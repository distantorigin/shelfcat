package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

func TestFolderName(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Dune: Part  One": "Dune - Part One", "What? A/B": "What AB", "J.R.R.": "J.R.R", "...": "", "...And Ladies": "And Ladies", "Cafe\u0301": "Caf\u00e9",
		"con": "_con", " a\u00a0b ": "a b", strings.Repeat("x", 300): strings.Repeat("x", 120), strings.Repeat("\u8a9e", 300): strings.Repeat("\u8a9e", 66),
	} {
		if got := folderName(in, 120); got != want {
			t.Errorf("%q became %q, not %q", in, got, want)
		}
	}
}

// Audiobookshelf saves what it has if an upload pauses, so nothing may be sent
// to it before all of the book is here.
func TestUploadStartsWhenAllIsHere(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	mine := newFakeABS(t)
	share(t, me, mine)
	theirs := newFakeABS(t, fakeBook{"b", "Emma", "Jane Austen", "Bo Day", map[string][]byte{"1.mp3": []byte("one"), "2.mp3": []byte("two")}, 0})
	release := make(chan struct{})
	theirs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, "ino-2.mp3") {
			<-release
		}
		return false
	})
	share(t, ann, theirs)
	pair(t, ann, me, "ann", "me")
	b := me.SearchAll(context.Background(), "emma").Results[0]
	if err := me.StartTransfer(b.Book, b.Sources); err != nil {
		t.Fatal(err)
	}
	tr := me.Transfers()[0]
	eventually(t, "the first file", 10*time.Second, func() bool { return tr.done.Load() == 3 })
	time.Sleep(300 * time.Millisecond)
	mine.mu.Lock()
	if slices.Contains(mine.paths, "/api/upload") {
		t.Error("the upload has started")
	}
	mine.mu.Unlock()
	close(release)
	eventually(t, "the book", 10*time.Second, func() bool { return !tr.Active() })
	u := mine.uploaded()
	if len(u) != 1 || len(u[0].files) != 2 || fmt.Sprint(u[0].about["nrt"], u[0].about["aut"], u[0].about["title"]) != "[Bo Day] [Jane Austen] [Emma]" {
		t.Errorf("uploaded %v", u)
	}
	if left, err := os.ReadDir(me.incoming()); err != nil || len(left) > 0 {
		t.Errorf("left behind: %v %v", left, err)
	}
}

