package main

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// shelf starts Shelfcat with a small library of its own, and an app.
func shelf(t *testing.T) (*Node, *phone) {
	t.Helper()
	n, _ := start(t, newDir(t, testRelay(t)))
	abs := newFakeABS(t,
		fakeBook{"a", "Alpha", "Ann Lee", "Nora, Ned", oneFile([]byte("alpha")), 0},
		fakeBook{"b", "Beta", "Ann Lee, Bo Day", "Ned", oneFile([]byte("beta")), 0},
		fakeBook{"g", "Gamma", "Cy Fox", "", map[string][]byte{"g.epub": []byte("an ebook")}, 0},
		fakeBook{"s", "A Show", "Host", "", map[string][]byte{"First.mp3": []byte("1"), "Second.mp3": []byte("22")}, 2})
	abs.tweak = func(id string, item, media, meta map[string]any) {
		item["addedAt"] = map[string]int{"a": 1000, "b": 3000, "g": 2000, "s": 1}[id]
		switch id {
		case "a":
			meta["seriesName"] = "Saga #10"
		case "b":
			meta["seriesName"] = "Saga #2"
		case "g":
			media["duration"], media["ebookFormat"] = 0, "epub"
		}
	}
	share(t, n, abs)
	return n, newPhone(t, n, "Tris")
}

func (p *phone) item(title string) string {
	p.t.Helper()
	id, _ := at(p.json("GET", p.library()+"/search?q="+url.QueryEscape(title), nil), "book", 0, "libraryItem", "id").(string)
	if id == "" {
		p.t.Fatalf("no book called %s", title)
	}
	return id
}

func filterOf(group, value string) string {
	return "filter=" + url.QueryEscape(group+"."+url.QueryEscape(base64.StdEncoding.EncodeToString([]byte(value))))
}

