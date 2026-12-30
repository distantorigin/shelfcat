package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

const (
	ownPath   = "/.shelfcat/"
	pairPath  = ownPath + "pair"
	helloPath = ownPath + "hello"
	tunPort   = 80
)

// Node shares our library with friends and reaches theirs.
type Node struct {
	dir  string
	logf logger.Logf
	srv  *tailcat.Server
	http *http.Server
	lib  Library

	ctx     context.Context // ends when the node closes
	cancel  context.CancelFunc
	routes  *http.ServeMux
	recheck chan struct{} // nudges watchFriends
	handles handles
	slots   chan struct{} // limits how many transfers run at once
	relayed chan struct{} // limits how many downloads we pass along at once

	mu       sync.Mutex
	st       *State
	remotes  map[string]*remote     // by friend name, created on first use
	conns    map[*peerConn]struct{} // open connections from friends
	updates  updates
	contacts map[key.NodePublic]*contact     // by friend
	online   map[string]bool                 // by friend name, as of the last check
	arrived  chan struct{}                   // closed and replaced when a friend comes online
	nearOnly map[key.NodePublic]bool         // friends who said they don't share with friends of friends
	closed   map[key.NodePublic]bool         // friends whose books can only be searched
	paired   map[key.NodePublic]pairedInvite // recently used invites, by their key
	joining  joining
	limiters map[key.NodePublic]chan struct{} // requests in progress, by friend
	passing  map[key.NodePublic]chan struct{} // the same, but only downloads we pass along

	transfers []*Transfer // newest first

	// For Audiobookshelf apps.
	catalog  catalog
	directs  directs
	guests   guests
	places   *listeners
	syncing  sync.Mutex   // held while syncing places
	added    atomic.Int64 // when a transfer last finished, in Unix milliseconds
	caughtUp atomic.Int64 // when that was last tried, in Unix milliseconds
	apps     *appServer
	appsAddr string // where they connect, when turned on
	appsErr  error  // why that failed at startup, if it did
}

// nodeOptions are only changed by tests.
type nodeOptions struct {
	// relayNow looks up our relay again. If it's gone, it returns nil.
	relayNow func(context.Context, *tailcfg.DERPRegion) *tailcfg.DERPRegion
	// fallback replaces a relay that is gone. If nil, the nearest is used.
	fallback *tailcfg.DERPRegion
	appsAddr string
	// updates is where to ask about new versions. If empty, we don't.
	updates string
}

func startNode(dir string, logf logger.Logf, opt nodeOptions) (*Node, error) {
	st, err := loadState(dir)
	if err != nil {
		return nil, err
	}
	n := &Node{
		dir: dir, logf: logf, st: st,
		remotes:  map[string]*remote{},
		conns:    map[*peerConn]struct{}{},
		online:   map[string]bool{},
		contacts: map[key.NodePublic]*contact{},
		arrived:  make(chan struct{}),
		nearOnly: map[key.NodePublic]bool{},
		closed:   map[key.NodePublic]bool{},
		paired:   map[key.NodePublic]pairedInvite{},
		limiters: map[key.NodePublic]chan struct{}{},
		passing:  map[key.NodePublic]chan struct{}{},
		recheck:  make(chan struct{}, 1),
		slots:    make(chan struct{}, 2),
		relayed:  make(chan struct{}, 12),
		updates:  updates{url: opt.updates, now: make(chan struct{}, 1)},
	}
	raw := st.Key.Raw32()
	mac := hmac.New(sha256.New, raw[:])
	mac.Write([]byte("shelfcat book handles"))
	n.handles.secret = mac.Sum(nil)
	mac = hmac.New(sha256.New, raw[:])
	mac.Write([]byte("shelfcat app IDs"))
	n.catalog = catalog{secret: mac.Sum(nil), lists: map[string]*friendList{}, onward: map[string]*friendList{}, sent: map[string]sentList{}, found: map[string]*item{}, missed: map[string]time.Time{}, details: map[string]*openItem{}}
	if n.places, err = loadListeners(dir); err != nil {
		return nil, err
	}
	n.loadContacts()
	n.apps = newAppServer(n)
	n.appsAddr = cmp.Or(opt.appsAddr, fmt.Sprintf(":%d", appsPort))

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if opt.relayNow == nil {
		opt.relayNow = relayNow
	}
	if st.Region != nil {
		if st.Region = opt.relayNow(ctx, st.Region); st.Region == nil {
			// Friends learn our new address when we next contact them.
			logf("our relay is gone; choosing another")
			st.Region = opt.fallback
		}
	}

	n.ctx, n.cancel = context.WithCancel(context.Background())
	n.routes = n.friendRoutes()
	n.srv = &tailcat.Server{
		Key:          st.Key,
		PresharedKey: st.PSK,
		Region:       st.Region,
		Logf:         logf,
		AllowClient:  n.allowClient,
	}
	fail := func(err error) (*Node, error) {
		n.cancel()
		n.srv.Close()
		return nil, err
	}
	ln, err := n.srv.Listen(ctx, "tcp", fmt.Sprintf(":%d", tunPort))
	if err != nil {
		return fail(fmt.Errorf("connecting to the relay: %w", err))
	}
	if st.Region == nil {
		ci, err := tailcat.ParseAddr(n.srv.TailcatAddr())
		if err != nil {
			return fail(err)
		}
		st.Region = ci.Region[0]
	}
	if err := st.save(dir); err != nil {
		return fail(err)
	}
	n.lib.Set(st.Server)
	n.http = tunnelServer(n.serveTunnel)
	go n.http.Serve(&peerListener{ln, n, n.srv})
	go n.watchFriends(n.ctx)
	go n.savePlaces(n.ctx)
	go n.keepPlaces(n.ctx)
	if opt.updates != "" {
		go n.watchUpdates(n.ctx)
	}
	if st.Apps.On {
		n.appsErr = n.apps.apply(true, n.appsAddr)
	}
	n.resumeTransfers()
	return n, nil
}

