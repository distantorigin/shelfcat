package main

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The catalogue is everyone's books as one library, for Audiobookshelf apps
// to browse. It holds what our own library, the friends who are online and
// their friends have, with copies of the same book combined.

// item is one book in the catalogue, however many places have it.
type item struct {
	ID string // what apps know it by; the same wherever the book comes from
	Book
	sort    string   // normal title
	sources []string // "friend/handle", or "/id" for our own library
	series  string
	number  string // position in the series
	authors []string
	// textOnly means that our own library has the ebook, and someone else has
	// the audiobook.
	textOnly bool
	// other has the lengths of sources that are another recording than the one
	// that Book describes, such as an abridged one.
	other map[string]float64
	// length is that of the only recording to open, if someone has a place in it.
	length float64
	whole  *item // with all of the sources, if this has only one recording
}

// from adds a source of a copy with this length.
func (it *item) from(source string, seconds float64) {
	it.sources = append(it.sources, source)
	if !it.Podcast && !sameLength(seconds, it.Seconds) {
		if it.other == nil {
			it.other = map[string]float64{}
		}
		it.other[source] = seconds
	}
}

// secondsOf is how long the copy from a source is.
func (it *item) secondsOf(source string) float64 { return cmp.Or(it.other[source], it.Seconds) }

// recording returns it with only the sources of a recording of this length.
func (it *item) recording(seconds float64) *item {
	if it == nil || it.Podcast || seconds <= 0 {
		return it
	}
	only := *it
	only.length, only.whole = seconds, cmp.Or(it.whole, it)
	only.sources = slices.DeleteFunc(slices.Clone(it.sources), func(s string) bool { return !sameLength(it.secondsOf(s), seconds) })
	return &only
}

// mine says whether it's in our own library.
func (it *item) mine() bool {
	return !it.textOnly && slices.ContainsFunc(it.sources, isOwn)
}

func (v *view) mine(id string) bool {
	it := v.byID[id]
	return it != nil && it.mine()
}

// covers reports whether it, which may be nil, will do for b. It won't if it's
// only the ebook of an audiobook. A friend with closed stacks may have that
// without it being in the catalogue.
func (it *item) covers(b *Book) bool { return it != nil && (it.hasAudio() || !b.hasAudio()) }

func isOwn(source string) bool { return strings.HasPrefix(source, "/") }

type catalog struct {
	secret []byte

	mu      sync.Mutex
	lists   map[string]*friendList
	onward  map[string]*friendList // what friends let us pass along
	sent    map[string]sentList    // what we last gave friends
	view    *view
	found   map[string]*item     // seen in searches but not in the view
	missed  map[string]time.Time // when a search for an audiobook only found the ebook
	details map[string]*openItem
	covers  coverCache
}

type friendList struct {
	path    string // what we ask for
	books   []Book
	keys    []string // of the books, if they may be passed along
	tag     string
	due     time.Time
	loading chan struct{} // closed when the load in progress ends; nil if none
	began   time.Time     // when we first asked
	version int           // goes up when books change
}

const (
	listLifetime = 10 * time.Minute
	listWait     = 8 * time.Second // for a list we've never had
	wideLifetime = 3 * time.Minute // for lists that take several steps to get here
	maxList      = 50000           // books from one friend
	maxListBytes = 48 << 20
	maxFound     = 5000
)

func decodeBooks(r io.Reader, most int) ([]Book, error) {
	d := json.NewDecoder(r)
	if t, err := d.Token(); err != nil || t != json.Delim('[') {
		return nil, errors.New("not a list")
	}
	var out []Book
	for d.More() && len(out) < most {
		var b Book
		if err := d.Decode(&b); err != nil {
			return nil, err
		}
		if b.tidy(); b.ID != "" && b.Title != "" {
			out = append(out, b)
		}
	}
	return out, nil
}

