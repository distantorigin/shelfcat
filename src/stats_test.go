package main

import (
	"fmt"
	"net/url"
	"testing"
	"time"
)

// What people play is kept as a list of sittings, whichever way they listen.
func TestListeningHistory(t *testing.T) {
	t.Parallel()
	n, page := start(t, newDir(t, testRelay(t)))
	share(t, n, newFakeABS(t,
		fakeBook{"b", "Book", "Ann Lee", "", oneFile([]byte("x")), 0},
		fakeBook{"p", "Show", "Host", "", map[string][]byte{"First.mp3": []byte("x")}, 1}))
	p, sam := newPhone(t, n, "Tris"), newPhone(t, n, "Sam")
	id := at(p.json("GET", p.library()+"/items", nil), "results", 0, "id").(string)

	s := p.json("POST", "/api/items/"+id+"/play", obj{"mediaPlayer": "exo"})
	sync := fmt.Sprintf("/api/session/%s/sync", s["id"])
	p.status("POST", sync, obj{"currentTime": 10, "timeListened": 10})
	p.status("POST", sync, obj{"currentTime": 30, "timeListened": 15})
	p.json("POST", "/api/items/"+id+"/play", obj{}) // opened, but not played
	now := time.Now()
	offline := obj{"id": "off", "libraryItemId": id, "currentTime": 5, "startTime": 2, "timeListening": 3, "duration": 60,
		"startedAt": now.Add(-49 * time.Hour).UnixMilli(), "updatedAt": now.Add(-48 * time.Hour).UnixMilli()}
	p.json("POST", "/api/session/local", offline)
	p.json("POST", "/api/session/local", offline) // sent twice, counted once

	got := p.json("GET", "/api/me/listening-sessions?itemsPerPage=1&page=0", nil)
	first := at(got, "sessions", 0)
	if got["total"] != 2.0 || got["numPages"] != 2.0 || count(got["sessions"]) != 1 || at(first, "id") != s["id"] ||
		at(first, "timeListening") != 25.0 || at(first, "startTime") != 0.0 || at(first, "currentTime") != 30.0 ||
		at(first, "displayTitle") != "Book" || at(first, "mediaMetadata", "title") != "Book" || at(first, "mediaPlayer") != "exo" {
		t.Errorf("latest: %v", got)
	}
	// What was played offline two days ago goes before it.
	got = p.json("GET", "/api/me/listening-sessions?itemsPerPage=1&page=1", nil)
	if at(got, "sessions", 0, "id") != "off" || at(got, "sessions", 0, "timeListening") != 3.0 || at(got, "sessions", 0, "date") != now.Add(-48*time.Hour).Format(time.DateOnly) {
		t.Errorf("earlier: %v", got)
	}
	if got := p.json("GET", "/api/me/listening-sessions?page=99999999999&itemsPerPage=-4", nil); count(got["sessions"]) != 0 || got["total"] != 2.0 {
		t.Errorf("odd page: %v", got)
	}
	stats := p.json("GET", "/api/me/listening-stats", nil)
	if stats["totalTime"] != 28.0 || stats["today"] != 25.0 || count(stats["recentSessions"]) != 2 || at(stats, "recentSessions", 0, "id") != s["id"] {
		t.Errorf("stats: %v", stats)
	}
	if got := sam.json("GET", "/api/me/listening-sessions", nil); got["total"] != 0.0 {
		t.Errorf("Sam sees %v", got)
	}

	// Listening on the page counts too, apart from the logins at first.
	hear := func(item, episode, seconds string) int {
		res, _ := page.post(t, "/listened", url.Values{"item": {item}, "episode": {episode}, "sitting": {"w" + episode}, "seconds": {seconds}, "at": {"400"}})
		return res.StatusCode
	}
	if c := hear(id, "", "300"); c != 204 {
		t.Errorf("listened: %d", c)
	}
	for _, bad := range [][2]string{{"nonsense", ""}, {id, "nonsense"}} {
		if c := hear(bad[0], bad[1], "300"); c != 404 {
			t.Errorf("listened to %v: %d", bad, c)
		}
	}
	for _, odd := range []string{"NaN", "-5", "x", ""} {
		hear(id, "", odd)
	}
	if err := n.SetApps(true); err != nil {
		t.Fatal(err)
	}
	want(t, "apps page", page.get(t, "/apps"), "Listening on this page", "5 min in all, 5 min in the last 7 days")

	// If a login has the page's name, it's the same person.
	name := n.state().Page.Name
	me := newPhone(t, n, name)
	show := at(me.json("GET", "/api/libraries/"+at(me.json("GET", "/api/libraries", nil), "libraries", 1, "id").(string)+"/items", nil), "results", 0, "id").(string)
	ep := at(me.json("GET", "/api/items/"+show+"?expanded=1", nil), "media", "episodes", 0, "id").(string)
	if c := hear(show, ep, "99999"); c != 204 {
		t.Errorf("listened to an episode: %d", c)
	}
	got = me.json("GET", "/api/me/listening-sessions", nil)
	if at(got, "sessions", 0, "displayTitle") != "First" || at(got, "sessions", 0, "timeListening") != 3600.0 || at(got, "sessions", 0, "episodeId") != ep {
		t.Errorf("on the page: %v", got)
	}
	want(t, "apps page", page.get(t, "/apps"), "Listened: 1 hr 0 min in all")

	// It's all still there after a restart.
	if err := n.places.save(); err != nil {
		t.Fatal(err)
	}
	again, err := loadListeners(n.dir)
	if err != nil {
		t.Fatal(err)
	}
	again.with(n.state().Apps.byName("Tris").ID, func(rec *Listener) {
		if len(rec.Sessions) != 2 || rec.Sessions[1].Seconds != 25 {
			t.Errorf("saved: %+v", rec.Sessions)
		}
	})
}

func TestSittings(t *testing.T) {
	t.Parallel()
	r := &Listener{Days: map[string]float64{}, Books: map[string]heard{}}
	it, at := &item{ID: "i"}, time.Now()
	for i := range maxSittings + 10 {
		r.sat(it, sitting{ID: fmt.Sprint(i)}, 1, at.Add(time.Duration(i)*time.Second))
	}
	if len(r.Sessions) != maxSittings || r.Sessions[0].ID != "10" {
		t.Errorf("kept %d, from %s", len(r.Sessions), r.Sessions[0].ID)
	}
	r.sat(it, sitting{ID: "10", To: 7}, 4, at.Add(time.Hour))
	if s := r.Sessions[maxSittings-1]; len(r.Sessions) != maxSittings || s.ID != "10" || s.Seconds != 5 || s.To != 7 {
		t.Errorf("carried on: %+v", s)
	}
	r.Days = map[string]float64{at.Format(time.DateOnly): 1, at.AddDate(0, 0, -6).Format(time.DateOnly): 2, at.AddDate(0, 0, -7).Format(time.DateOnly): 4}
	if got := r.recent(7, at); got != 3 {
		t.Errorf("last week: %v", got)
	}
}
