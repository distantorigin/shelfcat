package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

// ---- What friends can ask us for. This is all of it. ----

const (
	searchPath = ownPath + "search"
	booksPath  = ownPath + "books"        // with ?scope=wide, also what they can pass along
	sharedPath = ownPath + "shared-books" // only what may be passed along further
	bookPath   = ownPath + "book/"
)

// Searches between friends come in three kinds. With friends of friends, a
// search goes me -> friend -> their friend, and never further. Books from
// further away are found in the lists that friends pass along; see onward.go.
const (
	scopeOwn    = ""       // your own books
	scopeWide   = "wide"   // and those of your friends who share further, if you pass searches along
	scopeRelay  = "relay"  // your own books, for someone I know and you don't, if you share further
	maxQuery    = 200      // bytes
	maxPerReply = 300      // books
	maxReply    = 48 << 20 // bytes; the longest podcasts need most of this
)

type friendCtxKey struct{}

func friendOf(r *http.Request) *Friend { return r.Context().Value(friendCtxKey{}).(*Friend) }

func (n *Node) friendRoutes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+helloPath, func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get(addrHeader); a != "" {
			go n.moved(friendOf(r), tailcat.Addr(a))
			// Without an address, they're only checking that the tunnel works.
			n.heardOnward(friendOf(r), r.Header)
		}
		n.sayOnward(w.Header())
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET "+searchPath, n.serveSearch)
	mux.HandleFunc("GET "+booksPath, n.serveBooks)
	mux.HandleFunc("GET "+sharedPath, n.serveShared)
	mux.HandleFunc("GET "+bookPath+"{id}", n.serveBook)
	mux.HandleFunc("GET "+bookPath+"{id}/cover", n.serveCover)
	mux.HandleFunc("GET "+bookPath+"{id}/{file}", n.serveFile)
	mux.HandleFunc("POST "+bookPath+"{id}/direct", n.serveDirect)
	return mux
}

// onwardHeader tells friends whether we share with their friends, so that
// searches aren't sent on to people who'd only refuse them. Older versions
// don't say; they do get asked.
const onwardHeader = "X-Shelfcat-Onward"

// stacksHeader tells friends that we have closed stacks, so that they don't
// think we have no books.
const stacksHeader = "X-Shelfcat-Stacks"

// maxClosed is how many of our books a search may find with closed stacks, so
// that a few short searches don't add up to a list.
const maxClosed = 20

func (n *Node) sayOnward(h http.Header) {
	if n.state().ShareWide {
		h.Set(onwardHeader, "yes")
	} else {
		h.Set(onwardHeader, "no")
	}
	if n.state().ClosedStacks {
		h.Set(stacksHeader, "closed")
	}
}

func (n *Node) heardOnward(f *Friend, h http.Header) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if h.Get(onwardHeader) == "no" {
		n.nearOnly[f.Theirs] = true
	} else {
		delete(n.nearOnly, f.Theirs)
	}
	n.closed[f.Theirs] = h.Get(stacksHeader) == "closed"
}

// friendsOnward lists friends who are online and may share with someone
// else we know.
func (n *Node) friendsOnward(someone *Friend) []*Friend {
	out := n.friendsOnline()
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.DeleteFunc(out, func(f *Friend) bool { return f.Theirs == someone.Theirs || n.nearOnly[f.Theirs] })
}

func (n *Node) serveTunnel(w http.ResponseWriter, r *http.Request) {
	// Looked up on every request, so removing a friend takes effect at once.
	k := r.Context().Value(peerCtxKey{}).(key.NodePublic)
	friend, inv := n.lookup(k)
	switch {
	case friend != nil:
		n.sawOnline(friend.Name)
		if r.URL.Path != helloPath {
			done, ok := n.limit(r.Context(), k)
			if !ok {
				http.Error(w, "too many requests at once", http.StatusServiceUnavailable)
				return
			}
			defer done()
		}
		n.routes.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), friendCtxKey{}, friend)))
	case r.Method == "POST" && r.URL.Path == pairPath:
		n.servePair(w, r, k, inv)
	default:
		http.Error(w, "not allowed", http.StatusForbidden)
	}
}

