package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The other tests use a pretend Audiobookshelf. This one uses real ones, if
// SHELFCAT_TEST_ABS is the folder of a built copy of its source. It needs
// ffmpeg and ffprobe, and Node, whose location can be in SHELFCAT_TEST_NODE.

type realABS struct {
	t     *testing.T
	url   string
	admin string // token
	books string // folder
	key   string // of a user called "sharer", who can't see the library Private
}

func (a *realABS) call(token, method, path string, body any) (int, obj) {
	a.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	req, err := http.NewRequest(method, a.url+path, bytes.NewReader(b))
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil
	}
	defer res.Body.Close()
	var v obj
	json.NewDecoder(res.Body).Decode(&v)
	return res.StatusCode, v
}

func (a *realABS) login(name string) string {
	a.t.Helper()
	_, v := a.call("", "POST", "/login", obj{"username": name, "password": "pw"})
	token, _ := at(v, "user", "accessToken").(string)
	if token == "" {
		a.t.Fatalf("logging in to Audiobookshelf: %v", v)
	}
	return token
}

func makeAudio(t *testing.T, file, title, author string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "anoisesrc=d=60:c=pink", "-b:a", "64k",
		"-metadata", "title="+title, "-metadata", "album="+title, "-metadata", "artist="+author, file).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
}

func startRealABS(t *testing.T, fill func(books, private string)) *realABS {
	src, node := os.Getenv("SHELFCAT_TEST_ABS"), os.Getenv("SHELFCAT_TEST_NODE")
	if node == "" {
		node = "node"
	}
	dir := t.TempDir()
	books, private := filepath.Join(dir, "books"), filepath.Join(dir, "private")
	for _, d := range []string{books, private} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fill(books, private)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	ln.Close()
	c := exec.Command(node, "dist-server/index.js")
	c.Dir = src
	c.Env = append(os.Environ(), "PORT="+port, "HOST=127.0.0.1", "SKIP_BINARIES_CHECK=1", "REACT_CLIENT_PATH="+filepath.Join(src, "client-react"),
		"CONFIG_PATH="+filepath.Join(dir, "config"), "METADATA_PATH="+filepath.Join(dir, "metadata"))
	for env, name := range map[string]string{"FFMPEG_PATH": "ffmpeg", "FFPROBE_PATH": "ffprobe"} {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		c.Env = append(c.Env, env+"="+p)
	}
	log := new(output)
	c.Stdout, c.Stderr = log, log
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.Process.Kill()
		c.Wait()
		if t.Failed() {
			s := log.String()
			t.Logf("Audiobookshelf said: %s", s[max(0, len(s)-2000):])
		}
	})

	a := &realABS{t: t, url: "http://127.0.0.1:" + port, books: books}
	eventually(t, "Audiobookshelf to start", time.Minute, func() bool { c, _ := a.call("", "GET", "/ping", nil); return c == 200 })
	a.call("", "POST", "/init", obj{"newRoot": obj{"username": "root", "password": "pw"}})
	a.admin = a.login("root")
	library := func(name, folder string) string {
		_, v := a.call(a.admin, "POST", "/api/libraries", obj{"name": name, "mediaType": "book", "folders": []obj{{"fullPath": folder}}})
		id, _ := v["id"].(string)
		found, _ := os.ReadDir(folder)
		a.call(a.admin, "POST", "/api/libraries/"+id+"/scan", nil)
		eventually(t, "Audiobookshelf to scan "+name, time.Minute, func() bool {
			_, v := a.call(a.admin, "GET", "/api/libraries/"+id+"/items", nil)
			return v != nil && count(v["results"]) >= len(found)
		})
		return id
	}
	lib := library("Books", books)
	library("Private", private)
	_, u := a.call(a.admin, "POST", "/api/users", obj{"username": "sharer", "password": "pw", "type": "user", "isActive": true, "librariesAccessible": []string{lib},
		"permissions": obj{"download": true, "update": false, "delete": false, "upload": true, "accessAllLibraries": false, "accessAllTags": true, "accessExplicitContent": true}})
	_, k := a.call(a.admin, "POST", "/api/api-keys", obj{"name": "shelfcat", "userId": at(u, "user", "id"), "isActive": true})
	if a.key, _ = at(k, "apiKey", "apiKey").(string); a.key == "" {
		t.Fatalf("making an API key: %v %v", u, k)
	}
	return a
}