func TestWhereBooksGo(t *testing.T) {
	t.Parallel()
	abs := newFakeABS(t,
		fakeBook{"e", "Emma", "Austen", "Ann", oneFile([]byte("x")), 0},
		fakeBook{"p", "Persuasion", "Austen", "", oneFile([]byte("x")), 0},
		fakeBook{"pod", "Pod", "Host", "", map[string][]byte{"1.mp3": []byte("x"), "cover.jpg": []byte("x")}, 1},
		fakeBook{"text", "Middlemarch", "Eliot", "", map[string][]byte{"m.epub": []byte("x")}, 0},
		fakeBook{"tags", "Tag Pod", "Tag Host", "", map[string][]byte{"Ep 1.mp3": []byte("x")}, 1})
	abs.folders = []string{"Austen/Emma", "Austen/Persuasion", "Herbert/Dune", "Pod", "Eliot/Middlemarch", "Tag Pod"}
	abs.tweak = func(id string, item, media, _ map[string]any) {
		switch id {
		case "text":
			media["duration"], media["ebookFormat"] = 0, "epub"
		case "tags": // named after its files, in a folder named after what the friend has
			item["relPath"], media["metadata"] = "Tag Pod", map[string]any{"title": "Other", "authorName": "Someone"}
		}
	}
	var l Library
	l.Set(&Server{URL: abs.URL, Key: fakeKey})
	defer l.Set(nil)
	opened := 0
	add := func(b Book, names ...string) (string, error) {
		var files []BookFile
		for i, n := range names {
			files = append(files, BookFile{ID: fmt.Sprint(i), Name: n, Size: 1})
		}
		before := len(abs.uploaded())
		err := l.Add(context.Background(), b, files, into(t.TempDir(), func(BookFile) io.ReadCloser { opened++; return io.NopCloser(strings.NewReader("y")) }))
		u := abs.uploaded()
		if len(u) == before {
			return "", err
		}
		f, names := u[len(u)-1].fields, []string{}
		for n := range u[len(u)-1].files {
			names = append(names, n)
		}
		slices.Sort(names)
		return f["library"] + ":" + f["author"] + "/" + f["series"] + "/" + f["title"] + " " + strings.Join(names, ","), err
	}
	for _, tc := range []struct {
		b     Book
		files []string
		want  string
		err   string
	}{
		{Book{Title: "Emma", Author: "Austen", Narrator: "Bo"}, []string{"1.mp3"}, "lib:Austen//Emma {Bo} 1.mp3", ""},
		{Book{Title: "Emma", Author: "Austen"}, []string{"1.mp3"}, "", "already has a folder"},
		{Book{Title: "Persuasion", Author: "Austen", Narrator: "Bo"}, []string{"1.mp3"}, "", "already has a folder"},
		{Book{Title: "Dune Messiah", Author: "Herbert", Series: "Dune #2"}, []string{"1.mp3"}, "lib:Herbert//Dune Messiah 1.mp3", ""},
		{Book{Title: "Alone", Series: "Set #1"}, []string{"1.mp3"}, "lib://Alone 1.mp3", ""},
		{Book{Title: "It", Author: "King"}, []string{"a  1.mp3", "a 1.mp3"}, "lib:King//It a 1 (2).mp3,a 1.mp3", ""},
		{Book{Title: "Pod", Author: "Host", Podcast: true, Episodes: 2}, []string{"1.mp3", "2.mp3", "cover.jpg"}, "pods://Pod 2.mp3", ""},
		{Book{Title: "Pod", Author: "Host", Podcast: true, Episodes: 3}, []string{"1.mp3", "folder.jpg"}, "", "all of these episodes"},
		{Book{Title: "Middlemarch", Author: "Eliot", Narrator: "Bo", Seconds: 60}, []string{"1.mp3"}, "lib:Eliot//Middlemarch {Bo} 1.mp3", ""},
		{Book{Title: "Middlemarch", Author: "Eliot", Seconds: 60}, []string{"1.mp3"}, "", "already has a folder"}, // may be the one we just added
		{Book{Title: "Tag Pod", Author: "Host", Podcast: true, Episodes: 2}, []string{"Ep  1.mp3", "Ep 2.mp3"}, "pods://Tag Pod Ep 2.mp3", ""},
		{Book{Title: "Tag Pod", Author: "Host", Podcast: true, Episodes: 2}, []string{"Else.mp3"}, "", "already has a folder"},
	} {
		opened = 0
		got, err := add(tc.b, tc.files...)
		if got != tc.want || (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s by %q: %q, %v", tc.b.Title, tc.b.Narrator, got, err)
		}
		if tc.err != "" && opened > 0 {
			t.Errorf("%s was copied for nothing", tc.b.Title)
		}
	}
}

// Books wait while our own Audiobookshelf is away.
func TestTransferWaitsForOurServer(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	mine := newFakeABS(t)
	share(t, me, mine)
	share(t, ann, newFakeABS(t, fakeBook{"b", "Emma", "", "", oneFile([]byte("x")), 0}))
	pair(t, ann, me, "ann", "me")
	src := sourcesOf(t, me, "emma")
	mine.intercept(func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(502); return true })
	if err := me.StartTransfer(Book{Title: "Emma"}, src); err != nil {
		t.Fatal(err)
	}
	eventually(t, "waiting", 10*time.Second, func() bool { return me.Transfers()[0].Status() == "Waiting for your Audiobookshelf server" })
	if len(me.state().Queue) != 1 {
		t.Error("it left the queue")
	}
	mine.intercept(nil)
	tryAgain(me)
	eventually(t, "the book", 10*time.Second, func() bool { return len(mine.uploaded()) == 1 })
}

// An early "OK" doesn't mean that the whole book was saved.
func TestEarlyOK(t *testing.T) {
	t.Parallel()
	abs := newFakeABS(t)
	var read atomic.Bool
	abs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/api/upload" {
			io.ReadFull(r.Body, make([]byte, 1000))
			read.Store(true)
		}
		return r.URL.Path == "/api/upload"
	})
	var l Library
	l.Set(&Server{URL: abs.URL, Key: fakeKey})
	defer l.Set(nil)
	data := make([]byte, 40<<20)
	err := l.Add(context.Background(), Book{Title: "T"}, []BookFile{{ID: "1", Name: "a.mp3", Size: int64(len(data))}}, into(t.TempDir(), func(BookFile) io.ReadCloser { return io.NopCloser(bytes.NewReader(data)) }))
	if err == nil || !read.Load() {
		t.Errorf("read %v, %v", read.Load(), err)
	}
}

