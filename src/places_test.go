package main

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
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

// Audiobookshelf has its own rules for changing a place, so what we send has to
// end up as what we have.
func TestPlacesEndUpTheSame(t *testing.T) {
	t.Parallel()
	n, _ := start(t, newDir(t, testRelay(t)))
	abs := newFakeABS(t, fakeBook{"b", "Book", "", "", oneFile([]byte("x")), 0}, fakeBook{"b2", "Book", "", "", oneFile([]byte("x")), 0})
	abs.user = "tris"
	abs.seconds = map[string]float64{"": 600}
	share(t, n, abs)
	p := newPhone(t, n, "Tris")
	id := p.item("book")
	place := "/api/me/progress/" + id
	was := time.Now().Add(-24 * time.Hour).UnixMilli()
	patches := 0
	abs.intercept(func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == "PATCH" {
			patches++
		}
		return false
	})
	sync := func() {
		t.Helper()
		if err := n.syncPlaces(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	same := func(what string, current float64, finished bool) {
		t.Helper()
		sync()
		before := patches
		sync()
		if patches != before {
			t.Errorf("%s: sent again", what)
		}
		abs.mu.Lock()
		defer abs.mu.Unlock()
		there, here := abs.places["b"], p.json("GET", place, nil)
		if there["currentTime"] != current || there["isFinished"] != finished || here["currentTime"] != current || here["isFinished"] != finished || there["lastUpdate"] != here["lastUpdate"] {
			t.Errorf("%s: Audiobookshelf has %v, and we have %v", what, there, here)
		}
	}
	send := func(u obj) {
		t.Helper()
		if c := p.status("PATCH", place, u); c != 200 {
			t.Fatal(c)
		}
		time.Sleep(5 * time.Millisecond)
	}
	send(obj{"currentTime": 20, "duration": 600, "lastUpdate": was})
	same("an old place", 20, false)
	send(obj{"currentTime": 30})
	send(obj{"isFinished": true})
	same("moved and marked as finished", 30, true)
	send(obj{"currentTime": 35})
	same("listened again", 35, false)
	send(obj{"isFinished": true})
	same("finished", 35, true)
	send(obj{"isFinished": false})
	same("marked as not finished", 0, false)

	// In American time zones, Audiobookshelf 3.0.1 gives times that are too
	// early, and a clock may be ahead. The side that changed still wins.
	there := func(current float64, last int64) {
		abs.mu.Lock()
		defer abs.mu.Unlock()
		abs.places["b"]["currentTime"], abs.places["b"]["lastUpdate"] = current, last
	}
	send(obj{"currentTime": 40})
	sync()
	there(45, was)
	before := patches
	sync()
	if v := p.json("GET", place, nil); v["currentTime"] != 45.0 || patches != before {
		t.Errorf("listened there, with a time that's too early: %v, sent %d", v, patches-before)
	}
	there(50, time.Now().Add(time.Hour).UnixMilli())
	sync()
	send(obj{"currentTime": 55})
	sync()
	abs.mu.Lock()
	if v := abs.places["b"]["currentTime"]; v != 55.0 {
		t.Errorf("listened here, while the clock there was ahead: %v", v)
	}
	abs.mu.Unlock()

	// Someone who was listening there and presses play here carries on.
	there(60, time.Now().UnixMilli())
	n.caughtUp.Store(0)
	if v := p.json("POST", "/api/items/"+id+"/play", obj{}); v["currentTime"] != 60.0 {
		t.Errorf("playing starts at %v", v["currentTime"])
	}

	// The other copy was listened to there.
	n.places.change(p.id, func(r *Listener) { r.Progress[id].Hidden = true })
	abs.mu.Lock()
	abs.places["b2"] = obj{"libraryItemId": "b2", "currentTime": 50.0, "duration": 600.0, "lastUpdate": time.Now().UnixMilli() + 5000}
	abs.mu.Unlock()
	sync()
	if v := p.json("GET", place, nil); v["currentTime"] != 50.0 || v["hideFromContinueListening"] != false {
		t.Errorf("after listening to another copy: %v", v)
	}
}

func TestListeningOffline(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	abs := newFakeABS(t, fakeBook{"a", "Emma", "", "", oneFile([]byte("x")), 0}, fakeBook{"b", "Other", "", "", oneFile([]byte("x")), 0})
	abs.seconds = map[string]float64{"": 600}
	share(t, ann, abs)
	pair(t, ann, me, "ann", "me")
	p := newPhone(t, me, "Sam")
	id, other := p.item("emma"), p.item("other")
	now := float64(time.Now().UnixMilli())
	session := func(sid, item string, at, listened, updated float64) obj {
		return obj{"id": sid, "libraryItemId": item, "currentTime": at, "timeListening": listened, "duration": 600, "startedAt": updated - 50000.25, "updatedAt": updated}
	}
	heard := func() (s float64) {
		me.places.with(p.id, func(r *Listener) { s = r.Books[id].Seconds })
		return s
	}

	// The iPhone app's times have fractions.
	if c := p.status("POST", "/api/session/local", session("s1", id, 40, 10, now-1000.5)); c != 200 {
		t.Errorf("from an iPhone: %d", c)
	}

	// Streaming that lost its connection comes again as a saved session.
	s := p.json("POST", "/api/items/"+id+"/play", obj{})
	p.status("POST", "/api/session/"+s["id"].(string)+"/sync", obj{"currentTime": 80, "timeListened": 40})
	p.json("POST", "/api/session/local-all", obj{"sessions": []obj{session(s["id"].(string), id, 90, 50, now)}})
	if heard() != 60 {
		t.Errorf("heard %v seconds, not 60", heard())
	}

	// The iPhone app sends only what it hadn't reported yet.
	s = p.json("POST", "/api/items/"+id+"/play", obj{})
	p.status("POST", "/api/session/"+s["id"].(string)+"/sync", obj{"currentTime": 92, "timeListened": 20})
	for range 2 {
		p.json("POST", "/api/session/local-all", obj{"sessions": []obj{session(s["id"].(string), id, 95, 5, now)}})
	}
	if heard() != 85 {
		t.Errorf("heard %v seconds, not 85", heard())
	}

	// It may even be more than was reported.
	s = p.json("POST", "/api/items/"+id+"/play", obj{})
	p.status("POST", "/api/session/"+s["id"].(string)+"/sync", obj{"currentTime": 92, "timeListened": 10})
	rest := session(s["id"].(string), id, 95, 15, now)
	rest["mediaPlayer"] = "AVPlayer"
	p.json("POST", "/api/session/local-all", obj{"sessions": []obj{rest}})
	if heard() != 110 {
		t.Errorf("heard %v seconds, not 110", heard())
	}

	// Android counts everything, however often the connection was lost.
	s = p.json("POST", "/api/items/"+id+"/play", obj{})
	for i := range 2 {
		p.status("POST", "/api/session/"+s["id"].(string)+"/sync", obj{"currentTime": 95, "timeListened": 10})
		p.json("POST", "/api/session/local-all", obj{"sessions": []obj{session(s["id"].(string), id, 95, float64(11*(i+1)), now)}})
	}
	if heard() != 132 {
		t.Errorf("heard %v seconds, not 132", heard())
	}

	// Apps delete what they send unless we refuse all of it.
	me.setOnline("ann", false)
	both := obj{"sessions": []obj{session("s3", id, 95, 5, now), session("s4", other, 30, 5, now)}}
	for range 2 {
		if c := p.status("POST", "/api/session/local-all", both); c != 503 {
			t.Errorf("with ann offline: %d", c)
		}
	}
	if heard() != 137 {
		t.Errorf("heard %v seconds, not 137", heard())
	}
	if c := p.status("POST", "/api/session/local-all", obj{"sessions": []obj{session("s5", "gone", 30, 5, now-40*24*3600*1000)}}); c != 200 {
		t.Errorf("an old session of a book that's gone: %d", c)
	}
	me.setOnline("ann", true)
	if c := p.status("POST", "/api/session/local-all", both); c != 200 {
		t.Errorf("with ann back: %d", c)
	}
	if v := p.json("GET", "/api/me/progress/"+other, nil); v["currentTime"] != 30.0 {
		t.Errorf("the first place in a book: %v", v)
	}

	// Sending a session again doesn't bring back a discarded place.
	if c := p.status("DELETE", "/api/me/progress/"+id, nil); c != 200 {
		t.Fatal(c)
	}
	p.status("POST", "/api/session/local", session("s1", id, 40, 10, now-1000.5))
	if c := p.status("GET", "/api/me/progress/"+id, nil); c != 404 {
		t.Errorf("the place came back: %d", c)
	}
}

// Syncing when something goes wrong, or when we have more than one copy.
func TestAwkwardSyncing(t *testing.T) {
	t.Parallel()
	n, _ := start(t, newDir(t, testRelay(t)))
	abs := newFakeABS(t, fakeBook{"text", "Book", "", "", oneFile([]byte("x")), 0}, fakeBook{"b", "Book", "", "", oneFile([]byte("x")), 0}, fakeBook{"b2", "Book", "", "", oneFile([]byte("x")), 0})
	abs.tweak = func(id string, _, media, _ map[string]any) {
		if id == "text" {
			media["duration"], media["ebookFormat"] = 0, "epub"
		}
	}
	abs.user = "tris"
	abs.seconds = map[string]float64{"": 600}
	share(t, n, abs)
	p := newPhone(t, n, "Tris")
	place := "/api/me/progress/" + p.item("book")
	sync := func() error { time.Sleep(5 * time.Millisecond); return n.syncPlaces(context.Background()) }
	there := func(id, what string) any {
		abs.mu.Lock()
		defer abs.mu.Unlock()
		return abs.places[id][what]
	}

	p.status("PATCH", place, obj{"currentTime": 20, "duration": 600})
	if err := sync(); err != nil || there("b", "currentTime") != 20.0 {
		t.Fatalf("not in the first audiobook: %v, %v", err, abs.places)
	}

	// Reading the ebook there doesn't move the audiobook.
	abs.mu.Lock()
	abs.places["text"] = obj{"libraryItemId": "text", "id": "place-text", "currentTime": 0.0, "duration": 0.0, "lastUpdate": time.Now().UnixMilli() + 5000}
	abs.mu.Unlock()
	sync()
	if v := p.json("GET", place, nil); v["currentTime"] != 20.0 || there("text", "currentTime") != 0.0 {
		t.Errorf("after reading the ebook: %v", v)
	}

	// Marking as finished takes two requests, and the second fails.
	patches := 0
	abs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "PATCH" {
			patches++
		}
		if r.Method == "PATCH" && patches == 2 {
			w.WriteHeader(502)
			return true
		}
		return false
	})
	p.status("PATCH", place, obj{"isFinished": true})
	if err := sync(); err == nil {
		t.Error("nothing failed")
	}
	if err := sync(); err != nil || there("b", "isFinished") != true {
		t.Errorf("not finished there: %v", err)
	}

	// The clock there is ahead, and the place is discarded here.
	abs.mu.Lock()
	abs.places["b"]["lastUpdate"], abs.places["b"]["currentTime"], abs.places["b"]["isFinished"] = time.Now().Add(time.Minute).UnixMilli(), 50.0, false
	abs.mu.Unlock()
	sync()
	p.status("DELETE", place, nil)
	for range 2 {
		sync()
	}
	if c := p.status("GET", place, nil); c != 404 || there("b", "currentTime") != nil {
		t.Errorf("the discarded place came back: %d, %v", c, there("b", "currentTime"))
	}

	// Both copies have a place there, and the one we have is discarded there.
	p.status("PATCH", place, obj{"currentTime": 70, "duration": 600})
	sync()
	abs.mu.Lock()
	delete(abs.places, "b")
	abs.places["b2"] = obj{"libraryItemId": "b2", "id": "place-b2", "currentTime": 5.0, "duration": 600.0, "lastUpdate": 1000.0}
	abs.mu.Unlock()
	for range 2 {
		sync()
	}
	if v := there("b2", "currentTime"); v != 5.0 {
		t.Errorf("a place discarded there went to another copy: %v", v)
	}
}

