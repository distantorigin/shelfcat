package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Everyone who logs in with an app has their place kept here, on the Shelfcat
// they connect to. Friends whose books they play don't store any of it.

// Progress is how far someone is in a book or a podcast episode.
type Progress struct {
	Item     string // the ID apps use
	Episode  string `json:",omitempty"`
	Book     Book   // to find the book again, and to show it while nobody has it
	EpTitle  string `json:",omitempty"`
	Duration float64
	Current  float64
	Part     float64 // 0 to 1
	Finished bool    `json:",omitempty"`
	Hidden   bool    `json:",omitempty"` // from "Continue listening"

	EbookAt   any     `json:",omitempty"`
	EbookPart float64 `json:",omitempty"`

	Updated, Started int64 // Unix milliseconds
	Ended            int64 `json:",omitempty"`

	// The value of Updated when our own Audiobookshelf last had the same
	// place, and the ID it has there. If it's gone from there and hasn't
	// moved here since, someone discarded it there.
	Synced   int64  `json:",omitempty"`
	SyncedAs string `json:",omitempty"`
	There    int64  `json:",omitempty"` // when it changed, according to Audiobookshelf
	// Apart means that ours is another recording, so discarding this place
	// leaves the one there alone.
	Apart bool `json:",omitempty"`
}

func progressKey(item, episode string) string {
	if episode == "" {
		return item
	}
	return item + "-" + episode
}

type Bookmark struct {
	LibraryItemID string  `json:"libraryItemId"`
	Title         string  `json:"title"`
	Time          float64 `json:"time"`
	CreatedAt     int64   `json:"createdAt"`
}

// Listener is what we remember about one login.
type Listener struct {
	Progress  map[string]*Progress
	Bookmarks []Bookmark
	Days      map[string]float64 // seconds listened, by date
	Books     map[string]heard   // and by item
	Dropped   map[string]int64   `json:",omitempty"` // when places were discarded, by key
	Undone    map[string]int64   `json:",omitempty"` // Progress.There of those places, if our own Audiobookshelf had them
	Offline   []heard            // recent sessions reported by apps that were offline
	Sessions  []*sitting         `json:",omitempty"` // the latest, oldest first
}

// sitting is one time that someone listened to something.
type sitting struct {
	ID               string
	Item             string
	Episode, EpTitle string `json:",omitempty"`
	Book             Book
	Player           string `json:",omitempty"`
	Duration         float64
	From, To         float64 // places in the book
	Seconds          float64 // listened, in real time
	Started, Updated int64   // Unix milliseconds
}

const maxSittings = 300 // for each login

type heard struct {
	ID, Title, Author string
	Seconds           float64
	Kept              bool `json:",omitempty"` // we've seen to it being in our own library
	Rest              bool `json:",omitempty"` // the app only sends what it hadn't reported while streaming
}

// listeners is saved to listening.json.
type listeners struct {
	dir    string
	saving sync.Mutex

	mu    sync.Mutex
	by    map[string]*Listener // by login ID
	dirty bool
	moved bool // since the last sync with our own Audiobookshelf
}

func loadListeners(dir string) (*listeners, error) {
	l := &listeners{dir: dir, by: map[string]*Listener{}}
	b, err := readFile(filepath.Join(dir, "listening.json"))
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &l.by)
	}
	if err != nil {
		return nil, errors.New("reading saved places: " + err.Error())
	}
	return l, nil
}

func (l *listeners) save() error {
	l.saving.Lock() // or an older version could be written last
	defer l.saving.Unlock()
	l.mu.Lock()
	if !l.dirty {
		l.mu.Unlock()
		return nil
	}
	b, err := json.Marshal(l.by)
	l.dirty = false
	l.mu.Unlock()
	if err == nil {
		err = writeJSON(l.dir, "listening.json", json.RawMessage(b))
	}
	if err != nil {
		l.mu.Lock()
		l.dirty = true
		l.mu.Unlock()
	}
	return err
}