func TestAboutABook(t *testing.T) {
	t.Parallel()
	b := Book{Title: `A "B" <C> & D`, Subtitle: "It's", Author: "Ann Lee, Bo Day", Narrator: "Cy", Series: "S & T #1.5, Other #2"}
	want := map[string][]string{"title": {b.Title}, "subtitle": {b.Subtitle}, "aut": {"Ann Lee", "Bo Day"}, "nrt": {"Cy"}, "calibre:series": {"S & T"}, "calibre:series_index": {"1.5"}}
	if got := readOPF(t, about(&b)); !reflect.DeepEqual(got, want) {
		t.Errorf("%v\n%s", got, about(&b))
	}
}

// Two recordings added at once each get a folder, though neither is in the
// library when they start.
func TestTwoRecordingsAtOnce(t *testing.T) {
	t.Parallel()
	abs := newFakeABS(t)
	abs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		abs.mu.Lock()
		defer abs.mu.Unlock()
		if r.URL.Path == "/api/filesystem/pathexists" && len(abs.uploads) > 0 && len(abs.folders) == 0 {
			abs.folders = []string{"Austen/Emma"} // where the first went
		}
		return false
	})
	var l Library
	l.Set(&Server{URL: abs.URL, Key: fakeKey})
	defer l.Set(nil)
	var both, done sync.WaitGroup
	both.Add(2)
	for _, reader := range []string{"Bo", "Cy"} {
		done.Go(func() {
			if err := l.Add(context.Background(), Book{Title: "Emma", Author: "Austen", Narrator: reader, Seconds: 60}, []BookFile{{ID: "1", Name: "1.mp3", Size: 1}}, into(t.TempDir(), func(BookFile) io.ReadCloser {
				both.Done()
				both.Wait()
				return io.NopCloser(strings.NewReader("x"))
			})); err != nil {
				t.Error(err)
			}
		})
	}
	done.Wait()
	if u := abs.uploaded(); len(u) != 2 || u[0].fields["title"] != "Emma" || !strings.HasPrefix(u[1].fields["title"], "Emma {") {
		t.Errorf("uploaded %v", u)
	}
}

// Audiobookshelf before 2.38 saves what it has if an upload is cut off, unless
// it doesn't know where to put it.
func TestUploadSaysWhereLast(t *testing.T) {
	t.Parallel()
	abs := newFakeABS(t)
	var body []byte
	abs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/api/upload" {
			body, _ = io.ReadAll(r.Body)
		}
		return r.URL.Path == "/api/upload"
	})
	var l Library
	l.Set(&Server{URL: abs.URL, Key: fakeKey})
	defer l.Set(nil)
	if err := l.Add(context.Background(), Book{Title: "T"}, []BookFile{{ID: "1", Name: "a.mp3", Size: 7}}, into(t.TempDir(), func(BookFile) io.ReadCloser { return io.NopCloser(strings.NewReader("the end")) })); err != nil {
		t.Fatal(err)
	}
	if file, where := bytes.Index(body, []byte("the end")), bytes.Index(body, []byte(`name="library"`)); file < 0 || where < file {
		t.Errorf("the file is at %d, the library at %d", file, where)
	}
}

// Files that have arrived are kept, for when an upload fails, the friend goes
// offline or Shelfcat restarts.
func TestArrivedFilesAreKept(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	dir := newDir(t, reg)
	me, _ := start(t, dir)
	ann, _ := start(t, newDir(t, reg))
	mine := newFakeABS(t)
	share(t, me, mine)
	theirs := newFakeABS(t, fakeBook{"b", "Emma", "", "", map[string][]byte{"1.mp3": []byte("one"), "2.mp3": []byte("two")}, 0})
	share(t, ann, theirs)
	pair(t, ann, me, "ann", "me")
	src := sourcesOf(t, me, "emma")
	var refuse atomic.Bool
	refuse.Store(true)
	mine.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/api/upload" && refuse.Load() {
			w.WriteHeader(502)
			return true
		}
		return false
	})
	if err := me.StartTransfer(Book{Title: "Emma"}, src); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a failed upload", 20*time.Second, func() bool { return me.Transfers()[0].Status() == "Waiting for your Audiobookshelf server" })
	me.Close()
	os.MkdirAll(filepath.Join(dir, "incoming", "old"), 0o700)
	refuse.Store(false)
	me, _ = start(t, dir)
	eventually(t, "the book", 40*time.Second, func() bool { return len(mine.uploaded()) == 1 })
	if u := mine.uploaded()[0]; string(u.files["1.mp3"])+string(u.files["2.mp3"]) != "onetwo" {
		t.Errorf("uploaded %q", u.files)
	}
	eventually(t, "the clean-up", 10*time.Second, func() bool { left, _ := os.ReadDir(me.incoming()); return len(left) == 0 })
	theirs.mu.Lock()
	defer theirs.mu.Unlock()
	if n := len(slices.DeleteFunc(slices.Clone(theirs.paths), func(p string) bool { return !strings.HasSuffix(p, "/download") })); n != 2 {
		t.Errorf("the 2 files were fetched %d times", n)
	}
}

