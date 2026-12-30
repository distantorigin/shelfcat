package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

func oneFile(data []byte) map[string][]byte { return map[string][]byte{"book.mp3": data} }

// ---- Friends of friends ----

func TestFriendsOfFriends(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	middle, _ := start(t, newDir(t, reg))
	far, _ := start(t, newDir(t, reg))
	further, _ := start(t, newDir(t, reg))
	data := randomBytes(3 << 20)
	farABS := newFakeABS(t, fakeBook{"far-id", "Far Book", "", "", oneFile(data), 0})
	share(t, middle, newFakeABS(t, fakeBook{"mid-id", "Middle Book", "", "", oneFile(data), 0}))
	share(t, far, farABS)
	share(t, further, newFakeABS(t, fakeBook{"x", "Further Book", "", "", oneFile(data), 0}))
	pair(t, middle, me, "middle", "me")
	pair(t, middle, far, "middle", "far")
	pair(t, far, further, "far", "further")

	titles := func(n *Node) string {
		var out []string
		for _, r := range n.SearchAll(context.Background(), "book").Results {
			out = append(out, r.Title)
		}
		return strings.Join(out, ", ")
	}
	seeWide := func(on bool, n *Node) {
		if err := n.update(func(st *State) error { st.NearOnly = !on; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	// Whether someone's books are found depends only on their own choice, and
	// searches aren't even sent to them unless they made it.
	onward := func() bool { return len(middle.friendsOnward(middle.state().Friends[0])) > 0 }
	eventually(t, "far to say it doesn't share further", 20*time.Second, func() bool { return !onward() })
	setWide(t, true, me, middle)
	if got := titles(me); got != "Middle Book" || onward() {
		t.Errorf("without far's agreement, found %q", got)
	}
	if b, err := middle.searchFriend(context.Background(), "far", "book", scopeRelay); len(b) > 0 || err != nil {
		t.Errorf("asked anyway, far answered %v, %v", b, err)
	}
	setWide(t, false, me, middle)
	setWide(t, true, far)
	eventually(t, "far to say it shares further", 20*time.Second, onward)
	if got := titles(me); got != "Far Book, Middle Book" { // though me and middle don't share further
		t.Fatalf("found %q", got)
	}
	// A search itself goes no further than far, but lists do; see
	// TestBooksFromFarAway.
	setWide(t, true, further)
	if b, err := middle.searchFriend(context.Background(), "far", "book", scopeRelay); len(b) != 1 || err != nil {
		t.Errorf("far passed on a search: %v, %v", b, err)
	}
	setWide(t, false, further)
	// Seeing them can be turned off, by me or by whoever passes them along.
	for _, n := range []*Node{me, middle} {
		seeWide(false, n)
		if got := titles(me); got != "Middle Book" {
			t.Errorf("with it turned off, found %q", got)
		}
		seeWide(true, n)
	}

	src := sourcesOf(t, me, "far")
	if len(src) != 1 || !strings.HasPrefix(src[0], "middle/") || strings.Contains(src[0], "far-id") {
		t.Errorf("source %q gives away too much", src)
	}
	own := sourcesOf(t, me, "middle")
	if len(own[0]) != len(src[0]) {
		t.Error("handles show whether a book was passed along")
	}
	get := func() ([]byte, error) {
		s, err := me.open(context.Background(), Book{}, src)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		f := s.file(ctx, s.files[0])
		defer f.Close()
		var buf bytes.Buffer
		_, err = buf.ReadFrom(f)
		return buf.Bytes(), err
	}
	if got, err := get(); err != nil || !bytes.Equal(got, data) {
		t.Errorf("passed-along book: %d bytes, %v", len(got), err)
	}

	// Handles stop working for anyone else, and when someone opts out.
	_, handle, _ := strings.Cut(src[0], "/")
	if _, err := far.detailsFrom(context.Background(), "middle", handle); err == nil {
		t.Error("a handle worked for a different friend")
	}
	setWide(t, false, far)
	if _, err := get(); err == nil {
		t.Error("a book was still available after its owner stopped sharing further")
	}
	setWide(t, true, far)
	seeWide(false, middle)
	if _, err := get(); err == nil {
		t.Error("a book was still passed along after that was turned off")
	}
	seeWide(true, middle)
	if _, err := get(); err != nil {
		t.Errorf("after opting back in: %v", err)
	}
	if err := middle.Remove("far"); err != nil {
		t.Fatal(err)
	}
	if _, err := get(); err == nil {
		t.Error("still reached a friend the middle removed")
	}
}

func TestHandles(t *testing.T) {
	t.Parallel()
	h := handles{secret: []byte("s")}
	a, b := key.NewNode().Public(), key.NewNode().Public()
	first := h.issue(a, target{id: "book"})
	if h.issue(a, target{id: "book"}) != first {
		t.Error("handle changed")
	}
	if h.issue(b, target{id: "book"}) == first || h.issue(a, target{id: "book", wide: true}) == first || h.issue(a, target{id: "book", via: b}) == first {
		t.Error("handles for different things are the same")
	}
	if _, ok := h.lookup(b, first); ok {
		t.Error("handle worked for someone else")
	}
	for i := range 3 * maxHandles {
		h.issue(a, target{id: fmt.Sprint(i)})
	}
	if s := h.byFriend[a]; len(s.recent)+len(s.older) > 2*maxHandles {
		t.Error("handles grow forever")
	}
	if _, ok := h.lookup(a, h.name(a, target{id: fmt.Sprint(3*maxHandles - 1)})); !ok {
		t.Error("a recent handle was forgotten")
	}
	if _, ok := h.lookup(b, h.name(b, target{id: "book"})); !ok {
		t.Error("one friend used up another's handles")
	}
	h.forget(a)
	if _, ok := h.lookup(a, first); ok {
		t.Error("handle survived forget")
	}
}

// ---- Transfers ----

func TestTransferWaitsForFriend(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	dir, myDir := newDir(t, reg), newDir(t, reg)
	alice, err := startNode(dir, quiet, nodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	me, err := startNode(myDir, quiet, nodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mine := newFakeABS(t)
	share(t, me, mine)
	share(t, alice, newFakeABS(t, fakeBook{"b", "Book", "Author", "", oneFile([]byte("hello")), 0}))
	pair(t, alice, me, "alice", "me")
	src := sourcesOf(t, me, "book")
	alice.Close()
	me.setOnline("alice", false)
	want := Book{Title: "Book", Author: "Author"}
	if err := me.StartTransfer(want, src); err != nil {
		t.Fatal(err)
	}
	if err := me.StartTransfer(want, src); err != nil || len(me.Transfers()) != 1 {
		t.Errorf("asking twice queued %d transfers, %v", len(me.Transfers()), err)
	}
	// Restart before the friend is back. The queue must survive.
	me.Close()
	me, _ = start(t, myDir)
	if len(me.Transfers()) != 1 {
		t.Fatalf("%d transfers after a restart", len(me.Transfers()))
	}
	start(t, dir)
	eventually(t, "the transfer", 45*time.Second, func() bool { return len(mine.uploaded()) == 1 })
	eventually(t, "the queue to empty", 5*time.Second, func() bool { return len(me.state().Queue) == 0 })
	if got := mine.uploaded()[0]; string(got.files["book.mp3"]) != "hello" {
		t.Errorf("uploaded %v", got)
	}
}

func TestTransferCancelRetryAndFailure(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	alice, _ := start(t, newDir(t, reg))
	mine := newFakeABS(t)
	share(t, me, mine)
	theirs := newFakeABS(t, fakeBook{"b", "Book", "", "", oneFile(randomBytes(1 << 20)), 0})
	var hang atomic.Bool
	hang.Store(true)
	theirs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if hang.Load() && strings.HasSuffix(r.URL.Path, "/download") {
			w.Header().Set("Content-Length", fmt.Sprint(1<<20))
			w.Write(make([]byte, 1000))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return true
		}
		return false
	})
	share(t, alice, theirs)
	pair(t, alice, me, "alice", "me")
	if err := me.StartTransfer(Book{Title: "Book"}, sourcesOf(t, me, "book")); err != nil {
		t.Fatal(err)
	}
	tr := me.Transfers()[0]
	is := func(want transferState) func() bool {
		return func() bool { s, _ := me.Transfers()[0].get(); return s == want }
	}
	eventually(t, "some progress", 10*time.Second, func() bool { return tr.done.Load() > 0 })
	me.CancelTransfer(tr.Ref)
	eventually(t, "cancelling", 5*time.Second, is(cancelled))
	if len(mine.uploaded()) != 0 {
		t.Error("a cancelled transfer was uploaded")
	}

	hang.Store(false)
	mine.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/api/upload" {
			w.WriteHeader(409)
		}
		return r.URL.Path == "/api/upload"
	})
	if err := me.RetryTransfer(tr.Ref); err != nil {
		t.Fatal(err)
	}
	eventually(t, "failing", 10*time.Second, is(failed))
	mine.intercept(nil)
	if err := me.RetryTransfer(me.Transfers()[0].Ref); err != nil {
		t.Fatal(err)
	}
	eventually(t, "finishing", 10*time.Second, is(finished))
	if len(me.Transfers()) != 1 {
		t.Errorf("retrying left %d entries", len(me.Transfers()))
	}
	me.ClearTransfers()
	if len(me.Transfers()) != 0 || len(me.state().Queue) != 0 {
		t.Error("clearing left something behind")
	}
}