// with runs fn on a login's record, with everything locked.
func (l *listeners) with(login string, fn func(*Listener)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.by[login]
	if r == nil {
		r = &Listener{}
		l.by[login] = r
	}
	if r.Progress == nil {
		r.Progress = map[string]*Progress{}
	}
	if r.Days == nil {
		r.Days = map[string]float64{}
	}
	if r.Books == nil {
		r.Books = map[string]heard{}
	}
	if r.Dropped == nil {
		r.Dropped = map[string]int64{}
	}
	if r.Undone == nil {
		r.Undone = map[string]int64{}
	}
	fn(r)
}

func (l *listeners) change(login string, fn func(*Listener)) {
	l.with(login, func(r *Listener) {
		fn(r)
		l.dirty, l.moved = true, true
	})
}

func (l *listeners) forget(login string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.by, login)
	l.dirty = true
}

// all returns a copy of someone's progress, latest first.
func (l *listeners) all(login string) []Progress {
	out := []Progress{}
	l.with(login, func(r *Listener) {
		for _, p := range r.Progress {
			out = append(out, *p)
		}
	})
	slices.SortFunc(out, func(a, b Progress) int { return cmp.Compare(b.Updated, a.Updated) })
	return out
}

func (l *listeners) get(login, item, episode string) (p Progress, ok bool) {
	l.with(login, func(r *Listener) {
		if q := r.Progress[progressKey(item, episode)]; q != nil {
			p, ok = *q, true
		}
	})
	return p, ok
}

// progressUpdate is what apps send. Fields that are left out don't change.
type progressUpdate struct {
	LibraryItemID, EpisodeID  string
	Duration, CurrentTime     *float64
	Progress, EbookProgress   *float64
	IsFinished                *bool
	HideFromContinueListening *bool
	EbookLocation             any
	LastUpdate                millis
	StartedAt, FinishedAt     millis
}

// millis is a time in Unix milliseconds. The iPhone app sends fractions.
type millis int64

func (m *millis) UnmarshalJSON(b []byte) error {
	var f float64
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	*m = millis(max(0, min(f, 1e15)))
	return nil
}

const (
	placesEvery = 10 * time.Second
	idleSync    = 30 * time.Minute // it asks Audiobookshelf for the whole library
)

const finishedWithin = 10 // seconds from the end

// apply follows the same rules as Audiobookshelf.
func (p *Progress) apply(u progressUpdate, now int64) {
	if p.Started == 0 {
		p.Started = cmp.Or(int64(u.StartedAt), now)
	}
	if u.Duration != nil && *u.Duration > 0 {
		p.Duration = clampSeconds(*u.Duration)
	}
	before := p.Current
	switch {
	case u.IsFinished != nil && *u.IsFinished && !p.Finished:
		p.Finished, p.Ended = true, cmp.Or(int64(u.FinishedAt), now)
		if u.CurrentTime != nil {
			p.Current = clampSeconds(*u.CurrentTime)
		}
	case u.IsFinished != nil && !*u.IsFinished && p.Finished:
		p.Finished, p.Ended, p.Current = false, 0, 0
	case u.CurrentTime != nil:
		p.Current = clampSeconds(*u.CurrentTime)
		if p.Current != before {
			p.Hidden = false
			nearEnd := p.Duration > 0 && p.Duration-p.Current < finishedWithin
			if nearEnd && !p.Finished {
				p.Finished, p.Ended = true, now
			} else if !nearEnd && u.IsFinished == nil {
				p.Finished, p.Ended = false, 0
			}
		}
	}
	if u.HideFromContinueListening != nil {
		p.Hidden = *u.HideFromContinueListening
	}
	if u.EbookLocation != nil {
		p.EbookAt = u.EbookLocation
	}
	if u.EbookProgress != nil {
		p.EbookPart = max(0, min(*u.EbookProgress, 1))
	}
	switch {
	case p.Finished:
		p.Part = 1
	case p.Duration > 0:
		p.Part = min(p.Current/p.Duration, 1)
	case u.Progress != nil:
		p.Part = max(0, min(*u.Progress, 1))
	}
	p.Updated = now
	if last := int64(u.LastUpdate); last > 0 && last < now {
		p.Updated = last
	}
}

func (p *Progress) started() bool { return p.Current > 0 || p.EbookPart > 0 }

