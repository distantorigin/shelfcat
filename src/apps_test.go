package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// phone is a pretend Audiobookshelf app.
type phone struct {
	t           *testing.T
	base        string
	token       string
	refresh, id string
}

func (p *phone) do(method, path string, body any, header ...string) *http.Response {
	p.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, p.base+path, rd)
	if err != nil {
		p.t.Fatal(err)
	}
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	for i := 0; i < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { res.Body.Close() })
	return res
}

func (p *phone) json(method, path string, body any) obj {
	p.t.Helper()
	res := p.do(method, path, body)
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		p.t.Fatalf("%s %s: %s: %s", method, path, res.Status, b)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		p.t.Fatalf("%s %s: %v: %s", method, path, err, b)
	}
	if list, ok := v.([]any); ok {
		return obj{"list": list}
	}
	return v.(obj)
}

func (p *phone) status(method, path string, body any) int {
	p.t.Helper()
	return p.do(method, path, body).StatusCode
}

// at digs into decoded JSON: at(v, "a", 0, "b").
func at(v any, path ...any) any {
	for _, k := range path {
		switch k := k.(type) {
		case string:
			m, _ := v.(obj)
			v = m[k]
		case int:
			l, _ := v.([]any)
			if k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

func count(v any) int { l, _ := v.([]any); return len(l) }

func newPhone(t *testing.T, n *Node, name string) *phone {
	t.Helper()
	if err := n.SetApps(true); err != nil {
		t.Fatal(err)
	}
	pw, err := n.AddLogin(name)
	if err != nil {
		t.Fatal(err)
	}
	p := &phone{t: t, base: "http://" + n.apps.addr}
	// Phones like to add capitals and spaces.
	p.login(name, " "+strings.ToUpper(pw)+" ")
	return p
}

func (p *phone) login(name, pw string) {
	p.t.Helper()
	u := p.json("POST", "/login", obj{"username": name, "password": pw})["user"]
	p.token, p.refresh, p.id = at(u, "accessToken").(string), at(u, "refreshToken").(string), at(u, "id").(string)
}

func (p *phone) library() string {
	p.t.Helper()
	return "/api/libraries/" + at(p.json("GET", "/api/libraries", nil), "libraries", 0, "id").(string)
}

func titles(items any) string {
	var out []string
	for i := range count(items) {
		out = append(out, at(items, i, "media", "metadata", "title").(string))
	}
	return strings.Join(out, ", ")
}

func TestAppBrowsesAndPlays(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	alice, _ := start(t, newDir(t, reg))
	bob, _ := start(t, newDir(t, reg))
	one, two := randomBytes(400<<10), randomBytes(300<<10)
	share(t, me, newFakeABS(t, fakeBook{"m1", "Mine", "Me Myself", "", oneFile(one), 0}))
	share(t, alice, newFakeABS(t,
		fakeBook{"a1", "Two Parts", "Ann Lee, Bo Day", "Nora", map[string][]byte{"CD1/01.mp3": one, "CD1/02.mp3": two}, 0},
		fakeBook{"a2", "Zebra", "Ann Lee", "", oneFile(one), 0},
		fakeBook{"a3", "A Show", "Host", "", map[string][]byte{"First.mp3": one, "Second.mp3": two}, 2}))
	share(t, bob, newFakeABS(t, fakeBook{"b1", "Zebra", "Ann Lee", "", oneFile(one), 0}))
	pair(t, alice, me, "alice", "me")
	pair(t, bob, me, "bob", "me")
	p := newPhone(t, me, "Tris")

	libs := p.json("GET", "/api/libraries", nil)
	if at(libs, "libraries", 0, "mediaType") != "book" || at(libs, "libraries", 1, "mediaType") != "podcast" {
		t.Fatalf("libraries: %v", libs)
	}
	lib, pods := p.library(), "/api/libraries/"+at(libs, "libraries", 1, "id").(string)

	// Everyone's books, once each, in pages.
	all := p.json("GET", lib+"/items?limit=2&page=0&minified=1&sort=media.metadata.title", nil)
	if titles(all["results"]) != "Mine, Two Parts" || all["total"] != 3.0 {
		t.Errorf("first page: %s of %v", titles(all["results"]), all["total"])
	}
	if got := titles(p.json("GET", lib+"/items?limit=2&page=1", nil)["results"]); got != "Zebra" {
		t.Errorf("second page: %s", got)
	}
	if got := titles(p.json("GET", lib+"/items?desc=1", nil)["results"]); got != "Zebra, Two Parts, Mine" {
		t.Errorf("reversed: %s", got)
	}
	author := at(p.json("GET", lib+"/search?q=bo", nil), "authors", 0)
	if at(author, "name") != "Bo Day" {
		t.Errorf("author search: %v", author)
	}
	filter := url.QueryEscape("authors." + url.QueryEscape(base64.StdEncoding.EncodeToString([]byte(at(author, "id").(string)))))
	if got := titles(p.json("GET", lib+"/items?filter="+filter, nil)["results"]); got != "Two Parts" {
		t.Errorf("by author: %s", got)
	}
	hit := at(p.json("GET", lib+"/search?q=two", nil), "book", 0, "libraryItem")
	id, _ := at(hit, "id").(string)
	item := p.json("GET", "/api/items/"+id+"?expanded=1", nil)
	if at(item, "media", "metadata", "description") != "A book<br>alert(1)" {
		t.Errorf("description: %q", at(item, "media", "metadata", "description"))
	}
	if d := at(item, "media", "duration"); d != 120.0 || count(at(item, "media", "tracks")) != 2 {
		t.Errorf("duration %v, %d tracks", d, count(at(item, "media", "tracks")))
	}
	raw, _ := json.Marshal([]any{all, item, libs})
	for _, secret := range []string{"alice", "bob", `"a1"`, "ino-"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("apps are told %q", secret)
		}
	}

	// Playing: both ways that apps fetch audio, whole and in part.
	s := p.json("POST", "/api/items/"+id+"/play", obj{"deviceInfo": obj{"deviceId": "d1"}, "mediaPlayer": "test"})
	anon := &phone{t: t, base: p.base}
	for i, want := range [][]byte{one, two} {
		tr := at(s, "audioTracks", i)
		if at(tr, "startOffset") != 60.0*float64(i) || at(tr, "mimeType") != "audio/mpeg" {
			t.Errorf("track %d: %v", i, tr)
		}
		got, _ := io.ReadAll(p.do("GET", at(tr, "contentUrl").(string), nil).Body)
		got2, _ := io.ReadAll(anon.do("GET", fmt.Sprintf("/public/session/%s/track/%d", s["id"], i+1), nil).Body)
		if !bytes.Equal(got, want) || !bytes.Equal(got2, want) {
			t.Errorf("track %d: got %d and %d bytes, want %d", i, len(got), len(got2), len(want))
		}
		res := p.do("GET", at(tr, "contentUrl").(string)+"/download", nil, "Range", "bytes=1000-1999")
		if got, _ := io.ReadAll(res.Body); res.StatusCode != 206 || !bytes.Equal(got, want[1000:2000]) {
			t.Errorf("range: %s, %d bytes", res.Status, len(got))
		}
	}

	// Covers and podcasts.
	for _, who := range []*phone{p, anon} {
		res := who.do("GET", "/api/items/"+id+"/cover?width=400", nil)
		if b, _ := io.ReadAll(res.Body); res.Header.Get("Content-Type") != "image/png" || !bytes.HasSuffix(b, []byte("a1")) {
			t.Errorf("cover: %s %q", res.Status, b)
		}
	}
	show := at(p.json("GET", pods+"/items", nil), "results", 0)
	full := p.json("GET", "/api/items/"+at(show, "id").(string)+"?expanded=1", nil)
	ep := at(full, "media", "episodes", 1)
	if at(ep, "title") != "Second" {
		t.Fatalf("episodes: %v", at(full, "media", "episodes"))
	}
	s = p.json("POST", fmt.Sprintf("/api/items/%s/play/%s", full["id"], at(ep, "id")), obj{})
	if got, _ := io.ReadAll(p.do("GET", at(s, "audioTracks", 0, "contentUrl").(string), nil).Body); !bytes.Equal(got, two) {
		t.Errorf("episode: %d bytes", len(got))
	}
	p.status("POST", fmt.Sprintf("/api/session/%s/sync", s["id"]), obj{"currentTime": 20, "timeListened": 5})
	shelves := p.json("GET", pods+"/personalized", nil)
	if at(shelves, "list", 0, "id") != "continue-listening" || at(shelves, "list", 0, "entities", 0, "recentEpisode", "title") != "Second" {
		t.Errorf("home: %v", shelves)
	}
}

func TestAppNeedsLogin(t *testing.T) {
	t.Parallel()
	n, _ := start(t, newDir(t, testRelay(t)))
	share(t, n, newFakeABS(t, fakeBook{"b", "Book", "", "", oneFile([]byte("x")), 0}))
	p := newPhone(t, n, "Tris")
	if !strings.HasPrefix(p.base, "http://127.0.0.1:") {
		t.Fatal(p.base)
	}
	id := at(p.json("GET", p.library()+"/items", nil), "results", 0, "id").(string)
	paths := []string{"/api/me", "/api/libraries", p.library() + "/items", "/api/items/" + id, "/api/items/" + id + "/file/x", "/api/items/" + id + "/ebook"}
	for _, token := range []string{"", "x", "access.a.b", p.refresh, p.token + "x", strings.Replace(p.token, "access", "refresh", 1)} {
		bad := &phone{t: t, base: p.base, token: token}
		for _, path := range paths {
			if s := bad.status("GET", path, nil); s != 401 {
				t.Errorf("%s with token %q: %d", path, token, s)
			}
		}
		if s := bad.status("POST", "/api/items/"+id+"/play", obj{}); s != 401 {
			t.Errorf("play with token %q: %d", token, s)
		}
	}
	if s := p.status("GET", "/api/me?token="+url.QueryEscape(p.token), nil); s != 200 {
		t.Errorf("token in the address: %d", s)
	}
	for _, c := range []obj{{"username": "Tris", "password": "nope"}, {"username": "Nobody", "password": ""}, {"username": "", "password": ""}} {
		if s := p.status("POST", "/login", c); s != 401 {
			t.Errorf("login %v: %d", c, s)
		}
	}
	if res := p.do("POST", "/auth/refresh", obj{}, "X-Refresh-Token", p.refresh); res.StatusCode != 200 {
		t.Errorf("refresh: %s", res.Status)
	}
	if res := p.do("POST", "/auth/refresh", obj{}, "X-Refresh-Token", p.token); res.StatusCode != 401 {
		t.Errorf("refresh with the wrong token: %s", res.Status)
	}

	// The page itself, which has no login, must not be reachable this way.
	for _, path := range []string{"/settings", "/friends", "/apps", "/api/invite"} {
		if s := p.status("GET", path, nil); s != 404 {
			t.Errorf("%s: %d", path, s)
		}
	}

	// A new password, or removal, logs everything out.
	old := *p
	pw, err := n.AddLogin("tris")
	if err != nil {
		t.Fatal(err)
	}
	if s := old.status("GET", "/api/me", nil); s != 401 {
		t.Errorf("after a new password: %d", s)
	}
	p.login("Tris", pw)
	if p.id != old.id {
		t.Error("a new password lost the saved places")
	}
	if err := n.RemoveLogin(p.id); err != nil {
		t.Fatal(err)
	}
	if s := p.status("GET", "/api/me", nil); s != 401 {
		t.Errorf("after removal: %d", s)
	}
	if err := n.SetApps(false); err != nil {
		t.Fatal(err)
	}
	if _, err := http.Get(p.base + "/ping"); err == nil {
		t.Error("still listening after being turned off")
	}
}

func TestPlaces(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	dir := newDir(t, reg)
	me, err := startNode(dir, quiet, nodeOptions{appsAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	alice, _ := start(t, newDir(t, reg))
	share(t, alice, newFakeABS(t, fakeBook{"a", "Book", "Author", "", oneFile([]byte("hello")), 0}))
	pair(t, alice, me, "alice", "me")
	p := newPhone(t, me, "Tris")
	other := newPhone(t, me, "Sam")
	id := at(p.json("GET", p.library()+"/items", nil), "results", 0, "id").(string)

	// Another device of the same person hears about it live; Sam doesn't.
	listen := func(p *phone) chan string {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		t.Cleanup(cancel)
		c, _, err := websocket.Dial(ctx, strings.Replace(p.base, "http", "ws", 1)+"/socket.io/?EIO=4&transport=websocket", nil)
		if err != nil {
			t.Fatal(err)
		}
		out := make(chan string, 20)
		read := func() string {
			_, b, _ := c.Read(ctx)
			return string(b)
		}
		say := func(s string) { c.Write(ctx, websocket.MessageText, []byte(s)) }
		if m := read(); !strings.HasPrefix(m, `0{`) {
			t.Errorf("socket opened with %q", m)
		}
		say("40")
		read()
		say(`42["auth","wrong"]`)
		if m := read(); !strings.HasPrefix(m, `42["auth_failed"`) {
			t.Errorf("bad token got %q", m)
		}
		say(`42["auth","` + p.token + `"]`)
		if m := read(); !strings.HasPrefix(m, `42["init"`) {
			t.Errorf("good token got %q", m)
		}
		go func() {
			for {
				m := read()
				if m == "" {
					return
				}
				out <- m
			}
		}()
		return out
	}
	mine, sams := listen(p), listen(other)

	s := p.json("POST", "/api/items/"+id+"/play", obj{"deviceInfo": obj{"deviceId": "d"}})
	sync := fmt.Sprintf("/api/session/%s/sync", s["id"])
	p.status("POST", sync, obj{"currentTime": 25.5, "timeListened": 10, "duration": 60})
	select {
	case m := <-mine:
		if !strings.Contains(m, "user_item_progress_updated") || !strings.Contains(m, "25.5") {
			t.Errorf("live update: %s", m)
		}
	case <-time.After(5 * time.Second):
		t.Error("no live update")
	}
	if other.status("POST", sync, obj{"currentTime": 1}) != 404 {
		t.Error("someone else could change this session")
	}
	if other.status("GET", "/api/me/progress/"+id, nil) != 404 || len(sams) > 0 {
		t.Error("places leak between logins")
	}
	p.json("POST", "/api/me/item/"+id+"/bookmark", obj{"time": 12, "title": "Good bit"})

	// Everything survives a restart, and so do the phone's login and IDs.
	base := p.base
	me.Close()
	me, err = startNode(dir, quiet, nodeOptions{appsAddr: strings.TrimPrefix(base, "http://")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(me.Close)
	waitOnline(t, me, "alice")
	user := p.json("GET", "/api/me", nil)
	if at(user, "mediaProgress", 0, "currentTime") != 25.5 || at(user, "bookmarks", 0, "title") != "Good bit" {
		t.Errorf("after a restart: %v", user)
	}
	s = p.json("POST", "/api/items/"+id+"/play", obj{"deviceInfo": obj{"deviceId": "d"}})
	if s["currentTime"] != 25.5 {
		t.Errorf("resumed at %v", s["currentTime"])
	}

	// Offline listening: newer wins, older doesn't, and time isn't counted twice.
	now := time.Now().UnixMilli()
	off := func(at float64, listened float64, updated int64) any {
		return p.json("POST", "/api/session/local-all", obj{"sessions": []obj{{"id": "s1", "libraryItemId": id,
			"currentTime": at, "timeListening": listened, "duration": 60, "updatedAt": updated}}})["results"]
	}
	where := func() any { return p.json("GET", "/api/me/progress/"+id, nil)["currentTime"] }
	if r := off(40, 15, now); at(r, 0, "progressSynced") != true || where() != 40.0 {
		t.Errorf("newer: %v, at %v", r, where())
	}
	if r := off(5, 20, now-100000); at(r, 0, "progressSynced") != false || where() != 40.0 {
		t.Errorf("older: %v, at %v", r, where())
	}
	if total := p.json("GET", "/api/me/listening-stats", nil)["totalTime"]; total != 30.0 { // 10 + 15 + 5
		t.Errorf("listened for %v seconds", total)
	}

	// Near the end counts as finished; going back undoes that.
	sync = fmt.Sprintf("/api/session/%s/sync", s["id"])
	p.status("POST", sync, obj{"currentTime": 55, "timeListened": 1})
	if v := p.json("GET", "/api/me/progress/"+id, nil); v["isFinished"] != true || v["progress"] != 1.0 {
		t.Errorf("near the end: %v", v)
	}
	p.status("POST", sync, obj{"currentTime": 30, "timeListened": 1})
	if v := p.json("GET", "/api/me/progress/"+id, nil); v["isFinished"] != false || v["progress"] != 0.5 {
		t.Errorf("after going back: %v", v)
	}

	// The book stays on the home page while nobody who has it is online, and
	// its place can still be changed.
	me.setOnline("alice", false)
	alice.Close()
	home := p.json("GET", p.library()+"/personalized", nil)
	if at(home, "list", 0, "id") != "continue-listening" || titles(at(home, "list", 0, "entities")) != "Book" {
		t.Errorf("home while offline: %v", home)
	}
	if c := p.status("GET", "/api/items/"+id, nil); c != 503 {
		t.Errorf("opening it while offline: %d", c)
	}
	if c := p.status("PATCH", "/api/me/progress/"+id, obj{"isFinished": true}); c != 200 {
		t.Errorf("marking it finished while offline: %d", c)
	}
}

// If the friend we're playing from disappears, the same file from someone
// else takes over.
func TestAppSwitchesFriends(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	data := randomBytes(3 << 20)
	var served [2]atomic.Int32
	broken := make([]atomic.Bool, 2)
	for i, name := range []string{"alice", "bob"} {
		f, _ := start(t, newDir(t, reg))
		abs := newFakeABS(t, fakeBook{name + "-id", "Book", "", "", oneFile(data), 0})
		abs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/download") {
				return false
			}
			served[i].Add(1)
			if broken[i].Load() && r.Header.Get("Range") != "" {
				w.WriteHeader(404)
				return true
			}
			if broken[i].Load() {
				w.Header().Set("Content-Length", fmt.Sprint(len(data)))
				w.Write(data[:1<<20])
				panic(http.ErrAbortHandler)
			}
			return false
		})
		share(t, f, abs)
		pair(t, f, me, name, "me")
	}
	p := newPhone(t, me, "Tris")
	id := at(p.json("GET", p.library()+"/items", nil), "results", 0, "id").(string)
	s := p.json("POST", "/api/items/"+id+"/play", obj{})
	track := at(s, "audioTracks", 0, "contentUrl").(string)
	get := func() error {
		got, err := io.ReadAll(p.do("GET", track, nil).Body)
		if err == nil && !bytes.Equal(got, data) {
			err = fmt.Errorf("got %d bytes", len(got))
		}
		return err
	}
	if err := get(); err != nil {
		t.Fatal(err)
	}
	first := 0
	if served[1].Load() > 0 {
		first = 1
	}
	broken[first].Store(true)
	if err := get(); err == nil {
		t.Error("a failed file looked complete")
	}
	if err := get(); err != nil {
		t.Errorf("didn't switch: %v", err)
	}
	if served[1-first].Load() == 0 {
		t.Error("the other friend wasn't used")
	}
}

// Adding a book to the library carries the place over, and it's kept the
// same in both afterwards.
func TestPlacesFollowIntoLibrary(t *testing.T) {
	t.Parallel()
	n, _ := start(t, newDir(t, testRelay(t)))
	abs := newFakeABS(t, fakeBook{"b", "Book", "", "", oneFile([]byte("x")), 0}, fakeBook{"c", "Other", "", "", oneFile([]byte("x")), 0})
	abs.user = "tris"
	share(t, n, abs)
	p, sam := newPhone(t, n, "Tris"), newPhone(t, n, "Sam")
	item := func(title string) string {
		return at(p.json("GET", p.library()+"/search?q="+title, nil), "book", 0, "libraryItem", "id").(string)
	}
	id := item("book")
	for who, at := range map[*phone]float64{p: 30, sam: 45} {
		if c := who.status("PATCH", "/api/me/progress/"+id, obj{"currentTime": at, "duration": 60}); c != 200 {
			t.Fatal(c)
		}
	}
	if err := n.syncPlaces(context.Background()); err != nil {
		t.Fatal(err)
	}
	abs.mu.Lock()
	if abs.places["b"]["currentTime"] != 30.0 {
		t.Errorf("Audiobookshelf has %v", abs.places)
	}
	abs.places["b"] = obj{"libraryItemId": "b", "currentTime": 50.0, "duration": 100.0, "lastUpdate": time.Now().UnixMilli() + 5000}
	abs.places["c"] = obj{"libraryItemId": "c", "isFinished": true, "duration": 60.0, "lastUpdate": 5000}
	abs.mu.Unlock()
	for range 2 { // the second time must change nothing
		if err := n.syncPlaces(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if v := p.json("GET", "/api/me/progress/"+id, nil); v["currentTime"] != 50.0 || v["progress"] != 0.5 {
		t.Errorf("newer place in Audiobookshelf: %v", v)
	}
	if v := p.json("GET", "/api/me/progress/"+item("other"), nil); v["isFinished"] != true {
		t.Errorf("finished in Audiobookshelf: %v", v)
	}
	if v := sam.json("GET", "/api/me/progress/"+id, nil); v["currentTime"] != 45.0 {
		t.Errorf("Sam's place changed: %v", v)
	}
	abs.mu.Lock()
	defer abs.mu.Unlock()
	if abs.places["b"]["currentTime"] != 50.0 {
		t.Errorf("Audiobookshelf's newer place was replaced: %v", abs.places["b"])
	}
}

func TestSafeHTML(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"<p>One</p><p>Two</p>":                       "One<br>Two",
		"a < b & c":                                  "a &lt; b &amp; c",
		"&lt;img src=x onerror=alert(1)&gt;":         "&lt;img src=x onerror=alert(1)&gt;",
		"<img src=x onerror=alert(1)>hi<br/>there\r": "hi<br>there",
		"<scr<b>ipt>x":                               "ipt&gt;x",
	} {
		if got := safeHTML(in); got != want {
			t.Errorf("safeHTML(%q) = %q, want %q", in, got, want)
		}
		if again := safeHTML(safeHTML(in)); again != want { // it runs on both ends
			t.Errorf("safeHTML twice on %q = %q", in, again)
		}
	}
}

func FuzzSafeHTML(f *testing.F) {
	f.Add("<a href='javascript:x'>y</a>")
	f.Add("&amp;lt;b&amp;gt;")
	f.Fuzz(func(t *testing.T, s string) {
		if left := strings.ReplaceAll(safeHTML(s), "<br>", ""); strings.ContainsAny(left, "<>\"'") {
			t.Fatalf("safeHTML(%q) left %q", s, left)
		}
	})
}

func BenchmarkCatalogue50kBooks(b *testing.B) {
	books := manyBooks(50000)
	for b.Loop() {
		c := catalog{secret: []byte("x")}
		seen := map[string]bool{}
		for _, bk := range books {
			seen[c.newItem(bk, itemKey(&bk)).ID] = true
		}
	}
}
