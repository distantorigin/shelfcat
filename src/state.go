package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

const inviteLifetime = 24 * time.Hour

// State is everything that survives a restart. It contains private keys.
type State struct {
	Key    key.NodePrivate      // our server identity, the same for all friends
	PSK    tailcat.PresharedKey // part of our address
	Region *tailcfg.DERPRegion  `json:",omitempty"` // pinned so our address never changes
	Server *Server              `json:",omitempty"` // our Audiobookshelf, or nil if not sharing
	// Friends of friends, however far. By default we see what they share, but
	// don't share ours with them. An earlier setting, saved as Wide, let books
	// go one step past a friend. That wasn't agreeing to this, so it's ignored.
	ShareWide bool `json:"Far,omitempty"`
	NearOnly  bool `json:",omitempty"` // don't search them, or pass anything along
	HideIP    bool `json:",omitempty"` // only connect through relays
	// As in a library where you ask for a book instead of walking around: we
	// answer searches, but never list our books.
	ClosedStacks bool       `json:",omitempty"`
	Direct       bool       `json:",omitempty"` // connect directly to people beyond our friends, if they agree
	KeepAfter    int        `json:",omitempty"` // minutes someone listens to a book before we add it to our library; 0 means never
	Tailnet      bool       `json:",omitempty"` // join a Tailscale network as a machine
	NoUpdates    bool       `json:",omitempty"` // don't look for new versions
	Page         *PageLogin `json:",omitempty"` // who may use our page; nil until chosen
	Apps         Apps       // for Audiobookshelf apps
	Friends      []*Friend
	Invites      []*Invite
	Queue        []Wanted `json:",omitempty"`
}

// Friend is someone we have paired with. Names are chosen locally and are
// never sent to anyone.
type Friend struct {
	Name   string
	Theirs key.NodePublic  // the key they connect to us with
	Mine   key.NodePrivate // the key we connect to them with; unique per friend
	Addr   tailcat.Addr    // where they are
}

// Invite is a code that hasn't been used yet. The code carries the private
// half of Temp, which is only good for pairing, once.
type Invite struct {
	Name    string
	Temp    key.NodePublic
	Mine    key.NodePrivate
	Expires time.Time
}

func loadState(dir string) (*State, error) {
	b, err := readFile(filepath.Join(dir, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return &State{Key: key.NewNode(), PSK: tailcat.NewPresharedKey()}, nil
	}
	if err != nil {
		return nil, err
	}
	st := new(State)
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("reading saved state: %w", err)
	}
	if st.Key.IsZero() || st.PSK.IsZero() {
		return nil, errors.New("saved state has no identity key")
	}
	return st, nil
}

func (st *State) save(dir string) error { return writeJSON(dir, "state.json", st) }

// writeJSON atomically replaces dir/name, readable only by this user.
func writeJSON(dir, name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, name+".*.tmp") // created with mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no-op once renamed
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return insist(func() error { return os.Rename(f.Name(), filepath.Join(dir, name)) })
}

func readFile(name string) (b []byte, err error) {
	err = insist(func() error { b, err = os.ReadFile(name); return err })
	return b, err
}

// insist retries for up to a second. On Windows, files can't be opened or
// replaced while something else, like a virus scanner, has them open.
func insist(f func() error) error {
	for try := 0; ; try++ {
		err := f()
		if err == nil || errors.Is(err, os.ErrNotExist) || try == 14 {
			return err
		}
		time.Sleep(time.Duration(try) * 10 * time.Millisecond)
	}
}

// Names are used in commands and in source references, so keep them simple.
var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)

func (st *State) checkNewName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("%q can't be used as a name: use up to 32 lowercase letters, digits and dashes", name)
	}
	for _, f := range st.Friends {
		if f.Name == name {
			return fmt.Errorf("you already have a friend called %q", name)
		}
	}
	for _, i := range st.Invites {
		if i.Name == name && time.Now().Before(i.Expires) {
			return fmt.Errorf("there is already an unused invite for %q; remove it first to make a new one", name)
		}
	}
	return nil
}

func (st *State) dropExpiredInvites(now time.Time) {
	st.Invites = slices.DeleteFunc(st.Invites, func(i *Invite) bool { return !now.Before(i.Expires) })
}

// An invite code is for pasting into a friend's Shelfcat. It isn't a web link,
// because we can't know where their page is.
const linkPrefix = "shelfcat:"

type link struct {
	Addr tailcat.Addr    `json:"a"`
	Key  key.NodePrivate `json:"k"`
}

func (l link) String() string {
	b, err := json.Marshal(l)
	if err != nil {
		panic(err)
	}
	return linkPrefix + base64.RawURLEncoding.EncodeToString(b)
}

func parseLink(s string) (l link, err error) {
	bad := errors.New("that isn't a complete invite code; copy all of it, starting with \"shelfcat:\"")
	rest, ok := strings.CutPrefix(strings.TrimSpace(s), linkPrefix)
	if !ok {
		return l, bad
	}
	b, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil || json.Unmarshal(b, &l) != nil || l.Key.IsZero() || checkAddr(l.Addr) != nil {
		return link{}, bad
	}
	return l, nil
}

// checkAddr validates an address received from someone else.
func checkAddr(a tailcat.Addr) error {
	if len(a) > 4096 {
		return errors.New("address too long")
	}
	ci, err := tailcat.ParseAddr(a)
	if err != nil {
		return err
	}
	if ci.ServerPublic.IsZero() || ci.ServerDiscoPublic.IsZero() || len(ci.Region) != 1 || len(ci.Region[0].Nodes) == 0 {
		return errors.New("incomplete address")
	}
	return nil
}
