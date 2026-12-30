package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"tailscale.com/types/key"
)

// refreshLists makes everyone ask for new lists the next time they need them.
func refreshLists(nodes ...*Node) {
	for _, n := range nodes {
		c := &n.catalog
		c.mu.Lock()
		for _, l := range c.lists {
			l.due = time.Time{}
		}
		for _, l := range c.onward {
			l.due = time.Time{}
		}
		c.mu.Unlock()
	}
}

func onShelf(n *Node) string {
	var out []string
	for _, it := range n.View(context.Background()).items {
		out = append(out, it.Title)
	}
	return strings.Join(out, ", ")
}

// me - ann - bea - cat - dan. Ann, bea and cat also all know each other, and
// only dan and cat have books. Dan's reach me on the app's shelves.
func TestBooksFromFarAway(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, page := start(t, newDir(t, reg))
	beaDir := newDir(t, reg)
	ann, _ := start(t, newDir(t, reg))
	bea, err := startNode(beaDir, quiet, nodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cat, _ := start(t, newDir(t, reg))
	dan, _ := start(t, newDir(t, reg))
	data := randomBytes(300 << 10)
	share(t, cat, newFakeABS(t, fakeBook{"c", "Cat Book", "", "", oneFile(data), 0}))
	share(t, dan, newFakeABS(t, fakeBook{"dan-id", "Dan Book", "Dan", "", oneFile(data), 0}))
	pair(t, ann, me, "ann", "me")
	pair(t, bea, ann, "bea", "ann")
	pair(t, cat, bea, "cat", "bea")
	pair(t, ann, cat, "ann", "cat")
	pair(t, dan, cat, "dan", "cat")
	all := []*Node{me, ann, bea, cat, dan}

	settle := func(what, want string) {
		t.Helper()
		var got string
		for end := time.Now().Add(40 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			refreshLists(all...)
			if got = onShelf(me); got == want {
				return
			}
		}
		t.Fatalf("%s: got %q, want %q", what, got, want)
	}
	// Nobody has agreed to share this far, whatever they said before.
	settle("nobody shares", "")
	setWide(t, true, dan)
	settle("dan shares", "Dan Book")
	setWide(t, true, cat)
	settle("both share", "Cat Book, Dan Book")

	it := me.View(t.Context()).items[1]
	if len(it.sources) != 1 || !strings.HasPrefix(it.sources[0], "ann/") || strings.Contains(it.sources[0], "dan") || it.Steps != 0 {
		t.Errorf("the book gives away too much: %+v", it)
	}

	// The app plays it, and the page finds it by searching.
	p := newPhone(t, me, "Tris")
	list := p.json("GET", p.library()+"/items", nil)
	if titles(list["results"]) != "Cat Book, Dan Book" {
		t.Fatalf("in the app: %v", titles(list["results"]))
	}
	play := func() []byte {
		t.Helper()
		s := p.json("POST", "/api/items/"+at(list, "results", 1, "id").(string)+"/play", obj{})
		b, _ := io.ReadAll(p.do("GET", at(s, "audioTracks", 0, "contentUrl").(string), nil).Body)
		return b
	}
	if !bytes.Equal(play(), data) {
		t.Error("the app got the wrong thing")
	}
	if r := me.SearchAll(t.Context(), "dan book"); len(r.Results) != 1 || r.Results[0].Mine || len(r.Results[0].Sources) != 1 {
		t.Errorf("searching: %+v", r)
	}
	linkOn(t, page.get(t, "/?q=dan"), "Play Dan Book")

	// Once lists have settled, asking again gets nothing new, in spite of the
	// circle.
	for range 5 {
		refreshLists(all...)
		onShelf(me)
		time.Sleep(200 * time.Millisecond)
	}
	version := func() int {
		me.catalog.mu.Lock()
		defer me.catalog.mu.Unlock()
		return me.catalog.lists["ann"].version
	}
	before := version()
	for range 5 {
		refreshLists(all...)
		onShelf(me)
		time.Sleep(200 * time.Millisecond)
	}
	if v := version(); v != before {
		t.Errorf("the list kept changing: %d, then %d", before, v)
	}

	// Someone in the middle restarting doesn't matter.
	bea.Close()
	if bea, err = startNode(beaDir, quiet, nodeOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bea.Close() })
	all[2] = bea
	waitOnline(t, bea, "ann")
	waitOnline(t, bea, "cat")
	src := it.sources
	if _, err := me.open(t.Context(), Book{}, src); err != nil {
		t.Errorf("after a restart: %v", err)
	}

	// Dan changing their mind works at once, and circles don't keep the title.
	setWide(t, false, dan)
	if s, err := me.open(t.Context(), Book{}, src); err == nil {
		t.Errorf("still open after dan stopped sharing: %v", s)
	}
	settle("dan stopped", "Cat Book")
	if err := me.update(func(st *State) error { st.NearOnly = true; return nil }); err != nil {
		t.Fatal(err)
	}
	settle("seeing only friends' own", "")
}

