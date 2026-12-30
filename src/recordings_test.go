package main

import (
	"net/url"
	"slices"
	"testing"
	"time"
)

// These are about a book that exists as two recordings, one of them abridged.
// Nothing but their length tells them apart.

func TestSameLength(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b float64
		same bool
	}{{36000, 36900, true}, {36000, 38000, false}, {75000, 20000, false}, {300, 350, true}, {300, 400, false}, {0, 75000, true}} {
		if sameLength(tc.a, tc.b) != tc.same || sameLength(tc.b, tc.a) != tc.same {
			t.Errorf("%v and %v", tc.a, tc.b)
		}
	}
}

// twoRecordings connects us to ann, who has the short one, and bea, who has
// the long one.
func twoRecordings(t *testing.T) (me *Node, page *web) {
	reg := testRelay(t)
	me, page = start(t, newDir(t, reg))
	for name, seconds := range map[string]float64{"ann": 20000, "bea": 75000} {
		f, _ := start(t, newDir(t, reg))
		abs := newFakeABS(t, fakeBook{"b", "Emma", "Jane Austen", "", oneFile([]byte(name)), 0})
		abs.seconds = map[string]float64{"": seconds}
		share(t, f, abs)
		pair(t, f, me, name, "me")
	}
	return me, page
}

func TestPlaceStaysInItsRecording(t *testing.T) {
	t.Parallel()
	me, _ := twoRecordings(t)
	p := newPhone(t, me, "Tris")
	id := p.item("emma")
	play := "/api/items/" + id + "/play"
	place := "/api/me/progress/" + id
	for _, seconds := range []float64{75000, 20000} {
		p.status("PATCH", place, obj{"currentTime": 15000, "duration": seconds})
		if v := p.json("POST", play, obj{}); v["duration"] != seconds || v["currentTime"] != 15000.0 {
			t.Errorf("a place in the one of %v s opens one of %v s at %v", seconds, v["duration"], v["currentTime"])
		}
		if v := p.json("GET", "/api/items/"+id+"?expanded=1", nil); at(v, "media", "duration") != seconds {
			t.Errorf("shows %v s instead of %v s", at(v, "media", "duration"), seconds)
		}
	}

	p.status("PATCH", place, obj{"currentTime": 60000, "duration": 75000})
	me.setOnline("bea", false)
	if c := p.status("POST", play, obj{}); c != 503 {
		t.Errorf("with bea offline, playing gives %d", c)
	}
	if c := p.status("GET", "/api/items/"+id+"?expanded=1", nil); c != 200 {
		t.Errorf("the book can't be shown, to discard the place: %d", c)
	}
	if v := p.json("GET", place, nil); v["currentTime"] != 60000.0 {
		t.Errorf("the place is now %v", v["currentTime"])
	}
	p.status("DELETE", place, nil)
	if v := p.json("POST", play, obj{}); v["duration"] != 20000.0 || v["currentTime"] != 0.0 {
		t.Errorf("starting the other: %v s at %v", v["duration"], v["currentTime"])
	}
	me.setOnline("bea", true)
}

func TestAddsTheRecordingAskedFor(t *testing.T) {
	t.Parallel()
	me, page := twoRecordings(t)
	mine := newFakeABS(t)
	share(t, me, mine)
	r := me.SearchAll(t.Context(), "emma").Results[0]
	if len(r.Sources) != 1 || len(r.other) != 1 {
		t.Fatalf("sources %v, others %v", r.Sources, r.other)
	}
	all := r.Sources
	for s := range r.other {
		all = append(all, s)
	}
	for seconds, whose := range map[string]string{"20000": "ann", "75000": "bea"} {
		for range 2 {
			slices.Reverse(all)
			if _, b := page.post(t, "/download", url.Values{"title": {"Emma"}, "seconds": {seconds}, "source": all}); string(b) != whose {
				t.Errorf("downloading the one of %s s: %q", seconds, b)
			}
		}
	}
	// The source is out of date, so it has to search again.
	b := r.Book
	b.Seconds = 75000
	if err := me.StartTransfer(b, []string{"bea/gone"}); err != nil {
		t.Fatal(err)
	}
	b.Seconds = 20000
	if err := me.StartTransfer(b, all); err != nil {
		t.Fatal(err)
	}
	eventually(t, "both", 30*time.Second, func() bool { return len(mine.uploaded()) == 2 })
	var got []string
	for _, u := range mine.uploaded() {
		got = append(got, string(u.files["book.mp3"]))
	}
	if slices.Sort(got); !slices.Equal(got, []string{"ann", "bea"}) {
		t.Errorf("added %q", got)
	}
}

func TestSyncKeepsRecordingsApart(t *testing.T) {
	t.Parallel()
	me, _ := twoRecordings(t)
	mine := newFakeABS(t, fakeBook{"b", "Emma", "Jane Austen", "", oneFile([]byte("me")), 0})
	mine.seconds, mine.user = map[string]float64{"": 20000}, "tris"
	share(t, me, mine)
	p := newPhone(t, me, "Tris")
	place := "/api/me/progress/" + p.item("emma")
	sync := func() {
		t.Helper()
		for range 2 {
			if err := me.syncPlaces(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	there := func() any {
		mine.mu.Lock()
		defer mine.mu.Unlock()
		return mine.places["b"]["currentTime"]
	}
	p.status("PATCH", place, obj{"currentTime": 60000, "duration": 75000})
	sync()
	if there() != nil {
		t.Errorf("our own, shorter one was moved to %v", there())
	}
	mine.mu.Lock()
	mine.places["b"] = obj{"libraryItemId": "b", "id": "place-b", "currentTime": 100.0, "duration": 20000.0, "lastUpdate": time.Now().UnixMilli() + 5000}
	mine.mu.Unlock()
	sync()
	if v := p.json("GET", place, nil); v["currentTime"] != 60000.0 {
		t.Errorf("listening to our own moved the friend's to %v", v["currentTime"])
	}
	p.status("DELETE", place, nil)
	sync()
	if there() != 100.0 {
		t.Errorf("discarding the friend's left ours at %v", there())
	}
	if v := p.json("GET", place, nil); v["currentTime"] != 100.0 {
		t.Errorf("our own place isn't back: %v", v["currentTime"])
	}

	// Having finished the book doesn't depend on which one it was.
	p.status("PATCH", place, obj{"currentTime": 60000, "duration": 75000})
	sync()
	p.status("PATCH", place, obj{"isFinished": true})
	sync()
	p.status("DELETE", place, nil)
	sync()
	if c := p.status("GET", place, nil); c != 404 {
		t.Errorf("a finished place came back after it was discarded: %d", c)
	}
}
