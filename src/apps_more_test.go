package main

import (
	"fmt"
	"testing"
	"time"
)

// Requests that some apps make besides the usual ones. TestSameAsAudiobookshelf
// checks the replies in full.
func TestAppExtras(t *testing.T) {
	t.Parallel()
	n, _ := start(t, newDir(t, testRelay(t)))
	share(t, n, newFakeABS(t,
		fakeBook{"a", "Alone", "Ann Lee", "Nora Day, Sam Roe", oneFile([]byte("xx")), 0},
		fakeBook{"b", "Both", "Ann Lee", "Nora Day", oneFile([]byte("x")), 0},
		fakeBook{"p", "Show", "Host", "", map[string][]byte{"First.mp3": []byte("x")}, 1}))
	p := newPhone(t, n, "Tris")
	list := p.json("GET", p.library()+"/items?sort=media.metadata.title&collapseseries=1", nil)
	if titles(list["results"]) != "Alone, Both" || list["collapseseries"] != true {
		t.Fatalf("books: %v", list)
	}
	id, other := at(list, "results", 0, "id").(string), at(list, "results", 1, "id").(string)

	got := p.json("GET", p.library()+"/narrators", nil)
	if count(got["narrators"]) != 2 || at(got, "narrators", 0, "name") != "Nora Day" || at(got, "narrators", 0, "numBooks") != 2.0 {
		t.Errorf("narrators: %v", got)
	}
	got = p.json("GET", p.library()+"/stats", nil)
	if got["totalItems"] != 2.0 || got["totalAuthors"] != 1.0 || at(got, "authorsWithCount", 0, "count") != 2.0 || count(got["longestItems"]) != 2 {
		t.Errorf("library statistics: %v", got)
	}
	for path, key := range map[string]string{"/api/collections": "collections", "/api/playlists": "playlists"} {
		if got := p.json("GET", path, nil); got[key] == nil || count(got[key]) != 0 {
			t.Errorf("%s: %v", path, got)
		}
	}

	for _, b := range []string{id, other} {
		p.json("POST", "/api/me/item/"+b+"/bookmark", obj{"time": 5, "title": "Here"})
	}
	if got := p.json("GET", "/api/me/bookmarks", nil); count(got["bookmarks"]) != 2 {
		t.Errorf("all bookmarks: %v", got)
	}
	if got := p.json("GET", "/api/me/bookmarks/"+id, nil); count(got["bookmarks"]) != 1 || at(got, "bookmarks", 0, "libraryItemId") != id {
		t.Errorf("a book's bookmarks: %v", got)
	}

	// Listening, and what's said about it afterwards.
	s := p.json("POST", "/api/items/"+id+"/play", obj{"deviceInfo": obj{"deviceId": "d"}, "mediaPlayer": "test"})
	session := fmt.Sprintf("/api/session/%s", s["id"])
	if c := p.status("POST", session+"/sync", obj{"currentTime": 9, "timeListened": 9}); c != 200 {
		t.Fatal(c)
	}
	got = p.json("GET", session, nil)
	if got["currentTime"] != 9.0 || got["timeListening"] != 9.0 || got["displayTitle"] != "Alone" || count(got["audioTracks"]) != 1 {
		t.Errorf("session: %v", got)
	}
	if got := p.json("GET", "/api/me/item/listening-sessions/"+id, nil); got["total"] != 1.0 || at(got, "sessions", 0, "mediaMetadata", "narrators", 1) != "Sam Roe" {
		t.Errorf("a book's history: %v", got)
	}
	if got := p.json("GET", "/api/me/item/listening-sessions/"+other, nil); got["total"] != 0.0 {
		t.Errorf("history of a book that wasn't played: %v", got)
	}
	if c := p.status("PATCH", "/api/me/progress/"+id, obj{"isFinished": true}); c != 200 {
		t.Fatal(c)
	}
	year := time.Now().Format("/api/me/stats/year/2006")
	got = p.json("GET", year, nil)
	if got["totalListeningTime"] != 9.0 || got["totalListeningSessions"] != 1.0 || at(got, "topAuthors", 0, "name") != "Ann Lee" || got["numBooksFinished"] != 1.0 ||
		at(got, "mostListenedMonth", "month") != float64(time.Now().Month()-1) || at(got, "longestAudiobookFinished", "title") != "Alone" {
		t.Errorf("this year: %v", got)
	}
	if got := p.json("GET", "/api/me/stats/year/2001", nil); got["totalListeningTime"] != 0.0 || got["mostListenedNarrator"] != nil {
		t.Errorf("another year: %v", got)
	}
	if c := p.status("GET", "/api/me/stats/year/x", nil); c != 400 {
		t.Errorf("no year: %d", c)
	}

	shows := "/api/libraries/" + at(p.json("GET", "/api/libraries", nil), "libraries", 1, "id").(string)
	show := at(p.json("GET", shows+"/items", nil), "results", 0, "id").(string)
	ep := at(p.json("GET", "/api/items/"+show+"?expanded=1", nil), "media", "episodes", 0, "id").(string)
	if got := p.json("GET", "/api/podcasts/"+show+"/episode/"+ep, nil); got["title"] != "First" {
		t.Errorf("episode: %v", got)
	}
	if c := p.status("GET", "/api/podcasts/"+show+"/episode/x", nil); c != 404 {
		t.Errorf("no episode: %d", c)
	}
}

func TestCollapse(t *testing.T) {
	t.Parallel()
	n, _ := start(t, newDir(t, testRelay(t)))
	c := &n.catalog
	var items []*item
	for _, b := range []Book{{Title: "One", Series: "Saga #1"}, {Title: "Alone"}, {Title: "Two", Series: "Saga #2"}} {
		items = append(items, c.newItem(b, b.Title))
	}
	out, whole := n.apps.collapse(items)
	if len(out) != 2 || out[0].Title != "One" || out[1].Title != "Alone" || len(whole) != 1 || len(whole[out[0].ID].items) != 2 {
		t.Errorf("got %v, %v", out, whole)
	}
}