// tunnelServer serves connections from a peerListener.
func tunnelServer(h http.HandlerFunc) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, peerCtxKey{}, c.(*peerConn).key)
		},
	}
}

// relayNow looks up a relay we chose earlier, as its IP address may have
// changed. It returns nil only if the relay is gone for good. If two friends
// both moved to another, neither could find the other again, so one that is
// only down for now has to be waited for.
func relayNow(ctx context.Context, r *tailcfg.DERPRegion) *tailcfg.DERPRegion {
	for _, node := range r.Nodes {
		if node.InsecureForTests || node.HostName == "" {
			return r
		}
	}
	mctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	public, err := tailcat.FetchDERPMap(mctx)
	if err != nil {
		return r // perhaps the internet itself is down
	}
	if now := listedRelay(r, public); now != nil {
		return now
	}
	if relayAnswers(ctx, r) {
		return r
	}
	return nil
}

func relayAnswers(ctx context.Context, r *tailcfg.DERPRegion) bool {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	for _, node := range r.Nodes {
		host := node.HostName
		if node.DERPPort > 0 {
			host = net.JoinHostPort(host, fmt.Sprint(node.DERPPort))
		}
		req, err := http.NewRequestWithContext(ctx, "GET", "https://"+host+"/derp/probe", nil)
		if err != nil {
			continue
		}
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return true
			}
		}
	}
	return false
}

func (n *Node) Close() {
	n.cancel()
	n.apps.apply(false, "")
	n.endDirects("")
	n.endGuests(everyone)
	n.http.Close()
	if err := n.places.save(); err != nil {
		n.logf("saving places: %v", err)
	}
	n.saveContacts()
	n.lib.Set(nil)
	for _, t := range n.Transfers() { // they keep what has arrived
		select {
		case <-t.over:
		case <-time.After(3 * time.Second):
		}
	}
	n.mu.Lock()
	remotes := n.remotes
	n.remotes = map[string]*remote{}
	n.mu.Unlock()
	for _, r := range remotes {
		r.close()
	}
	n.srv.Close()
}

// update applies fn to the state and saves it, undoing fn if either fails.
// Friends and Invites are shared with readers, so fn must replace, not modify, them.
func (n *Node) update(fn func(*State) error) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	next := *n.st
	next.Friends = slices.Clone(n.st.Friends)
	next.Invites = slices.Clone(n.st.Invites)
	next.Queue = slices.Clone(n.st.Queue)
	next.dropExpiredInvites(time.Now())
	if err := fn(&next); err != nil {
		return err
	}
	if err := next.save(n.dir); err != nil {
		return err
	}
	n.st = &next
	return nil
}

// state returns the current state, which must not be modified.
func (n *Node) state() *State {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.st
}

// lookup says who a key belongs to: a friend, an open invite, or neither.
func (n *Node) lookup(k key.NodePublic) (*Friend, *Invite) {
	st := n.state()
	for _, f := range st.Friends {
		if f.Theirs == k {
			return f, nil
		}
	}
	for _, i := range st.Invites {
		if i.Temp == k && time.Now().Before(i.Expires) {
			return nil, i
		}
	}
	return nil, nil
}

