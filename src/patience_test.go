package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tailscale.com/types/key"
)

// These are about friends and libraries that are slow, that have only just
// started, or that send far too much.

// stallBooks makes an Audiobookshelf never finish listing its books.
func stallBooks(t *testing.T, a *fakeABS) {
	over := make(chan struct{})
	t.Cleanup(func() { close(over) })
	a.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/items") {
			return false
		}
		select {
		case <-r.Context().Done():
		case <-over:
		}
		return true
	})
}

// Checking that a tunnel still works mustn't look like a change of settings.
func TestCheckDoesNotForgetSettings(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	hub, _ := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	pair(t, hub, ann, "hub", "ann")
	if err := ann.SetReach(Reach{SeeWide: true, ClosedStacks: true}); err != nil {
		t.Fatal(err)
	}
	knows := func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		k := hub.st.Friends[0].Theirs
		return hub.nearOnly[k] && hub.closed[k]
	}
	eventually(t, "hub to hear", 20*time.Second, knows)
	s, err := ann.remote("hub").session(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s.heard.Store(time.Now().Add(-time.Minute).UnixNano())
	if !s.alive() {
		t.Fatal("hub didn't answer")
	}
	if !knows() {
		t.Error("hub forgot that ann doesn't share further, and that she has closed stacks")
	}
}

func TestSlowLibraryDoesNotHoldUpSearches(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	cat, _ := start(t, newDir(t, reg))
	share(t, cat, newFakeABS(t, fakeBook{"x", "Cat Book", "", "", oneFile([]byte("x")), 0}))
	setWide(t, true, cat)
	pair(t, ann, me, "ann", "me")
	pair(t, ann, cat, "ann", "cat")
	for _, n := range []*Node{ann, me} {
		slow := newFakeABS(t)
		stallBooks(t, slow)
		share(t, n, slow)
	}
	began := time.Now()
	res := me.SearchAll(t.Context(), "cat book")
	if len(res.Results) != 1 || res.Own == nil {
		t.Errorf("found %d books; our own library: %v", len(res.Results), res.Own)
	}
	if took := time.Since(began); took > 15*time.Second {
		t.Errorf("took %v", took)
	}
}

// Everyone waits once for a friend whose list is slow, and not on every page.
func TestSlowListIsWaitedForOnce(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	bea, _ := start(t, newDir(t, reg))
	slow := newFakeABS(t)
	stallBooks(t, slow)
	share(t, ann, slow)
	share(t, bea, newFakeABS(t, fakeBook{"x", "Bea Book", "", "", oneFile([]byte("x")), 0}))
	pair(t, ann, me, "ann", "me")
	pair(t, bea, me, "bea", "me")
	mine := newFakeABS(t) // our own can be slow, too
	stallBooks(t, mine)
	share(t, me, mine)
	onShelf(me)
	began := time.Now()
	if got := onShelf(me); got != "Bea Book" {
		t.Errorf("on the shelf: %q", got)
	}
	if took := time.Since(began); took > 4*time.Second {
		t.Errorf("the second look took %v", took)
	}
}