// id makes the ID that apps use for something. Being keyed, IDs can't be
// guessed by someone who only knows a title.
func (c *catalog) id(kind, key string) string {
	mac := hmac.New(sha256.New, c.secret)
	mac.Write([]byte(kind + "\x00" + key))
	h := hex.EncodeToString(mac.Sum(nil)[:16])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// itemKey is like Book.key, but doesn't change when a podcast gets a new
// episode.
func itemKey(b *Book) string {
	if b.Podcast {
		return "podcast|" + normal(b.Title) + "|" + normal(b.Author)
	}
	return b.key()
}

func (c *catalog) newItem(b Book, key string) *item {
	it := &item{ID: c.id("item", key), Book: b, sort: normal(b.Title)}
	first, _, _ := strings.Cut(b.Series, ", ")
	it.series = seriesName(first)
	if it.series != first {
		it.number = first[len(it.series)+2:]
	}
	for _, a := range strings.Split(b.Author, ", ") {
		if a != "" {
			it.authors = append(it.authors, a)
		}
	}
	it.Book.ID, it.Book.Steps = "", 0
	return it
}

// ---- The combined view ----

type view struct {
	made   string  // what it was made from
	items  []*item // by title
	byID   map[string]*item
	steps  map[string]int // by source, how many friends it was passed along by
	mu     sync.Mutex
	sorted map[string][]*item // the same in other orders, made when needed
	index  func() *index      // for searching, with positions in items as IDs
}

// View returns the current catalogue, refreshing lists that are due in the
// background. It waits, but not for long, for friends it knows nothing about.
func (n *Node) View(ctx context.Context) *view {
	c := &n.catalog
	ctx, cancel := context.WithTimeout(ctx, listWait)
	defer cancel()
	friends := n.friendsOnline()
	n.loadBooks(ctx, friends)
	own, _ := n.lib.known(ctx) // it's been loading all along

	c.mu.Lock()
	defer c.mu.Unlock()
	var made strings.Builder
	if own != nil {
		made.WriteString(own.tag())
	}
	// Someone may have been removed while we waited.
	friends = slices.DeleteFunc(friends, func(f *Friend) bool { return c.lists[f.Name] == nil })
	for _, f := range friends {
		l := c.lists[f.Name]
		fmt.Fprintf(&made, "\n%s %s %d %q", f.Name, f.Theirs, l.version, l.tag)
	}
	if c.view != nil && c.view.made == made.String() {
		return c.view
	}
	v := &view{made: made.String(), byID: map[string]*item{}, sorted: map[string][]*item{}, steps: map[string]int{}}
	add := func(source string, books []Book) {
		for _, b := range books {
			key := itemKey(&b)
			it := c.newItem(b, key)
			if old := v.byID[it.ID]; old != nil {
				it.merge(old, source == "")
			}
			it.from(source+"/"+b.ID, b.Seconds)
			v.steps[source+"/"+b.ID] = b.Steps
			v.byID[it.ID] = it
		}
	}
	if own != nil {
		add("", own.books)
	}
	for _, f := range friends {
		add(f.Name, c.lists[f.Name].books)
	}
	v.items = slices.Collect(maps.Values(v.byID))
	slices.SortFunc(v.items, byTitle)
	v.index = sync.OnceValue(func() *index {
		books := make([]Book, len(v.items))
		for i, it := range v.items {
			books[i] = it.Book
			books[i].ID = strconv.Itoa(i)
		}
		return newIndex(books)
	})
	c.view = v
	return v
}

// loadBooks refreshes the lists of what we can get from friends.
func (n *Node) loadBooks(ctx context.Context, friends []*Friend) {
	path := booksPath
	if !n.state().NearOnly {
		path += "?scope=" + scopeWide
	}
	n.loadLists(ctx, n.catalog.lists, friends, path)
}

// Sharing counts what we can get from each friend. Those whose lists we
// haven't had yet aren't in it.
func (n *Node) Sharing(ctx context.Context) map[string]shared {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	n.loadBooks(ctx, n.friendsOnline())
	out := map[string]shared{}
	c := &n.catalog
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, l := range c.lists {
		if l.version == 0 {
			continue
		}
		var s shared
		for _, b := range l.books {
			t := &s.own
			if b.Steps > 0 {
				t = &s.others
			}
			if b.Podcast {
				t.podcasts++
			} else {
				t.books++
			}
		}
		out[name] = s
	}
	return out
}

// shared is what we can get from a friend: their own, and what they pass along
// from people further away.
type shared struct{ own, others tally }

func (s shared) String() string {
	out := s.own.String()
	if others := s.others.String(); others != "" {
		out = strings.TrimPrefix(out+". Indirect: "+others, ". ")
	}
	return out
}

type tally struct{ books, podcasts int }

// String leaves out what there's none of.
func (t tally) String() string {
	var out []string
	count := func(n int, what string) {
		switch {
		case n == 1:
			out = append(out, "1 "+what)
		case n > 1:
			out = append(out, fmt.Sprintf("%d %ss", n, what))
		}
	}
	count(t.books, "book")
	count(t.podcasts, "podcast")
	return strings.Join(out, ", ")
}

func (v *view) search(query string) (out []*item) {
	for _, b := range v.index().search(query) {
		i, _ := strconv.Atoi(b.ID)
		out = append(out, v.items[i])
	}
	return out
}

// merge takes over from an item for the same book that was found earlier. own
// says whether this copy is ours. Our copies come first.
func (it *item) merge(old *item, own bool) {
	it.sources, it.other = old.sources, maps.Clone(old.other)
	it.textOnly = old.textOnly || !own && old.mine() && !old.hasAudio() && it.hasAudio()
	added := max(it.Added, old.Added)
	cover := it.Cover || old.Cover
	ebook := cmp.Or(old.Ebook, it.Ebook)
	better := it.Episodes > old.Episodes
	if !it.Podcast {
		better = it.hasAudio() && !old.hasAudio()
	}
	if !better {
		it.Book = old.Book
	}
	it.Added, it.Cover, it.Ebook = added, cover, ebook
}

func byTitle(a, b *item) int {
	return cmp.Or(strings.Compare(a.sort, b.sort), strings.Compare(a.ID, b.ID))
}

// loadLists refreshes friends' lists that are due, in the background. It waits
// for those it has never had, but not for one that has already taken too long.
func (n *Node) loadLists(ctx context.Context, lists map[string]*friendList, friends []*Friend, path string) {
	c := &n.catalog
	var wait []chan struct{}
	var last time.Time
	c.mu.Lock()
	for _, f := range friends {
		l := lists[f.Name]
		if l == nil || l.path != path {
			l = &friendList{path: path}
			lists[f.Name] = l
		}
		if l.loading == nil && time.Now().After(l.due) {
			l.loading = make(chan struct{})
			if l.began.IsZero() {
				l.began = time.Now()
			}
			go n.loadList(f.Name, l, l.tag)
		}
		if l.loading != nil && l.version == 0 {
			wait = append(wait, l.loading)
			if l.began.After(last) {
				last = l.began
			}
		}
	}
	c.mu.Unlock()
	ctx, cancel := context.WithDeadline(ctx, last.Add(listWait))
	defer cancel()
	for _, w := range wait {
		select {
		case <-w:
		case <-ctx.Done():
		}
	}
}

func (n *Node) loadList(name string, l *friendList, tag string) {
	ctx, cancel := context.WithTimeout(n.ctx, 5*time.Minute)
	defer cancel()
	books, newTag, partial, err := n.booksOf(ctx, name, l.path, tag)
	var keys []string
	if l.path == sharedPath {
		for i := range books {
			keys = append(keys, books[i].key())
		}
	}
	c := &n.catalog
	c.mu.Lock()
	defer c.mu.Unlock()
	close(l.loading)
	l.loading = nil
	l.due = time.Now().Add(listLifetime)
	if l.path != booksPath {
		l.due = time.Now().Add(wideLifetime)
	}
	switch {
	case errors.Is(err, errNotModified):
	case err != nil:
		n.logf("listing %s's books: %v", name, err)
		l.due = time.Now().Add(retryLoad)
	default:
		if partial {
			l.due = time.Now().Add(time.Minute)
		}
		l.books, l.keys, l.tag = books, keys, newTag
		l.version++
	}
}

func (c *catalog) forget(friend string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.lists, friend)
	delete(c.onward, friend)
	clear(c.sent)
	c.view, c.found, c.missed, c.details = nil, map[string]*item{}, map[string]time.Time{}, map[string]*openItem{}
}

