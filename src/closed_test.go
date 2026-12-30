package main

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

// With closed stacks, people can find, play and download our books, but never
// get a list of them. That goes for friends of friends, too.
func TestClosedStacks(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	ann, annPage := start(t, newDir(t, reg))
	hub, hubPage := start(t, newDir(t, reg))
	cat, _ := start(t, newDir(t, reg))
	var books []fakeBook
	for i := range 30 {
		books = append(books, fakeBook{fmt.Sprint("b", i), fmt.Sprintf("Emma %02d", i), "Jane Austen", "", oneFile([]byte("emma")), 0})
	}
	share(t, ann, newFakeABS(t, books...))
	pair(t, ann, hub, "ann", "hub")
	pair(t, hub, cat, "hub", "cat")
	p := newPhone(t, hub, "Tris")
	want(t, "at first", hubPage.get(t, "/friends"), "<td>30 books</td>")

	_, b := annPage.post(t, "/privacy", url.Values{"seewide": {"1"}, "sharewide": {"1"}, "closedstacks": {"1"}})
	want(t, "turning it on", string(b), "Saved.", `aria-describedby="closedhelp" checked`)
	if st := ann.state(); !st.ClosedStacks || !st.ShareWide || st.NearOnly {
		t.Fatalf("saved %+v", st)
	}

	// Ask for the lists themselves, as changed code might.
	for _, path := range []string{booksPath, booksPath + "?scope=" + scopeWide, sharedPath} {
		if got, _, _, err := hub.booksOf(t.Context(), "ann", path, ""); err != nil || len(got) != 0 {
			t.Errorf("%s lists %d books, %v", path, len(got), err)
		}
	}
	eventually(t, "hub to notice", 40*time.Second, func() bool {
		hub.catalog.mu.Lock()
		if l := hub.catalog.lists["ann"]; l != nil {
			l.due = time.Time{} // ask again now
		}
		hub.catalog.mu.Unlock()
		return strings.Contains(hubPage.get(t, "/friends"), "Search only")
	})
	// The old list is used until the new one has arrived.
	eventually(t, "apps to list nothing", 20*time.Second, func() bool {
		return p.json("GET", p.library()+"/items", nil)["total"] == 0.0
	})

	// Searching still works, up to a point.
	for _, n := range []*Node{hub, cat} {
		if got := len(n.SearchAll(t.Context(), "emma").Results); got != maxClosed {
			t.Errorf("found %d books", got)
		}
		res := n.SearchAll(t.Context(), "emma 27").Results
		if len(res) != 1 || res[0].Title != "Emma 27" {
			t.Fatalf("looking for one: %+v", res)
		}
		src, err := n.open(t.Context(), res[0].Book, res[0].Sources)
		if err != nil || len(src.files) != 1 {
			t.Errorf("opening it: %v", err)
		}
	}
	id := at(p.json("GET", p.library()+"/search?q=emma+27", nil), "book", 0, "libraryItem", "id").(string)
	if c := p.status("POST", "/api/items/"+id+"/play", obj{}); c != 200 {
		t.Errorf("playing it in an app: %d", c)
	}

	annPage.post(t, "/privacy", url.Values{"seewide": {"1"}})
	if got, _, _, err := hub.booksOf(t.Context(), "ann", booksPath, ""); err != nil || len(got) != 30 {
		t.Errorf("after turning it off: %d books, %v", len(got), err)
	}
}
