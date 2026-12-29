package main

import (
	"bytes"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// linkOn finds a link by its text or label, and returns where it goes.
func linkOn(t *testing.T, page, text string) string {
	t.Helper()
	m := regexp.MustCompile(`<a href="([^"]*)"[^>]*(?:>|aria-label=")` + regexp.QuoteMeta(html.EscapeString(text)) + `[<"]`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no link %q on:\n%s", text, page[max(0, strings.Index(page, "<main>")):])
	}
	return html.UnescapeString(m[1])
}

// audioOn returns the address in the page's player.
func audioOn(t *testing.T, page string) string {
	t.Helper()
	m := regexp.MustCompile(`<audio [^>]*src="([^"]*)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no player on:\n%s", page[max(0, strings.Index(page, "<main>")):])
	}
	return html.UnescapeString(m[1])
}

// Search, press Play, and listen to a friend's book in the browser.
func TestPlayOnPage(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	alice, _ := start(t, newDir(t, reg))
	me, s := start(t, newDir(t, reg))
	one, two := randomBytes(300<<10), randomBytes(200<<10)
	abs := newFakeABS(t,
		fakeBook{"b", "Long <Book>", "Ann Lee", "Sam Roe", map[string][]byte{"1.mp3": one, "2.mp3": two, "notes.pdf": []byte("x")}, 0},
		fakeBook{"p", "Long Talks", "", "", map[string][]byte{"Hello.mp3": one, "Goodbye.mp3": two}, 2},
		fakeBook{"e", "Long Read", "", "", map[string][]byte{"r.epub": []byte("x")}, 0})
	abs.tweak = func(id string, item, media, metadata map[string]any) {
		media["coverPath"] = "/cover.png"
		if id == "e" {
			media["duration"], media["ebookFormat"] = 0, "epub"
		}
	}
	share(t, alice, abs)
	pair(t, alice, me, "alice", "me")

	results := s.get(t, "/?q=long")
	if strings.Contains(results, "Play Long Read") {
		t.Error("offered to play a book without audio")
	}
	where := linkOn(t, results, "Play Long <Book>")
	page := s.get(t, where)
	want(t, "book", page, "Long <Book>", "By Ann Lee", "Read by Sam Roe", "Part 1 of 2", "Next: Part 2 of 2", "One")
	if strings.Contains(page, "alice") {
		t.Error("the page says who has the book")
	}

	fetch := func(path, byteRange string) (*http.Response, []byte) {
		t.Helper()
		path, _, _ = strings.Cut(path, "#")
		req, _ := http.NewRequest("GET", s.url()+path[1:], nil)
		if byteRange != "" {
			req.Header.Set("Range", byteRange)
		}
		res, err := s.signedInDo(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res, b
	}
	audio := audioOn(t, page)
	res, got := fetch(audio, "")
	if !bytes.Equal(got, one) || res.Header.Get("Content-Type") != "audio/mpeg" {
		t.Errorf("part 1: %s, %d bytes of %s", res.Status, len(got), res.Header.Get("Content-Type"))
	}
	if res, got := fetch(audio, "bytes=1000-1999"); res.StatusCode != http.StatusPartialContent || !bytes.Equal(got, one[1000:2000]) {
		t.Errorf("skipping ahead: %s, %d bytes", res.Status, len(got))
	}
	if _, got := fetch(audioOn(t, s.get(t, linkOn(t, page, "Next: Part 2 of 2"))), ""); !bytes.Equal(got, two) {
		t.Error("part 2 is wrong")
	}
	if res, _ := fetch(where+"/cover", ""); res.Header.Get("Content-Type") != "image/png" {
		t.Errorf("cover: %s", res.Status)
	}

	// The page may play audio and run its own script, and nothing else. What
	// allows the script is different every time.
	scriptRE := regexp.MustCompile(`<script nonce="(\w{20,})" src="/play.js" defer></script>`)
	var nonces []string
	for range 2 {
		res, b := fetch(where, "")
		m := scriptRE.FindAllSubmatch(b, -1)
		if len(m) != 1 || bytes.Count(b, []byte("<script")) != 1 {
			t.Fatalf("scripts: %q", m)
		}
		nonces = append(nonces, string(m[0][1]))
		if p := res.Header.Get("Content-Security-Policy"); !strings.Contains(p, "default-src 'none'") || !strings.Contains(p, "media-src 'self'") || !strings.Contains(p, "; script-src 'nonce-"+nonces[len(nonces)-1]+"';") {
			t.Errorf("policy: %s", p)
		}
	}
	if nonces[0] == nonces[1] {
		t.Error("the nonce was used twice")
	}
	if res, _ := fetch("/?q=long", ""); strings.Contains(res.Header.Get("Content-Security-Policy"), "script") {
		t.Error("another page may run scripts")
	}
	if res, b := fetch("/play.js", ""); !strings.HasPrefix(res.Header.Get("Content-Type"), "text/javascript") || !bytes.Contains(b, []byte("localStorage")) {
		t.Errorf("script: %s", res.Status)
	}

	// Only audio is served, and only to someone signed in.
	it := me.Item(t.Context(), strings.TrimPrefix(where, "/play/"), nil)
	o, err := me.OpenItem(t.Context(), it)
	if err != nil {
		t.Fatal(err)
	}
	for id, f := range o.files {
		if res, _ := fetch(where+"/"+id, ""); (res.StatusCode == http.StatusOK) != strings.HasSuffix(f.Name, ".mp3") {
			t.Errorf("%s: %s", f.Name, res.Status)
		}
	}
	stranger := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	path, _, _ := strings.Cut(audio, "#")
	for _, p := range []string{where, where + "/cover", path} {
		res, err := stranger.Get(s.url() + p[1:])
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if !strings.HasPrefix(res.Header.Get("Location"), "/login") {
			t.Errorf("%s without signing in: %s", p, res.Status)
		}
	}

	where = linkOn(t, results, "Play Long Talks")
	page = s.get(t, where)
	want(t, "podcast", page, "Choose an episode", "Hello", "Goodbye", "14 November 2023")
	page = s.get(t, linkOn(t, page, "Goodbye"))
	want(t, "episode", page, "Goodbye</strong>")
	if _, got := fetch(audioOn(t, page), ""); !bytes.Equal(got, two) {
		t.Error("the wrong episode")
	}

	want(t, "unknown book", s.get(t, "/play/nonsense"), "can't be played")
}

// Our own books can be played too, with nobody else around.
func TestPlayOwnBook(t *testing.T) {
	t.Parallel()
	n, s := start(t, newDir(t, testRelay(t)))
	data := randomBytes(1000)
	share(t, n, newFakeABS(t, fakeBook{"b", "Mine", "", "", oneFile(data), 0}))
	page := s.get(t, linkOn(t, s.get(t, "/?q=mine"), "Play Mine"))
	path, _, _ := strings.Cut(audioOn(t, page), "#")
	if got := s.get(t, path); got != string(data) {
		t.Errorf("got %d bytes", len(got))
	}
}

// Chapters and parts lead to the right file, at the right time.
func TestPlayFrom(t *testing.T) {
	t.Parallel()
	o := &openItem{item: &item{}, Details: &Details{
		Files:    []BookFile{{ID: "b", Track: 2, Seconds: 50}, {ID: "a", Track: 1, Seconds: 100.2}, {ID: "x"}, {ID: "c", Track: 3, Seconds: 4000}},
		Chapters: []Chapter{{Start: 0, Title: "First"}, {Start: 60.5}, {Start: 100.1, Title: "Third"}, {Start: 3750.2}},
	}, inos: map[string]string{"a": "A", "b": "B", "c": "C", "x": "X"}}
	for _, c := range []struct {
		at             float64
		part           int
		file, from, on string // on is the chapter
	}{
		{0, 0, "A", "0", "First"},
		{60.5, 0, "A", "60.5", "Chapter 2"},
		{100.1, 0, "B", "0", "Third"}, // starts a file, but for rounding
		{3750.2, 0, "C", "3600", "Chapter 4"},
		{1e8, 0, "C", "99999849.8", "Chapter 4"},
		{0, 2, "B", "0", "Third"},
		{0, 99, "A", "0", "First"},
		{0, -1, "A", "0", "First"},
	} {
		d := player{item: &item{}}
		d.book(o, c.at, c.part)
		var now []string
		for _, l := range d.Links {
			if l.Now {
				now = append(now, l.Title)
			}
		}
		if d.File != d.script.Files[d.script.Part] || len(d.script.Starts) != 3 {
			t.Errorf("at %v, part %d: the script was told %+v", c.at, c.part, d.script)
		}
		if d.File != c.file || d.At != c.from || strings.Join(now, " ") != c.on {
			t.Errorf("at %v, part %d: file %s from %s, chapter %q", c.at, c.part, d.File, d.At, now)
		}
	}
	d := player{item: &item{}}
	d.book(o, 0, 0)
	if got := d.Links[3].When; got != "1:02:30" || d.Kind != "Chapters" || d.Links[2].When != "1:40" {
		t.Errorf("links: %+v", d.Links)
	}

	// Without times, only parts can be offered.
	o.Files[0].Seconds = 0
	d = player{item: &item{}}
	d.book(o, 500, 0)
	if d.File != "A" || d.At != "0" || d.script.Starts != nil || d.Kind != "Parts" || len(d.Links) != 3 || d.Links[0].When != "" {
		t.Errorf("without times: %+v", d)
	}
}