// Books that wait for a friend who is offline don't hold up the others.
func TestWaitingBooksStepAside(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	bea, err := startNode(newDir(t, reg), quiet, nodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mine := newFakeABS(t)
	share(t, me, mine)
	share(t, ann, newFakeABS(t, fakeBook{"x", "Here", "", "", oneFile([]byte("x")), 0}))
	pair(t, ann, me, "ann", "me")
	pair(t, bea, me, "bea", "me")
	src := sourcesOf(t, me, "here")
	bea.Close()
	me.setOnline("bea", false)
	var wg sync.WaitGroup
	for i := range 12 {
		for range 4 { // several presses at once count as one
			wg.Go(func() {
				if err := me.StartTransfer(Book{Title: fmt.Sprint("Gone ", i)}, []string{"bea/x"}); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	if n := len(me.Transfers()); n != 12 {
		t.Errorf("%d transfers", n)
	}
	if err := me.StartTransfer(Book{Title: "Here"}, src); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the book that's available", 10*time.Second, func() bool { return len(mine.uploaded()) == 1 })
}

// Someone who has just started doesn't know yet what they can pass along, so
// they mustn't say that a book is gone.
func TestJustStartedIsNotGone(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	cat, _ := start(t, newDir(t, reg))
	share(t, cat, newFakeABS(t, fakeBook{"x", "Cat Book", "", "", oneFile([]byte("x")), 0}))
	setWide(t, true, cat)
	pair(t, ann, me, "ann", "me")
	pair(t, ann, cat, "ann", "cat")
	eventually(t, "the book", 30*time.Second, func() bool { refreshLists(me, ann); return onShelf(me) == "Cat Book" })
	_, handle, _ := strings.Cut(me.View(t.Context()).items[0].sources[0], "/")

	who := ann.state().Friends[0]
	ann.mu.Lock()
	delete(ann.online, "cat") // as at the start, before the first check
	ann.mu.Unlock()
	if _, _, err := ann.resolve(t.Context(), who, handle); err == nil || errors.Is(err, errNotFound) {
		t.Errorf("before knowing who is online: %v", err)
	}
	if _, complete := ann.onward(t.Context(), who); complete {
		t.Error("the list claims to be complete")
	}
	ann.setOnline("cat", false)
	if _, _, err := ann.resolve(t.Context(), who, handle); !errors.Is(err, errNotFound) {
		t.Errorf("once cat is known to be offline: %v", err)
	}
}

// A friend with closed stacks beyond ann is only found by searching. When ann
// restarts, she forgets what she called their books.
func TestSearchesAgainForForgottenBook(t *testing.T) {
	t.Parallel()
	for _, ebook := range []bool{false, true} {
		t.Run(fmt.Sprintf("we have the ebook %v", ebook), func(t *testing.T) { t.Parallel(); testForgottenBook(t, ebook) })
	}
}

func testForgottenBook(t *testing.T, ebook bool) {
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	if ebook {
		mine := newFakeABS(t, fakeBook{"mine", "Cat Book", "", "", map[string][]byte{"Cat.epub": []byte("text")}, 0})
		mine.tweak = func(_ string, _, media, _ map[string]any) { media["duration"], media["ebookFormat"] = 0, "epub" }
		share(t, me, mine)
	}
	ann, _ := start(t, newDir(t, reg))
	cat, _ := start(t, newDir(t, reg))
	share(t, cat, newFakeABS(t, fakeBook{"x", "Cat Book", "", "", oneFile([]byte("x")), 0}))
	pair(t, ann, me, "ann", "me")
	pair(t, ann, cat, "ann", "cat")
	if err := cat.SetReach(Reach{SeeWide: true, ShareWide: true, ClosedStacks: true}); err != nil {
		t.Fatal(err)
	}
	p := newPhone(t, me, "Tris")
	var id string
	eventually(t, "the book", 30*time.Second, func() bool {
		items := me.SearchItems(t.Context(), "cat book", section{})
		if len(items) == 1 && items[0].hasAudio() {
			id = items[0].ID
		}
		return id != ""
	})
	if c := p.status("POST", "/api/items/"+id+"/play", obj{}); c != 200 {
		t.Fatalf("playing it: %d", c)
	}
	ann.handles.forget(ann.state().Friends[0].Theirs)
	me.catalog.mu.Lock()
	clear(me.catalog.details)
	me.catalog.mu.Unlock()
	if c := p.status("POST", "/api/items/"+id+"/play", obj{}); c != 200 {
		t.Errorf("playing it after ann forgot it: %d", c)
	}
}

func TestOneFriendLeavesPlaces(t *testing.T) {
	t.Parallel()
	n := &Node{passing: map[key.NodePublic]chan struct{}{}, relayed: make(chan struct{}, 12)}
	ann, bea := key.NewNode().Public(), key.NewNode().Public()
	quick, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	taken := []func(){}
	for range 12 {
		if done, ok := n.relay(quick, ann); ok {
			taken = append(taken, done)
		}
	}
	if len(taken) != 8 {
		t.Errorf("one friend took %d places", len(taken))
	}
	if _, ok := n.relay(t.Context(), bea); !ok {
		t.Error("nothing was left for someone else")
	}
	for _, done := range taken {
		done()
	}
	if len(n.relayed) != 1 {
		t.Errorf("%d places are still taken", len(n.relayed))
	}
}

// ---- Too much of everything ----

func TestRepliesAreCutShort(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	evil, _ := start(t, newDir(t, reg))
	pair(t, evil, me, "evil", "me")
	const many = 200000
	var read atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc(searchPath, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "[")
		for range many {
			if _, err := io.WriteString(w, `{"ID":"x","Title":"Spam, and a good deal more of it than anyone could want"},`); err != nil {
				return
			}
			read.Add(1)
		}
		io.WriteString(w, `{"ID":"x","Title":"Last"}]`)
	})
	mux.HandleFunc(bookPath, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"Files":[`+strings.Repeat("{},", many)+`{}],"Episodes":[`+strings.Repeat("{},", many)+`{}]}`)
	})
	evil.mu.Lock()
	evil.routes = mux
	evil.mu.Unlock()
	books, err := me.searchFriend(t.Context(), "evil", "x", scopeOwn)
	if err != nil || len(books) != maxPerReply {
		t.Errorf("%d books, %v", len(books), err)
	}
	if read.Load() == many {
		t.Error("read all of a search reply that was far too long")
	}
	var d Details
	if err := me.askJSON(t.Context(), "evil", bookPath+"x", &d); err != nil || len(d.Files) != maxFiles || len(d.Episodes) != maxFiles {
		t.Errorf("%d files, %d episodes, %v", len(d.Files), len(d.Episodes), err)
	}
}

func TestManyFilesOfOneName(t *testing.T) {
	t.Parallel()
	var in []BookFile
	for i := range maxFiles {
		in = append(in, BookFile{ID: fmt.Sprint(i), Name: []string{"a.mp3", "A (3).mp3", "b.mp3"}[i%3], Size: 1})
	}
	began := time.Now()
	out := cleanFiles(in)
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("took %v", took)
	}
	// Apps know files by these names, so they have to stay as they are.
	for i, want := range []string{"a.mp3", "A (3).mp3", "b.mp3", "a (2).mp3", "A (3) (2).mp3", "b (2).mp3", "a (4).mp3"} {
		if out[i].Name != want {
			t.Errorf("file %d is %q, not %q", i, out[i].Name, want)
		}
	}
}

// ---- Things that look alike ----

func TestEbookDoesNotHideAudiobook(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, page := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	mine := newFakeABS(t, fakeBook{"mine", "Dune", "Frank Herbert", "", map[string][]byte{"Dune.epub": []byte("text")}, 0})
	mine.tweak = func(_ string, _, media, _ map[string]any) { media["duration"], media["ebookFormat"] = 0, "epub" }
	share(t, me, mine)
	share(t, ann, newFakeABS(t, fakeBook{"hers", "Dune", "Frank Herbert", "", oneFile([]byte("audio")), 0}))
	pair(t, ann, me, "ann", "me")
	p := newPhone(t, me, "Tris")
	v := me.View(t.Context())
	if len(v.items) != 1 || !v.items[0].hasAudio() || v.items[0].mine() {
		t.Fatalf("in the catalogue: %+v", v.items)
	}
	full := p.json("GET", "/api/items/"+v.items[0].ID, nil)
	if n := at(full, "media", "numTracks"); n != 1.0 {
		t.Errorf("%v tracks", n)
	}
	b, _ := io.ReadAll(p.do("GET", "/api/items/"+v.items[0].ID+"/ebook", nil).Body)
	if string(b) != "text" {
		t.Errorf("the ebook is %q", b)
	}
	if r := me.search(t.Context(), "dune", true); len(r.Results) != 1 {
		t.Errorf("among books I don't have: %+v", r)
	}
	want(t, "searching", page.get(t, "/?q="+url.QueryEscape("dune")), "Add to my library")
}

func TestEpisodesWithTheSameTitle(t *testing.T) {
	t.Parallel()
	n := &Node{catalog: catalog{secret: []byte("s")}}
	it := &item{ID: "x"}
	d := &Details{Episodes: []Episode{{Title: "News", File: "3", Published: 3}, {Title: "News", File: "1", Published: 1}, {Title: "News", File: "2", Published: 2}}}
	o := &openItem{item: it, Details: d, episodeIDs: n.catalog.episodeIDs(it, d.Episodes)}
	for i, e := range d.Episodes {
		if got, ok := n.episode(o, o.episodeIDs[i]); !ok || got.File != e.File {
			t.Errorf("asked for file %s, got %q", e.File, got.File)
		}
	}
	// Saved places refer to the ID that the first has always had.
	if o.episodeIDs[1] != n.catalog.episodeID(it, d.Episodes[1]) {
		t.Error("the first episode's ID changed")
	}
}

// Friends who all know each other, and don't share any further, can't wait for
// each other's lists forever.
func TestCircleOfFriendsSettles(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	var all []*Node
	for range 3 {
		n, _ := start(t, newDir(t, reg))
		all = append(all, n)
	}
	for i, names := range []string{"ab", "bc", "ca"} {
		pair(t, all[i], all[(i+1)%3], names[:1], names[1:])
	}
	a := all[0]
	b := a.state().Friends[0]
	if _, complete := a.onward(t.Context(), b); complete {
		t.Skip("the lists settled by themselves")
	}
	a.catalog.mu.Lock()
	for _, l := range a.catalog.onward {
		l.began = time.Now().Add(-firstList)
	}
	a.catalog.mu.Unlock()
	if _, complete := a.onward(t.Context(), b); !complete {
		t.Error("still waiting after a minute")
	}
	if _, _, err := a.resolve(t.Context(), b, "gone"); !errors.Is(err, errNotFound) {
		t.Errorf("a book that's gone: %v", err)
	}
}

// What a friend passes along can be opened while their own library hangs.
func TestHubWithSlowLibrary(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	hub, _ := start(t, newDir(t, reg))
	far, _ := start(t, newDir(t, reg))
	setWide(t, true, hub, far)
	share(t, far, newFakeABS(t, fakeBook{"x", "Far Book", "", "", oneFile([]byte("x")), 0}))
	pair(t, hub, me, "hub", "me")
	pair(t, hub, far, "hub", "far")
	var it *item
	eventually(t, "the far book", 30*time.Second, func() bool {
		it = nil
		if items := me.View(t.Context()).items; len(items) > 0 {
			it = items[0]
			return true
		}
		me.catalog.mu.Lock() // look again now
		for _, l := range me.catalog.lists {
			l.due = time.Time{}
		}
		me.catalog.mu.Unlock()
		return false
	})
	slow := newFakeABS(t)
	stallBooks(t, slow)
	share(t, hub, slow)
	hub.handles.mu.Lock() // as after a restart
	hub.handles.byFriend = nil
	hub.handles.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	if _, err := me.open(ctx, it.Book, it.sources); err != nil {
		t.Errorf("opening it: %v", err)
	}
}

// Someone who pauses for long gives up their place in the queue.
func TestPausedPlayerLetsGo(t *testing.T) {
	t.Parallel()
	ended := make(chan error, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ended <- stream(w, io.LimitReader(zeros{}, 1<<30), 300*time.Millisecond)
	}))
	defer s.Close()
	res, err := http.Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	res.Body.Read(make([]byte, 100))
	select {
	case err := <-ended:
		if err == nil {
			t.Error("it was all taken")
		}
	case <-time.After(10 * time.Second):
		t.Error("still waiting for the player")
	}
}

func TestOwnEbookAndAudiobookAreOurs(t *testing.T) {
	t.Parallel()
	n, _ := start(t, newDir(t, testRelay(t)))
	abs := newFakeABS(t, fakeBook{"text", "Dune", "", "", map[string][]byte{"d.epub": []byte("x")}, 0}, fakeBook{"audio", "Dune", "", "", oneFile([]byte("x")), 0})
	abs.tweak = func(id string, _, media, _ map[string]any) {
		if id == "text" {
			media["duration"], media["ebookFormat"] = 0, "epub"
		}
	}
	share(t, n, abs)
	if items := n.View(t.Context()).items; len(items) != 1 || !items[0].mine() {
		t.Errorf("not ours: %+v", items)
	}
}

func TestGenresAreCutShort(t *testing.T) {
	t.Parallel()
	var d Details
	if err := json.Unmarshal([]byte(`{"Genres":[`+strings.Repeat(`"",`, 3*maxFiles)+`""]}`), &d); err != nil {
		t.Fatal(err)
	}
	if d.tidy(); cap(d.Genres) > 100 {
		t.Errorf("room for %d genres", cap(d.Genres))
	}
}

// Someone further away has the audiobook of an ebook we have.
func TestFarAudiobookIsNotOurs(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	var all []*Node
	for range 4 {
		n, _ := start(t, newDir(t, reg))
		all = append(all, n)
	}
	me, cat := all[0], all[3]
	mine := newFakeABS(t, fakeBook{"mine", "Dune", "", "", map[string][]byte{"Dune.epub": []byte("text")}, 0})
	mine.tweak = func(_ string, _, media, _ map[string]any) { media["duration"], media["ebookFormat"] = 0, "epub" }
	share(t, me, mine)
	share(t, cat, newFakeABS(t, fakeBook{"hers", "Dune", "", "", oneFile([]byte("audio")), 0}))
	for i, names := range [][2]string{{"me", "ann"}, {"ann", "bea"}, {"bea", "cat"}} {
		pair(t, all[i+1], all[i], names[1], names[0])
	}
	setWide(t, true, cat)
	eventually(t, "the audiobook", 40*time.Second, func() bool {
		refreshLists(all...)
		items := me.View(t.Context()).items
		return len(items) == 1 && items[0].hasAudio()
	})
	if r := me.search(t.Context(), "dune", true); len(r.Results) != 1 || r.Results[0].Mine || !r.Results[0].hasAudio() {
		t.Errorf("among books we don't have: %+v", r)
	}
}

// Someone who failed a moment ago is asked again if nobody else can be.
func TestFailedSourceIsAskedAgain(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	book := fakeBook{"b", "Emma", "", "", oneFile([]byte("x")), 0}
	for _, name := range []string{"ann", "bea"} {
		f, _ := start(t, newDir(t, reg))
		share(t, f, newFakeABS(t, book))
		pair(t, f, me, name, "me")
	}
	it := me.View(t.Context()).items[0]
	if len(it.sources) != 2 {
		t.Fatal(it.sources)
	}
	first, err := me.OpenItem(t.Context(), it)
	if err != nil {
		t.Fatal(err)
	}
	me.catalog.distrust(it, first.source)
	second, err := me.OpenItem(t.Context(), it)
	if err != nil || second.source == first.source {
		t.Fatalf("not from the other friend: %v", err)
	}
	me.catalog.distrust(it, second.source)
	if _, err := me.OpenItem(t.Context(), it); err != nil {
		t.Errorf("after both failed: %v", err)
	}
}

// A friend with closed stacks has the audiobook of an ebook we have, so it's not
// in the catalogue.
func TestHiddenAudiobookOfOurEbook(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, page := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	mine := newFakeABS(t, fakeBook{"mine", "Dune", "", "", map[string][]byte{"Dune.epub": []byte("text")}, 0})
	mine.tweak = func(_ string, _, media, _ map[string]any) { media["duration"], media["ebookFormat"] = 0, "epub" }
	mine.user = "tris"
	share(t, me, mine)
	share(t, ann, newFakeABS(t, fakeBook{"hers", "Dune", "", "", oneFile([]byte("audio")), 0}))
	if err := ann.update(func(st *State) error { st.ClosedStacks = true; return nil }); err != nil {
		t.Fatal(err)
	}
	pair(t, ann, me, "ann", "me")
	if r := me.search(t.Context(), "dune", true); len(r.Results) != 1 || !r.Results[0].hasAudio() {
		t.Errorf("among books I don't have: %+v", r)
	}
	want(t, "searching", page.get(t, "/?q=dune"), "Add to my library")

	p := newPhone(t, me, "Tris")
	id := p.item("dune")
	for _, restarted := range []bool{false, true} {
		full := p.json("GET", "/api/items/"+id, nil)
		if n := at(full, "media", "numTracks"); n != 1.0 {
			t.Errorf("restarted %v: %v tracks", restarted, n)
		}
		if b, _ := io.ReadAll(p.do("GET", "/api/items/"+id+"/ebook", nil).Body); string(b) != "text" {
			t.Errorf("restarted %v: the ebook is %q", restarted, b)
		}
		// Reading the ebook in Audiobookshelf doesn't move the audiobook.
		p.status("PATCH", "/api/me/progress/"+id, obj{"currentTime": 300, "duration": 3600})
		mine.mu.Lock()
		mine.places["mine"] = map[string]any{"libraryItemId": "mine", "id": "place-mine", "currentTime": 0.0, "duration": 0.0, "lastUpdate": time.Now().UnixMilli() + 5000}
		mine.mu.Unlock()
		if err := me.syncPlaces(t.Context()); err != nil {
			t.Fatal(err)
		}
		if v := p.json("GET", "/api/me/progress/"+id, nil); v["currentTime"] != 300.0 {
			t.Errorf("the place is %v", v["currentTime"])
		}
		me.catalog.mu.Lock()
		clear(me.catalog.found)
		me.catalog.mu.Unlock()
	}

	// If a search didn't find the audiobook, the ebook is there without another.
	audio := Book{Title: "Dune", Seconds: 3600}
	me.catalog.mu.Lock()
	me.catalog.missed[id] = time.Now()
	me.catalog.mu.Unlock()
	if it := me.Item(t.Context(), id, &audio); it == nil || it.hasAudio() {
		t.Errorf("just after a search: %+v", it)
	}
	me.catalog.mu.Lock()
	me.catalog.missed[id] = time.Now().Add(-time.Hour)
	me.catalog.mu.Unlock()
	if it := me.Item(t.Context(), id, &audio); it == nil || !it.hasAudio() || it.mine() {
		t.Errorf("later: %+v", it)
	}

	// Searching on the page doesn't make it ours.
	page.get(t, "/?q=dune")
	if it := me.Item(t.Context(), id, nil); !it.hasAudio() || it.mine() || !slices.Contains(it.sources, "/mine") {
		t.Errorf("after searching on the page: %+v", it)
	}

	// Listening while ann is offline doesn't make us forget it's an audiobook.
	login := me.state().Apps.byName("Tris").ID
	ann.Close()
	me.catalog.mu.Lock()
	clear(me.catalog.found)
	me.catalog.mu.Unlock()
	p.status("PATCH", "/api/me/progress/"+id, obj{"currentTime": 400})
	p.status("POST", "/api/session/local", obj{"id": "offline", "libraryItemId": id, "currentTime": 500, "duration": 3600, "timeListening": 100, "updatedAt": time.Now().UnixMilli()})
	if pl, _ := me.places.get(login, id, ""); !pl.Book.hasAudio() || pl.Current != 500 {
		t.Errorf("after listening offline: %+v", pl)
	}

	// Discarding the place leaves our ebook's place in Audiobookshelf.
	if c := p.status("DELETE", "/api/me/progress/"+id, nil); c != 200 {
		t.Fatalf("discarding: %d", c)
	}
	for range 2 {
		if err := me.syncPlaces(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	mine.mu.Lock()
	defer mine.mu.Unlock()
	if mine.places["mine"] == nil {
		t.Error("the ebook's place is gone")
	}
	if pl, had := me.places.get(login, id, ""); had {
		t.Errorf("the discarded place came back: %+v", pl)
	}
}