func TestAppLibraryRoutes(t *testing.T) {
	t.Parallel()
	_, p := shelf(t)
	lib := p.library()
	list := func(query string) string {
		p.t.Helper()
		return titles(p.json("GET", lib+"/items?"+query, nil)["results"])
	}

	series := p.json("GET", lib+"/series", nil)
	saga, _ := at(series, "results", 0, "id").(string)
	if series["total"] != 1.0 || at(series, "results", 0, "name") != "Saga" || titles(at(series, "results", 0, "books")) != "Beta, Alpha" {
		t.Fatalf("series: %v", series)
	}
	authors := p.json("GET", lib+"/authors", nil)
	ann, _ := at(authors, "results", 0, "id").(string)
	if authors["total"] != 3.0 || at(authors, "results", 0, "name") != "Ann Lee" || at(authors, "results", 0, "numBooks") != 2.0 {
		t.Fatalf("authors: %v", authors)
	}
	for id, c := range map[string]int{p.item("alpha"): 200, p.item("beta"): 200} {
		if got := p.status("PATCH", "/api/me/progress/"+id, obj{"currentTime": 20, "duration": 60}); got != c {
			t.Fatal(got)
		}
	}
	p.status("PATCH", "/api/me/progress/"+p.item("beta"), obj{"isFinished": true})

	for query, want := range map[string]string{
		"":                                       "Alpha, Beta, Gamma",
		"filter=all":                             "Alpha, Beta, Gamma",
		"sort=addedAt&desc=1":                    "Beta, Gamma, Alpha",
		"sort=media.metadata.authorNameLF":       "Gamma, Alpha, Beta", // Fox, Lee, Lee
		"sort=nonsense":                          "Alpha, Beta, Gamma",
		filterOf("series", saga):                 "Beta, Alpha", // 2 before 10
		filterOf("series", "no-series"):          "Gamma",
		filterOf("authors", ann):                 "Alpha, Beta",
		filterOf("narrators", "Nora"):            "Alpha",
		filterOf("narrators", "Ned"):             "Alpha, Beta",
		filterOf("ebooks", "ebook"):              "Gamma",
		filterOf("progress", "in-progress"):      "Alpha",
		filterOf("progress", "finished"):         "Beta",
		filterOf("progress", "not-started"):      "Gamma",
		filterOf("progress", "not-finished"):     "Alpha, Gamma",
		filterOf("genres", "Fiction"):            "", // lists don't say
		filterOf("nonsense", "x"):                "",
		"filter=authors.%25%25%25":               "",
		"limit=1&page=1":                         "Beta",
		"limit=2&page=99999999999":               "",
		"limit=99999999999&page=99999999999":     "",
		"limit=-5&page=-5":                       "Alpha, Beta, Gamma",
		"limit=x&page=y":                         "Alpha, Beta, Gamma",
		"limit=1&sort=addedAt&desc=1&minified=1": "Beta",
	} {
		if got := list(query); got != want {
			t.Errorf("items?%s: %q, want %q", query, got, want)
		}
	}
	if got := strings.Split(list("sort=random"), ", "); len(got) != 3 {
		t.Errorf("in random order: %q", got)
	}

	for _, data := range []any{p.json("GET", lib+"/filterdata", nil), p.json("GET", lib+"?include=filterdata", nil)["filterdata"]} {
		if fmt.Sprint(at(data, "narrators")) != "[Ned Nora]" || count(at(data, "authors")) != 3 || at(data, "series", 0, "name") != "Saga" || at(data, "bookCount") != 3.0 {
			t.Errorf("filter choices: %v", data)
		}
	}
	if v := p.json("GET", lib, nil); at(v, "stats", "totalItems") != 3.0 {
		t.Errorf("library: %v", v)
	}
	one := p.json("GET", "/api/series/"+saga, nil)
	if count(at(one, "progress", "libraryItemIds")) != 2 || count(at(one, "progress", "libraryItemIdsFinished")) != 1 || at(one, "progress", "isFinished") != false {
		t.Errorf("one series: %v", one["progress"])
	}
	if v := p.json("GET", "/api/authors/"+ann, nil); titles(v["libraryItems"]) != "Alpha, Beta" {
		t.Errorf("one author: %v", v)
	}
	search := p.json("GET", lib+"/search?q=ned", nil)
	if at(search, "narrators", 0, "name") != "Ned" || at(search, "narrators", 0, "numBooks") != 2.0 {
		t.Errorf("narrator search: %v", search["narrators"])
	}
	if v := p.json("GET", lib+"/search?q=saga", nil); at(v, "series", 0, "series", "name") != "Saga" || count(v["book"]) != 2 {
		t.Errorf("series search: %v", v)
	}
	if v := p.json("GET", lib+"/search?q=", nil); count(v["book"])+count(v["authors"]) != 0 {
		t.Errorf("empty search: %v", v)
	}

	var home []string
	shelves := p.json("GET", lib+"/personalized", nil)["list"]
	for i := range count(shelves) {
		var names []string
		for j := range count(at(shelves, i, "entities")) {
			e := at(shelves, i, "entities", j)
			names = append(names, fmt.Sprint(cmp.Or(at(e, "name"), at(e, "media", "metadata", "title"))))
		}
		home = append(home, fmt.Sprint(at(shelves, i, "id"), ": ", strings.Join(names, ", ")))
	}
	if want := []string{"continue-listening: Alpha", "recently-added: Beta, Gamma, Alpha", "recent-series: Saga", "discover: Gamma", "listen-again: Beta", "newest-authors: Ann Lee, Bo Day, Cy Fox"}; !slices.Equal(home, want) {
		t.Errorf("home: %q\nwant: %q", home, want)
	}

	for _, path := range []string{"/collections", "/playlists", "/recent-episodes"} { // not supported, but apps ask
		p.json("GET", lib+path, nil)
	}
	for _, path := range []string{"/api/libraries/x", "/api/libraries/x/items", "/api/items/x", "/api/items/x/cover", "/api/items/x/ebook",
		"/api/items/x/file/y", "/api/series/x", "/api/authors/x", "/api/session/x", "/api/me/progress/x", "/public/session/x/track/1", "/api/nonsense"} {
		if c := p.status("GET", path, nil); c != 404 {
			t.Errorf("%s: %d, want 404", path, c)
		}
	}
}

