package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