// limit keeps one friend from taking up all our attention.
func (n *Node) limit(ctx context.Context, k key.NodePublic) (done func(), ok bool) {
	return acquire(ctx, n.limiter(n.limiters, k, 16), 5*time.Second)
}

func (n *Node) limiter(m map[key.NodePublic]chan struct{}, k key.NodePublic, size int) chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	if m[k] == nil {
		m[k] = make(chan struct{}, size)
	}
	return m[k]
}

// relay takes one of the few places for downloads that we pass along, and
// leaves some for our other friends.
func (n *Node) relay(ctx context.Context, k key.NodePublic) (done func(), ok bool) {
	one, ok := acquire(ctx, n.limiter(n.passing, k, 8), 10*time.Second)
	if !ok {
		return nil, false
	}
	all, ok := acquire(ctx, n.relayed, 10*time.Second)
	if !ok {
		one()
		return nil, false
	}
	return func() { all(); one() }, true
}

func acquire(ctx context.Context, sem chan struct{}, wait time.Duration) (release func(), ok bool) {
	release = func() { <-sem }
	select {
	case sem <- struct{}{}:
		return release, true
	default:
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case sem <- struct{}{}:
		return release, true
	case <-t.C:
	case <-ctx.Done():
	}
	return nil, false
}

func (n *Node) replyJSON(w http.ResponseWriter, v any, err error) {
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, errNoLibrary):
		http.Error(w, "not found", http.StatusNotFound)
	case err != nil:
		n.logf("answering a friend: %v", err) // details are our business, not theirs
		http.Error(w, "library unavailable", http.StatusBadGateway)
	default:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
}

func (n *Node) serveSearch(w http.ResponseWriter, r *http.Request) {
	friend, st := friendOf(r), n.state()
	query, scope := r.FormValue("q"), r.FormValue("scope")
	if len(query) > maxQuery {
		http.Error(w, "query too long", http.StatusBadRequest)
		return
	}
	if scope == scopeRelay && !st.ShareWide {
		n.replyJSON(w, []Book{}, nil) // we only answer people we know
		return
	}

	var relayed [][]Book
	var vias []*Friend
	var wg sync.WaitGroup
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second) // less than they wait for us
	defer cancel()
	if scope == scopeWide && !st.NearOnly {
		vias = n.friendsOnward(friend)
		relayed = make([][]Book, len(vias))
		for i, via := range vias {
			wg.Go(func() { relayed[i], _ = n.searchFriend(ctx, via.Name, query, scopeRelay) })
		}
	}
	own, err := n.lib.Search(ctx, query)
	wg.Wait()
	if err != nil && !errors.Is(err, errNoLibrary) && len(vias) == 0 {
		n.replyJSON(w, nil, err)
		return
	}

	if st.ClosedStacks {
		own = own[:min(len(own), maxClosed)]
	}
	out := []Book{}
	for _, b := range own {
		b.ID = n.handles.issue(friend.Theirs, target{id: b.ID, wide: scope == scopeRelay})
		out = append(out, b)
	}
	for i, books := range relayed {
		for _, b := range books {
			if len(out) == maxPerReply {
				break
			}
			b.ID = n.handles.issue(friend.Theirs, target{via: vias[i].Theirs, id: b.ID})
			out = append(out, b)
		}
	}
	// Mixed together, so that order doesn't show which books are ours.
	slices.SortFunc(out, func(a, b Book) int {
		return cmp.Or(strings.Compare(a.Title, b.Title), strings.Compare(a.ID, b.ID))
	})
	n.replyJSON(w, out, nil)
}