func TestAppEbooks(t *testing.T) {
	t.Parallel()
	_, p := shelf(t)
	id := p.item("gamma")
	ino, _ := at(p.json("GET", "/api/items/"+id, nil), "media", "ebookFile", "ino").(string)
	for _, path := range []string{"/ebook", "/ebook/" + ino, "/file/" + ino, "/file/" + ino + "/download"} {
		res := p.do("GET", "/api/items/"+id+path, nil)
		if b, _ := io.ReadAll(res.Body); string(b) != "an ebook" || res.Header.Get("Content-Type") != "application/epub+zip" {
			t.Errorf("%s: %s %s %q", path, res.Status, res.Header.Get("Content-Type"), b)
		}
	}
	if c := p.status("GET", "/api/items/"+p.item("alpha")+"/ebook", nil); c != 404 {
		t.Errorf("ebook of an audiobook: %d", c)
	}
	if c := p.status("POST", "/api/items/"+id+"/play", obj{}); c != 404 {
		t.Errorf("playing something without audio: %d", c)
	}
	if c := p.status("PATCH", "/api/me/progress/"+id, obj{"ebookLocation": "epubcfi(/6/4)", "ebookProgress": 0.3}); c != 200 {
		t.Fatal(c)
	}
	if v := p.json("GET", "/api/me/progress/"+id, nil); v["ebookLocation"] != "epubcfi(/6/4)" || v["ebookProgress"] != 0.3 || v["isFinished"] != false {
		t.Errorf("place: %v", v)
	}
	if v := p.json("GET", p.library()+"/personalized", nil); at(v, "list", 0, "id") != "continue-reading" {
		t.Errorf("home: %v", at(v, "list", 0))
	}
}