// in returns the items of one of our libraries in the given order.
func (v *view) in(sec section, order string) []*item {
	v.mu.Lock()
	defer v.mu.Unlock()
	k := fmt.Sprint(sec, order)
	if s, ok := v.sorted[k]; ok {
		return s
	}
	s := []*item{}
	for _, it := range v.items {
		if it.Podcast == sec.podcasts && !(sec.friends && it.mine()) {
			s = append(s, it)
		}
	}
	var by func(a, b *item) int
	switch order {
	case "addedAt":
		by = func(a, b *item) int { return cmp.Compare(a.Added, b.Added) }
	case "size":
		by = func(a, b *item) int { return cmp.Compare(a.Size, b.Size) }
	case "media.duration":
		by = func(a, b *item) int { return cmp.Compare(a.Seconds, b.Seconds) }
	case "media.numTracks", "media.metadata.numEpisodes":
		by = func(a, b *item) int { return cmp.Compare(a.Episodes, b.Episodes) }
	case "media.metadata.authorName", "media.metadata.author":
		by = func(a, b *item) int { return strings.Compare(normal(a.Author), normal(b.Author)) }
	case "media.metadata.authorNameLF":
		by = func(a, b *item) int { return strings.Compare(normal(lastFirst(a.Author)), normal(lastFirst(b.Author))) }
	case "sequence":
		by = func(a, b *item) int { return compareNumbers(a.number, b.number) }
	}
	if by != nil {
		slices.SortStableFunc(s, by)
	}
	v.sorted[k] = s
	return s
}

