package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
)

// ---- Skipping the friends in between ----

// A book from far away goes through every friend in between, so it's only as
// fast as the slowest of them. If both ends agree, they're introduced to each
// other instead: we send a new key along the way the book would come, and its
// owner answers with an address where that key can fetch that one book.
//
// Each side then sees the other's IP address, which is why both have to turn
// it on. Everything else is made up for the occasion. Our usual address is the
// same for all our friends, so a stranger who got it could compare notes with
// them. The friends in between see the address too, but only the holder of the
// new key can use it.

// introduction asks a book's owner to let someone in.
type introduction struct{ Key key.NodePublic }

// introduced is the owner's answer.
type introduced struct{ Addr tailcat.Addr }

const (
	directIdle  = 5 * time.Minute  // how long to keep a connection that isn't used
	directRetry = 10 * time.Minute // before asking again after it didn't work
	directWait  = 12 * time.Second // for a file, before getting it the usual way
	nearStall   = 5 * time.Second  // without data, before going back to the usual way
	maxDirect   = 6                // connections we make at once
	maxGuests   = 60
	worthMoving = 2 << 20 // bytes left, to make it worth switching in the middle of a file
)

// direct says whether we agree to connect directly to people we don't know.
func (st *State) direct() bool { return st.Direct && !st.HideIP }

func readJSON(r io.Reader, v any) error { return json.NewDecoder(io.LimitReader(r, 16<<10)).Decode(v) }