func TestAppPlaceRoutes(t *testing.T) {
	t.Parallel()
	n, p := shelf(t)
	a, b := p.item("alpha"), p.item("beta")
	place := func(id string) any { return p.json("GET", "/api/me/progress/"+id, nil)["currentTime"] }
	inProgress := func() string { return titles(p.json("GET", "/api/me/items-in-progress", nil)["libraryItems"]) }
	do := func(want int, method, path string, body any) {
		t.Helper()
		if c := p.status(method, path, body); c != want {
			t.Errorf("%s %s: %d, want %d", method, path, c, want)
		}
	}

	// One unknown book in a batch doesn't stop the rest.
	do(200, "PATCH", "/api/me/progress/batch/update", []obj{{"libraryItemId": a, "currentTime": 10, "duration": 60},
		{"libraryItemId": "unknown", "currentTime": 1}, {"libraryItemId": b, "currentTime": 20, "duration": 60}})
	if place(a) != 10.0 || place(b) != 20.0 || count(p.json("GET", "/api/me/progress", nil)["mediaProgress"]) != 2 {
		t.Errorf("after a batch: %v, %v", place(a), place(b))
	}
	do(404, "PATCH", "/api/me/progress/unknown", obj{"currentTime": 1})
	do(400, "PATCH", "/api/me/progress/"+a, "not an object")
	do(200, "GET", "/api/me/progress/"+a+"/remove-from-continue-listening", nil)
	if home := p.json("GET", p.library()+"/personalized", nil); titles(at(home, "list", 0, "entities")) != "Beta" {
		t.Errorf("home after hiding one: %v", at(home, "list", 0))
	}
	do(200, "DELETE", "/api/me/progress/"+b, nil)
	do(200, "DELETE", "/api/me/progress/"+b, nil) // twice is fine
	do(404, "GET", "/api/me/progress/"+b, nil)
	if got := inProgress(); got != "Alpha" {
		t.Errorf("in progress: %s", got)
	}

	// Bookmarks.
	mark := "/api/me/item/" + a + "/bookmark"
	do(200, "POST", mark, obj{"time": 12.5, "title": "One"})
	do(200, "POST", mark, obj{"time": 30, "title": "Two"})
	do(200, "PATCH", mark, obj{"time": 12.5, "title": "Renamed"})
	do(400, "POST", mark, obj{"title": "No time"})
	do(400, "POST", mark, obj{"time": 5})
	do(200, "DELETE", mark+"/30", nil)
	do(400, "DELETE", mark+"/x", nil)
	if m := p.json("GET", "/api/me", nil)["bookmarks"]; count(m) != 1 || at(m, 0, "title") != "Renamed" || at(m, 0, "time") != 12.5 {
		t.Errorf("bookmarks: %v", m)
	}

	// A session, from start to end.
	s := p.json("POST", "/api/items/"+a+"/play", obj{"deviceInfo": obj{"deviceId": "d"}})
	session := "/api/session/" + s["id"].(string)
	do(400, "POST", session+"/sync", "x")
	do(200, "POST", session+"/sync", obj{"currentTime": 15, "timeListened": 5})
	if v := p.json("GET", session, nil); v["currentTime"] != 15.0 || v["timeListening"] != 5.0 || v["libraryItemId"] != a {
		t.Errorf("session: %v", v)
	}
	for track, c := range map[string]int{"0": 200, "1": 200, "2": 404, "-1": 404, "x": 404} {
		do(c, "GET", "/public/session/"+s["id"].(string)+"/track/"+track, nil)
	}
	do(200, "POST", session+"/close", obj{"currentTime": 18, "timeListened": 3})
	do(404, "GET", session, nil)
	do(404, "GET", "/public/session/"+s["id"].(string)+"/track/1", nil)
	if place(a) != 18.0 {
		t.Errorf("after closing: %v", place(a))
	}

	// Listening that happened offline, reported one at a time.
	do(200, "POST", "/api/session/local", obj{"id": "off", "libraryItemId": b, "currentTime": 33, "duration": 60, "timeListening": 7})
	do(404, "POST", "/api/session/local", obj{"id": "off2", "libraryItemId": "unknown", "currentTime": 33})
	if place(b) != 33.0 {
		t.Errorf("after listening offline: %v", place(b))
	}
	if stats := p.json("GET", "/api/me/listening-stats", nil); stats["totalTime"] != 15.0 || stats["today"] != 15.0 || at(stats, "items", a, "timeListening") != 8.0 {
		t.Errorf("statistics: %v", stats)
	}
	p.json("GET", "/api/me/listening-sessions", nil)

	// Podcast episodes have places of their own.
	libs := p.json("GET", "/api/libraries", nil)
	show := at(p.json("GET", "/api/libraries/"+at(libs, "libraries", 1, "id").(string)+"/items", nil), "results", 0, "id").(string)
	eps := at(p.json("GET", "/api/items/"+show, nil), "media", "episodes")
	first, second := at(eps, 0, "id").(string), at(eps, 1, "id").(string)
	do(200, "PATCH", "/api/me/progress/"+show+"/"+second, obj{"currentTime": 9, "duration": 60})
	do(404, "PATCH", "/api/me/progress/"+show+"/unknown", obj{"currentTime": 9})
	do(404, "GET", "/api/me/progress/"+show+"/"+first, nil)
	if v := p.json("GET", "/api/me/progress/"+show+"/"+second, nil); v["currentTime"] != 9.0 || v["mediaItemType"] != "podcastEpisode" {
		t.Errorf("episode: %v", v)
	}
	if v := p.json("GET", "/api/items/"+show+"?include=progress&episode="+second, nil); at(v, "userMediaProgress", "currentTime") != 9.0 {
		t.Errorf("place sent with the podcast: %v", v["userMediaProgress"])
	}

	// None of it is anyone else's.
	sam := newPhone(t, n, "Sam")
	if me := sam.json("GET", "/api/me", nil); count(me["mediaProgress"])+count(me["bookmarks"]) != 0 {
		t.Errorf("Sam sees %v", me)
	}
	if v := sam.json("GET", "/api/me/listening-stats", nil); v["totalTime"] != 0.0 {
		t.Errorf("Sam's statistics: %v", v)
	}
}

