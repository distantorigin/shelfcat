package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---- Reading a book from a friend ----

// source is a book on a friend's server that we know how to fetch.
type source struct {
	n     *Node
	name  string // the friend, or "" for our own library
	id    string
	files []BookFile
}

var errUnavailable = errors.New("nobody who has this can be reached right now")

// open finds the first source of b that is reachable, trying friends who seem to
// be online first. The ebook and the audiobook can both be sources of one book.
func (n *Node) open(ctx context.Context, b Book, sources []string) (*source, error) {
	for _, s := range n.byAvailability(sources) {
		name, id, _ := strings.Cut(s, "/")
		tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		d, err := n.detailsFrom(tctx, name, id)
		cancel()
		if err == nil && b.Seconds > 0 && !slices.ContainsFunc(d.Files, func(f BookFile) bool { return audioTypes[fileType(f.Name)] != "" }) {
			err = errors.New("no audio")
		}
		if err == nil && !b.Podcast && !sameLength(d.seconds(), b.Seconds) {
			err = errors.New("another recording")
		}
		if err == nil && len(d.Files) > 0 {
			return &source{n, name, id, d.Files}, nil
		}
		n.logf("opening from %s: %v", name, err)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, errUnavailable
}

func (s *source) size() (total int64) {
	for _, f := range s.files {
		total += f.Size
	}
	return total
}

// file reads one file, picking up where it left off if the connection drops.
func (s *source) file(ctx context.Context, f BookFile) io.ReadCloser {
	return &resumer{ctx: ctx, s: s, f: f}
}

type resumer struct {
	ctx   context.Context
	s     *source
	f     BookFile
	at    int64
	body  io.ReadCloser
	stop  context.CancelFunc // ends the current connection
	stall *time.Timer        // calls stop if nothing arrives for a while
	fails int                // in a row, without receiving anything
	link  *directLink        // to whoever has it, if there is or will be one
	near  bool               // whether body comes through it
	last  time.Time          // when something last arrived
	idle  bool               // nobody read from body for a while

	failed bool // gave up, for a reason on the friend's side
}

const (
	maxFails   = 6
	stallAfter = 30 * time.Second
)

func (r *resumer) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.idle = r.idle || !r.last.IsZero() && time.Since(r.last) > pausedFor/2
	for {
		if r.at == r.f.Size {
			return 0, io.EOF
		}
		var err error
		if r.body != nil && !r.near && r.link != nil && r.link.ready.Load() != nil && r.f.Size-r.at > worthMoving {
			r.Close() // carry on directly
		}
		if r.body == nil {
			err = r.connect()
		}
		if err == nil {
			limit := stallAfter
			if r.near {
				limit = nearStall // there's another way to get it
			}
			r.stall.Reset(limit)
			var got int
			got, err = r.body.Read(p[:min(int64(len(p)), r.f.Size-r.at)])
			r.stall.Stop() // whoever is reading may take their time
			if got > 0 {
				r.at += int64(got)
				r.fails, r.last = 0, time.Now()
				if r.near {
					r.link.touch()
				}
				return got, nil // any error will come up again on the next read
			}
			if err == nil {
				continue
			}
		}
		r.Close()
		if r.ctx.Err() != nil {
			return 0, r.ctx.Err()
		}
		if r.near && r.idle {
			r.idle = false // they only stopped waiting for us (see stream)
			continue
		}
		if r.near {
			r.link.fail()
		}
		r.fails++
		if r.fails >= maxFails || errors.Is(err, errNotFound) {
			r.failed = true
			return 0, fmt.Errorf("the connection was lost: %w", err)
		}
		select {
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		case <-time.After(time.Duration(r.fails) * time.Second):
		}
	}
}

func (r *resumer) connect() error {
	ctx, cancel := context.WithCancel(r.ctx)
	r.stop, r.stall = cancel, time.AfterFunc(stallAfter, cancel)
	want, byteRange := http.StatusOK, ""
	if r.at > 0 {
		want, byteRange = http.StatusPartialContent, fmt.Sprintf("bytes=%d-", r.at)
	}
	var res *http.Response
	r.link, r.near, r.idle = r.s.n.directTo(r.s.name+"/"+r.s.id), false, false
	if r.link != nil && r.link.ready.Load() != nil {
		var err error
		if res, err = r.link.open(ctx, r.f.ID, byteRange); err == nil {
			r.near = true
		} else if ctx.Err() == nil {
			r.s.n.logf("the direct connection stopped working: %v", err)
			r.link.fail()
		}
	}
	var err error
	if !r.near {
		res, err = r.s.n.openFrom(ctx, r.s.name, r.s.id, r.f.ID, byteRange)
	}
	if err != nil {
		return err
	}
	ok := res.StatusCode == want
	if ok && r.at > 0 {
		ok = res.Header.Get("Content-Range") == fmt.Sprintf("bytes %d-%d/%d", r.at, r.f.Size-1, r.f.Size)
	} else if ok {
		ok = res.ContentLength == r.f.Size
	}
	if !ok {
		res.Body.Close()
		return fmt.Errorf("unexpected reply %s", res.Status)
	}
	r.body = res.Body
	return nil
}