func TestSecondFriendIsTried(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	mine := newFakeABS(t)
	share(t, me, mine)
	var broken atomic.Pointer[fakeABS] // whoever is asked first
	for _, name := range []string{"ann", "bea"} {
		f, _ := start(t, newDir(t, reg))
		abs := newFakeABS(t, fakeBook{"b", "Emma", "", "", oneFile([]byte("x")), 0})
		abs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/download") || !broken.CompareAndSwap(nil, abs) && broken.Load() != abs {
				return false
			}
			w.WriteHeader(404) // the file is gone, and Audiobookshelf hasn't noticed
			return true
		})
		share(t, f, abs)
		pair(t, f, me, name, "me")
	}
	if err := me.StartTransfer(Book{Title: "Emma"}, sourcesOf(t, me, "emma")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a failure", 20*time.Second, func() bool { return broken.Load() != nil && strings.HasPrefix(me.Transfers()[0].Status(), "Waiting") })
	tryAgain(me)
	eventually(t, "the book", 20*time.Second, func() bool { return len(mine.uploaded()) == 1 })
}

func TestTryAgainAfterQueueNotSaved(t *testing.T) {
	t.Parallel()
	dir := newDir(t, testRelay(t))
	me, _ := start(t, dir)
	share(t, me, newFakeABS(t))
	if err := me.StartTransfer(Book{Title: "Emma"}, []string{"ann/x"}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "state.json")
	os.Rename(file, file+".old")
	os.MkdirAll(filepath.Join(file, "x"), 0o700) // so that saving fails
	tr := me.Transfers()[0]
	me.CancelTransfer(tr.Ref)
	eventually(t, "the end", 20*time.Second, func() bool { return !tr.Active() })
	me.ClearTransfers()
	os.RemoveAll(file)
	os.Rename(file+".old", file)
	if err := me.RetryTransfer(tr.Ref); err != nil {
		t.Fatal(err)
	}
	if all := me.Transfers(); len(all) != 1 || !all[0].Active() || len(me.state().Queue) != 1 {
		t.Errorf("transfers %v, queue %v", all, me.state().Queue)
	}
	me.CancelTransfer(me.Transfers()[0].Ref)
	eventually(t, "the end", 20*time.Second, func() bool { return !me.Transfers()[0].Active() })
	me.ClearTransfers()
	if len(me.Transfers())+len(me.state().Queue) != 0 {
		t.Error("something is left")
	}
}

// tryAgain is as when a friend comes online.
func tryAgain(n *Node) {
	n.mu.Lock()
	defer n.mu.Unlock()
	close(n.arrived)
	n.arrived = make(chan struct{})
}

// The ebook and the audiobook can be one result, with both as sources.
func TestAudiobookIsNotTheEbook(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, s := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	mine := newFakeABS(t)
	share(t, me, mine)
	theirs := newFakeABS(t,
		fakeBook{"text", "Emma", "", "", map[string][]byte{"emma.epub": []byte("text")}, 0},
		fakeBook{"audio", "Emma", "", "", map[string][]byte{"emma.m4b": []byte("audio")}, 0})
	theirs.tweak = func(id string, _, media, _ map[string]any) {
		if id == "text" {
			media["duration"], media["ebookFormat"] = 0, "epub"
		}
	}
	share(t, ann, theirs)
	pair(t, ann, me, "ann", "me")
	r := me.SearchAll(context.Background(), "emma").Results[0]
	if len(r.Sources) != 2 {
		t.Fatalf("sources %v", r.Sources)
	}
	page := s.get(t, "/?q=emma")
	form := url.Values{"title": {r.Title}, "source": r.Sources}
	for _, name := range []string{"seconds", "ebook"} {
		m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindSubmatch([]byte(page))
		if m == nil {
			t.Fatalf("the form has no %s", name)
		}
		form.Set(name, string(m[1]))
	}
	for range 2 {
		if _, b := s.post(t, "/download", form); string(b) != "audio" {
			t.Errorf("downloaded %q", b)
		}
		slices.Reverse(form["source"])
	}
	if err := me.StartTransfer(r.Book, r.Sources); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the book", 20*time.Second, func() bool { return len(mine.uploaded()) == 1 })
	if u := mine.uploaded()[0]; u.files["emma.m4b"] == nil {
		t.Errorf("uploaded %q", u.files)
	}
}