// Only what someone agreed to is passed along, and never from the friend who
// is asking.
func TestSharedListNeedsConsent(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	a, _ := start(t, newDir(t, reg))
	b, _ := start(t, newDir(t, reg))
	share(t, a, newFakeABS(t, fakeBook{"x", "Private", "", "", oneFile([]byte("x")), 0}))
	pair(t, a, b, "a", "b")
	if res, err := b.ask(t.Context(), "a", sharedPath, http.Header{}); err == nil {
		res.Body.Close()
		t.Error("a list to pass along was given without agreement")
	}
	if books, _, _, err := b.booksOf(t.Context(), "a", booksPath+"?scope=wide", ""); err != nil || len(books) != 1 {
		t.Errorf("a friend's own list: %v, %v", books, err)
	}
	setWide(t, true, a)
	books, tag, partial, err := b.booksOf(t.Context(), "a", sharedPath, "")
	if err != nil || len(books) != 1 || books[0].ID == "x" || tag == "" || partial {
		t.Errorf("after agreeing: %+v %q %v %v", books, tag, partial, err)
	}
	if _, _, _, err := b.booksOf(t.Context(), "a", sharedPath, tag); err != errNotModified {
		t.Errorf("asking again: %v", err)
	}
}

func TestListFor(t *testing.T) {
	t.Parallel()
	n := &Node{handles: handles{secret: []byte("s")}}
	one, two, to := &Friend{Theirs: key.NewNode().Public()}, &Friend{Theirs: key.NewNode().Public()}, &Friend{Theirs: key.NewNode().Public()}
	list := func(f *Friend, books ...Book) onwardList {
		l := onwardList{via: f, books: books}
		for i := range books {
			l.keys = append(l.keys, books[i].key())
		}
		return l
	}
	lists := []onwardList{
		list(one, Book{ID: "1", Title: "Near", Steps: 3}, Book{ID: "2", Title: "Mine"}, Book{ID: "3", Title: "Lost", Steps: maxSteps - 1}),
		list(two, Book{ID: "4", Title: "Near", Steps: 1}, Book{ID: "5", Title: "Edge", Steps: maxSteps - 2}),
	}
	got := n.listFor(to, target{wide: true}, newIndex([]Book{{ID: "m", Title: "Mine"}}), lists)
	var text []string
	for _, b := range got {
		text = append(text, b.Title)
	}
	if strings.Join(text, ", ") != "Edge, Mine, Near" || got[0].Steps != maxSteps-1 || got[1].Steps != 0 || got[2].Steps != 2 {
		t.Errorf("got %+v", got)
	}
	// Every name leads somewhere, also those for copies that weren't listed.
	if tt, ok := n.handles.lookupOnward(to.Theirs, got[2].ID, lists); !ok || tt.via != two.Theirs || tt.id != "4" {
		t.Errorf("name for %q: %+v, %v", got[2].Title, tt, ok)
	}
	if _, ok := n.handles.lookupOnward(to.Theirs, n.handles.name(to.Theirs, target{via: one.Theirs, id: "1"}), lists); !ok {
		t.Error("a name from before a nearer copy turned up stopped working")
	}
	if _, ok := n.handles.lookupOnward(one.Theirs, got[2].ID, lists); ok {
		t.Error("a name worked for someone else")
	}
}

func TestNearestFirst(t *testing.T) {
	t.Parallel()
	n := &Node{online: map[string]bool{"far": true, "near": true, "found": true}}
	n.catalog.view = &view{steps: map[string]int{"far/1": 4, "near/1": 0, "away/1": 0}}
	got := n.byAvailability([]string{"away/1", "far/1", "found/1", "near/1", "/own"})
	if want := "/own near/1 found/1 far/1 away/1"; strings.Join(got, " ") != want {
		t.Errorf("got %v, want %s", got, want)
	}
}
