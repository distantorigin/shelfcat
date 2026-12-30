package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestCleanFiles(t *testing.T) {
	t.Parallel()
	var in []BookFile
	for _, name := range []string{"CD1/01.mp3", `..\..\evil.mp3`, "../../evil.MP3", "a\x00b:c.m4b", "run.exe", "x.mp3.bat",
		"noext", ".mp3", "/etc/x.pdf", "CON.mp3", "a.mp3", "a (2).mp3", "a.mp3"} {
		in = append(in, BookFile{ID: "x", Name: name, Size: 1})
	}
	in = append(in, BookFile{ID: "x", Name: "negative.mp3", Size: -1}, BookFile{Name: "noid.mp3"})
	var got []string
	for _, f := range cleanFiles(in) {
		got = append(got, f.Name)
	}
	want := []string{"CD1 - 01.mp3", "- .. - evil.mp3", "- .. - evil (2).mp3", "a_b_c.m4b", "untitled.mp3", "etc - x.pdf",
		"_CON.mp3", "a.mp3", "a (2).mp3", "a (3).mp3"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestSmallText(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"Dune #1, Other #2": "Dune", "Dune": "Dune", "": ""} {
		if got := seriesName(in); got != want {
			t.Errorf("seriesName(%q) = %q", in, got)
		}
	}
	for in, want := range map[string]string{
		"  Les Misérables! ": "les miserables", "Don't  Panic": "dont panic", "…": "", "日本 Tale": "日本 tale", "A-B_c": "a b c"} {
		if got := normal(in); got != want {
			t.Errorf("normal(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[int64]string{0: "1 MB", 1: "1 MB", 5 << 20: "5 MB", 3 << 29: "1.5 GB"} {
		if got := sizeText(in); got != want {
			t.Errorf("sizeText(%d) = %q", in, got)
		}
	}
}

func TestSearchRanking(t *testing.T) {
	t.Parallel()
	x := newIndex([]Book{
		{ID: "1", Title: "Biography of a Desert", Author: "Dune Smith"},
		{ID: "2", Title: "The Road to Dune"},
		{ID: "3", Title: "Dune Messiah"},
		{ID: "4", Title: "Dune"},
		{ID: "5", Title: "Undune"},
	})
	var got []string
	for _, b := range x.search("DUNE") {
		got = append(got, b.ID)
	}
	if !slices.Equal(got, []string{"4", "3", "2", "1"}) {
		t.Errorf("got %q", got)
	}
	if r := x.search("smith desert"); len(r) != 1 || r[0].ID != "1" {
		t.Errorf("words from different fields: %v", r)
	}
	if r := x.search(" !? "); r != nil {
		t.Errorf("empty search found %v", r)
	}
}

// The first load outlives the request that started it, and later searches
// never wait or fail because Audiobookshelf is slow or down.
func TestLibrarySurvivesBadServer(t *testing.T) {
	t.Parallel()
	abs := newFakeABS(t, fakeBook{"b", "Book", "", "", nil, 0})
	gate := make(chan struct{})
	abs.intercept(func(w http.ResponseWriter, r *http.Request) bool { <-gate; return false })
	var l Library
	l.Set(&Server{URL: abs.URL, Key: fakeKey})
	defer l.Set(nil)
	short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := l.Search(short, "book"); err == nil {
		t.Fatal("search finished before the books were loaded")
	}
	close(gate)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if b, err := l.Search(ctx, "book"); err != nil || len(b) != 1 {
		t.Fatalf("after a slow load: %v, %v", b, err)
	}

	failed := make(chan struct{}, 10)
	abs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(500)
		failed <- struct{}{}
		return true
	})
	l.Stale(0)
	for range 3 {
		if b, err := l.Search(ctx, "book"); err != nil || len(b) != 1 {
			t.Errorf("while the server is failing: %v, %v", b, err)
		}
		select {
		case <-failed:
		case <-time.After(20 * time.Millisecond):
		}
	}
	l.Set(nil)
	if _, err := l.Search(ctx, "book"); err != errNoLibrary {
		t.Errorf("after disconnecting: %v", err)
	}
}

func TestSetServerExplainsProblems(t *testing.T) {
	t.Parallel()
	n, _ := start(t, newDir(t, testRelay(t)))
	abs := newFakeABS(t)
	for _, tc := range []struct{ url, key, want string }{
		{"localhost:13378", "k", "web address"},
		{"ftp://x", "k", "web address"},
		{"http://user:pw@localhost", "k", "web address"},
		{abs.URL, "", "API key"},
		{abs.URL, "two words", "API key"},
		{abs.URL, "wrong", "didn't accept"},
		{abs.URL + "/elsewhere", fakeKey, "like Audiobookshelf"},
		{"http://127.0.0.1:1", "k", "couldn't reach"},
	} {
		err := n.SetServer(context.Background(), &Server{URL: tc.url, Key: tc.key})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s with key %q: %v", tc.url, tc.key, err)
		}
	}
	if n.state().Server != nil {
		t.Error("a server that doesn't work was saved")
	}
}

