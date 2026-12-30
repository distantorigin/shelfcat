package main

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"
)

func ptr[T any](v T) *T { return &v }

func TestPlaceRules(t *testing.T) {
	t.Parallel()
	at := func(s float64) progressUpdate { return progressUpdate{CurrentTime: &s} }
	for name, tc := range map[string]struct {
		from             Progress
		u                progressUpdate
		current, part    float64
		finished, hidden bool
	}{
		"moving":                 {Progress{Duration: 100}, at(25), 25, .25, false, false},
		"just short of the end":  {Progress{Duration: 100}, at(90), 90, .9, false, false},
		"close to the end":       {Progress{Duration: 100}, at(90.5), 90.5, 1, true, false},
		"past the end":           {Progress{Duration: 100}, at(500), 500, 1, true, false},
		"length unknown":         {Progress{}, at(25), 25, 0, false, false},
		"negative":               {Progress{Duration: 100, Current: 5}, at(-3), 0, 0, false, false},
		"back from the end":      {Progress{Duration: 100, Current: 95, Finished: true}, at(10), 10, .1, false, false},
		"same spot, finished":    {Progress{Duration: 100, Current: 10, Finished: true}, at(10), 10, 1, true, false},
		"marked finished":        {Progress{Duration: 100, Current: 10}, progressUpdate{IsFinished: ptr(true)}, 10, 1, true, false},
		"marked unfinished":      {Progress{Duration: 100, Current: 95, Finished: true}, progressUpdate{IsFinished: ptr(false)}, 0, 0, false, false},
		"new length":             {Progress{Duration: 100, Current: 50}, progressUpdate{Duration: ptr(200.0)}, 50, .25, false, false},
		"zero length is ignored": {Progress{Duration: 100, Current: 50}, progressUpdate{Duration: ptr(0.0)}, 50, .5, false, false},
		"hidden":                 {Progress{Duration: 100, Current: 50}, progressUpdate{HideFromContinueListening: ptr(true)}, 50, .5, false, true},
		"playing shows it again": {Progress{Duration: 100, Current: 50, Hidden: true}, at(51), 51, .51, false, false},
		"only a fraction":        {Progress{}, progressUpdate{Progress: ptr(7.0)}, 0, 1, false, false},
	} {
		p := tc.from
		p.apply(tc.u, 1000)
		if p.Current != tc.current || p.Part != tc.part || p.Finished != tc.finished || p.Hidden != tc.hidden || (p.Ended > 0) != (tc.finished && !tc.from.Finished) {
			t.Errorf("%s: %+v", name, p)
		}
	}

	// Times that apps send are used, but not ones in the future.
	for sent, want := range map[millis]int64{0: 1000, 400: 400, 5000: 1000} {
		var p Progress
		p.apply(progressUpdate{CurrentTime: ptr(1.0), LastUpdate: sent, StartedAt: 300}, 1000)
		if p.Updated != want || p.Started != 300 {
			t.Errorf("sent %d: updated %d, started %d", sent, p.Updated, p.Started)
		}
	}
}

// Discarding a place in one of Shelfcat and our own Audiobookshelf discards it
// in the other, instead of it coming back.
func TestDiscardedPlacesStayDiscarded(t *testing.T) {
	t.Parallel()
	n, _ := start(t, newDir(t, testRelay(t)))
	abs := newFakeABS(t, fakeBook{"b", "Book", "", "", oneFile([]byte("x")), 0}, fakeBook{"c", "Other", "", "", oneFile([]byte("x")), 0})
	abs.user = "tris"
	share(t, n, abs)
	p := newPhone(t, n, "Tris")
	sync := func() {
		t.Helper()
		if err := n.syncPlaces(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	there := func(id string) any {
		abs.mu.Lock()
		defer abs.mu.Unlock()
		return abs.places[id]["currentTime"]
	}
	for theirs, title := range map[string]string{"b": "book", "c": "other"} {
		id := at(p.json("GET", p.library()+"/search?q="+title, nil), "book", 0, "libraryItem", "id").(string)
		place := "/api/me/progress/" + id
		move := func(to float64) {
			if c := p.status("PATCH", place, obj{"currentTime": to, "duration": 60}); c != 200 {
				t.Fatal(c)
			}
		}
		move(20)
		sync()
		if there(theirs) != 20.0 {
			t.Fatalf("not copied: %v", there(theirs))
		}
		if title == "book" { // in the app
			p.status("DELETE", place, nil)
		} else { // in Audiobookshelf
			abs.mu.Lock()
			delete(abs.places, theirs)
			abs.mu.Unlock()
		}
		for range 2 {
			sync()
			if c := p.status("GET", place, nil); c != 404 || there(theirs) != nil {
				t.Errorf("%s: after discarding, the app gets %d and Audiobookshelf has %v", title, c, there(theirs))
			}
		}
		time.Sleep(5 * time.Millisecond)
		move(5) // starting over works
		sync()
		if c := p.status("GET", place, nil); c != 200 || there(theirs) != 5.0 {
			t.Errorf("%s: after starting over, the app gets %d and Audiobookshelf has %v", title, c, there(theirs))
		}
	}

	// A book that was deleted from the library and added again has no place
	// there, but nobody discarded it.
	id := at(p.json("GET", p.library()+"/search?q=book", nil), "book", 0, "libraryItem", "id").(string)
	n.places.with(p.id, func(r *Listener) { r.Progress[id].SyncedAs = "an earlier copy" })
	abs.mu.Lock()
	delete(abs.places, "b")
	abs.mu.Unlock()
	sync()
	if there("b") != 5.0 {
		t.Errorf("the place wasn't carried over to the new copy: %v", there("b"))
	}
}

// Deleting a book from Audiobookshelf isn't discarding the place.
func TestDeletedBookKeepsPlace(t *testing.T) {
	t.Parallel()
	n, _ := start(t, newDir(t, testRelay(t)))
	abs := newFakeABS(t, fakeBook{"b", "Book", "", "", oneFile([]byte("x")), 0})
	abs.user = "tris"
	share(t, n, abs)
	p := newPhone(t, n, "Tris")
	place := "/api/me/progress/" + p.item("book")
	p.status("PATCH", place, obj{"currentTime": 20, "duration": 600})
	sync := func() {
		t.Helper()
		if err := n.syncPlaces(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	abs.mu.Lock()
	delete(abs.places, "b")
	abs.mu.Unlock()
	abs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/items/b" {
			return false
		}
		w.WriteHeader(404)
		return true
	})
	sync()
	if c := p.status("GET", place, nil); c != 200 {
		t.Errorf("the place is gone: %d", c)
	}
	abs.intercept(nil)
	sync()
	if c := p.status("GET", place, nil); c != 404 {
		t.Errorf("the discarded place is still here: %d", c)
	}
}

func TestSavingPlacesInOrder(t *testing.T) {
	t.Parallel()
	l, err := loadListeners(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 30 {
		var wg sync.WaitGroup
		for j := range 3 {
			l.change("x", func(r *Listener) { r.Days["d"] = float64(i*3 + j) })
			wg.Go(func() { l.save() })
		}
		wg.Wait()
		again, err := loadListeners(l.dir)
		if err != nil || again.by["x"].Days["d"] != float64(i*3+2) {
			t.Fatalf("round %d: %v, %v", i, again.by["x"], err)
		}
	}
}
