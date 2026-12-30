package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

func setDirect(t testing.TB, on bool, nodes ...*Node) {
	t.Helper()
	for _, n := range nodes {
		st := n.state()
		if err := n.SetReach(Reach{SeeWide: !st.NearOnly, ShareWide: st.ShareWide, Direct: on}); err != nil {
			t.Fatal(err)
		}
	}
}

func (n *Node) guestCount() int {
	n.guests.mu.Lock()
	defer n.guests.mu.Unlock()
	return len(n.guests.known)
}

// me - ann - bea - cat, who has the book.
func TestDirect(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	bea, _ := start(t, newDir(t, reg))
	cat, _ := start(t, newDir(t, reg))
	data := randomBytes(6 << 20)
	share(t, cat, newFakeABS(t, fakeBook{"cat-id", "Far Book", "", "", oneFile(data), 0}, fakeBook{"other", "Other", "", "", oneFile([]byte("other")), 0}))
	pair(t, ann, me, "ann", "me")
	pair(t, bea, ann, "bea", "ann")
	pair(t, cat, bea, "cat", "bea")
	setWide(t, true, cat)
	eventually(t, "the book to arrive", 40*time.Second, func() bool {
		refreshLists(me, ann, bea, cat)
		return strings.Contains(onShelf(me), "Far Book")
	})
	v := me.View(t.Context())
	src := v.items[slices.IndexFunc(v.items, func(it *item) bool { return it.Title == "Far Book" })].sources
	if steps, ok := me.catalog.stepsTo(src[0]); !ok || steps != 2 {
		t.Fatalf("steps: %d, %v", steps, ok)
	}
	book, err := me.open(t.Context(), Book{}, src)
	if err != nil {
		t.Fatal(err)
	}
	read := func(r io.Reader, want []byte) {
		t.Helper()
		if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("got %d bytes, want %d: %v", len(got), len(want), err)
		}
	}
	begin := func() *resumer {
		t.Helper()
		r := book.file(t.Context(), book.files[0]).(*resumer)
		t.Cleanup(func() { r.Close() })
		if _, err := io.ReadFull(r, make([]byte, 1000)); err != nil {
			t.Fatal(err)
		}
		return r
	}

	// It takes both ends to agree.
	r := begin()
	if r.link != nil || r.near {
		t.Error("connecting directly without having turned it on")
	}
	read(r, data[1000:])
	setDirect(t, true, me)
	r = begin()
	eventually(t, "it to give up", 20*time.Second, func() bool { return r.link.ctx.Err() != nil })
	read(r, data[1000:])
	if r.near || cat.guestCount() != 0 {
		t.Error("connected directly to someone who hadn't turned it on")
	}

	// It starts the usual way, and changes over in the middle of the file.
	setDirect(t, true, cat)
	me.endDirects("") // forget that it didn't work
	r = begin()
	eventually(t, "a direct connection", 40*time.Second, func() bool { return r.link.ready.Load() != nil })
	read(r, data[1000:])
	if !r.near {
		t.Error("didn't change over")
	}

	// Someone who paused for long carries on with the same connection.
	r = begin()
	if !r.near {
		t.Fatal("didn't begin directly")
	}
	r.last = time.Now().Add(-pausedFor)
	r.stop() // as when the other side gives up
	read(r, data[1000:])
	if !r.near || r.link.ctx.Err() != nil {
		t.Error("pausing ended the direct connection")
	}

	// Nothing goes through the friends in between any more.
	var release []func()
	for range cap(ann.relayed) {
		done, ok := acquire(t.Context(), ann.relayed, 5*time.Second)
		if !ok {
			t.Fatal("ann is still busy")
		}
		release = append(release, done)
	}
	quick, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	read(book.file(quick, book.files[0]), data)
	for _, done := range release {
		done()
	}

	// The key is for one book, and nothing else.
	near := r.link.ready.Load()
	for _, path := range []string{booksPath, sharedPath, searchPath + "?q=other", bookPath + "other/ino-a.mp3", bookPath + "other", guestPath, guestPath + "nothing"} {
		if res, err := near.ask(t.Context(), "GET", path, nil, nil); err == nil {
			res.Body.Close()
			t.Errorf("a guest could get %s", path)
		}
	}
	if near.addr == cat.srv.TailcatAddr() || strings.Contains(string(near.addr), string(cat.srv.TailcatAddr())) {
		t.Error("a stranger got the address that friends use")
	}
	stranger := newRemote(near.addr, key.NewNode(), quiet)
	defer stranger.close()
	sctx, scancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer scancel()
	if res, err := stranger.ask(sctx, "GET", helloPath, nil, nil); err == nil {
		res.Body.Close()
		t.Error("someone else could use the address")
	}

	// If the owner changes their mind, it goes back to the usual way.
	r = begin()
	if !r.near {
		t.Error("the second time should start out direct")
	}
	setDirect(t, false, cat)
	if cat.guestCount() != 0 {
		t.Error("guests stayed after it was turned off")
	}
	off := time.Now()
	read(r, data[1000:])
	if d := time.Since(off); d > 15*time.Second {
		t.Errorf("a gap of %v in the middle of a book", d)
	}
	if r.near {
		t.Error("still direct after the owner turned it off")
	}

	// Removing a friend also cuts off whoever came through them.
	setDirect(t, true, cat)
	me.endDirects("")
	r = begin()
	eventually(t, "another direct connection", 40*time.Second, func() bool { return r.link.ready.Load() != nil })
	if err := cat.Remove("bea"); err != nil {
		t.Fatal(err)
	}
	if cat.guestCount() != 0 {
		t.Error("a guest stayed after the friend they came through was removed")
	}
}