func (n *Node) allowClient(k key.NodePublic) bool {
	f, i := n.lookup(k)
	if f != nil || i != nil {
		return true
	}
	_, ok := n.recentlyPaired(k)
	return ok
}

// ---- Pairing ----

type pairRequest struct {
	Key  key.NodePublic // what the joiner will connect to us with
	Addr tailcat.Addr   // where the joiner is
}

type pairResponse struct {
	Key key.NodePublic // what we will connect to the joiner with
}

// pairedInvite lets the friend who used an invite ask again for the reply, in
// case it was lost on the way. It's no use to anyone else.
type pairedInvite struct {
	friend key.NodePublic
	reply  pairResponse
	until  time.Time
}

const pairRetryTime = 2 * time.Minute

func (n *Node) recentlyPaired(k key.NodePublic) (pairedInvite, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p, ok := n.paired[k]
	return p, ok && time.Now().Before(p.until)
}

func (n *Node) Invite(name string) (string, error) {
	temp, mine := key.NewNode(), key.NewNode()
	err := n.update(func(st *State) error {
		if err := st.checkNewName(name); err != nil {
			return err
		}
		st.Invites = append(st.Invites, &Invite{
			Name: name, Temp: temp.Public(), Mine: mine, Expires: time.Now().Round(0).Add(inviteLifetime), // Round, as only the time of day counts time spent asleep
		})
		return nil
	})
	if err != nil {
		return "", err
	}
	return link{Addr: n.srv.TailcatAddr(), Key: temp}.String(), nil
}

// joining is the last invite we tried, and the key we sent with it.
type joining struct {
	invite string
	key    key.NodePrivate
}

// joinKey is the same each time for one invite. If a friend's side accepted us
// but we never heard, it only answers that key when we try again.
func (n *Node) joinKey(invite string) key.NodePrivate {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.joining.invite != invite {
		n.joining = joining{invite, key.NewNode()}
	}
	return n.joining.key
}

func (n *Node) Join(ctx context.Context, linkText, name string) error {
	l, err := parseLink(linkText)
	if err != nil {
		return err
	}
	ci, _ := tailcat.ParseAddr(l.Addr)
	if ci.ServerPublic.NodePublic == n.srv.Key.Public() {
		return errors.New("that's your own invite code; send it to a friend")
	}
	check := func(st *State) error {
		for _, f := range st.Friends {
			if fi, _ := tailcat.ParseAddr(f.Addr); fi.ServerPublic.NodePublic == ci.ServerPublic.NodePublic {
				return fmt.Errorf("you're already connected to them, as %s. To connect again, remove %s first", f.Name, f.Name)
			}
		}
		return st.checkNewName(name)
	}
	if err := check(n.state()); err != nil {
		return err
	}

	mine := n.joinKey(l.String())
	body, err := json.Marshal(pairRequest{Key: mine.Public(), Addr: n.srv.TailcatAddr()})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	var pr pairResponse
	for try := 1; ; try++ {
		// A friend's side that already accepted us answers a repeat the same way.
		tctx, tcancel := context.WithTimeout(ctx, 20*time.Second)
		retry, err := n.pairOnce(tctx, l, body, &pr)
		tcancel()
		if err == nil {
			break
		}
		if !retry || try == 3 || ctx.Err() != nil {
			return err
		}
	}
	err = n.update(func(st *State) error {
		// They may have just used an invite of ours, too, which is fine.
		for _, f := range st.Friends {
			if f.Theirs == pr.Key {
				return fmt.Errorf("you're already connected to them, as %s", f.Name)
			}
		}
		if err := st.checkNewName(name); err != nil {
			return err
		}
		st.Friends = append(st.Friends, &Friend{Name: name, Theirs: pr.Key, Mine: mine, Addr: l.Addr})
		return nil
	})
	n.checkNow()
	return err
}