func TestAppOddRequests(t *testing.T) {
	t.Parallel()
	n, p := shelf(t)
	anon := &phone{t: t, base: p.base}
	for path, want := range map[string]string{"/": "Shelfcat", "/ping": "true", "/healthcheck": "OK", "/status": `"isInit":true`, "/audiobookshelf/ping": "true"} {
		if b, _ := io.ReadAll(anon.do("GET", path, nil).Body); !strings.Contains(string(b), want) {
			t.Errorf("%s: %s", path, b)
		}
	}

	// The phone apps may call us from their built-in browser; websites may not.
	for origin, ok := range map[string]bool{"capacitor://localhost": true, "http://localhost": true, "https://evil.example": false, "http://localhost.evil.example": false, "null": false} {
		for _, method := range []string{"GET", "OPTIONS"} {
			res := anon.do(method, "/status", nil, "Origin", origin)
			if got := res.Header.Get("Access-Control-Allow-Origin"); (got == origin) != ok || !ok && got != "" {
				t.Errorf("%s from %s: allowed origin %q", method, origin, got)
			}
			if res.Header.Get("Access-Control-Allow-Credentials") != "" {
				t.Error("cookies are allowed")
			}
		}
	}

	pw, err := n.AddLogin("Sam")
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.PostForm(p.base+"/login", url.Values{"username": {"sam"}, "password": {pw}})
	if err != nil || res.StatusCode != 200 {
		t.Errorf("login sent as a form: %v %v", res, err)
	}
	res.Body.Close()

	send := func(path, body string) int {
		req, _ := http.NewRequest("POST", p.base+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+p.token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0 // cut off
		}
		res.Body.Close()
		return res.StatusCode
	}
	play := "/api/items/" + p.item("alpha") + "/play"
	for name, tc := range map[string][2]string{
		"empty login":   {"/login", ""},
		"broken login":  {"/login", "{"},
		"broken play":   {play, "[1,2"},
		"wrong type":    {play, `{"deviceInfo":7}`},
		"huge":          {play, `{"mediaPlayer":"` + strings.Repeat("x", 6<<20) + `"}`},
		"broken places": {"/api/session/local-all", `{"sessions":7}`},
	} {
		if c := send(tc[0], tc[1]); c != 400 && !(name == "huge" && c == 0) {
			t.Errorf("%s: %d, want 400", name, c)
		}
	}
	if c := send(play, `{"deviceInfo":{"deviceId":7,"model":{"a":[1]}}}`); c != 200 {
		t.Errorf("odd device details: %d", c)
	}
	if c := send(p.library(), "{}"); c != 405 {
		t.Errorf("posting to a list: %d", c)
	}
	if c := anon.status("GET", "/socket.io/?EIO=4&transport=polling", nil); c != 400 {
		t.Errorf("live updates without a websocket: %d", c)
	}

	// Parts of files, as players ask for them.
	id := p.item("beta")
	file := "/api/items/" + id + "/file/" + at(p.json("GET", "/api/items/"+id, nil), "media", "tracks", 0, "ino").(string)
	for ask, want := range map[string]string{"bytes=0-0": "206 b", "bytes=1-": "206 eta", "bytes=-2": "206 ta", "bytes=9-": "416", "": "200 beta"} {
		res := p.do("GET", file, nil, "Range", ask)
		b, _ := io.ReadAll(res.Body)
		if got := fmt.Sprintf("%d %s", res.StatusCode, b); !strings.HasPrefix(got, want) {
			t.Errorf("range %q: %q, want %q", ask, got, want)
		}
	}
	if res := p.do("HEAD", file, nil); res.ContentLength != 4 || !bytes.Contains([]byte(res.Header.Get("Accept-Ranges")), []byte("bytes")) {
		t.Errorf("HEAD: %v", res.Header)
	}
}