// Deleting a book from Audiobookshelf isn't discarding the place.
func TestDeletedBookKeepsPlace(t *testing.T) {
	t.Parallel()
	n, _ := start(t, newDir(t, testRelay(t)))
	abs := newFakeABS(t, fakeBook{"b", "Book", "", "", oneFile([]byte("x")), 0})
	abs.user = "tris"
	abs.seconds = map[string]float64{"": 600}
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

// Shelfcat 0.1 may have saved the ebook's place, which says nothing about the
// audiobook.
// An audiobook can have its ebook with it, and opening that there gives the
// book a place at 0.
func TestReadingKeepsPlace(t *testing.T) {
	t.Parallel()
	for _, two := range []bool{false, true} {
		n, _ := start(t, newDir(t, testRelay(t)))
		books := []fakeBook{{"both", "Book", "", "", oneFile([]byte("x")), 0}}
		if two {
			books = append(books, fakeBook{"audio", "Book", "", "", oneFile([]byte("x")), 0})
		}
		abs := newFakeABS(t, books...)
		abs.user = "tris"
		abs.seconds = map[string]float64{"": 600}
		share(t, n, abs)
		p := newPhone(t, n, "Tris")
		place := "/api/me/progress/" + p.item("book")
		sync := func() {
			t.Helper()
			if err := n.syncPlaces(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		there := func(id string) any {
			abs.mu.Lock()
			defer abs.mu.Unlock()
			return abs.places[id]["currentTime"]
		}
		p.status("PATCH", place, obj{"currentTime": 30, "duration": 600})
		if two {
			abs.mu.Lock()
			abs.places["audio"] = obj{"libraryItemId": "audio", "id": "place-audio", "currentTime": 30.0, "duration": 600.0, "lastUpdate": time.Now().UnixMilli() + 1500}
			abs.mu.Unlock()
			sync()
		}
		abs.mu.Lock()
		abs.places["both"] = obj{"libraryItemId": "both", "id": "place-both", "currentTime": 0.0, "duration": 0.0, "ebookLocation": 1, "ebookProgress": 0, "lastUpdate": time.Now().UnixMilli() + 5000}
		abs.mu.Unlock()
		for range 2 {
			sync()
		}
		if v := p.json("GET", place, nil); v["currentTime"] != 30.0 {
			t.Errorf("two copies %v: after reading the ebook, the place is %v", two, v["currentTime"])
		}
		if !two && there("both") != 30.0 {
			t.Errorf("Audiobookshelf has %v", there("both"))
		}
	}
}

// Audiobookshelf takes a place, but its answer is lost.
func TestDiscardAfterLostAnswer(t *testing.T) {
	t.Parallel()
	n, _ := start(t, newDir(t, testRelay(t)))
	abs := newFakeABS(t, fakeBook{"b", "Book", "", "", oneFile([]byte("x")), 0})
	abs.user = "tris"
	abs.seconds = map[string]float64{"": 600}
	share(t, n, abs)
	p := newPhone(t, n, "Tris")
	place := "/api/me/progress/" + p.item("book")
	p.status("PATCH", place, obj{"currentTime": 20, "duration": 600})
	if err := n.syncPlaces(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.status("PATCH", place, obj{"currentTime": 40})
	v := p.json("GET", place, nil)
	abs.mu.Lock()
	abs.places["b"]["currentTime"], abs.places["b"]["lastUpdate"] = 40.0, v["lastUpdate"]
	abs.mu.Unlock()
	if err := n.syncPlaces(t.Context()); err != nil {
		t.Fatal(err)
	}
	abs.mu.Lock()
	delete(abs.places, "b")
	abs.mu.Unlock()
	if err := n.syncPlaces(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c := p.status("GET", place, nil); c != 404 {
		t.Errorf("the place discarded there is still here: %d", c)
	}
}

func TestOldEbookPlace(t *testing.T) {
	t.Parallel()
	for _, finished := range []bool{false, true} {
		n, _ := start(t, newDir(t, testRelay(t)))
		abs := newFakeABS(t, fakeBook{"text", "Book", "", "", oneFile([]byte("x")), 0}, fakeBook{"b", "Book", "", "", oneFile([]byte("x")), 0})
		abs.tweak = func(id string, _, media, _ map[string]any) {
			if id == "text" {
				media["duration"], media["ebookFormat"] = 0, "epub"
			}
		}
		abs.user = "tris"
		share(t, n, abs)
		p := newPhone(t, n, "Tris")
		id := p.item("book")
		old := time.Now().Add(-time.Hour).UnixMilli()
		n.places.with(n.state().Apps.byName("Tris").ID, func(r *Listener) {
			r.Progress[id] = &Progress{Item: id, Book: Book{Title: "Book", Ebook: "epub"}, Finished: finished, Updated: old, Synced: old, SyncedAs: "text"}
		})
		abs.mu.Lock()
		abs.places["text"] = obj{"libraryItemId": "text", "id": "place-text", "currentTime": 0.0, "duration": 0.0, "isFinished": finished, "lastUpdate": old}
		abs.places["b"] = obj{"libraryItemId": "b", "id": "place-b", "currentTime": 500.0, "duration": 3600.0, "lastUpdate": old - 1000000}
		abs.mu.Unlock()
		for range 2 {
			if err := n.syncPlaces(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		abs.mu.Lock()
		if there := abs.places["b"]; there["currentTime"] != 500.0 || there["isFinished"] == true {
			t.Errorf("finished %v: there %v", finished, there)
		}
		abs.mu.Unlock()
		if v := p.json("GET", "/api/me/progress/"+id, nil); v["currentTime"] != 500.0 || v["isFinished"] != false {
			t.Errorf("finished %v: here %v", finished, v)
		}
	}
}

// Audiobookshelf's page marks an audiobook as finished without a duration, so
// that looks like an ebook's place. It has to outlast the copy it was made with.
func TestFinishedCopyReplaced(t *testing.T) {
	t.Parallel()
	for _, older := range []bool{false, true} { // whether the other copy has a place
		n, _ := start(t, newDir(t, testRelay(t)))
		abs := newFakeABS(t, fakeBook{"old", "Book", "", "", oneFile([]byte("x")), 0}, fakeBook{"new", "Book", "", "", oneFile([]byte("x")), 0})
		abs.user = "tris"
		var gone atomic.Bool
		abs.tweak = func(id string, _, _, meta map[string]any) {
			if id == "old" && gone.Load() {
				meta["title"] = "Something else"
			}
		}
		share(t, n, abs)
		p := newPhone(t, n, "Tris")
		id := p.item("book")
		at := time.Now().Add(-time.Hour).UnixMilli()
		abs.mu.Lock()
		abs.places["old"] = obj{"libraryItemId": "old", "id": "place-old", "currentTime": 0.0, "duration": 0.0, "isFinished": true, "finishedAt": at, "lastUpdate": at}
		if older {
			abs.places["new"] = obj{"libraryItemId": "new", "id": "place-new", "currentTime": 500.0, "duration": 3600.0, "isFinished": false, "lastUpdate": at - 1e8}
		}
		abs.mu.Unlock()
		if err := n.syncPlaces(t.Context()); err != nil {
			t.Fatal(err)
		}
		abs.mu.Lock()
		delete(abs.places, "old")
		abs.mu.Unlock()
		gone.Store(true)
		n.lib.Stale(0)
		eventually(t, "the new list", 20*time.Second, func() bool {
			_, idx, err := n.lib.index(t.Context())
			return err == nil && slices.ContainsFunc(idx.books, func(b Book) bool { return b.Title == "Something else" })
		})
		if err := n.syncPlaces(t.Context()); err != nil {
			t.Fatal(err)
		}
		here := p.json("GET", "/api/me/progress/"+id, nil)
		abs.mu.Lock()
		if there := abs.places["new"]; here["isFinished"] != true || there["isFinished"] != true {
			t.Errorf("older place %v: here %v, there %v", older, here, there)
		}
		abs.mu.Unlock()
	}
}

func TestEbookPlaceOutlastsFriendsAudiobook(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	mine := newFakeABS(t, fakeBook{"mine", "Dune", "", "", map[string][]byte{"Dune.epub": []byte("text")}, 0})
	mine.tweak = func(_ string, _, media, _ map[string]any) { media["duration"], media["ebookFormat"] = 0, "epub" }
	mine.user = "tris"
	share(t, me, mine)
	share(t, ann, newFakeABS(t, fakeBook{"hers", "Dune", "", "", oneFile([]byte("audio")), 0}))
	pair(t, ann, me, "ann", "me")
	p := newPhone(t, me, "Tris")
	id := p.item("dune")
	sync := func() {
		t.Helper()
		if err := me.syncPlaces(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	mine.mu.Lock()
	mine.places["mine"] = obj{"libraryItemId": "mine", "id": "place-mine", "currentTime": 0.0, "duration": 0.0, "ebookProgress": 0.6, "lastUpdate": time.Now().Add(-time.Hour).UnixMilli()}
	mine.mu.Unlock()
	sync()
	if c := p.status("PATCH", "/api/me/progress/"+id, obj{"currentTime": 60, "duration": 3600}); c != 200 {
		t.Fatalf("listening: %d", c)
	}
	sync()
	if c := p.status("DELETE", "/api/me/progress/"+id, nil); c != 200 {
		t.Fatalf("discarding: %d", c)
	}
	sync()
	mine.mu.Lock()
	defer mine.mu.Unlock()
	if mine.places["mine"] == nil {
		t.Error("the ebook's place is gone")
	}
}