func TestRealAudiobookshelf(t *testing.T) {
	if os.Getenv("SHELFCAT_TEST_ABS") == "" {
		t.Skip("SHELFCAT_TEST_ABS isn't set")
	}
	t.Parallel()
	var annABS, meABS *realABS
	var wg sync.WaitGroup
	wg.Go(func() {
		annABS = startRealABS(t, func(books, private string) {
			dir := filepath.Join(books, "Jane Austen", "Emma")
			makeAudio(t, filepath.Join(dir, "Emma 1.mp3"), "Emma", "Jane Austen")
			makeAudio(t, filepath.Join(dir, "Emma 2.mp3"), "Emma", "Jane Austen")
			img := image.NewRGBA(image.Rect(0, 0, 600, 600))
			for i := range 600 * 600 {
				img.Set(i%600, i/600, color.RGBA{200, uint8(i), 40, 255})
			}
			var b bytes.Buffer
			jpeg.Encode(&b, img, nil)
			if err := os.WriteFile(filepath.Join(dir, "cover.jpg"), b.Bytes(), 0o644); err != nil {
				t.Error(err)
			}
			makeAudio(t, filepath.Join(private, "Ann", "Diary", "Diary.mp3"), "Diary", "Ann")
		})
	})
	wg.Go(func() { meABS = startRealABS(t, func(string, string) {}) })
	wg.Wait()
	if annABS == nil || meABS == nil || t.Failed() {
		t.FailNow()
	}

	reg := testRelay(t)
	ann, annPage := start(t, newDir(t, reg))
	me, page := start(t, newDir(t, reg))
	_, b := annPage.post(t, "/settings", url.Values{"url": {annABS.url}, "key": {"wrong"}})
	want(t, "wrong key", string(b), "didn't accept the API key")
	_, b = annPage.post(t, "/settings", url.Values{"url": {annABS.url}, "key": {annABS.key}})
	want(t, "Ann's key", string(b), "You're sharing 1.")
	_, b = page.post(t, "/settings", url.Values{"url": {meABS.url}, "key": {meABS.key}})
	want(t, "my key", string(b), "You're sharing 0.")
	pair(t, ann, me, "ann", "me")

	// What Ann's key can't see, friends can't find.
	if r := me.SearchAll(context.Background(), "diary"); len(r.Results) != 0 || r.Asked != 1 || r.Failed != 0 {
		t.Errorf("the private library was searched: %+v", r)
	}

	// Playing from Ann's server.
	p := newPhone(t, me, "Sharer")
	id := p.item("emma")
	item := p.json("GET", "/api/items/"+id, nil)
	if at(item, "media", "metadata", "authorName") != "Jane Austen" || count(at(item, "media", "tracks")) != 2 {
		t.Errorf("item: %v", item)
	}
	for i := range 2 {
		want, err := os.ReadFile(filepath.Join(annABS.books, "Jane Austen", "Emma", fmt.Sprintf("Emma %d.mp3", i+1)))
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(p.do("GET", at(item, "media", "tracks", i, "contentUrl").(string), nil).Body)
		if !bytes.Equal(got, want) {
			t.Errorf("part %d: %d bytes, want %d", i+1, len(got), len(want))
		}
	}
	res := p.do("GET", "/api/items/"+id+"/cover", nil)
	pic, kind, err := image.Decode(res.Body)
	if err != nil {
		t.Errorf("cover: %s %s: %v", res.Status, res.Header.Get("Content-Type"), err)
	} else {
		t.Logf("cover: %s, %v", kind, pic.Bounds())
	}
	if at(item, "media", "coverPath") == nil {
		t.Error("apps aren't told there's a cover")
	}
	if c := p.status("PATCH", "/api/me/progress/"+id, obj{"currentTime": 70, "duration": 120}); c != 200 {
		t.Fatal(c)
	}

	// Adding it to my own library, where my place follows.
	page.post(t, "/add", fields(t, page.get(t, "/?q=emma"), "<h2>Emma</h2>"))
	eventually(t, "the book to be added", time.Minute, func() bool { return strings.Contains(page.get(t, "/transfers"), "Added to your library") })
	token := meABS.login("sharer")
	places := func() any { _, v := meABS.call(token, "GET", "/api/me", nil); return v["mediaProgress"] }
	eventually(t, "Audiobookshelf to notice it", 45*time.Second, func() bool {
		_, v := meABS.call(token, "GET", "/api/libraries", nil)
		_, v = meABS.call(token, "GET", "/api/libraries/"+at(v, "libraries", 0, "id").(string)+"/items", nil)
		return titles(v["results"]) == "Emma"
	})
	me.lib.Stale(0)
	sync := func() {
		if err := me.syncPlaces(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "my place", 30*time.Second, func() bool { sync(); return at(places(), 0, "currentTime") == 70.0 })

	// Discarding it in the app discards it there, and the other way round.
	p.status("DELETE", "/api/me/progress/"+id, nil)
	sync()
	sync()
	if count(places()) != 0 || p.status("GET", "/api/me/progress/"+id, nil) != 404 {
		t.Errorf("discarded in the app, but Audiobookshelf has %v", places())
	}
	p.status("PATCH", "/api/me/progress/"+id, obj{"currentTime": 30, "duration": 120})
	sync()
	if at(places(), 0, "currentTime") != 30.0 {
		t.Fatalf("starting over: %v", places())
	}
	meABS.call(token, "DELETE", "/api/me/progress/"+at(places(), 0, "id").(string), nil)
	sync()
	sync()
	if count(places()) != 0 || p.status("GET", "/api/me/progress/"+id, nil) != 404 {
		t.Errorf("discarded in Audiobookshelf, but it has %v", places())
	}
}

// What a real Audiobookshelf makes of the places and books we send it. Set TZ to
// America/New_York to try this with times that 3.0.1 gets wrong.
func TestRealPlacesAndBooks(t *testing.T) {
	if os.Getenv("SHELFCAT_TEST_ABS") == "" {
		t.Skip("SHELFCAT_TEST_ABS isn't set")
	}
	t.Parallel()
	var annABS, meABS *realABS
	var wg sync.WaitGroup
	wg.Go(func() {
		annABS = startRealABS(t, func(books, _ string) {
			makeAudio(t, filepath.Join(books, "Ann Lee", "Alpha", "1.mp3"), "Alpha", "Ann Lee")
			makeAudio(t, filepath.Join(books, "Ann Lee", "Alpha (Unabridged)", "1.mp3"), "Alpha (Unabridged)", "Ann Lee")
		})
	})
	wg.Go(func() { meABS = startRealABS(t, func(string, string) {}) })
	wg.Wait()
	if annABS == nil || meABS == nil || t.Failed() {
		t.FailNow()
	}
	// Ann corrected the details, so they differ from the tags in the files.
	items := func(a *realABS) any {
		_, v := a.call(a.key, "GET", "/api/libraries", nil)
		_, v = a.call(a.key, "GET", "/api/libraries/"+at(v, "libraries", 0, "id").(string)+"/items", nil)
		return v["results"]
	}
	eventually(t, "both books", 20*time.Second, func() bool { return count(items(annABS)) == 2 })
	list := items(annABS)
	for i := range count(list) {
		reader := []string{"Bo Day", "Cy Fox"}[i]
		if c, _ := annABS.call(annABS.admin, "PATCH", "/api/items/"+at(list, i, "id").(string)+"/media", obj{"metadata": obj{"title": "Alpha", "narrators": []string{reader}, "series": []obj{{"id": "new-1", "name": "Letters", "sequence": "1"}}}}); c != 200 {
			t.Fatal(c)
		}
	}
	reg := testRelay(t)
	ann, _ := start(t, newDir(t, reg))
	me, _ := start(t, newDir(t, reg))
	for n, a := range map[*Node]*realABS{ann: annABS, me: meABS} {
		if err := n.SetServer(context.Background(), &Server{URL: a.url, Key: a.key}); err != nil {
			t.Fatal(err)
		}
	}
	pair(t, ann, me, "ann", "me")
	p := newPhone(t, me, "Sharer")
	item := func() string {
		for _, it := range me.View(context.Background()).items {
			if it.Narrator == "Bo Day" {
				return it.ID
			}
		}
		t.Fatalf("no book read by Bo Day: %v", items(annABS))
		return ""
	}
	id := item()
	move := func(u obj) {
		t.Helper()
		if c := p.status("PATCH", "/api/me/progress/"+id, u); c != 200 {
			t.Fatal(c)
		}
		time.Sleep(20 * time.Millisecond)
	}
	move(obj{"currentTime": 20, "duration": 60, "lastUpdate": time.Now().Add(-240 * time.Hour).UnixMilli()})

	for i, reader := range []string{"Bo Day", "Cy Fox"} {
		for _, r := range me.SearchAll(context.Background(), "alpha").Results {
			if r.Narrator == reader {
				if err := me.StartTransfer(r.Book, r.Sources); err != nil {
					t.Fatal(err)
				}
			}
		}
		eventually(t, "copying", 20*time.Second, func() bool { return !me.Transfers()[0].Active() })
		if s, err := me.Transfers()[0].get(); s != finished {
			t.Fatalf("%s's: %v", reader, err)
		}
		eventually(t, "Audiobookshelf to notice it", 45*time.Second, func() bool { return count(items(meABS)) == i+1 })
		me.lib.Stale(0)
		eventually(t, "the list", 20*time.Second, func() bool { own, _ := me.lib.Search(context.Background(), "alpha"); return len(own) == i+1 })
	}
	own, _ := me.lib.Search(context.Background(), "alpha")
	for _, b := range own {
		if b.Title != "Alpha" || b.Author != "Ann Lee" || b.Series != "Letters #1" || b.Narrator != "Bo Day" && b.Narrator != "Cy Fox" {
			t.Errorf("became %+v", b)
		}
	}
	if own[0].Narrator == own[1].Narrator {
		t.Error("the recordings were mixed up")
	}
	if item() != id {
		t.Error("our copy looks like another book")
	}

	token, theirs := meABS.login("sharer"), own[0].ID
	if own[1].Narrator == "Bo Day" {
		theirs = own[1].ID
	}
	same := func(what string, current float64, finished bool) {
		t.Helper()
		var v obj
		for range 2 {
			if err := me.syncPlaces(context.Background()); err != nil {
				t.Fatal(err)
			}
			_, v = meABS.call(token, "GET", "/api/me/progress/"+theirs, nil)
			here := p.json("GET", "/api/me/progress/"+id, nil)
			if v["currentTime"] != current || v["isFinished"] != finished || here["currentTime"] != current || here["isFinished"] != finished {
				t.Errorf("%s: Audiobookshelf has %v, and we have %v", what, v, here)
			}
		}
		if last, _ := v["lastUpdate"].(float64); what == "an old place" && last > float64(time.Now().Add(-24*time.Hour).UnixMilli()) {
			t.Errorf("an old place looks new: %v", v)
		}
	}
	same("an old place", 20, false)
	move(obj{"currentTime": 30})
	move(obj{"isFinished": true})
	same("moved and marked as finished", 30, true)
	move(obj{"currentTime": 35})
	same("listened again", 35, false)
	move(obj{"isFinished": true})
	same("finished", 35, true)
	move(obj{"isFinished": false})
	same("marked as not finished", 0, false)
}

// What people correct in Audiobookshelf stays, and copies are recognised, even
// if the tags in the files say something else.
func TestRealUploads(t *testing.T) {
	if os.Getenv("SHELFCAT_TEST_ABS") == "" {
		t.Skip("SHELFCAT_TEST_ABS isn't set")
	}
	t.Parallel()
	src := t.TempDir()
	for _, name := range []string{"1.mp3", "Zed.mp3", "Alpha.mp3", "Ep 1.mp3", "Ep 2.mp3", "Book 2 1.mp3", "Book 2 2.mp3", "Book 2 10.mp3"} {
		makeAudio(t, filepath.Join(src, name), "Tag Title", "Tag Author")
	}
	a := startRealABS(t, func(string, string) {})
	pods := filepath.Join(filepath.Dir(a.books), "pods")
	if err := os.Mkdir(pods, 0o755); err != nil {
		t.Fatal(err)
	}
	if c, _ := a.call(a.admin, "POST", "/api/libraries", obj{"name": "Pods", "mediaType": "podcast", "folders": []obj{{"fullPath": pods}}}); c != 200 {
		t.Fatal(c)
	}
	var l Library
	l.Set(&Server{URL: a.url, Key: a.admin})
	defer l.Set(nil)
	add := func(b Book, names ...string) error {
		var files []BookFile
		for i, name := range names {
			st, err := os.Stat(filepath.Join(src, name))
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, BookFile{ID: fmt.Sprint(i), Name: name, Size: st.Size(), Track: i + 1})
		}
		b.Seconds = 60
		return l.Add(context.Background(), b, files, into(t.TempDir(), func(f BookFile) io.ReadCloser {
			parts := strings.Split(f.Name, " - ")
			r, err := os.Open(filepath.Join(src, parts[len(parts)-1]))
			if err != nil {
				t.Error(err)
			}
			return r
		}))
	}
	find := func(what string, ok func(Book) bool) (b Book) {
		t.Helper()
		eventually(t, what, 45*time.Second, func() bool {
			l.Stale(0)
			_, idx, _ := l.index(context.Background())
			if idx == nil {
				return false
			}
			i := slices.IndexFunc(idx.books, ok)
			if i >= 0 {
				b = idx.books[i]
			}
			return i >= 0
		})
		return b
	}

	emma := Book{Title: "Emma & <Friends>", Author: "Jane Austen, Ann Lee", Series: "Set #1.5"}
	var wg sync.WaitGroup
	for _, reader := range []string{"Bo", "Cy"} {
		wg.Go(func() {
			b := emma
			b.Narrator = reader
			if err := add(b, "1.mp3"); err != nil {
				t.Errorf("read by %s: %v", reader, err)
			}
		})
	}
	wg.Wait()
	for _, reader := range []string{"Bo", "Cy"} {
		b := find("the one read by "+reader, func(b Book) bool { return b.Narrator == reader })
		// Audiobookshelf may change the order of authors it already had.
		if b.Title != emma.Title || b.Author != emma.Author && b.Author != "Ann Lee, Jane Austen" || b.Series != emma.Series {
			t.Errorf("added as %+v", b)
		}
	}
	id := find("a book", func(b Book) bool { return b.Narrator == "Bo" }).ID
	if c, _ := a.call(a.admin, "PATCH", "/api/items/"+id+"/media", obj{"metadata": obj{"title": "My Title", "narrators": []string{"Mine"}}}); c != 200 {
		t.Fatal(c)
	}
	if c, _ := a.call(a.admin, "POST", "/api/items/"+id+"/scan", nil); c != 200 {
		t.Fatal(c)
	}
	time.Sleep(2 * time.Second)
	if _, v := a.call(a.admin, "GET", "/api/items/"+id+"?expanded=1", nil); at(v, "media", "metadata", "title") != "My Title" || at(v, "media", "metadata", "narratorName") != "Mine" {
		t.Errorf("scanning undid the corrections: %v", at(v, "media", "metadata"))
	}

	if err := add(Book{Title: "Order", Author: "Bo", Subtitle: "It's"}, "Zed.mp3", "Alpha.mp3"); err != nil {
		t.Fatal(err)
	}
	if err := add(Book{Title: "2", Author: "Bo", Subtitle: "It's"}, "Zed.mp3", "Alpha.mp3"); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"Order", "2"} {
		id = find("the one with two files", func(b Book) bool { return b.Title == title && b.Subtitle == "It's" }).ID
		if _, v := a.call(a.admin, "GET", "/api/items/"+id+"?expanded=1", nil); count(at(v, "media", "tracks")) != 2 || !strings.Contains(fmt.Sprint(at(v, "media", "tracks", 0)), "Zed") {
			t.Errorf("playing order of %s: %v", title, at(v, "media", "tracks"))
		}
	}

	if err := add(Book{Title: "Book 2", Author: "Bo", Series: "Set"}, "Book 2 1.mp3", "Book 2 2.mp3", "Book 2 10.mp3"); err != nil {
		t.Fatal(err)
	}
	id = find("the one in a series", func(b Book) bool { return b.Title == "Book 2" }).ID
	if _, v := a.call(a.admin, "GET", "/api/items/"+id+"?expanded=1", nil); count(at(v, "media", "tracks")) != 3 || !strings.Contains(fmt.Sprint(at(v, "media", "tracks", 1)), "Book 2 2.mp3") {
		t.Errorf("playing order in a series: %v", at(v, "media", "tracks"))
	}

	pod := Book{Title: "The Friend's Pod", Author: "Host", Podcast: true, Episodes: 1}
	if err := add(pod, "Ep 1.mp3"); err != nil {
		t.Fatal(err)
	}
	find("the podcast", func(b Book) bool { return b.Podcast })
	if err := add(pod, "Ep 1.mp3", "Ep 2.mp3"); err != nil {
		t.Errorf("adding an episode: %v", err)
	}
	find("the new episode", func(b Book) bool { return b.Podcast && b.Episodes == 2 })
}