// lastFirst turns "Ann Lee, Bo Day" into "Lee, Ann, Day, Bo".
func lastFirst(authors string) string {
	var out []string
	for _, a := range strings.Split(authors, ", ") {
		if i := strings.LastIndexByte(a, ' '); i > 0 {
			a = a[i+1:] + ", " + a[:i]
		}
		out = append(out, a)
	}
	return strings.Join(out, ", ")
}

// ---- Finding things ----

// SearchItems searches everyone, like SearchAll, for the apps.
func (n *Node) SearchItems(ctx context.Context, query string, k section) []*item {
	res := n.search(ctx, query, k.friends)
	v := n.View(ctx)
	c := &n.catalog
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []*item{}
	seen := map[string]bool{}
	for _, r := range res.Results {
		if r.Podcast != k.podcasts {
			continue
		}
		it := c.newItem(r.Book, itemKey(&r.Book))
		if known := v.byID[it.ID]; known.covers(&r.Book) {
			it = known
		} else {
			c.remember(it, r, known)
		}
		if !seen[it.ID] {
			seen[it.ID] = true
			out = append(out, it)
		}
	}
	return out
}

// remember lets Item find a search result later. known is what the catalogue
// has for it, if anything. c.mu must be held.
func (c *catalog) remember(it *item, r *Result, known *item) {
	if r.own != "" {
		it.from("/"+r.own, r.ownSeconds)
	}
	it.sources = append(it.sources, r.Sources...)
	for s, seconds := range r.other {
		it.from(s, seconds)
	}
	if known != nil {
		for _, s := range known.sources {
			if !slices.Contains(it.sources, s) {
				it.from(s, known.secondsOf(s))
			}
		}
	}
	it.textOnly = !r.have // if any of those is ours, it's only the ebook
	if len(c.found) >= maxFound {
		c.found = map[string]*item{}
	}
	c.found[it.ID] = it
}