// introduce passes our key, or that of whoever asked us, towards a book's owner.
func (n *Node) introduce(ctx context.Context, name, id string, k key.NodePublic) (out introduced, err error) {
	body, err := json.Marshal(introduction{k})
	if err != nil {
		return out, err
	}
	res, err := n.askFor(ctx, name, "POST", bookPath+url.PathEscape(id)+"/direct", nil, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	defer res.Body.Close()
	if err := readJSON(res.Body, &out); err != nil {
		return introduced{}, err
	}
	return out, checkAddr(out.Addr)
}

func (n *Node) serveDirect(w http.ResponseWriter, r *http.Request) {
	var in introduction
	if err := readJSON(r.Body, &in); err != nil || in.Key.IsZero() {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	friend := friendOf(r)
	t, via, err := n.resolve(r.Context(), friend, r.PathValue("id"))
	var out introduced
	switch {
	case err != nil:
	case via != nil:
		out, err = n.introduce(r.Context(), via.Name, t.id, in.Key)
	case !t.wide: // friends are connected to us already
		err = errNotFound
	default:
		out.Addr, err = n.admitGuest(r.Context(), friend, in.Key, t.id)
	}
	n.replyJSON(w, out, err)
}

// ---- Fetching ----

// directs are our direct connections, by the source of the book.
type directs struct {
	mu    sync.Mutex
	links map[string]*directLink
}

type directLink struct {
	ctx   context.Context
	stop  context.CancelFunc
	ready atomic.Pointer[remote] // nil until connected, and once it's over
	used  atomic.Int64           // Unix seconds
	retry time.Time              // when to try again, once it's over
}

func (l *directLink) touch() { l.used.Store(time.Now().Unix()) }

// fail gives up on the connection. The book still comes the usual way.
func (l *directLink) fail() {
	l.ready.Store(nil)
	l.stop()
}

// directTo returns the direct connection for a source, which may not be ready
// yet, or nil if there won't be one. The first call starts making it.
func (n *Node) directTo(source string) *directLink {
	if !n.state().direct() || strings.HasPrefix(source, "/") {
		return nil
	}
	if steps, ok := n.catalog.stepsTo(source); ok && steps == 0 {
		return nil // it's the friend's own
	}
	d := &n.directs
	d.mu.Lock()
	defer d.mu.Unlock()
	busy := 0
	for s, l := range d.links {
		if l.ctx.Err() == nil {
			busy++
		} else if time.Now().After(l.retry) {
			delete(d.links, s)
		}
	}
	if l := d.links[source]; l != nil {
		if l.ctx.Err() != nil {
			return nil
		}
		return l
	}
	if busy >= maxDirect {
		return nil
	}
	l := &directLink{retry: time.Now().Add(directRetry)}
	l.ctx, l.stop = context.WithCancel(n.ctx)
	if d.links == nil {
		d.links = map[string]*directLink{}
	}
	d.links[source] = l
	go n.keepDirect(source, l)
	return l
}

// keepDirect makes a direct connection, and closes it when it's not needed.
func (n *Node) keepDirect(source string, l *directLink) {
	defer l.fail()
	ctx, cancel := context.WithTimeout(l.ctx, 45*time.Second)
	defer cancel()
	name, id, _ := strings.Cut(source, "/")
	k := key.NewNode()
	in, err := n.introduce(ctx, name, id, k.Public())
	if err == nil {
		in.Addr, err = n.checkRelay(ctx, in.Addr)
	}
	if err != nil {
		n.logf("not connecting directly: %v", err)
		return
	}
	r := newRemote(in.Addr, k, n.logf)
	defer r.close()
	if err := r.waitDirect(ctx); err != nil {
		n.logf("couldn't connect directly: %v", err)
		return
	}
	l.touch()
	l.ready.Store(r)
	for time.Since(time.Unix(l.used.Load(), 0)) < directIdle {
		select {
		case <-l.ctx.Done():
			return
		case <-time.After(directIdle / 10):
		}
	}
	n.directs.mu.Lock()
	l.retry = time.Time{} // it worked, so there's no need to wait
	n.directs.mu.Unlock()
}

// endDirects closes direct connections, to books from one friend or to all.
func (n *Node) endDirects(friend string) {
	d := &n.directs
	d.mu.Lock()
	defer d.mu.Unlock()
	for s, l := range d.links {
		if friend == "" || strings.HasPrefix(s, friend+"/") {
			l.fail()
			delete(d.links, s)
		}
	}
}

// checkRelay makes sure that an address from a stranger uses our own relay or
// a public one. Otherwise they could have us connect to anything, such as a
// device on our own network. It returns the address with the IP addresses that
// the relay has now.
func (n *Node) checkRelay(ctx context.Context, addr tailcat.Addr) (tailcat.Addr, error) {
	ci, err := tailcat.ParseAddr(addr)
	if err != nil {
		return "", err
	}
	if len(ci.Region) != 1 {
		return "", errors.New("an address without a relay")
	}
	if ours := n.state().Region; ours != nil && relaysIn(ci.Region[0], ours) {
		return addr, nil
	}
	public, err := tailcat.FetchDERPMap(ctx)
	if err != nil {
		return "", err
	}
	now := listedRelay(ci.Region[0], public)
	if now == nil {
		return "", errors.New("an address with a relay we don't know")
	}
	ci.Region[0] = now
	return ci.Addr(), nil
}

// friendsRelay does the same for a friend's address. Friends may use any relay,
// unless we hide our IP address: they could run one to find it out.
func (n *Node) friendsRelay(ctx context.Context, addr tailcat.Addr) (tailcat.Addr, error) {
	hide := n.state().HideIP
	if ci, err := tailcat.ParseAddr(addr); err == nil && !hide && slices.ContainsFunc(ci.Region[0].Nodes, func(x *tailcfg.DERPNode) bool { return x.InsecureForTests }) {
		return addr, nil
	}
	if hide {
		return n.checkRelay(ctx, addr)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second) // the address we have most likely works
	defer cancel()
	if now, err := n.checkRelay(ctx, addr); err == nil {
		return now, nil
	}
	return addr, nil
}

// listedRelay finds a relay in the public list by its name, and returns it with
// its current IP addresses, or nil if it isn't there.
func listedRelay(r *tailcfg.DERPRegion, public *tailcfg.DERPMap) *tailcfg.DERPRegion {
	for _, region := range public.Regions {
		now := *r
		now.Nodes = nil
		for _, x := range r.Nodes {
			for _, y := range region.Nodes {
				if x.HostName == y.HostName && x.CertName == y.CertName && x.DERPPort == y.DERPPort && x.STUNPort == y.STUNPort && x.InsecureForTests == y.InsecureForTests {
					node := *x
					node.IPv4, node.IPv6 = y.IPv4, y.IPv6
					now.Nodes = append(now.Nodes, &node)
				}
			}
		}
		if len(now.Nodes) > 0 {
			return &now
		}
	}
	return nil
}

// relaysIn says whether all the relays in a are also in b. An address may
// leave details out.
func relaysIn(a, b *tailcfg.DERPRegion) bool {
	same := func(a, b string) bool { return a == "" || a == b }
	for _, x := range a.Nodes {
		ok := false
		for _, y := range b.Nodes {
			ok = ok || x.HostName == y.HostName && same(x.IPv4, y.IPv4) && same(x.IPv6, y.IPv6) && same(x.CertName, y.CertName) &&
				x.DERPPort == y.DERPPort && x.STUNPort == y.STUNPort && x.InsecureForTests == y.InsecureForTests
		}
		if !ok {
			return false
		}
	}
	return len(a.Nodes) > 0
}

// waitDirect waits until data goes straight to the other side, and not
// through a relay, which would be no better than going through friends.
func (r *remote) waitDirect(ctx context.Context) error {
	s, err := r.session(ctx)
	if err != nil {
		return err
	}
	for {
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		res, err := s.client.DiscoPing(pctx)
		cancel()
		if err == nil && res.Endpoint != "" {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("no way through: %w", ctx.Err())
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// open gets a file, or part of it, without waiting long.
func (l *directLink) open(ctx context.Context, file, byteRange string) (*http.Response, error) {
	r := l.ready.Load()
	if r == nil {
		return nil, errUnavailable
	}
	l.touch()
	ctx, cancel := context.WithCancel(ctx)
	slow := time.AfterFunc(directWait, cancel)
	res, err := r.ask(ctx, "GET", guestPath+url.PathEscape(file), rangeHeader(byteRange), nil)
	if !slow.Stop() && err == nil {
		res.Body.Close()
		err = context.DeadlineExceeded
	}
	if err != nil {
		cancel()
		return nil, err
	}
	forget := context.AfterFunc(l.ctx, cancel) // so that ending it works at once
	context.AfterFunc(ctx, func() { forget() })
	return res, nil
}

// ---- Letting people in ----

// guests are people we don't know who may fetch one book each. They have a
// server of their own, with a new identity each time it starts.
type guests struct {
	mu    sync.Mutex
	srv   *tailcat.Server // nil while there are no guests
	http  *http.Server
	known map[key.NodePublic]*guest
}

type guest struct {
	book   string
	by     key.NodePublic // the friend they came through
	active int            // requests in progress
	used   time.Time
}

const guestPath = bookPath + "it/" // a guest's key says which book

func (n *Node) admitGuest(ctx context.Context, by *Friend, k key.NodePublic, book string) (tailcat.Addr, error) {
	if !n.state().direct() {
		return "", errNotFound
	}
	if f, i := n.lookup(k); f != nil || i != nil {
		return "", errNotFound
	}
	g := &n.guests
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.known[k] != nil || len(g.known) >= maxGuests || n.ctx.Err() != nil {
		return "", errNotFound
	}
	if g.srv == nil {
		if err := n.startGuests(ctx); err != nil {
			return "", err
		}
	}
	g.known[k] = &guest{book: book, by: by.Theirs, used: time.Now()}
	return g.srv.TailcatAddr(), nil
}

// startGuests starts the server for guests. guests.mu must be held.
func (n *Node) startGuests(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	g := &n.guests
	srv := &tailcat.Server{Key: key.NewNode(), PresharedKey: tailcat.NewPresharedKey(), Region: n.state().Region, Logf: n.logf}
	srv.AllowClient = func(k key.NodePublic) bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.known[k] != nil
	}
	ln, err := srv.Listen(ctx, "tcp", fmt.Sprintf(":%d", tunPort))
	if err != nil {
		srv.Close()
		return fmt.Errorf("letting someone in: %w", err)
	}
	g.srv, g.http, g.known = srv, tunnelServer(n.serveGuest), map[key.NodePublic]*guest{}
	go g.http.Serve(&peerListener{ln, n, srv})
	go func() {
		for {
			select {
			case <-n.ctx.Done():
			case <-time.After(time.Minute):
			}
			n.endGuests(func(g *guest) bool { return g.active == 0 && time.Since(g.used) > 2*directIdle })
			g.mu.Lock()
			over := g.srv != srv
			g.mu.Unlock()
			if over || n.ctx.Err() != nil {
				return
			}
		}
	}()
	return nil
}

// endGuests cuts off some guests, and closes their server if none are left.
func (n *Node) endGuests(which func(*guest) bool) {
	g := &n.guests
	g.mu.Lock()
	srv, server := g.srv, g.http
	var gone []key.NodePublic
	for k, one := range g.known {
		if which(one) {
			gone = append(gone, k)
			delete(g.known, k)
		}
	}
	empty := len(g.known) == 0
	if empty {
		g.srv, g.http = nil, nil
	}
	g.mu.Unlock()
	if srv == nil {
		return
	}
	for _, k := range gone {
		n.hangUp(k)
		srv.DisconnectClient(k)
		n.mu.Lock()
		delete(n.limiters, k)
		n.mu.Unlock()
	}
	if empty {
		server.Close()
		srv.Close()
	}
}

func everyone(*guest) bool { return true }

func (n *Node) serveGuest(w http.ResponseWriter, r *http.Request) {
	// Looked up on every request, like friends.
	k := r.Context().Value(peerCtxKey{}).(key.NodePublic)
	st, g := n.state(), &n.guests
	g.mu.Lock()
	one := g.known[k]
	if one != nil {
		one.active++
	}
	g.mu.Unlock()
	if one == nil {
		http.Error(w, "not allowed", http.StatusForbidden)
		return
	}
	defer func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		one.active--
		one.used = time.Now()
	}()
	file, ok := strings.CutPrefix(r.URL.Path, guestPath)
	switch {
	case !st.ShareWide || !st.direct():
		http.Error(w, "not allowed", http.StatusForbidden)
	case r.Method == "GET" && r.URL.Path == helloPath:
		w.WriteHeader(http.StatusNoContent)
	case r.Method == "GET" && ok:
		done, ok := n.limit(r.Context(), k)
		if !ok {
			http.Error(w, "too many requests at once", http.StatusServiceUnavailable)
			return
		}
		defer done()
		n.sendFile(w, r, "", one.book, file)
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}
