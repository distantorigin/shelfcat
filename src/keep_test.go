package main

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

// With the setting on, a friend's book is added to our own library once
// someone has listened to it for that long, and only once.
func TestKeepLiked(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, page := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	mine := newFakeABS(t, fakeBook{"m", "Mine", "Me", "", oneFile([]byte("x")), 0})
	share(t, me, mine)
	share(t, ann, newFakeABS(t,
		fakeBook{"a", "Emma", "Ann Lee", "", oneFile([]byte("emma")), 0},
		fakeBook{"b", "Dracula", "Ann Lee", "", oneFile([]byte("dracula")), 0},
		fakeBook{"c", "Offline", "Ann Lee", "", oneFile([]byte("offline")), 0},
		fakeBook{"d", "Persuasion", "Ann Lee", "", oneFile([]byte("persuasion")), 0},
		fakeBook{"p", "Show", "Host", "", map[string][]byte{"First.mp3": []byte("x")}, 1}))
	pair(t, ann, me, "ann", "me")
	p := newPhone(t, me, "Tris")
	ids := map[string]string{}
	libs := p.json("GET", "/api/libraries", nil)["libraries"]
	for i := range count(libs) {
		list := p.json("GET", "/api/libraries/"+at(libs, i, "id").(string)+"/items", nil)["results"]
		for j := range count(list) {
			ids[at(list, j, "media", "metadata", "title").(string)] = at(list, j, "id").(string)
		}
	}
	hear := func(title string, seconds int) {
		t.Helper()
		s := p.json("POST", "/api/items/"+ids[title]+"/play", obj{})
		if c := p.status("POST", fmt.Sprintf("/api/session/%s/sync", s["id"]), obj{"currentTime": 10, "timeListened": seconds}); c != 200 {
			t.Fatalf("listening to %s: %d", title, c)
		}
	}
	onPage := func(title string, seconds string) {
		t.Helper()
		if res, b := page.post(t, "/listened", url.Values{"item": {ids[title]}, "sitting": {"s"}, "seconds": {seconds}, "at": {"400"}}); res.StatusCode != 204 {
			t.Fatalf("listening to %s: %s", title, b)
		}
	}
	added := func(n int, title string) {
		t.Helper()
		eventually(t, title+" to be added", 20*time.Second, func() bool { return len(mine.uploaded()) == n })
		if got := string(mine.uploaded()[n-1].files["book.mp3"]); got != strings.ToLower(title) {
			t.Errorf("added %q, not %s", got, title)
		}
	}
	none := func(what string) {
		t.Helper()
		time.Sleep(300 * time.Millisecond) // it would start in the background
		for _, tr := range me.Transfers() {
			if tr.Active() {
				t.Errorf("%s: %s was added", what, tr.Book.Title)
			}
		}
	}

	hear("Emma", 2000)
	none("while it's off")
	want(t, "at first", page.get(t, "/settings"), `<option value="0" selected>Never</option><option value="30">30 minutes</option><option value="60">1 hour</option><option value="120">2 hours</option><option value="360">6 hours</option>`)
	choose := func(minutes string) string {
		_, b := page.post(t, "/keep", url.Values{"after": {minutes}})
		return string(b)
	}
	want(t, "two hours", choose("120"), "Saved.", `<option value="120" selected>`)
	hear("Emma", 5)
	none("before two hours")
	for _, bad := range []string{"", "31", "-30", "x"} {
		want(t, "choosing "+bad, choose(bad), `role="alert"`, "choose one of the times", `<option value="120" selected>`)
	}
	want(t, "half an hour", choose("30"), "Saved.", `<option value="30" selected>`)
	hear("Emma", 5) // more than half an hour in all
	added(1, "Emma")

	hear("Dracula", 1000)
	hear("Dracula", 799)
	none("just before half an hour")
	hear("Mine", 2000)
	none("our own")
	if ids["Show"] == "" {
		t.Fatal("no podcast")
	}
	me.places.change(me.state().Apps.byName("Tris").ID, func(r *Listener) { r.Books[ids["Show"]] = heard{Seconds: 9999} })
	me.keepLiked(me.state().Apps.byName("Tris").ID, me.View(t.Context()).byID[ids["Show"]])
	none("a podcast")
	hear("Dracula", 1)
	added(2, "Dracula")

	eventually(t, "both to finish", 10*time.Second, func() bool { return len(me.state().Queue) == 0 })
	me.ClearTransfers()
	hear("Emma", 3000) // the pretend library never lists it, as if it had been deleted
	none("a second time")

	// Playing a downloaded copy counts, and so does the page.
	p.json("POST", "/api/session/local", obj{"id": "off", "libraryItemId": ids["Offline"], "currentTime": 5, "timeListening": 1900, "duration": 6000, "updatedAt": time.Now().UnixMilli()})
	added(3, "Offline")
	eventually(t, "it to finish", 10*time.Second, func() bool { return len(me.state().Queue) == 0 })
	onPage("Emma", "1900") // someone else
	added(4, "Emma")

	// BookPlayer only says what place someone has got to.
	began := time.Now().Add(-3 * time.Hour)
	at := func(place float64, after time.Duration) {
		t.Helper()
		if c := p.status("PATCH", "/api/me/progress/"+ids["Persuasion"], obj{"currentTime": place, "progress": 0.1, "lastUpdate": began.Add(after).UnixMilli()}); c != 200 {
			t.Fatalf("moving to %v: %d", place, c)
		}
	}
	at(5000, 0) // where they start doesn't say how long they've listened
	at(6700, time.Hour)
	at(9000, time.Hour+time.Minute) // skipped ahead
	at(1000, time.Hour+2*time.Minute)
	none("after 29 minutes and 20 seconds")
	s := p.json("POST", "/api/items/"+ids["Persuasion"]+"/play", obj{})
	p.status("POST", fmt.Sprintf("/api/session/%s/sync", s["id"]), obj{"currentTime": 1010, "timeListened": 10})
	p.status("PATCH", "/api/me/progress/"+ids["Persuasion"], obj{"currentTime": 1500})
	none("after another app counted it already")
	me.places.with(me.state().Apps.byName("Tris").ID, func(r *Listener) {
		if got := r.Books[ids["Persuasion"]].Seconds; got != 1700+60+10 {
			t.Errorf("counted %v seconds", got)
		}
	})
	hear("Persuasion", 30)
	added(5, "Persuasion")

	want(t, "never", choose("0"), "Saved.", `<option value="0" selected>`)
}