// playable gives the results that can be played a page to do that on.
func (n *Node) playable(ctx context.Context, results []*Result) {
	v := n.View(ctx)
	c := &n.catalog
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range results {
		if it := c.newItem(r.Book, itemKey(&r.Book)); it.hasAudio() {
			c.remember(it, r, v.byID[it.ID])
			r.Play = it.ID
		}
	}
}

// Item finds a book by the ID apps use. hint describes the book if we know
// of it from elsewhere, so that it can be searched for.
func (n *Node) Item(ctx context.Context, id string, hint *Book) *item {
	known := n.View(ctx).byID[id]
	c := &n.catalog
	c.mu.Lock()
	it := c.found[id]
	c.mu.Unlock()
	if it == nil || known.covers(&it.Book) {
		it = known
	}
	if hint == nil || it.covers(hint) {
		return it
	}
	if again := n.searchFor(ctx, id, hint, it != nil); again != nil {
		return again
	}
	return it
}

// searchFor looks for a book that the catalogue doesn't have. If we have its
// ebook to offer instead, it doesn't keep trying while the search finds nothing.
func (n *Node) searchFor(ctx context.Context, id string, b *Book, ebook bool) *item {
	c := &n.catalog
	c.mu.Lock()
	missed := c.missed[id]
	c.mu.Unlock()
	if ebook && time.Since(missed) < time.Minute {
		return nil
	}
	for _, it := range n.SearchItems(ctx, titleQuery(*b), section{podcasts: b.Podcast}) {
		if it.ID == id && it.covers(b) {
			return it
		}
	}
	if ebook && ctx.Err() == nil {
		c.mu.Lock()
		if len(c.missed) >= maxFound {
			clear(c.missed)
		}
		c.missed[id] = time.Now()
		c.mu.Unlock()
	}
	return nil
}

// ---- Opening things ----

// openItem is an item with its details, as one source gives them.
type openItem struct {
	*item
	*Details
	source string
	// distrusted until then, because a transfer from there failed
	bad   time.Time
	files map[string]BookFile // by the ID that apps use
	inos  map[string]string   // and that ID by the source's own
	// the IDs that apps use for the episodes, in the same order
	episodeIDs []string
	at         time.Time
}

// fileID is the same for the same file, whoever we get it from, so that an
// app can carry on with another friend's copy.
func (c *catalog) fileID(it *item, f BookFile) string {
	b, _ := json.Marshal([]any{it.ID, f.Name, f.Size})
	return strings.ReplaceAll(c.id("file", string(b)), "-", "")
}

func (c *catalog) episodeID(it *item, e Episode) string {
	return c.id("episode", it.ID+"\x00"+normal(e.Title)+"\x00"+e.Season+"\x00"+e.Number)
}

// episodeIDs names each episode. Some podcasts give many of them the same title,
// and then all but the earliest are told apart by when they came out, too.
func (c *catalog) episodeIDs(it *item, eps []Episode) []string {
	out, first := make([]string, len(eps)), map[string]int{}
	for i, e := range eps {
		out[i] = c.episodeID(it, e)
		if j, ok := first[out[i]]; !ok || e.Published < eps[j].Published {
			first[out[i]] = i
		}
	}
	for i, e := range eps {
		if first[out[i]] != i {
			out[i] = c.id("episode", out[i]+"\x00"+strconv.FormatInt(e.Published, 10))
		}
	}
	return out
}

// stepsTo says how many friends a source was passed along by, if we know.
func (c *catalog) stepsTo(source string) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.view == nil {
		return 0, false
	}
	steps, ok := c.view.steps[source]
	return steps, ok
}