func TestUploadErrors(t *testing.T) {
	t.Parallel()
	abs := newFakeABS(t)
	var l Library
	l.Set(&Server{URL: abs.URL, Key: fakeKey, BookTo: "lib2"})
	defer l.Set(nil)
	add := func(b Book, body io.Reader) error {
		return l.Add(context.Background(), b, []BookFile{{ID: "1", Name: "a.mp3", Size: 5}}, into(t.TempDir(), func(BookFile) io.ReadCloser { return io.NopCloser(body) }))
	}
	if err := add(Book{Title: "T"}, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	if err := add(Book{Title: "P", Podcast: true}, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	u := abs.uploaded()
	if u[0].fields["library"] != "lib2" || u[0].fields["folder"] != "fold2" || u[1].fields["library"] != "pods" {
		t.Errorf("went to the wrong libraries: %v, %v", u[0].fields, u[1].fields)
	}
	for code, want := range map[int]string{403: "allowed to upload", 408: "five minutes", 409: "already has files", 500: "refused"} {
		abs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/api/upload" {
				return false
			}
			w.WriteHeader(code) // without reading the body
			return true
		})
		if err := add(Book{Title: "U"}, io.LimitReader(zeros{}, 20<<20)); err == nil || !strings.Contains(err.Error(), want) {
			// A server that answers early may also just drop the connection.
			if err == nil || !strings.Contains(err.Error(), "couldn't send") {
				t.Errorf("%d: %v", code, err)
			}
		}
	}
	abs.intercept(nil)
	if _, ok := add(Book{Title: "V"}, io.MultiReader(strings.NewReader("he"), brokenReader{})).(errSource); !ok {
		t.Error("a failure on the friend's side wasn't recognized as one")
	}
	if len(abs.uploaded()) != 2 {
		t.Error("a broken upload was accepted")
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, fmt.Errorf("broken") }

// ---- Random input ----

func FuzzCleanName(f *testing.F) {
	for _, s := range []string{"a", "../..", "CD1/01", "con", "nul.txt", "\xff\xfe", strings.Repeat("é", 300), " . ", "a\u202eb"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := cleanName(s)
		if got == "" || !utf8.ValidString(got) || len(got) > 201 || strings.ContainsAny(got, "/\\<>:\"|?*\x00\n") {
			t.Fatalf("cleanName(%q) = %q", s, got)
		}
		if name := got + ".mp3"; path.Base(name) != name || filepath.Base(name) != name || !filepath.IsLocal(name) {
			t.Fatalf("cleanName(%q) = %q isn't a plain filename", s, got)
		}
	})
}

func FuzzCleanFiles(f *testing.F) {
	f.Add("a.mp3", "A.MP3", "a (2).mp3")
	f.Add("x/y.m4b", `x\y.m4b`, "x - y.m4b")
	f.Fuzz(func(t *testing.T, a, b, c string) {
		seen := map[string]bool{}
		for _, g := range cleanFiles([]BookFile{{ID: "1", Name: a, Size: 1}, {ID: "2", Name: b, Size: 1}, {ID: "3", Name: c, Size: 1}, {ID: "4", Name: a, Size: 1}}) {
			k := strings.ToLower(g.Name)
			if seen[k] {
				t.Fatalf("%q twice from %q %q %q", g.Name, a, b, c)
			}
			seen[k] = true
		}
	})
}

func FuzzNormal(f *testing.F) {
	f.Add("Les Misérables")
	f.Add("ǅ don’t\u0301")
	f.Fuzz(func(t *testing.T, s string) {
		got := normal(s)
		if strings.Contains(got, "  ") || strings.TrimSpace(got) != got {
			t.Fatalf("normal(%q) = %q", s, got)
		}
	})
}

func FuzzParseLink(f *testing.F) {
	f.Add(linkPrefix + "e30")
	f.Add("shelfcat:eyJhIjoidGNvbUZ3IiwiayI6InByaXZrZXk6MDAifQ")
	f.Fuzz(func(t *testing.T, s string) {
		if l, err := parseLink(s); err == nil && (l.Key.IsZero() || checkAddr(l.Addr) != nil) {
			t.Fatalf("accepted %q", s)
		}
		checkAddr(link{}.Addr)
	})
}

func FuzzFriendReply(f *testing.F) {
	f.Add(`[{"ID":"x","Title":"y","Size":-5,"Seconds":1e300}]`)
	f.Fuzz(func(t *testing.T, s string) {
		var books []Book
		if json.Unmarshal([]byte(s), &books) != nil {
			return
		}
		for i := range books {
			b := &books[i]
			b.tidy()
			if b.Size < 0 || b.Seconds < 0 || len(b.ID) > 64 || utf8.RuneCountInString(b.Title) > 301 {
				t.Fatalf("%+v", b)
			}
			b.key()
			lengthText(b.Seconds)
		}
	})
}

// ---- Speed ----

func manyBooks(n int) []Book {
	words := strings.Fields("the shadow of wind river last empire night garden stone king daughter winter silent sea house light dark road memory")
	out := make([]Book, n)
	for i := range out {
		w := func(k int) string { return words[(i*k+i/len(words))%len(words)] }
		out[i] = Book{ID: fmt.Sprint(i), Title: w(3) + " " + w(7) + " " + w(11), Author: w(5) + " " + w(13) + "son", Narrator: w(17) + " Reader"}
	}
	return out
}

func BenchmarkSearch50kBooks(b *testing.B) {
	x := newIndex(manyBooks(50000))
	b.ResetTimer()
	for b.Loop() {
		x.search("winter gard")
	}
}

func BenchmarkIndex50kBooks(b *testing.B) {
	books := manyBooks(50000)
	b.ReportAllocs()
	for b.Loop() {
		newIndex(books)
	}
}