// Seek makes a resumer usable for serving parts of a file.
func (r *resumer) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += r.at
	case io.SeekEnd:
		offset += r.f.Size
	}
	if offset < 0 || offset > r.f.Size {
		return 0, errors.New("seek outside the file")
	}
	if offset != r.at {
		r.Close()
		r.at = offset
	}
	return offset, nil
}

func (r *resumer) Close() error {
	if r.stop != nil {
		r.stall.Stop()
		r.stop()
		r.stop = nil
	}
	if r.body != nil {
		r.body.Close()
		r.body = nil
	}
	return nil
}

// ---- Transfers into our own library ----

// Wanted is a book we've asked for. It's saved, so that a restart doesn't
// lose it.
type Wanted struct {
	Ref     string
	Book    Book
	Sources []string
}

// Transfer is a book on its way to our Audiobookshelf.
type Transfer struct {
	Wanted
	total, done atomic.Int64
	from, bad   string // the last source, and the last that failed, only for run
	ctx         context.Context
	cancel      context.CancelFunc
	over        chan struct{} // closed when run is

	mu    sync.Mutex
	state transferState
	err   error
}

type transferState int

const (
	queued transferState = iota
	waiting
	copying
	finished
	failed
	cancelled
)

func (t *Transfer) set(s transferState, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.state, t.err = s, err
}

func (t *Transfer) get() (transferState, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state, t.err
}

// Status describes the transfer in words.
func (t *Transfer) Status() string {
	state, err := t.get()
	switch state {
	case queued:
		return "Waiting its turn"
	case waiting:
		if errors.Is(err, errAway) || errors.Is(err, errSaving) {
			return "Waiting for your Audiobookshelf server"
		}
		return "Waiting for someone who has it to come online"
	case finished:
		return "Added to your library"
	case failed:
		return "Failed: " + err.Error()
	case cancelled:
		return "Cancelled"
	}
	percent := t.Percent()
	if percent == 100 {
		return "Saving to your library"
	}
	return fmt.Sprintf("%d%% of %s", percent, sizeText(t.total.Load()))
}

// Stage is one word for how far it's got, for the page and its script.
func (t *Transfer) Stage() string {
	state, _ := t.get()
	if state == copying && t.Percent() == 100 {
		return "saving"
	}
	return [...]string{queued: "queued", waiting: "waiting", copying: "copying", finished: "finished", failed: "failed", cancelled: "cancelled"}[state]
}

// Percent is how much of it has been copied. It's 100 only once all of it has.
func (t *Transfer) Percent() int64 {
	return min(100, 100*t.done.Load()/max(t.total.Load(), 1))
}

func (t *Transfer) Active() bool {
	state, _ := t.get()
	return state < finished
}

func (t *Transfer) CanRetry() bool {
	state, _ := t.get()
	return state == failed || state == cancelled
}

var errQueued = errors.New("already on its way")

// StartTransfer queues a book. Asking for one that's already on its way does
// nothing.
func (n *Node) StartTransfer(b Book, sources []string) error {
	st := n.state()
	if st.Server == nil {
		return errNoLibrary
	}
	if len(sources) == 0 || b.Title == "" {
		return errNotFound
	}
	w := Wanted{Ref: rand.Text(), Book: b, Sources: sources}
	err := n.update(func(st *State) error {
		st.Queue = slices.DeleteFunc(st.Queue, n.hasEnded)
		if slices.ContainsFunc(st.Queue, func(o Wanted) bool {
			return o.Book.key() == b.key() && (b.Podcast || sameLength(o.Book.Seconds, b.Seconds))
		}) {
			return errQueued
		}
		st.Queue = append(st.Queue, w)
		return nil
	})
	if errors.Is(err, errQueued) {
		return nil
	}
	if err != nil {
		return err
	}
	n.launch(w)
	return nil
}

// hasEnded reports whether something in the queue shouldn't be there, because we
// couldn't save that it ended. The caller holds n.mu.
func (n *Node) hasEnded(w Wanted) bool {
	return slices.ContainsFunc(n.transfers, func(t *Transfer) bool { return t.Ref == w.Ref && !t.Active() })
}