// byAvailability puts sources we can reach first: our own, then the nearest,
// as every friend in between makes it slower and may go offline.
func (n *Node) byAvailability(sources []string) []string {
	n.mu.Lock()
	up := maps.Clone(n.online)
	n.mu.Unlock()
	rank := func(s string) int {
		switch friend, _, _ := strings.Cut(s, "/"); {
		case friend == "":
			return 0
		case up[friend]:
			// Those we only found by searching are at most one step away.
			steps, ok := n.catalog.stepsTo(s)
			if !ok {
				steps = 1
			}
			return 1 + steps
		}
		return maxSteps + 2
	}
	sources = slices.Clone(sources[:min(len(sources), 50)])
	ranks := map[string]int{}
	for _, s := range sources {
		ranks[s] = rank(s)
	}
	slices.SortStableFunc(sources, func(a, b string) int { return ranks[a] - ranks[b] })
	return sources
}

// openItemFrom gets an item's details from one source.
var errDistrusted = errors.New("this source failed a moment ago")

func (n *Node) openItemFrom(ctx context.Context, it *item, source string) (*openItem, error) {
	c := &n.catalog
	k := it.ID + "/" + source
	c.mu.Lock()
	o := c.details[k]
	bad := o != nil && time.Now().Before(o.bad)
	c.mu.Unlock()
	if bad {
		return nil, errDistrusted
	}
	if o != nil && time.Since(o.at) < listLifetime {
		return o, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	name, id, _ := strings.Cut(source, "/")
	d, err := n.detailsFrom(ctx, name, id)
	if err != nil {
		return nil, err
	}
	if len(d.Files) == 0 {
		return nil, errNotFound
	}
	o = &openItem{item: cmp.Or(it.whole, it), Details: d, source: source, files: map[string]BookFile{}, inos: map[string]string{}, at: time.Now(),
		episodeIDs: c.episodeIDs(it, d.Episodes)}
	for _, f := range d.Files {
		ino := c.fileID(it, f)
		o.files[ino], o.inos[f.ID] = f, ino
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.details) >= 300 {
		clear(c.details)
	}
	c.details[k] = o
	return o, nil
}

// retrust makes us ask a source for an item's details again.
func (c *catalog) retrust(it *item, source string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.details, it.ID+"/"+source)
}

// distrust makes other sources get a chance after one has failed.
func (c *catalog) distrust(it *item, source string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if o := c.details[it.ID+"/"+source]; o != nil {
		o.bad = time.Now().Add(20 * time.Second)
	}
}

// OpenItem gets an item's details from the best source that answers, and that
// has the audio if anyone does.
func (n *Node) OpenItem(ctx context.Context, it *item) (*openItem, error) {
	if !it.Podcast && it.Seconds > 0 {
		o, err := n.openWhere(ctx, it, func(o *openItem) bool { return len(o.tracks()) > 0 })
		if !errors.Is(err, errNotFound) {
			return o, err
		}
	}
	return n.openWhere(ctx, it, func(*openItem) bool { return true })
}

// openWhere gets an item's details from the best source that ok accepts.
func (n *Node) openWhere(ctx context.Context, it *item, ok func(*openItem) bool) (*openItem, error) {
	o, err := n.openKnown(ctx, it, ok)
	c := &n.catalog
	c.mu.Lock()
	searched := c.found[it.ID] == it || it.length > 0 // someone may have it with closed stacks
	c.mu.Unlock()
	if !searched || !errors.Is(err, errUnavailable) {
		return o, err
	}
	// Friends forget what they called a book that only a search found.
	if again := n.searchFor(ctx, it.ID, &it.Book, it.length > 0 || errors.Is(err, errNotFound)); again != nil {
		return n.openKnown(ctx, again.recording(it.length), ok)
	}
	return nil, err
}