func (n *Node) pairOnce(ctx context.Context, l link, body []byte, out *pairResponse) (retry bool, _ error) {
	r := newRemote(l.Addr, l.Key, n.logf)
	r.lookUp = n.friendsRelay
	defer r.close()
	req, err := http.NewRequestWithContext(ctx, "POST", "http://shelfcat"+pairPath, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	res, err := r.RoundTrip(req)
	if err != nil {
		n.logf("pairing: %v", err)
		return true, errors.New("couldn't reach your friend. Shelfcat has to be running on their computer, and the code must be unused and less than a day old")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return false, errors.New("this invite has already been used or was cancelled. Ask your friend for a new one")
	}
	err = json.NewDecoder(io.LimitReader(res.Body, 8<<10)).Decode(out)
	if err != nil || out.Key.IsZero() {
		return true, errors.New("your friend's Shelfcat sent a reply that doesn't make sense. Ask for a new invite")
	}
	return false, nil
}

func (n *Node) servePair(w http.ResponseWriter, r *http.Request, temp key.NodePublic, inv *Invite) {
	var pr pairRequest
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&pr)
	if err != nil || pr.Key.IsZero() || checkAddr(pr.Addr) != nil {
		http.Error(w, "bad pairing request", http.StatusBadRequest)
		return
	}
	reply := func(p pairResponse) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(p)
	}
	if inv == nil {
		if p, ok := n.recentlyPaired(temp); ok && p.friend == pr.Key {
			reply(p.reply)
			return
		}
		http.Error(w, "invite can't be used", http.StatusForbidden)
		return
	}
	err = n.update(func(st *State) error {
		i := slices.Index(st.Invites, inv)
		if i < 0 {
			return errors.New("invite already used")
		}
		if slices.ContainsFunc(st.Friends, func(f *Friend) bool { return f.Theirs == pr.Key }) {
			return errors.New("key already in use")
		}
		st.Invites = slices.Delete(st.Invites, i, i+1)
		st.Friends = append(st.Friends, &Friend{Name: inv.Name, Theirs: pr.Key, Mine: inv.Mine, Addr: pr.Addr})
		return nil
	})
	if err != nil {
		http.Error(w, "invite can't be used", http.StatusForbidden)
		return
	}
	n.mu.Lock()
	n.paired[temp] = pairedInvite{pr.Key, pairResponse{inv.Mine.Public()}, time.Now().Add(pairRetryTime)}
	n.mu.Unlock()
	time.AfterFunc(pairRetryTime, func() {
		n.mu.Lock()
		delete(n.paired, temp)
		n.mu.Unlock()
		n.disconnect(temp)
	})
	reply(pairResponse{inv.Mine.Public()})
}

// Remove forgets a friend, or cancels an unused invite, effective immediately.
func (n *Node) Remove(name string) error {
	var gone key.NodePublic
	err := n.update(func(st *State) error {
		for i, f := range st.Friends {
			if f.Name == name {
				gone = f.Theirs
				st.Friends = slices.Delete(st.Friends, i, i+1)
				return nil
			}
		}
		for i, inv := range st.Invites {
			if inv.Name == name {
				gone = inv.Temp
				st.Invites = slices.Delete(st.Invites, i, i+1)
				return nil
			}
		}
		return fmt.Errorf("you don't have a friend or invite called %q", name)
	})
	if err != nil {
		return err
	}
	n.disconnect(gone)
	n.endDirects(name)
	n.endGuests(func(g *guest) bool { return g.by == gone })
	n.handles.forget(gone)
	n.catalog.forget(name)
	n.mu.Lock()
	r := n.remotes[name]
	delete(n.remotes, name)
	delete(n.online, name)
	delete(n.limiters, gone)
	delete(n.passing, gone)
	delete(n.nearOnly, gone)
	delete(n.closed, gone)
	delete(n.contacts, gone)
	n.mu.Unlock()
	if r != nil {
		r.close()
	}
	return nil
}

// ---- Settings ----

// Reach is who we connect to, and how.
type Reach struct{ SeeWide, ShareWide, ClosedStacks, Direct, HideIP bool }

func (n *Node) SetReach(r Reach) error {
	err := n.update(func(st *State) error {
		st.NearOnly, st.ShareWide, st.ClosedStacks, st.Direct, st.HideIP = !r.SeeWide, r.ShareWide, r.ClosedStacks, r.Direct, r.HideIP
		return nil
	})
	if err != nil {
		return err
	}
	st := n.state()
	if !st.direct() {
		n.endDirects("")
	}
	if !st.direct() || !st.ShareWide {
		n.endGuests(everyone)
	}
	n.checkNow() // tells friends whether to send their friends' searches
	return nil
}

// SetServer changes which Audiobookshelf we share and add books to; nil for none.
func (n *Node) SetServer(ctx context.Context, srv *Server) error {
	if srv != nil {
		u, err := url.Parse(srv.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return fmt.Errorf("%q isn't a web address like http://localhost:13378", srv.URL)
		}
		if srv.Key == "" || strings.ContainsFunc(srv.Key, func(r rune) bool { return r <= ' ' || r > '~' }) {
			return errors.New("that isn't an Audiobookshelf API key")
		}
		libs, err := srv.libraries(ctx)
		if err != nil {
			return err
		}
		if len(libs) == 0 {
			return errors.New("that API key's user can't see any libraries")
		}
	}
	if err := n.update(func(st *State) error { st.Server = srv; return nil }); err != nil {
		return err
	}
	n.lib.Set(srv)
	return nil
}