// Every connection breaks after a while; the file must still arrive intact.
func TestFlakyConnection(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	alice, _ := start(t, newDir(t, reg))
	data := randomBytes(5 << 20)
	abs := newFakeABS(t, fakeBook{"b", "Book", "", "", oneFile(data), 0})
	var cuts atomic.Int32
	abs.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/download") {
			return false
		}
		var from int
		fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &from)
		if len(data)-from <= 1<<20 {
			return false
		}
		cuts.Add(1)
		h := w.Header()
		h.Set("Content-Length", fmt.Sprint(len(data)-from))
		if from > 0 {
			h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(data)-1, len(data)))
			w.WriteHeader(206)
		}
		w.Write(data[from : from+1<<20])
		panic(http.ErrAbortHandler)
	})
	share(t, alice, abs)
	pair(t, alice, me, "alice", "me")
	s, err := me.open(context.Background(), Book{}, sourcesOf(t, me, "book"))
	if err != nil {
		t.Fatal(err)
	}
	f := s.file(context.Background(), s.files[0])
	defer f.Close()
	var got bytes.Buffer
	if _, err := got.ReadFrom(f); err != nil || !bytes.Equal(got.Bytes(), data) {
		t.Errorf("got %d of %d bytes, %v", got.Len(), len(data), err)
	}
	if cuts.Load() < 3 {
		t.Errorf("only %d cuts", cuts.Load())
	}
}