// forApps is a progress record as Audiobookshelf sends it.
func (p *Progress) forApps(login string) obj {
	o := obj{
		"id": progressKey(p.Item, p.Episode), "userId": login, "libraryItemId": p.Item, "episodeId": nil,
		"mediaItemId": cmp.Or(p.Episode, p.Item), "mediaItemType": "book",
		"duration": p.Duration, "progress": p.Part, "currentTime": p.Current, "isFinished": p.Finished,
		"hideFromContinueListening": p.Hidden, "ebookLocation": p.EbookAt, "ebookProgress": p.EbookPart,
		"lastUpdate": p.Updated, "startedAt": p.Started, "finishedAt": nil,
	}
	if p.Episode != "" {
		o["episodeId"], o["mediaItemType"] = p.Episode, "podcastEpisode"
	}
	if p.Ended > 0 {
		o["finishedAt"] = p.Ended
	}
	return o
}

// listened adds to someone's statistics.
func (r *Listener) listened(it *item, seconds float64, at time.Time) {
	seconds = min(clampSeconds(seconds), 24*3600)
	if seconds == 0 {
		return
	}
	r.Days[at.Format(time.DateOnly)] += seconds
	h := r.Books[it.ID]
	r.Books[it.ID] = heard{ID: it.ID, Title: it.Title, Author: it.Author, Seconds: h.Seconds + seconds, Kept: h.Kept}
}

// moved adds to someone's statistics when an app only says what place they've
// got to, as BookPlayer does. Skipping ahead counts as no more than the time
// that went by.
func (r *Listener) moved(it *item, old Progress) {
	now := r.Progress[progressKey(old.Item, old.Episode)]
	if now == nil || slices.ContainsFunc(r.Sessions, func(s *sitting) bool {
		return s.Item == old.Item && s.Episode == old.Episode && s.Updated >= old.Updated
	}) {
		return // the app said how long they listened, too
	}
	passed := float64(now.Updated-old.Updated) / 1000
	r.listened(it, min(now.Current-old.Current, passed), time.UnixMilli(now.Updated))
}

// sat adds to someone's statistics, and to the sitting that now has this ID.
func (r *Listener) sat(it *item, now sitting, seconds float64, at time.Time) {
	r.listened(it, seconds, at)
	i := slices.IndexFunc(r.Sessions, func(s *sitting) bool { return s.ID == now.ID })
	if i < 0 && seconds <= 0 {
		return // opened, but not listened to
	}
	now.Item, now.Book, now.Updated = it.ID, it.Book, at.UnixMilli()
	now.Seconds = max(0, min(clampSeconds(seconds), 24*3600))
	if now.Started <= 0 || now.Started > now.Updated {
		now.Started = now.Updated
	}
	if i >= 0 {
		old := r.Sessions[i]
		now.Seconds += old.Seconds
		now.From, now.Started = old.From, min(old.Started, now.Started)
		if old.Updated > now.Updated {
			now.To, now.Updated = old.To, old.Updated
		}
		r.Sessions = slices.Delete(r.Sessions, i, i+1)
	}
	pos := len(r.Sessions)
	for pos > 0 && r.Sessions[pos-1].Updated > now.Updated {
		pos-- // an app may only now report what it played offline
	}
	r.Sessions = slices.Insert(r.Sessions, pos, &now)
	r.Sessions = r.Sessions[max(0, len(r.Sessions)-maxSittings):]
}