// Friends don't get let in as guests, and nobody can take up all the room.
func TestGuests(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	n, _ := start(t, newDir(t, reg))
	f, _ := start(t, newDir(t, reg))
	pair(t, n, f, "n", "f")
	setWide(t, true, n)
	friend := n.state().Friends[0]
	admit := func(k key.NodePublic) error { _, err := n.admitGuest(t.Context(), friend, k, "x"); return err }
	k := key.NewNode().Public()
	if admit(k) == nil {
		t.Error("let someone in while it's off")
	}
	setDirect(t, true, n)
	if err := admit(k); err != nil {
		t.Fatal(err)
	}
	first := n.guests.srv.TailcatAddr()
	if admit(k) == nil || admit(friend.Theirs) == nil {
		t.Error("a key was used for two things")
	}
	for range maxGuests + 5 {
		admit(key.NewNode().Public())
	}
	if n.guestCount() != maxGuests {
		t.Errorf("%d guests", n.guestCount())
	}
	n.endGuests(everyone)
	if err := admit(k); err != nil || n.guests.srv.TailcatAddr() == first {
		t.Errorf("starting again: %v, or the same address", err)
	}
	n.SetReach(Reach{SeeWide: true, ShareWide: true, Direct: true, HideIP: true})
	if n.guestCount() != 0 || admit(key.NewNode().Public()) == nil {
		t.Error("let someone in while hiding our address")
	}
}

func TestStrangersRelay(t *testing.T) {
	t.Parallel()
	ours := &tailcfg.DERPRegion{RegionID: 1, Nodes: []*tailcfg.DERPNode{{HostName: "relay.example.com", IPv4: "192.0.2.1"}}}
	for _, c := range []struct {
		node *tailcfg.DERPNode
		ok   bool
	}{
		{&tailcfg.DERPNode{HostName: "relay.example.com"}, true},
		{&tailcfg.DERPNode{HostName: "relay.example.com", IPv4: "192.0.2.1"}, true},
		{&tailcfg.DERPNode{HostName: "relay.example.com", IPv4: "192.168.1.1"}, false},
		{&tailcfg.DERPNode{HostName: "relay.example.com", DERPPort: 8080}, false},
		{&tailcfg.DERPNode{HostName: "router.local"}, false},
	} {
		if got := relaysIn(&tailcfg.DERPRegion{Nodes: []*tailcfg.DERPNode{c.node}}, ours); got != c.ok {
			t.Errorf("%+v: %v", c.node, got)
		}
	}
	if relaysIn(&tailcfg.DERPRegion{}, ours) {
		t.Error("no relay at all")
	}

	// A public relay is known by its name, and may have moved.
	public := &tailcfg.DERPMap{Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{1: ours}}
	old := &tailcfg.DERPRegion{RegionID: 1, Nodes: []*tailcfg.DERPNode{{HostName: "relay.example.com", IPv4: "192.168.1.1"}}}
	if now := listedRelay(old, public); now == nil || now.Nodes[0].IPv4 != "192.0.2.1" || old.Nodes[0].IPv4 != "192.168.1.1" {
		t.Errorf("found %+v", now)
	}
	old.Nodes[0].HostName = "router.local"
	if now := listedRelay(old, public); now != nil {
		t.Errorf("found %+v", now)
	}
}

// Someone who hides their IP address must not connect to a server that a
// friend made up, as that friend would then see it.
func TestHiddenFromFriendsRelay(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	a, _ := start(t, newDir(t, reg))
	if err := a.SetReach(Reach{SeeWide: true, HideIP: true}); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	connected := make(chan struct{})
	go func() {
		if c, err := ln.Accept(); err == nil {
			c.Close()
			close(connected)
		}
	}()
	ci, err := tailcat.ParseAddr(a.srv.TailcatAddr())
	if err != nil {
		t.Fatal(err)
	}
	ci.ServerPublic.NodePublic = key.NewNode().Public()
	ci.Region = []*tailcfg.DERPRegion{{RegionID: 1, Nodes: []*tailcfg.DERPNode{{HostName: "spy.example", IPv4: "127.0.0.1", IPv6: "none", DERPPort: ln.Addr().(*net.TCPAddr).Port}}}}
	if err := a.update(func(st *State) error {
		st.Friends = append(st.Friends, &Friend{Name: "spy", Theirs: key.NewNode().Public(), Mine: key.NewNode(), Addr: ci.Addr()})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if a.Online(t.Context(), "spy") {
		t.Error("spy is online")
	}
	select {
	case <-connected:
		t.Error("connected to a friend's own relay")
	default:
	}
}

func FuzzIntroduction(f *testing.F) {
	f.Add([]byte(`{"Key":"nodekey:00"}`))
	f.Add([]byte(`{"Addr":"tcabc"}`))
	n := &Node{st: &State{}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.Fuzz(func(t *testing.T, b []byte) {
		var in introduction
		readJSON(bytes.NewReader(b), &in)
		var out introduced
		if readJSON(bytes.NewReader(b), &out) == nil && checkAddr(out.Addr) == nil {
			n.checkRelay(ctx, out.Addr)
		}
	})
}