// resolve finds out what a friend's handle stands for: one of our books, or
// a book of another friend's that we're passing along.
func (n *Node) resolve(ctx context.Context, friend *Friend, handle string) (t target, via *Friend, err error) {
	t, ok := n.handles.lookup(friend.Theirs, handle)
	if !ok {
		// We may have restarted since. Handles for our own books don't change.
		// Nor do those for books in the lists we pass along.
		st := n.state()
		idx, err := n.lib.known(ctx)
		if err == nil {
			t, ok = n.handles.lookupOwn(friend.Theirs, handle, idx, st.ShareWide)
		}
		if !ok && !st.NearOnly {
			lists, complete := n.onward(ctx, friend)
			t, ok = n.handles.lookupOnward(friend.Theirs, handle, lists)
			if !ok && !complete {
				return t, nil, errListsLoading
			}
		}
		switch {
		case ok:
		case err != nil && !errors.Is(err, errNoLibrary):
			return t, nil, err
		default:
			return t, nil, errNotFound
		}
	}
	st := n.state()
	if t.wide && !st.ShareWide || !t.via.IsZero() && st.NearOnly {
		return t, nil, errNotFound // turned off since
	}
	if t.via.IsZero() {
		return t, nil, nil
	}
	for _, f := range st.Friends {
		if f.Theirs == t.via {
			return t, f, nil
		}
	}
	return t, nil, errNotFound
}

func (n *Node) serveBook(w http.ResponseWriter, r *http.Request) {
	t, via, err := n.resolve(r.Context(), friendOf(r), r.PathValue("id"))
	var d *Details
	if err == nil {
		d, err = n.detailsFrom(r.Context(), nameOf(via), t.id)
	}
	n.replyJSON(w, d, err)
}

// nameOf is how the functions that fetch things refer to a friend, or to our
// own library.
func nameOf(f *Friend) string {
	if f == nil {
		return ""
	}
	return f.Name
}

func (n *Node) serveCover(w http.ResponseWriter, r *http.Request) {
	t, via, err := n.resolve(r.Context(), friendOf(r), r.PathValue("id"))
	var c cover
	if err == nil {
		c, err = n.coverFrom(r.Context(), nameOf(via), t.id)
	}
	if err != nil {
		n.replyJSON(w, nil, err)
		return
	}
	w.Header().Set("Content-Type", c.mime)
	w.Write(c.data)
}