// year sums up a year, as Audiobookshelf does. The time comes from every day,
// but the favourites only from the sittings we still have.
func (r *Listener) year(year int) obj {
	var total, podcasts float64
	months, books := map[int]float64{}, map[string]bool{}
	for day, s := range r.Days {
		if at, err := time.Parse(time.DateOnly, day); err == nil && at.Year() == year {
			total += s
			months[int(at.Month())-1] += s
		}
	}
	authors, narrators := map[string]float64{}, map[string]float64{}
	covers, finishedCovers, sittings := []string{}, []string{}, 0
	for _, s := range r.Sessions {
		if time.UnixMilli(s.Updated).Year() != year {
			continue
		}
		sittings++
		if s.Book.Podcast {
			podcasts += s.Seconds
			continue
		}
		books[s.Item] = true
		for to, names := range map[*map[string]float64]string{&authors: s.Book.Author, &narrators: s.Book.Narrator} {
			for _, name := range strings.Split(names, ", ") {
				if name != "" {
					(*to)[name] += s.Seconds
				}
			}
		}
		if s.Book.Cover && len(covers) < 25 && !slices.Contains(covers, s.Item) {
			covers = append(covers, s.Item)
		}
	}
	finished, longest := 0, obj(nil)
	for _, p := range r.Progress {
		if !p.Finished || p.Book.Podcast || time.UnixMilli(p.Ended).Year() != year {
			continue
		}
		finished++
		if d := math.Round(p.Duration); d > 0 && (longest == nil || d > longest["duration"].(float64)) {
			longest = obj{"id": p.Item, "title": p.Book.Title, "duration": d, "finishedAt": time.UnixMilli(p.Ended).UTC().Format(time.RFC3339)}
		}
		if p.Book.Cover && len(finishedCovers) < 5 {
			finishedCovers = append(finishedCovers, p.Item)
			covers = slices.DeleteFunc(covers, func(id string) bool { return id == p.Item })
		}
	}
	top := func(m map[string]float64) (out []obj) {
		out = []obj{}
		for _, name := range slices.SortedFunc(maps.Keys(m), func(a, b string) int { return cmp.Or(cmp.Compare(m[b], m[a]), strings.Compare(a, b)) }) {
			out = append(out, obj{"name": name, "time": math.Round(m[name])})
		}
		return out[:min(len(out), 3)]
	}
	var narrator, month any
	if t := top(narrators); len(t) > 0 {
		narrator = t[0]
	}
	most := 0.0
	for m, s := range months {
		if s > most {
			most, month = s, obj{"month": m, "time": math.Round(s)}
		}
	}
	var long any
	if longest != nil {
		long = longest
	}
	return obj{
		"totalListeningSessions": sittings, "totalListeningTime": math.Round(total), "totalPodcastListeningTime": math.Round(podcasts),
		"totalBookListeningTime": math.Round(max(0, total-podcasts)), "topAuthors": top(authors), "topGenres": []any{},
		"mostListenedNarrator": narrator, "mostListenedMonth": month, "numBooksFinished": finished, "numBooksListened": len(books),
		"longestAudiobookFinished": long, "booksWithCovers": covers, "finishedBooksWithCovers": finishedCovers,
	}
}

// ---- Keeping in step with our own Audiobookshelf ----

// savePlaces saves places as they change.
func (n *Node) savePlaces(ctx context.Context) {
	t := time.NewTicker(placesEvery)
	defer t.Stop()
	remembered := time.Now() // friends change all the time, so not each time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := n.places.save(); err != nil {
			n.logf("saving places: %v", err)
		}
		if time.Since(remembered) > 5*time.Minute {
			n.saveContacts()
			remembered = time.Now()
		}
	}
}

// keepPlaces keeps someone's place the same here and in our own Audiobookshelf,
// if the user our API key belongs to also has a login here with the same name.
// That's how adding a book to the library carries over where they were.
func (n *Node) keepPlaces(ctx context.Context) {
	t := time.NewTicker(placesEvery)
	defer t.Stop()
	var synced time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if st := n.state(); st.Server == nil || !st.Apps.On {
			continue
		}
		n.places.mu.Lock()
		moved := n.places.moved
		n.places.moved = false
		n.places.mu.Unlock()
		inUse := time.Since(time.UnixMilli(n.apps.used.Load())) < 2*time.Minute
		// It takes a while until our library lists a new book.
		added := time.Since(time.UnixMilli(n.added.Load())) < 10*time.Minute
		if !moved && !inUse && !added && time.Since(synced) < idleSync {
			continue
		}
		if err := n.syncPlaces(ctx); err != nil {
			n.logf("syncing places: %v", err)
			n.places.mu.Lock()
			n.places.moved = n.places.moved || moved
			n.places.mu.Unlock()
			continue
		}
		synced = time.Now()
		n.caughtUp.Store(synced.UnixMilli())
	}
}

// discard forgets a place, and remembers that so that syncing doesn't bring
// it back.
func (r *Listener) discard(key string, now time.Time) {
	if p := r.Progress[key]; p != nil {
		delete(r.Progress, key)
		if p.Apart {
			return
		}
		r.Dropped[key] = now.UnixMilli()
		if delete(r.Undone, key); p.There > 0 {
			r.Undone[key] = p.There
		}
	}
}

