package main

import (
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// ---- Lists of books, and passing them along ----

// Friends give each other lists of their books. In the list for a friend, we
// include what our other friends let us pass along, which includes what
// theirs do, and so on. That's how a book gets to people any number of steps
// away. Each step only knows the next: whoever plays the book asks their own
// friend for it, who asks theirs, until it reaches the owner.
//
// Friends often know each other, so lists go round in circles. Each book
// keeps count of its steps, and only the nearest copy is passed along, so
// circles settle down. When a book disappears, the steps in a circle count up
// until the limit, and then it's gone.
const maxSteps = 20

// onwardList is what one friend lets us pass along.
type onwardList struct {
	via   *Friend
	books []Book
	keys  []string // of the books
	made  string   // changes when the books do
}

// firstList is how long a friend's first list can take before we carry on as if
// it were empty.
const firstList = time.Minute

var errListsLoading = errors.New("lists to pass along are still loading")

// onward gets what we can pass along to someone, and the names they would
// have for it all. It waits, but not for long, for lists we don't have yet,
// and says whether it got them all.
func (n *Node) onward(ctx context.Context, someone *Friend) (out []onwardList, complete bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c := &n.catalog
	friends := slices.DeleteFunc(n.friendsOnline(), func(f *Friend) bool { return f.Theirs == someone.Theirs })
	n.loadLists(ctx, c.onward, friends, sharedPath)
	c.mu.Lock()
	defer c.mu.Unlock()
	complete = n.checkedAll()
	for _, f := range friends {
		switch l := c.onward[f.Name]; {
		case l == nil: // removed while we waited
		// Friends who all know each other wait for each other's lists, so
		// someone has to go first.
		case l.version == 0 && time.Since(l.began) < firstList:
			complete = false
		case len(l.books) > 0:
			out = append(out, onwardList{f, l.books, l.keys, fmt.Sprintf("%s %p %d", f.Theirs, l, l.version)})
		}
	}
	return out, complete
}

func madeFrom(lists []onwardList) string {
	var b strings.Builder
	for _, l := range lists {
		b.WriteString(l.made + "\n")
	}
	return b.String()
}

// serveBooks lists all our books, unless we have closed stacks, for a friend
// who browses instead of searching, and with a wide scope, everything we can pass along to them.
func (n *Node) serveBooks(w http.ResponseWriter, r *http.Request) {
	n.replyBooks(w, r, true, r.FormValue("scope") == scopeWide && !n.state().NearOnly)
}

// serveShared lists what a friend may pass along to theirs: our own books if
// we share that far, and what others let us pass along. It's separate from
// serveBooks so that versions that don't know about it refuse.
func (n *Node) serveShared(w http.ResponseWriter, r *http.Request) {
	n.replyBooks(w, r, false, !n.state().NearOnly)
}

func (n *Node) replyBooks(w http.ResponseWriter, r *http.Request, direct, wide bool) {
	friend := friendOf(r)
	own := target{wide: !direct}
	var idx *index
	err := errNoLibrary
	if st := n.state(); !st.ClosedStacks && (direct || st.ShareWide) {
		idx, err = n.lib.known(r.Context())
	}
	var lists []onwardList
	complete := true
	if wide {
		lists, complete = n.onward(r.Context(), friend)
	}
	if err != nil && len(lists) == 0 {
		if !complete {
			err = errListsLoading
		}
		n.replyJSON(w, nil, err)
		return
	}
	complete = complete && (err == nil || errors.Is(err, errNoLibrary))

	// Making a big list takes a while, so remember what the last one was.
	made := madeFrom(lists)
	if idx != nil {
		made += idx.tag()
	}
	k := fmt.Sprint(friend.Theirs, direct, wide)
	n.catalog.mu.Lock()
	last := n.catalog.sent[k]
	n.catalog.mu.Unlock()
	var books []Book
	if last.made != made {
		books = n.listFor(friend, own, idx, lists)
		last = sentList{made, listTag(books)}
		n.catalog.mu.Lock()
		n.catalog.sent[k] = last
		n.catalog.mu.Unlock()
	}
	if complete {
		w.Header().Set("ETag", last.tag)
		if r.Header.Get("If-None-Match") == last.tag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	} else {
		w.Header().Set("Retry-After", "60") // for the rest
	}
	if books == nil {
		books = n.listFor(friend, own, idx, lists)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Encoding", "gzip")
	z := gzip.NewWriter(w)
	defer z.Close()
	json.NewEncoder(z).Encode(books)
}

type sentList struct{ made, tag string }

func listTag(books []Book) string {
	h := sha256.New()
	json.NewEncoder(h).Encode(books)
	return `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
}

// listFor makes the list for a friend. The same books always give the same
// list, or lists going round in circles would never stop changing.
func (n *Node) listFor(friend *Friend, own target, idx *index, lists []onwardList) []Book {
	out, have := []Book{}, map[string]bool{}
	if idx != nil {
		for _, b := range idx.books {
			own.id = b.ID
			b.ID, b.Steps = n.handles.name(friend.Theirs, own), 0
			out = append(out, b)
			if len(lists) > 0 {
				have[b.key()] = true
			}
		}
	}
	type found struct {
		list, book int
	}
	var all []found
	for i, l := range lists {
		for j := range l.books {
			if l.books[j].Steps+1 < maxSteps {
				all = append(all, found{i, j})
			}
		}
	}
	slices.SortStableFunc(all, func(a, b found) int {
		return cmp.Compare(lists[a.list].books[a.book].Steps, lists[b.list].books[b.book].Steps)
	})
	for _, f := range all {
		l := lists[f.list]
		if have[l.keys[f.book]] || len(out) >= maxList {
			continue
		}
		have[l.keys[f.book]] = true
		b := l.books[f.book]
		b.ID = n.handles.name(friend.Theirs, target{via: l.via.Theirs, id: b.ID})
		b.Steps++
		out = append(out, b)
	}
	// Mixed together, like search results.
	slices.SortFunc(out, func(a, b Book) int {
		return cmp.Or(strings.Compare(a.Title, b.Title), strings.Compare(a.ID, b.ID))
	})
	return out
}

// booksOf gets one of a friend's lists. If it hasn't changed since tag was
// current, it returns errNotModified. partial means that there's more to come.
func (n *Node) booksOf(ctx context.Context, name, path, tag string) (books []Book, newTag string, partial bool, err error) {
	h := http.Header{}
	if tag != "" {
		h.Set("If-None-Match", tag)
	}
	res, err := n.ask(ctx, name, path, h)
	if errors.Is(err, errNotFound) {
		return nil, "", false, nil // they aren't sharing anything
	}
	if err != nil {
		return nil, "", false, err
	}
	defer res.Body.Close()
	z, err := gzip.NewReader(res.Body)
	if err != nil {
		return nil, "", false, fmt.Errorf("list of books: %w", err)
	}
	books, err = decodeBooks(io.LimitReader(z, maxListBytes), maxList)
	if err != nil {
		return nil, "", false, fmt.Errorf("list of books: %w", err)
	}
	return books, shorten(res.Header.Get("ETag"), 100), res.Header.Get("Retry-After") != "", nil
}