func (n *Node) serveFile(w http.ResponseWriter, r *http.Request) {
	t, via, err := n.resolve(r.Context(), friendOf(r), r.PathValue("id"))
	if err != nil {
		n.replyJSON(w, nil, err)
		return
	}
	if via != nil {
		done, ok := n.relay(r.Context(), friendOf(r).Theirs)
		if !ok {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		defer done()
	}
	n.sendFile(w, r, nameOf(via), t.id, r.PathValue("file"))
}

func (n *Node) sendFile(w http.ResponseWriter, r *http.Request, name, id, file string) {
	res, err := n.openFrom(r.Context(), name, id, file, r.Header.Get("Range"))
	if err != nil {
		n.replyJSON(w, nil, err)
		return
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK, http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable:
	case http.StatusNotFound:
		n.replyJSON(w, nil, errNotFound)
		return
	default:
		n.replyJSON(w, nil, fmt.Errorf("file: %s", res.Status))
		return
	}
	for _, k := range []string{"Content-Length", "Content-Range"} {
		if v := res.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(res.StatusCode)
	if err := stream(w, res.Body, pausedFor); err != nil {
		panic(http.ErrAbortHandler) // so the friend can tell it was cut short
	}
}

const pausedFor = 2 * time.Minute

// stream copies src to w, without holding on to data that trickles in. It gives
// up if nobody takes the data for as long as patience, as when a player is paused. The other
// side asks for the rest when it needs it.
func stream(w http.ResponseWriter, src io.Reader, patience time.Duration) error {
	buf := make([]byte, 128<<10)
	flush := http.NewResponseController(w)
	defer flush.SetWriteDeadline(time.Time{})
	for {
		n, err := src.Read(buf)
		if n > 0 {
			flush.SetWriteDeadline(time.Now().Add(patience))
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if n < len(buf)/8 {
				flush.Flush()
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// ---- Asking friends ----

var errNotModified = errors.New("not modified")

// ask sends a request to a friend and checks for errors.
func (n *Node) ask(ctx context.Context, name, path string, header http.Header) (*http.Response, error) {
	return n.askFor(ctx, name, "GET", path, header, nil)
}

func (n *Node) askFor(ctx context.Context, name, method, path string, header http.Header, body io.Reader) (*http.Response, error) {
	r := n.remote(name)
	if r == nil {
		return nil, errNotFound
	}
	return r.ask(ctx, method, path, header, body)
}

func (n *Node) askJSON(ctx context.Context, name, path string, v any) error {
	res, err := n.ask(ctx, name, path, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return json.NewDecoder(io.LimitReader(res.Body, maxReply)).Decode(v)
}

func (n *Node) searchFriend(ctx context.Context, name, query, scope string) ([]Book, error) {
	res, err := n.ask(ctx, name, searchPath+"?"+url.Values{"q": {query}, "scope": {scope}}.Encode(), nil)
	if errors.Is(err, errNotFound) {
		return nil, nil // they aren't sharing anything
	}
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	return decodeBooks(io.LimitReader(res.Body, maxReply), maxPerReply)
}

// tidy limits what a friend's reply can do to our page.
func (b *Book) tidy() {
	for _, s := range []*string{&b.Title, &b.Subtitle, &b.Author, &b.Narrator, &b.Series} {
		if r := []rune(strings.ToValidUTF8(*s, "")); len(r) > 300 {
			*s = string(r[:300]) + "…"
		}
	}
	if !slices.Contains(ebookTypes, b.Ebook) {
		b.Ebook = ""
	}
	if now := time.Now().UnixMilli(); b.Added < 0 || b.Added > now {
		b.Added = 0
	}
	if len(b.ID) > 64 {
		b.ID = ""
	}
	b.Seconds = clampSeconds(b.Seconds)
	b.Size = max(0, min(b.Size, 1<<44))
	b.Episodes = max(0, min(b.Episodes, 1e6))
	b.Steps = max(0, min(b.Steps, maxSteps))
}

// friendsOnline lists friends who answered the last check.
func (n *Node) friendsOnline() []*Friend {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []*Friend
	for _, f := range n.st.Friends {
		if n.online[f.Name] {
			out = append(out, f)
		}
	}
	return out
}

// ---- Searching everyone at once ----

// Result is one book, however many friends have it.
type Result struct {
	Book
	Mine    bool     // already in our own library
	Sources []string // "friend/handle", for each place to get it
	own     string   // our own book's ID, if searching our library found it
	// Other recordings, such as an abridged one: how long ours is, and the
	// lengths of those from friends, by source.
	ownSeconds float64
	other      map[string]float64
	have       bool   // like Mine, but also for podcasts with other episodes
	Play       string // the ID of its page for playing it, if it has audio
}

// from adds a friend's copy with this length.
func (r *Result) from(source string, seconds float64) {
	if r.Podcast || sameLength(seconds, r.Seconds) {
		r.Sources = append(r.Sources, source)
		return
	}
	if r.other == nil {
		r.other = map[string]float64{}
	}
	r.other[source] = seconds
}

// SearchResults also says how complete the search was.
type SearchResults struct {
	Results []*Result
	More    int   // how many weaker matches were left out
	Asked   int   // friends who answered
	Failed  int   // friends who are online but didn't answer
	Own     error // why our own library couldn't be searched, if it couldn't
}

// Total counts every match, shown or not.
func (r SearchResults) Total() int { return len(r.Results) + r.More }

func (n *Node) SearchAll(ctx context.Context, query string) SearchResults {
	return n.search(ctx, query, false)
}

// search searches everyone. With others, it leaves out what we have ourselves.
func (n *Node) search(ctx context.Context, query string, others bool) SearchResults {
	var out SearchResults
	q := normal(query)
	if q == "" || len(query) > maxQuery {
		return out
	}
	scope := scopeOwn
	if !n.state().NearOnly {
		scope = scopeWide
	}
	friends := n.friendsOnline()
	found := make([][]Book, len(friends)+1) // ours is last
	answered := make([]bool, len(friends))
	var failed atomic.Int32
	var wg sync.WaitGroup
	for i, f := range friends {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			var err error
			if found[i], err = n.searchFriend(ctx, f.Name, query, scope); err != nil {
				found[i] = nil
				n.logf("searching %s: %v", f.Name, err)
				failed.Add(1)
				return
			}
			answered[i] = true
		})
	}
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		found[len(friends)], out.Own = n.lib.Search(ctx, query)
		if errors.Is(out.Own, errNoLibrary) {
			out.Own = nil
		}
	})
	var v *view
	var known []*item
	wg.Go(func() { v = n.View(ctx); known = v.search(query) })
	wg.Wait()
	out.Failed = int(failed.Load())
	out.Asked = len(friends) - out.Failed

	merged := map[string]*Result{}
	result := func(b Book) *Result {
		k := b.key()
		r := merged[k]
		if r == nil {
			r = &Result{Book: b}
			merged[k] = r
			out.Results = append(out.Results, r)
		} else if b.hasAudio() && !r.hasAudio() {
			r.Book = b
		}
		return r
	}
	own := map[*Result]bool{} // and whether we have the audio
	for i, books := range found {
		for _, b := range books {
			r := result(b)
			if i == len(friends) {
				r.own, r.ownSeconds = b.ID, b.Seconds
				own[r] = own[r] || b.hasAudio()
			} else {
				r.from(friends[i].Name+"/"+b.ID, b.Seconds)
			}
		}
	}

	// The lists we have may know of more, from further away. Those of friends
	// who didn't answer may be out of date: they may even have removed us.
	from := map[string]bool{}
	for i, f := range friends {
		from[f.Name] = answered[i]
	}
	for _, it := range known {
		for _, s := range it.sources {
			if name, _, _ := strings.Cut(s, "/"); !from[name] {
				continue // this includes our own library, which has been searched
			}
			if r := result(it.Book); !slices.Contains(r.Sources, s) && r.other[s] == 0 {
				r.from(s, it.secondsOf(s))
			}
		}
	}

	for r, audio := range own {
		r.Mine = audio || !r.hasAudio() // having the ebook isn't having the audiobook
	}
	for _, r := range out.Results {
		// Our own copy may not have matched, if it says less about the book.
		it := v.byID[n.catalog.id("item", itemKey(&r.Book))]
		r.have = r.Mine || it.covers(&r.Book) && it.mine()
		r.Mine = r.Mine || r.have && !r.Podcast // a friend may have more episodes
	}
	if others {
		out.Results = slices.DeleteFunc(out.Results, func(r *Result) bool { return r.have })
	}

	want := strings.Fields(q)
	for i := range want {
		want[i] = " " + want[i]
	}
	type sortKey struct {
		rank  int
		title string
	}
	keys := make(map[*Result]sortKey, len(out.Results))
	for _, r := range out.Results {
		t := normal(r.Title)
		keys[r] = sortKey{rank(t, q, want), t}
	}
	slices.SortStableFunc(out.Results, func(a, b *Result) int {
		return cmp.Or(keys[a].rank-keys[b].rank, strings.Compare(keys[a].title, keys[b].title))
	})
	if len(out.Results) > maxResults {
		out.More = len(out.Results) - maxResults
		out.Results = out.Results[:maxResults]
	}
	return out
}