// openKnown does that without searching. If some sources don't answer and ok
// accepts none of the others, the error is both errNotFound and errUnavailable.
func (n *Node) openKnown(ctx context.Context, it *item, ok func(*openItem) bool) (*openItem, error) {
	var refused, failed error
	sources := n.byAvailability(it.sources)
	if len(it.other) > 0 { // rather open what we said it is
		near := n.withinReach(sources)
		slices.SortStableFunc(sources, func(a, b string) int {
			rank := func(s string) int {
				if !slices.Contains(near, s) {
					return 2
				}
				if it.other[s] > 0 {
					return 1
				}
				return 0
			}
			return rank(a) - rank(b)
		})
	}
	last := len(sources)
	for i := 0; i < len(sources); i++ {
		s := sources[i]
		if i >= last {
			n.catalog.retrust(it, s)
		}
		o, oerr := n.openItemFrom(ctx, it, s)
		if errors.Is(oerr, errDistrusted) && i < last {
			sources = append(sources, s) // in case nobody else can be reached
			continue
		}
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case oerr != nil:
			n.logf("opening %s: %v", it.ID, oerr)
			failed = errUnavailable
		case ok(o):
			return o, nil
		default:
			refused = errNotFound
		}
	}
	if refused == nil {
		return nil, errUnavailable
	}
	return nil, errors.Join(refused, failed)
}

// tracks lists the audio of a book in order.
func (o *openItem) tracks() []BookFile {
	var out []BookFile
	for _, f := range o.Files {
		if f.Track > 0 {
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(a, b BookFile) int { return a.Track - b.Track })
	return out
}

func (o *openItem) ebook() (BookFile, bool) {
	for _, t := range ebookTypes {
		for _, f := range o.Files {
			if fileType(f.Name) == t {
				return f, true
			}
		}
	}
	return BookFile{}, false
}

func (n *Node) episode(o *openItem, id string) (Episode, bool) {
	if i := slices.Index(o.episodeIDs, id); i >= 0 {
		return o.Episodes[i], true
	}
	return Episode{}, false
}

// ---- Covers ----

// coverCache keeps recent covers, up to a total size.
type coverCache struct {
	mu      sync.Mutex
	covers  map[string]cachedCover
	size    int
	loading map[string]chan struct{}
}

type cachedCover struct {
	cover // empty if there is none
	at    time.Time
}

const maxCovers = 48 << 20

func (n *Node) Cover(ctx context.Context, it *item) (cover, error) {
	c := &n.catalog.covers
	c.mu.Lock()
	for {
		if got, ok := c.covers[it.ID]; ok && (got.data != nil || time.Since(got.at) < listLifetime) {
			c.mu.Unlock()
			if got.data == nil {
				return cover{}, errNotFound
			}
			return got.cover, nil
		}
		wait := c.loading[it.ID]
		if wait == nil {
			break
		}
		c.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return cover{}, ctx.Err()
		}
		c.mu.Lock()
	}
	if c.loading == nil {
		c.covers, c.loading = map[string]cachedCover{}, map[string]chan struct{}{}
	}
	done := make(chan struct{})
	c.loading[it.ID] = done
	c.mu.Unlock()

	var got cover
	err := errNotFound
	for _, s := range n.byAvailability(it.sources) {
		name, id, _ := strings.Cut(s, "/")
		if got, err = n.coverFrom(ctx, name, id); err == nil || ctx.Err() != nil {
			break
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.loading, it.ID)
	close(done)
	if err != nil && !errors.Is(err, errNotFound) {
		return cover{}, err
	}
	for k, old := range c.covers { // any will do
		if c.size+len(got.data) <= maxCovers && len(c.covers) < 5000 {
			break
		}
		c.size -= len(old.data)
		delete(c.covers, k)
	}
	c.size += len(got.data) - len(c.covers[it.ID].data)
	c.covers[it.ID] = cachedCover{got, time.Now()}
	return got, err
}

// compareNumbers sorts positions in a series, which may be like "2", "10" or
// "1.5". Books without one come last.
func compareNumbers(a, b string) int {
	x, xerr := strconv.ParseFloat(a, 64)
	y, yerr := strconv.ParseFloat(b, 64)
	switch {
	case xerr == nil && yerr == nil:
		return cmp.Compare(x, y)
	case xerr == nil:
		return -1
	case yerr == nil:
		return 1
	}
	return strings.Compare(a, b)
}