func (n *Node) resumeTransfers() {
	queue := n.state().Queue
	old, _ := os.ReadDir(n.incoming())
	for _, e := range old {
		if !slices.ContainsFunc(queue, func(w Wanted) bool { return w.Ref == e.Name() }) {
			n.forgetFiles(e.Name())
		}
	}
	for _, w := range queue {
		n.launch(w)
	}
}

func (n *Node) launch(w Wanted) {
	t := &Transfer{Wanted: w}
	t.ctx, t.cancel = context.WithCancel(n.ctx)
	t.over = make(chan struct{})
	n.mu.Lock()
	n.transfers = append([]*Transfer{t}, n.transfers...)
	n.mu.Unlock()
	go n.run(t)
}

// Transfers lists transfers, newest first.
func (n *Node) Transfers() []*Transfer {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.transfers)
}

func (n *Node) transfer(ref string) *Transfer {
	for _, t := range n.Transfers() {
		if t.Ref == ref {
			return t
		}
	}
	return nil
}

func (n *Node) CancelTransfer(ref string) {
	if t := n.transfer(ref); t != nil && t.Active() {
		t.cancel()
	}
}

func (n *Node) RetryTransfer(ref string) error {
	t := n.transfer(ref)
	if t == nil || !t.CanRetry() {
		return nil
	}
	if err := n.StartTransfer(t.Book, t.Sources); err != nil {
		return err
	}
	n.drop(func(o *Transfer) bool { return o == t })
	return nil
}

// ClearTransfers forgets everything that has ended.
func (n *Node) ClearTransfers() {
	if slices.ContainsFunc(n.state().Queue, func(w Wanted) bool { t := n.transfer(w.Ref); return t != nil && !t.Active() }) {
		if err := n.update(func(st *State) error { st.Queue = slices.DeleteFunc(st.Queue, n.hasEnded); return nil }); err != nil {
			n.logf("saving the queue: %v", err)
			return // or they couldn't be asked for again
		}
	}
	n.drop(func(t *Transfer) bool { return !t.Active() })
}

func (n *Node) drop(which func(*Transfer) bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.transfers = slices.DeleteFunc(slices.Clone(n.transfers), which)
}

const (
	retryTransfer = time.Minute
	maxRestarts   = 5 // times to start a book over
)

func (n *Node) run(t *Transfer) {
	defer close(t.over)
	defer t.cancel()
	end := func(s transferState, err error) {
		if n.ctx.Err() != nil {
			return // Shelfcat is closing: stay in the queue for next time
		}
		n.logf("transfer of %q ended: %d %v", t.Book.Title, s, err)
		if s == finished {
			n.added.Store(time.Now().UnixMilli())
		}
		n.forgetFiles(t.Ref) // first, as saving fails if the disk is full
		if uerr := n.update(func(st *State) error {
			st.Queue = slices.DeleteFunc(st.Queue, func(w Wanted) bool { return w.Ref == t.Ref })
			return nil
		}); uerr != nil {
			n.logf("saving the queue: %v", uerr)
		}
		t.set(s, err)
	}
	restarts, best := 0, map[string]int64{} // the most we've had, by source
	for {
		n.mu.Lock()
		arrived := n.arrived // taken before trying, so an arrival isn't missed
		n.mu.Unlock()
		var err error
		select {
		case <-t.ctx.Done():
			err = t.ctx.Err()
		case n.slots <- struct{}{}:
			err = n.attempt(t)
			<-n.slots
		}
		if here := t.done.Load(); here > best[t.from] {
			restarts, best[t.from] = 0, here // it's getting somewhere
		}
		var fromFriend errSource
		switch {
		case err == nil:
			end(finished, nil)
			return
		case t.ctx.Err() != nil:
			end(cancelled, nil)
			return
		case errors.As(err, &fromFriend):
			if restarts++; restarts >= maxRestarts {
				if t.done.Load() == 0 {
					end(failed, errors.New("whoever has this can't send it at the moment"))
				} else {
					end(failed, errors.New("the connection kept dropping"))
				}
				return
			}
		case errors.Is(err, errAway), errors.Is(err, errSaving):
			if t.done.Load() > 0 { // it was the upload that failed
				restarts++
			}
			if restarts >= maxRestarts {
				end(failed, err)
				return
			}
		case !errors.Is(err, errUnavailable):
			end(failed, err)
			return
		}
		n.logf("transfer of %q will try again: %v", t.Book.Title, err)
		t.set(waiting, err)
		select {
		case <-t.ctx.Done():
		case <-arrived:
		case <-time.After(retryTransfer):
		}
	}
}