// ---- Reaching friends ----

func (n *Node) remote(name string) *remote {
	n.mu.Lock()
	defer n.mu.Unlock()
	if r := n.remotes[name]; r != nil {
		return r
	}
	if n.ctx.Err() != nil {
		return nil
	}
	for _, f := range n.st.Friends {
		if f.Name == name {
			r := newRemote(f.Addr, f.Mine, n.logf)
			r.from, r.lookUp = n.contactOf(f.Theirs), n.friendsRelay
			n.remotes[name] = r
			return r
		}
	}
	return nil
}

// addrHeader tells friends our current address, in case it changed.
const addrHeader = "X-Shelfcat-Addr"

// Online reports whether a friend answers right now.
func (n *Node) Online(ctx context.Context, name string) bool {
	r := n.remote(name)
	if r == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, onlineTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://shelfcat"+helloPath, nil)
	if err != nil {
		return false
	}
	req.Header.Set(addrHeader, string(n.srv.TailcatAddr()))
	n.sayOnward(req.Header)
	res, err := r.RoundTrip(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return false
	}
	for _, f := range n.state().Friends {
		if f.Name == name {
			n.heardOnward(f, res.Header)
		}
	}
	return true
}

// moved records a friend's new address. The identity in it can't change.
func (n *Node) moved(friend *Friend, addr tailcat.Addr) {
	if addr == friend.Addr || checkAddr(addr) != nil {
		return
	}
	was, err1 := tailcat.ParseAddr(friend.Addr)
	now, err2 := tailcat.ParseAddr(addr)
	if err1 != nil || err2 != nil || was.ServerPublic != now.ServerPublic {
		return
	}
	err := n.update(func(st *State) error {
		i := slices.Index(st.Friends, friend)
		if i < 0 {
			return errNotFound
		}
		f := *friend
		f.Addr = addr
		st.Friends[i] = &f
		return nil
	})
	if err != nil {
		return
	}
	n.mu.Lock()
	r := n.remotes[friend.Name]
	delete(n.remotes, friend.Name)
	n.mu.Unlock()
	if r != nil {
		r.close()
	}
	n.checkNow()
}

const (
	checkEvery = 45 * time.Second
	checkAgain = 5 * time.Second // after someone stops answering, a few times
	// When either side has just restarted, the first handshake tends to go to
	// an old address, and the tunnel only tries again after 5 seconds.
	onlineTimeout = 12 * time.Second
)

// watchFriends keeps track of who is online. Doing it in the background means
// a search never waits for someone who is offline, and tunnels are already
// open when it starts.
func (n *Node) watchFriends(ctx context.Context) {
	missed := map[key.NodePublic]int{} // checks in a row
	for {
		friends := n.state().Friends
		up := make([]bool, len(friends))
		var wg sync.WaitGroup
		for i, f := range friends {
			wg.Go(func() {
				up[i] = n.Online(ctx, f.Name)
				n.setOnline(f.Name, up[i])
			})
		}
		wg.Wait()
		wait := checkEvery
		for i, f := range friends {
			if up[i] {
				delete(missed, f.Theirs)
			} else if missed[f.Theirs]++; missed[f.Theirs] <= 3 {
				wait = checkAgain
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-n.recheck:
		case <-time.After(wait):
		}
	}
}

func (n *Node) setOnline(name string, up bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if up && !n.online[name] {
		close(n.arrived)
		n.arrived = make(chan struct{})
	}
	n.online[name] = up
	if up {
		for _, f := range n.st.Friends {
			if f.Name == name {
				n.contactOf(f.Theirs).seen.Store(time.Now().Unix())
			}
		}
	}
}

// checkedAll reports whether we've found out who is online since we started.
func (n *Node) checkedAll() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return !slices.ContainsFunc(n.st.Friends, func(f *Friend) bool { _, ok := n.online[f.Name]; return !ok })
}

func (n *Node) checkNow() {
	select {
	case n.recheck <- struct{}{}:
	default:
	}
}

// sawOnline is called when a friend contacts us, so we can contact them.
func (n *Node) sawOnline(name string) {
	n.mu.Lock()
	known := n.online[name]
	n.mu.Unlock()
	if !known {
		n.checkNow()
	}
}