func TestHalfAFileIsKept(t *testing.T) {
	t.Parallel()
	in := arriving{dir: t.TempDir(), from: "ann/x"}
	var here, at int64
	in.got = func(h, _ int64) { here = h }
	f := BookFile{ID: "1", Name: "a.m4b", Size: 10}
	body := func(s string) func(BookFile, int64) io.ReadCloser {
		return func(_ BookFile, from int64) io.ReadCloser { at = from; return io.NopCloser(strings.NewReader(s)) }
	}
	broken := func(_ BookFile, from int64) io.ReadCloser {
		at = from
		return io.NopCloser(io.MultiReader(strings.NewReader("hell"), iotest.ErrReader(errors.New("gone"))))
	}
	fetch := func(open func(BookFile, int64) io.ReadCloser) error { in.open = open; return in.fetch([]BookFile{f}) }
	if err := fetch(broken); !errors.As(err, new(errSource)) {
		t.Fatal(err)
	}
	in.from = "bea/x" // may have another file
	if err := fetch(broken); err == nil || here != 0 || at != 0 {
		t.Errorf("someone else's: %v, %d here, from %d", err, here, at)
	}
	in.from = "ann/x"
	if err := fetch(body("o worl")); err != nil || here != 4 || at != 4 {
		t.Errorf("the rest: %v, %d here, from %d", err, here, at)
	}
	if b, _ := os.ReadFile(filepath.Join(in.dir, "a.m4b")); string(b) != "hello worl" {
		t.Errorf("got %q", b)
	}
	other := f
	if other.Seconds = 60; in.partly(other) == in.partly(f) {
		t.Error("a recording of another length would continue this one")
	}
	os.Remove(filepath.Join(in.dir, "a.m4b"))
	os.WriteFile(filepath.Join(in.dir, "writing"), []byte("something else"), 0o600) // as after a power cut
	busy, _ := os.Open(filepath.Join(in.dir, "writing"))                            // Windows can't remove it now
	defer busy.Close()
	go func() { time.Sleep(200 * time.Millisecond); busy.Close() }()
	if err := fetch(body("hello worl")); err != nil || at != 0 {
		t.Errorf("after a power cut: %v, from %d", err, at)
	}
	if b, _ := os.ReadFile(filepath.Join(in.dir, "a.m4b")); string(b) != "hello worl" {
		t.Errorf("after a power cut: %q", b)
	}
}

// A proxy may give up on an upload that Audiobookshelf goes on to save.
func TestSavedWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	mine := newFakeABS(t, fakeBook{"new", "Emma", "Austen", "", oneFile([]byte("x")), 0})
	var uploads, listed atomic.Int32
	mine.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/api/upload":
			io.Copy(io.Discard, r.Body)
			uploads.Add(1)
			mine.mu.Lock()
			mine.folders = []string{"Austen/Emma"}
			mine.mu.Unlock()
			w.WriteHeader(504)
			return true
		case strings.HasSuffix(r.URL.Path, "/items") && listed.Load() == 0:
			io.WriteString(w, `{"results":[]}`)
			return true
		}
		return false
	})
	mine.tweak = func(_ string, item, _, _ map[string]any) { item["relPath"] = "Austen/Emma" }
	share(t, me, mine)
	share(t, ann, newFakeABS(t, fakeBook{"b", "Emma", "Austen", "", oneFile([]byte("x")), 0}))
	pair(t, ann, me, "ann", "me")
	src := sourcesOf(t, me, "emma")
	if err := me.StartTransfer(Book{Title: "Emma", Author: "Austen"}, src); err != nil {
		t.Fatal(err)
	}
	tr := me.Transfers()[0]
	waits := func() bool { state, _ := tr.get(); return state == waiting }
	eventually(t, "the wait", 20*time.Second, waits)
	tryAgain(me)
	eventually(t, "a second look", 20*time.Second, func() bool { _, err := tr.get(); return errors.Is(err, errSaving) })
	listed.Store(1)
	eventually(t, "the book", 20*time.Second, func() bool {
		if waits() {
			tryAgain(me)
		}
		return !tr.Active()
	})
	if tr.Status() != "Added to your library" || uploads.Load() != 1 {
		t.Errorf("%s, after %d uploads", tr.Status(), uploads.Load())
	}
}