// syncPlaces copies whichever place is newer, book by book. Places discarded
// on one side are discarded on the other.
func (n *Node) syncPlaces(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	n.syncing.Lock()
	defer n.syncing.Unlock()
	srv, idx, err := n.lib.index(ctx)
	if err != nil {
		return err
	}
	type absProgress struct {
		ID                       string
		LibraryItemID, EpisodeID string
		Duration, CurrentTime    float64
		EbookProgress            float64
		EbookLocation            any // text or a number, or nothing
		IsFinished               bool
		LastUpdate, StartedAt    int64
		FinishedAt               int64
	}
	fetch := func() (name string, places map[string]absProgress, err error) {
		var me struct {
			Username      string
			MediaProgress []absProgress
		}
		err = srv.getJSON(ctx, "/api/me", &me)
		places = map[string]absProgress{}
		for _, p := range me.MediaProgress {
			if p.EpisodeID == "" {
				places[p.LibraryItemID] = p
			}
		}
		return me.Username, places, err
	}
	name, theirs, err := fetch()
	if err != nil {
		return err
	}
	login := n.state().Apps.byName(name)
	if login == nil {
		return nil
	}

	own := map[string][]Book{} // item ID to our copies
	for _, b := range idx.books {
		if !b.Podcast {
			id := n.catalog.id("item", itemKey(&b))
			own[id] = append(own[id], b)
		}
	}
	type pushed struct {
		id    string
		p     Progress
		there absProgress
	}
	var pushes []pushed
	var pulled []obj
	var drops []string          // IDs of places in Audiobookshelf
	gone := map[string]string{} // items whose place is gone there, and which copy
	n.places.with(login.ID, func(r *Listener) {
		for id, copies := range own {
			// Reading the ebook doesn't change the place in the audiobook, whether
			// that is ours or a friend's.
			here := r.Progress[id]
			fromEbook := here != nil && (!here.Book.hasAudio() || slices.ContainsFunc(copies, func(c Book) bool { return !c.hasAudio() && c.ID == here.SyncedAs }))
			if i := slices.IndexFunc(copies, func(c Book) bool { return c.hasAudio() }); i >= 0 {
				copies = slices.DeleteFunc(copies, func(c Book) bool { return !c.hasAudio() })
			} else if here != nil && here.Duration > 0 {
				here.There = 0 // so that discarding it leaves the ebook's place alone
				continue
			}
			// A place in one recording is the wrong part of the book in another.
			if here != nil {
				if here.Current > 0 && !here.Finished {
					copies = slices.DeleteFunc(copies, func(c Book) bool { return !sameLength(c.Seconds, here.Duration) && c.ID != here.SyncedAs })
				}
				if apart := len(copies) == 0; here.Apart != apart {
					here.Apart, n.places.dirty = apart, true
				}
				if here.Apart {
					continue
				}
			}
			// An audiobook can have its ebook with it. Opening that there gives the
			// book a place at 0, unless it had one.
			onlyRead := func(c Book) bool {
				there := theirs[c.ID]
				read := there.EbookProgress > 0 || there.EbookLocation != nil // the first page is 0
				return c.hasAudio() && read && there.CurrentTime == 0 && there.Duration == 0 && !there.IsFinished &&
					here != nil && here.SyncedAs != c.ID && (here.Current > 0 || here.Finished)
			}
			heard := func(c Book) int64 {
				if onlyRead(c) {
					return 0
				}
				return theirs[c.ID].LastUpdate
			}
			// The copy last listened to, or else the one we synced with. If the place
			// was discarded in the one we synced with, it shouldn't go to another.
			b := copies[0]
			for _, c := range copies {
				last, synced := heard(b), here != nil && here.SyncedAs == c.ID
				if synced && heard(c) == 0 && here.Updated == here.Synced {
					b = c
					break
				}
				if heard(c) > last || last == 0 && synced {
					b = c
				}
			}
			there := theirs[b.ID]
			const slack = 1000 // ms; so rounding doesn't make copies go in circles
			when, dropped := r.Dropped[id]
			again := there.LastUpdate > when+slack && there.LastUpdate != r.Undone[id] // the clock there may be ahead
			if dropped && (here != nil || there.LastUpdate == 0 || again) {
				delete(r.Dropped, id) // done, or it was started again since
				delete(r.Undone, id)
				dropped = false
				n.places.dirty = true
			}
			// Which side is newer. Audiobookshelf's clock may be wrong, and 3.0.1
			// gets times wrong in American time zones, so times are only compared
			// if both sides changed, or if we don't know what changed.
			pull := there.LastUpdate > 0 && (here == nil || there.LastUpdate > here.Updated+slack)
			push := here != nil && here.Updated > there.LastUpdate && (here.Updated != here.Synced || here.SyncedAs != b.ID)
			if here != nil && here.There > 0 && here.SyncedAs == b.ID && there.LastUpdate > 0 {
				ours, others := here.Updated != here.Synced, there.LastUpdate != here.There
				if !ours || !others {
					pull, push = others, ours
				}
			}
			// A place from before we had the audiobook, or knew that it's the same
			// book, may only say that the ebook was opened or finished.
			if fromEbook && b.hasAudio() && here.SyncedAs != b.ID && here.Current == 0 && here.Duration == 0 && (!here.Finished || here.Updated == here.Synced) {
				pull, push = there.LastUpdate > 0, false
			}
			if onlyRead(b) {
				pull, push = false, true
			}
			switch {
			case dropped && !b.hasAudio() && r.Undone[id] == 0:
				// It was the place in a friend's audiobook, not in our ebook.
			case dropped:
				drops = append(drops, there.ID)
			case here != nil && there.LastUpdate == 0 && here.SyncedAs == b.ID && here.Updated == here.Synced:
				gone[id] = b.ID
			case pull:
				p := Progress{Item: id, Book: b}
				if here != nil {
					p = *here
				}
				if p.Current != there.CurrentTime {
					p.Hidden = false // as when it changes here
				}
				p.Duration, p.Current, p.Finished = there.Duration, there.CurrentTime, there.IsFinished
				// It's newer than ours, whatever the clock there says.
				p.Updated = min(max(there.LastUpdate, p.Updated+1), time.Now().UnixMilli()-1) // so that the next move here is later
				p.Started, p.Ended = cmp.Or(p.Started, there.StartedAt), there.FinishedAt
				p.Part = 0
				if p.Finished {
					p.Part = 1
				} else if p.Duration > 0 {
					p.Part = min(p.Current/p.Duration, 1)
				}
				p.Synced, p.SyncedAs, p.There = p.Updated, b.ID, there.LastUpdate
				r.Progress[id] = &p
				n.places.dirty = true
				pulled = append(pulled, p.forApps(login.ID))
			case push && (here.Current > 0 || here.Finished || there.LastUpdate > 0):
				pushes = append(pushes, pushed{b.ID, *here, there})
			case here != nil && here.SyncedAs == b.ID && here.Updated == here.Synced && here.There != there.LastUpdate:
				here.There = there.LastUpdate // from before we kept this
				n.places.dirty = true
			case here != nil && here.Updated != here.Synced && (here.SyncedAs == b.ID || here.SyncedAs == "") &&
				here.Updated == there.LastUpdate && here.Current == there.CurrentTime && here.Finished == there.IsFinished:
				// It took the place, but we never heard.
				here.Synced, here.SyncedAs, here.There = here.Updated, b.ID, there.LastUpdate
				n.places.dirty = true
			}
		}
	})
	for _, p := range pulled {
		n.apps.tell(login.ID, "user_item_progress_updated", obj{"id": p["id"], "data": p})
	}
	for id, copy := range gone {
		// Deleting a book there also deletes the place, but a friend may have it.
		res, err := srv.do(ctx, "GET", "/api/items/"+url.PathEscape(copy), nil, nil)
		if err != nil {
			return err
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			n.lib.Stale(0)
			continue
		}
		n.places.with(login.ID, func(r *Listener) {
			if p := r.Progress[id]; p != nil && p.SyncedAs == copy && p.Updated == p.Synced {
				delete(r.Progress, id)
				n.places.dirty = true
			}
		})
	}
	for _, id := range drops {
		res, err := srv.do(ctx, "DELETE", "/api/me/progress/"+url.PathEscape(id), nil, nil)
		if err != nil {
			return err
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNotFound {
			return errors.New("Audiobookshelf didn't discard a place: " + res.Status)
		}
	}
	for _, u := range pushes {
		for _, body := range placeSteps(&u.p, u.there.LastUpdate, u.there.IsFinished) {
			b, err := json.Marshal(body)
			if err != nil {
				return err
			}
			res, err := srv.do(ctx, "PATCH", "/api/me/progress/"+url.PathEscape(u.id), http.Header{"Content-Type": {"application/json"}}, bytes.NewReader(b))
			if err != nil {
				return err
			}
			res.Body.Close()
			if res.StatusCode != http.StatusOK {
				return errors.New("Audiobookshelf didn't take a place: " + res.Status)
			}
		}
		n.places.with(login.ID, func(r *Listener) {
			if p := r.Progress[u.p.Item]; p != nil {
				p.Synced, p.SyncedAs, p.There = u.p.Updated, u.id, 0
				n.places.dirty = true
			}
		})
	}
	if len(pushes) == 0 {
		return nil
	}
	if _, theirs, err = fetch(); err != nil { // to see what times it gave them
		return err
	}
	n.places.with(login.ID, func(r *Listener) {
		for _, u := range pushes {
			if p, there := r.Progress[u.p.Item], theirs[u.id]; p != nil && there.CurrentTime == u.p.Current && there.IsFinished == u.p.Finished {
				p.There = there.LastUpdate
			}
		}
	})
	return nil
}

// catchUp syncs places before someone starts to play, if that hasn't been done
// for a while. They may have been listening with Audiobookshelf itself.
func (n *Node) catchUp(ctx context.Context) {
	now, last := time.Now(), n.caughtUp.Load()
	if n.state().Server == nil || now.Sub(time.UnixMilli(last)) < time.Minute || !n.caughtUp.CompareAndSwap(last, now.UnixMilli()) {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := n.syncPlaces(n.ctx); err != nil {
			n.logf("syncing places: %v", err)
		}
	}()
	select {
	case <-done:
	case <-ctx.Done():
	case <-time.After(3 * time.Second): // play anyway
	}
}

// placeSteps is what to send Audiobookshelf, in order, so that it ends up with p.
// was and finished describe what it has now; was is 0 if it has nothing.
func placeSteps(p *Progress, was int64, finished bool) (steps []obj) {
	place := obj{"duration": p.Duration, "currentTime": p.Current, "progress": p.Part, "lastUpdate": p.Updated, "startedAt": p.Started}
	end := obj{"isFinished": true, "finishedAt": cmp.Or(p.Ended, p.Updated), "lastUpdate": p.Updated}
	if was == 0 {
		place["createdAt"] = p.Started
		if p.Finished {
			maps.Copy(place, end)
		}
		return []obj{place, {"lastUpdate": p.Updated}} // it ignores the time in the first
	}
	if finished && !p.Finished {
		// This also sets the place to 0. If we're interrupted, the old time
		// keeps that from looking newer than what we have.
		steps = append(steps, obj{"isFinished": false, "lastUpdate": was})
	}
	if p.Finished {
		place["lastUpdate"] = was        // as above
		return append(steps, place, end) // separate, as a new place would undo it
	}
	return append(steps, place)
}

// ---- Logins ----

// Apps is the settings for Audiobookshelf apps.
type Apps struct {
	On     bool     `json:",omitempty"`
	Logins []*Login `json:",omitempty"`
}

// Login lets one person use us from an app. The password is long and random,
// so a plain hash of it is safe to keep.
type Login struct {
	ID   string
	Name string
	Hash []byte
}

func (a *Apps) byName(name string) *Login {
	for _, l := range a.Logins {
		if strings.EqualFold(l.Name, name) {
			return l
		}
	}
	return nil
}

func (a *Apps) byID(id string) *Login {
	for _, l := range a.Logins {
		if l.ID == id {
			return l
		}
	}
	return nil
}

// recent adds up the last days, including today.
func (r *Listener) recent(days int, now time.Time) (total float64) {
	for i := range days {
		total += r.Days[now.AddDate(0, 0, -i).Format(time.DateOnly)]
	}
	return total
}

func (r *Listener) dayTotals() (total float64, days map[string]float64) {
	days = maps.Clone(r.Days)
	for _, s := range days {
		total += s
	}
	return total, days
}