// attempt copies the book once, from whoever has it.
func (n *Node) attempt(t *Transfer) error {
	t.done.Store(0)
	// Whoever couldn't send it last time is only asked if nobody else has it.
	others := func(s []string) []string { return slices.DeleteFunc(s, func(s string) bool { return s == t.bad }) }
	src, err := n.open(t.ctx, t.Book, others(n.withinReach(t.Sources)))
	if err != nil {
		// Someone else may have it, or the same friend under a new handle.
		src, err = n.open(t.ctx, t.Book, others(n.findAgain(t.ctx, t.Book)))
	}
	if err != nil && t.bad != "" {
		src, err = n.open(t.ctx, t.Book, n.withinReach([]string{t.bad}))
	}
	if err != nil {
		return err
	}
	t.total.Store(src.size())
	t.set(copying, nil)
	t.from, t.bad = src.name+"/"+src.id, ""
	err = n.lib.Add(t.ctx, t.Book, src.files, arriving{
		dir:  filepath.Join(n.incoming(), t.Ref),
		from: t.from,
		open: func(f BookFile, at int64) io.ReadCloser {
			return &counter{&resumer{ctx: t.ctx, s: src, f: f, at: at}, &t.done}
		},
		got: func(here, total int64) {
			t.done.Store(here)
			t.total.Store(total)
		},
	})
	if errors.As(err, new(errSource)) {
		t.bad = t.from
	}
	return err
}

// incoming is where books are kept until they can be uploaded.
func (n *Node) incoming() string { return filepath.Join(n.dir, "incoming") }

// forgetFiles deletes what has arrived for a transfer.
func (n *Node) forgetFiles(ref string) {
	if err := insist(func() error { return os.RemoveAll(filepath.Join(n.incoming(), ref)) }); err != nil {
		n.logf("deleting files of a transfer: %v", err)
	}
}

// withinReach leaves out friends who are offline. Trying them takes a while, and
// books that are waiting for them would hold up all the others.
func (n *Node) withinReach(sources []string) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(sources), func(s string) bool {
		name, _, _ := strings.Cut(s, "/")
		return !isOwn(s) && !n.online[name]
	})
}

func (n *Node) findAgain(ctx context.Context, b Book) []string {
	for _, r := range n.SearchAll(ctx, titleQuery(b)).Results {
		if r.key() == b.key() {
			return slices.AppendSeq(r.Sources, maps.Keys(r.other)) // open looks for the right recording
		}
	}
	return nil
}

// ---- Adding books that people keep listening to ----

type keepChoice struct {
	Minutes int
	Name    string
}

// keepChoices are how long that can take.
var keepChoices = []keepChoice{{0, "Never"}, {30, "30 minutes"}, {60, "1 hour"}, {2 * 60, "2 hours"}, {6 * 60, "6 hours"}}

// keepLiked adds a book to our own library once someone has listened to it for
// long enough, if that's turned on. It does so once for each listener, so a
// book that's cancelled or deleted later doesn't come back. Podcasts are left
// out, because adding one copies every episode.
func (n *Node) keepLiked(login string, it *item) {
	st := n.state()
	if st.KeepAfter <= 0 || st.Server == nil || it.Podcast {
		return
	}
	kept := func(from, to bool) (changed bool) {
		n.places.change(login, func(r *Listener) {
			h := r.Books[it.ID]
			if changed = h.Seconds >= float64(st.KeepAfter*60) && h.Kept == from; changed {
				h.Kept = to
				r.Books[it.ID] = h
			}
		})
		return changed
	}
	if !kept(false, true) {
		return
	}
	go func() {
		// Ask our library itself, or a book could be added twice.
		own, err := n.lib.Search(n.ctx, titleQuery(it.Book))
		if err == nil {
			if now := n.View(n.ctx).byID[it.ID]; now.covers(&it.Book) {
				it = now // people who have it may have changed since
			}
			if it.mine() || slices.ContainsFunc(own, func(b Book) bool { return b.hasAudio() && itemKey(&b) == itemKey(&it.Book) }) {
				return
			}
			b := it.Book
			if p, ok := n.places.get(login, it.ID, ""); ok && p.Duration > 0 {
				b.Seconds = p.Duration // the recording they listened to
			}
			err = n.StartTransfer(b, slices.DeleteFunc(slices.Clone(it.sources), isOwn))
		}
		if err != nil {
			n.logf("adding %q after listening to it: %v", it.Title, err)
			kept(true, false) // try again when they listen some more
		}
	}()
}

// titleQuery makes a search that finds a book we know of.
func titleQuery(b Book) string {
	q := normal(b.Title + " " + b.Author)
	for len(q) > maxQuery {
		i := strings.LastIndexByte(q, ' ')
		if i < 0 {
			return ""
		}
		q = q[:i]
	}
	return q
}

type counter struct {
	io.ReadCloser
	n *atomic.Int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func sizeText(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MB", max(1, (n+1<<19)>>20))
}