func TestTracksStayInOrder(t *testing.T) {
	t.Parallel()
	long := " Tales " + strings.Repeat("of the goblet ", 10) + ".mp3"
	for _, tc := range []struct{ names, want []string }{
		{[]string{"01 One.mp3", "02 Two.mp3"}, []string{"01 One.mp3", "02 Two.mp3"}},
		{[]string{"Book.m4b"}, []string{"Book.m4b"}},
		{[]string{"Disk 1/01.mp3", "Disk 1/02.mp3", "Disk 2/01.mp3"}, []string{"001 - Disk 1 - 01.mp3", "002 - Disk 1 - 02.mp3", "003 - Disk 2 - 01.mp3"}},
		{[]string{"Two.mp3", "One.mp3"}, []string{"001 - Two.mp3", "002 - One.mp3"}},
	} {
		var files []BookFile
		for i, name := range tc.names {
			files = append(files, BookFile{ID: "x", Name: name, Track: i + 1})
		}
		files = append(files, BookFile{ID: "x", Name: "cover.jpg"})
		var got []string
		for _, f := range numbered(uploadNames(files), "") {
			got = append(got, f.Name)
		}
		if want := append(tc.want, "cover.jpg"); !slices.Equal(got, want) {
			t.Errorf("%q became %q", tc.names, got)
		}
	}
	// Audiobookshelf removes the title from the names first.
	for _, tc := range []struct{ title, one, two, want string }{
		{"1", "Zed.mp3", "Alpha.mp3", "1 - 001 - Zed.mp3"},
		{"1", "02.mp3", "10.mp3", "1 - 001 - 02.mp3"},
		{"1984", "1984 01.mp3", "1984 02.mp3", "1984 - 001 - 1984 01.mp3"},
		{"Book 2", "Book 2 1.mp3", "Book 2 2.mp3", "001 - Book 2 1.mp3"},
		{"Emma", "Emma 01.mp3", "Emma 02.mp3", "Emma 01.mp3"},
	} {
		if got := numbered([]BookFile{{Name: tc.one, Track: 1}, {Name: tc.two, Track: 2}}, tc.title); got[0].Name != tc.want {
			t.Errorf("%s in %s became %s", tc.one, tc.title, got[0].Name)
		}
	}
	for i, f := range numbered(uploadNames(cleanFiles([]BookFile{{ID: "1", Name: "01" + long, Track: 1}, {ID: "2", Name: "02" + long, Track: 2}})), "") {
		if !strings.HasPrefix(f.Name, fmt.Sprintf("%03d - ", i+1)) {
			t.Errorf("a long name became %q", f.Name)
		}
	}
}

func TestEpisodesNeedPermission(t *testing.T) {
	t.Parallel()
	abs := newFakeABS(t, fakeBook{"pod", "Pod", "Host", "", map[string][]byte{"1.mp3": []byte("x")}, 1})
	var may, conflict atomic.Bool
	conflict.Store(true)
	abs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/api/me":
			fmt.Fprintf(w, `{"permissions":{"update":%v}}`, may.Load())
		case r.URL.Path == "/api/upload" && conflict.Load():
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(409)
		default:
			return false
		}
		return true
	})
	var l Library
	l.Set(&Server{URL: abs.URL, Key: fakeKey})
	defer l.Set(nil)
	dir, opened := t.TempDir(), 0
	add := func() error {
		return l.Add(context.Background(), Book{Title: "Pod", Author: "Host", Podcast: true, Episodes: 2}, []BookFile{{ID: "1", Name: "1.mp3", Size: 1}, {ID: "2", Name: "2.mp3", Size: 1}},
			into(dir, func(BookFile) io.ReadCloser { opened++; return io.NopCloser(strings.NewReader("y")) }))
	}
	if err := add(); err == nil || !strings.Contains(err.Error(), "permission to update") || opened > 0 {
		t.Errorf("without permission: %v, fetched %d", err, opened)
	}
	may.Store(true)
	if err := add(); err == nil || errors.Is(err, errSaving) {
		t.Errorf("a file is in the way: %v", err)
	}
	// This time, it may be there because we sent it.
	if err := add(); !errors.Is(err, errSaving) {
		t.Errorf("sent before: %v", err)
	}
}