// ---- Hostile and broken friends ----

func TestHostileFriend(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, page := start(t, newDir(t, reg))
	evil, _ := start(t, newDir(t, reg))
	pair(t, evil, me, "evil", "me")
	var mode atomic.Value
	mode.Store("")
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+helloPath, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case "script":
			json.NewEncoder(w).Encode([]Book{{ID: `x"><script>alert(1)</script>`, Title: `<script>alert(1)</script>`, Author: `" onload="x`, Size: -1, Seconds: -5}})
		case "endless":
			w.Write([]byte("["))
			for r.Context().Err() == nil {
				if _, err := w.Write(bytes.Repeat([]byte(`{"ID":"a","Title":"b"},`), 10000)); err != nil {
					return
				}
			}
		case "garbage":
			w.Write(randomBytes(5000))
		case "many":
			books := make([]Book, 5000)
			for i := range books {
				books[i] = Book{ID: fmt.Sprint(i), Title: fmt.Sprint("t", i)}
			}
			json.NewEncoder(w).Encode(books)
		case "lies":
			if strings.Count(r.URL.Path, "/") == 3 {
				json.NewEncoder(w).Encode(Details{Files: []BookFile{{ID: "f", Name: "../../x.mp3", Size: 100}, {ID: "f", Name: "run.exe", Size: 1}, {ID: "g", Name: "huge.mp3", Size: 1 << 62}}})
				return
			}
			w.Write(randomBytes(5000)) // more than it said
		}
	})
	evil.mu.Lock()
	evil.routes = mux
	evil.mu.Unlock()

	mode.Store("script")
	if html := page.get(t, "/?q=x"); strings.Contains(html, "<script") || strings.Contains(html, `" onload="x`) {
		t.Error("a friend put markup on our page")
	}
	mode.Store("garbage")
	if r := me.SearchAll(context.Background(), "x"); len(r.Results) != 0 || r.Failed != 1 {
		t.Errorf("garbage: %d results, %d failed", len(r.Results), r.Failed)
	}
	mode.Store("endless")
	began := time.Now()
	if r := me.SearchAll(context.Background(), "x"); r.Total() != 1 || time.Since(began) > 5*time.Second { // all the same book
		t.Errorf("endless: %d results after %v", r.Total(), time.Since(began))
	}
	mode.Store("many")
	if r := me.SearchAll(context.Background(), "x"); r.Total() != maxPerReply || len(r.Results) != maxResults {
		t.Errorf("many: %d of %d", len(r.Results), r.Total())
	}
	mode.Store("lies")
	s, err := me.open(context.Background(), Book{}, []string{"evil/x"})
	if err != nil || len(s.files) != 1 || strings.ContainsAny(s.files[0].Name, `/\`) {
		t.Fatalf("files: %+v, %v", s, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	f := s.file(ctx, s.files[0])
	defer f.Close()
	var got bytes.Buffer
	if _, err := got.ReadFrom(f); err == nil || got.Len() > 100 {
		t.Errorf("took %d bytes of a 100-byte file, %v", got.Len(), err)
	}
}

func TestFriendCantHogUs(t *testing.T) {
	t.Parallel()
	n := &Node{limiters: map[key.NodePublic]chan struct{}{}}
	a, b := key.NewNode().Public(), key.NewNode().Public()
	ctx, cancel := context.WithCancel(context.Background())
	for range 16 {
		if _, ok := n.limit(ctx, a); !ok {
			t.Fatal("limited too early")
		}
	}
	cancel()
	if _, ok := n.limit(ctx, a); ok {
		t.Error("no limit")
	}
	if done, ok := n.limit(ctx, b); !ok {
		t.Error("one friend's limit affects another")
	} else {
		done()
	}
}

// ---- Pairing and identity ----

// If the reply to a join is lost, trying again must work, but only for the
// same person.
func TestLostPairingReply(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	a, _ := start(t, newDir(t, reg))
	b, _ := start(t, newDir(t, reg))
	text, err := a.Invite("bob")
	if err != nil {
		t.Fatal(err)
	}
	l, err := parseLink(text)
	if err != nil {
		t.Fatal(err)
	}
	req := func(k key.NodePublic) []byte {
		body, _ := json.Marshal(pairRequest{Key: k, Addr: b.srv.TailcatAddr()})
		return body
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	bob := key.NewNode().Public()
	var first, second, thief pairResponse
	if _, err := b.pairOnce(ctx, l, req(bob), &first); err != nil {
		t.Fatal(err)
	}
	if _, err := b.pairOnce(ctx, l, req(bob), &second); err != nil || first != second {
		t.Errorf("asking again: %v", err)
	}
	if _, err := b.pairOnce(ctx, l, req(key.NewNode().Public()), &thief); err == nil {
		t.Error("someone else reused the invite")
	}
	if len(a.state().Friends) != 1 {
		t.Errorf("%d friends", len(a.state().Friends))
	}
}

func TestMovesWhenRelayIsGone(t *testing.T) {
	t.Parallel()
	old, next := testRelay(t), testRelay(t)
	dir := newDir(t, old)
	a, err := startNode(dir, quiet, nodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := start(t, newDir(t, old))
	share(t, a, newFakeABS(t, fakeBook{"b", "Book", "", "", oneFile(nil), 0}))
	pair(t, a, b, "alice", "bob")
	before := a.srv.TailcatAddr()
	a.Close()
	a, err = startNode(dir, quiet, nodeOptions{
		relayNow: func(context.Context, *tailcfg.DERPRegion) *tailcfg.DERPRegion { return nil },
		fallback: next,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.srv.TailcatAddr() == before {
		t.Fatal("still on the old relay")
	}
	eventually(t, "bob to learn the new address", 30*time.Second, func() bool {
		return b.state().Friends[0].Addr == a.srv.TailcatAddr()
	})
	eventually(t, "bob to find the book", 30*time.Second, func() bool {
		return len(b.SearchAll(context.Background(), "book").Results) == 1
	})

	// Nobody can use this to redirect us to a different identity.
	evil := &tailcat.Server{Region: next, Logf: quiet}
	if err := evil.Start(); err != nil {
		t.Fatal(err)
	}
	defer evil.Close()
	b.moved(b.state().Friends[0], evil.TailcatAddr())
	if b.state().Friends[0].Addr != a.srv.TailcatAddr() {
		t.Error("a friend's identity was replaced")
	}
}

// ---- State ----

func TestStateFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Server = &Server{URL: "u", Key: "k", BookTo: "l"}
	st.ShareWide = true
	st.Friends = []*Friend{{Name: "a", Theirs: key.NewNode().Public(), Mine: key.NewNode(), Addr: "x"}}
	st.Queue = []Wanted{{Ref: "r", Book: Book{Title: "t"}, Sources: []string{"a/b"}}}
	// Many saves at once must never leave a broken file.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 10 {
				if err := st.save(dir); err != nil {
					t.Error(err)
				}
				if _, err := loadState(dir); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	got, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(st)
	b, _ := json.Marshal(got)
	if !strings.Contains(string(a), `"Far":true`) {
		t.Error("the setting's name in saved files changed, which would lose people's choice")
	}
	if !bytes.Equal(a, b) || !got.Key.Equal(st.Key) {
		t.Errorf("saved  %s\nloaded %s", a, b)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) != 0 {
		t.Errorf("left behind %q", left)
	}
	for _, bad := range []string{"", "{", "{}", "null", `{"Key":"nonsense"}`} {
		os.WriteFile(filepath.Join(dir, "state.json"), []byte(bad), 0o600)
		if _, err := loadState(dir); err == nil {
			t.Errorf("accepted %q; it would replace your identity", bad)
		}
	}
}

func TestFailedSaveChangesNothing(t *testing.T) {
	t.Parallel()
	n := &Node{dir: t.TempDir(), st: &State{Friends: []*Friend{{Name: "a"}, {Name: "b"}}}}
	if err := n.update(func(st *State) error {
		st.Friends = slices.Delete(st.Friends, 0, 1)
		return errNotFound
	}); err == nil {
		t.Fatal("no error")
	}
	if f := n.state().Friends; len(f) != 2 || f[0].Name != "a" {
		t.Errorf("state changed: %v", f)
	}
}

// ---- Load ----

// Everything at once, mainly for the race detector.
func TestManyAtOnce(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	hub, page := start(t, newDir(t, reg))
	hubABS := newFakeABS(t)
	share(t, hub, hubABS)
	const friends = 5
	data := randomBytes(300 << 10)
	for i := range friends {
		f, _ := start(t, newDir(t, reg))
		share(t, f, newFakeABS(t, fakeBook{"b", fmt.Sprint("Book ", i), "", "", oneFile(data), 0}))
		pair(t, hub, f, "hub", fmt.Sprint("friend", i))
	}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			switch i % 4 {
			case 0:
				if r := hub.SearchAll(context.Background(), "book"); len(r.Results) != friends || r.Failed != 0 {
					t.Errorf("%d results, %d failed", len(r.Results), r.Failed)
				}
			case 1:
				page.get(t, "/friends")
				page.get(t, "/transfers")
			case 2:
				name := fmt.Sprint("temp", i)
				if _, err := hub.Invite(name); err != nil {
					t.Error(err)
				}
				if err := hub.Remove(name); err != nil {
					t.Error(err)
				}
			case 3:
				title := fmt.Sprint("Book ", i%friends)
				if r := hub.SearchAll(context.Background(), title); len(r.Results) == 1 {
					if err := hub.StartTransfer(r.Results[0].Book, r.Results[0].Sources); err != nil {
						t.Error(err)
					}
				}
			}
		})
	}
	wg.Wait()
	eventually(t, "every transfer to end", 30*time.Second, func() bool {
		return !slices.ContainsFunc(hub.Transfers(), (*Transfer).Active)
	})
	for _, tr := range hub.Transfers() {
		if s, err := tr.get(); s != finished {
			t.Errorf("%s: %s, %v", tr.Book.Title, tr.Status(), err)
		}
	}
	for _, u := range hubABS.uploaded() {
		if !bytes.Equal(u.files["book.mp3"], data) {
			t.Error("a book was corrupted")
		}
	}
	if len(hub.state().Invites) != 0 || len(hub.state().Queue) != 0 {
		t.Error("something was left behind")
	}
}

// How fast a book arrives, straight from a friend and passed along.
func BenchmarkDownload(b *testing.B) {
	reg := testRelay(b)
	var nodes []*Node
	for range 3 {
		n, _ := start(b, newDir(b, reg))
		nodes = append(nodes, n)
	}
	me, middle, far := nodes[0], nodes[1], nodes[2]
	setWide(b, true, nodes...)
	data := randomBytes(64 << 20)
	share(b, middle, newFakeABS(b, fakeBook{"m", "Near", "", "", oneFile(data), 0}))
	share(b, far, newFakeABS(b, fakeBook{"f", "Far", "", "", oneFile(data), 0}))
	pair(b, middle, me, "middle", "me")
	pair(b, middle, far, "middle", "far")
	for _, title := range []string{"Near", "Far"} {
		s, err := me.open(context.Background(), Book{}, sourcesOf(b, me, title))
		if err != nil {
			b.Fatal(err)
		}
		b.Run(title, func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				f := s.file(context.Background(), s.files[0])
				if n, err := io.Copy(io.Discard, f); err != nil || n != int64(len(data)) {
					b.Fatal(n, err)
				}
				f.Close()
			}
		})
	}
}
