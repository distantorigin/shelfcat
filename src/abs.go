package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Server is an Audiobookshelf and the API key we use with it. The key acts as
// one Audiobookshelf user, so that user's permissions decide what is shared.
type Server struct {
	URL       string
	Key       string
	BookTo    string `json:",omitempty"` // library to add books to; "" for the first
	PodcastTo string `json:",omitempty"`
}

// Book is a search result, as sent between friends. Podcasts are books with
// episodes.
type Book struct {
	ID       string
	Title    string
	Subtitle string  `json:",omitempty"`
	Author   string  `json:",omitempty"`
	Narrator string  `json:",omitempty"`
	Series   string  `json:",omitempty"`
	Podcast  bool    `json:",omitempty"`
	Episodes int     `json:",omitempty"`
	Seconds  float64 `json:",omitempty"`
	Size     int64
	Ebook    string `json:",omitempty"` // its format, if there is one
	Cover    bool   `json:",omitempty"`
	Added    int64  `json:",omitempty"` // Unix milliseconds
	Steps    int    `json:",omitempty"` // in lists: how many friends it was passed along by

	folder string // of our own podcasts, within the library
}

// key is the same for books we'd call the same.
func (b *Book) key() string {
	k := normal(b.Title) + "|" + normal(b.Author) + "|" + normal(b.Narrator)
	if b.Podcast {
		k += fmt.Sprintf("|podcast %d", b.Episodes)
	}
	return k
}

// sameLength reports whether two copies of a book can be the same recording.
// Copies differ a little, and some don't say how long they are.
func sameLength(a, b float64) bool {
	return a <= 0 || b <= 0 || math.Abs(a-b) <= max(60, 0.03*max(a, b))
}

func (b *Book) hasAudio() bool { return b.Podcast || b.Seconds > 0 || b.Ebook == "" }

// BookFile is one file of a book.
type BookFile struct {
	ID   string
	Name string // a plain filename, unique within the book
	Size int64

	// For audio that is played as part of the book, or as an episode.
	Track   int     `json:",omitempty"` // position in the book, from 1; 0 for the rest
	Seconds float64 `json:",omitempty"`
}

var (
	errNoLibrary = errors.New("no Audiobookshelf server is set up")
	errNotFound  = errors.New("not found")
	errAway      = errors.New("couldn't reach Audiobookshelf") // it may be back soon
	errSaving    = errors.New("your Audiobookshelf may have saved this, in a folder that it doesn't list yet")
	errHaveAll   = errors.New("your library already has all of these episodes")
)

// The key must never follow a redirect to somewhere else.
var absClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       time.Minute,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 5 * time.Minute,
		DisableCompression:    true,
		ReadBufferSize:        64 << 10,
		WriteBufferSize:       64 << 10,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// uploadClient waits longer for a reply, because Audiobookshelf may have to copy
// everything to another disk first.
var uploadClient = func() *http.Client {
	c, t := *absClient, absClient.Transport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = time.Hour
	c.Transport = t
	return &c
}()

func (s *Server) do(ctx context.Context, method, path string, header http.Header, body io.Reader) (*http.Response, error) {
	return s.doWith(absClient, ctx, method, path, header, body)
}

func (s *Server) doWith(c *http.Client, ctx context.Context, method, path string, header http.Header, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.URL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	if header != nil {
		req.Header = header
	}
	req.Header.Set("Authorization", "Bearer "+s.Key)
	return c.Do(req)
}

func (s *Server) getJSON(ctx context.Context, path string, v any) error {
	res, err := s.do(ctx, "GET", path, nil, nil)
	if err != nil {
		return fmt.Errorf("%w: %w", errAway, err)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return fmt.Errorf("%w: it replied %s", errAway, res.Status)
	case http.StatusUnauthorized:
		return errors.New("Audiobookshelf didn't accept the API key")
	case http.StatusNotFound:
		return errNotFound
	default:
		return fmt.Errorf("Audiobookshelf replied %s", res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(v); err != nil {
		return errors.New("that address didn't answer like Audiobookshelf does")
	}
	return nil
}

type absLibrary struct {
	ID        string
	Name      string
	MediaType string
	Folders   []absFolder
}

type absFolder struct{ ID, FullPath string }

func (l absLibrary) podcasts() bool { return l.MediaType == "podcast" }

func (s *Server) libraries(ctx context.Context) ([]absLibrary, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var v struct{ Libraries []absLibrary }
	err := s.getJSON(ctx, "/api/libraries", &v)
	if errors.Is(err, errNotFound) {
		return nil, errors.New("that address didn't answer like Audiobookshelf does")
	}
	return v.Libraries, err
}

func (s *Server) allBooks(ctx context.Context) ([]Book, error) {
	libs, err := s.libraries(ctx)
	if err != nil {
		return nil, err
	}
	var out []Book
	for _, l := range libs {
		var v struct {
			Results []struct {
				ID                   string
				IsMissing, IsInvalid bool
				Size, AddedAt        int64
				RelPath              string
				Media                struct {
					Duration    float64
					NumEpisodes int
					EbookFormat string
					CoverPath   string
					Metadata    struct{ Title, Subtitle, Author, AuthorName, NarratorName, SeriesName string }
				}
			}
		}
		if err := s.getJSON(ctx, "/api/libraries/"+url.PathEscape(l.ID)+"/items?minified=1&limit=0", &v); err != nil {
			return nil, err
		}
		for _, r := range v.Results {
			if r.IsMissing || r.IsInvalid || (l.podcasts() && r.Media.NumEpisodes == 0) {
				continue
			}
			m := r.Media.Metadata
			out = append(out, Book{
				ID: r.ID, Title: m.Title, Subtitle: m.Subtitle, Author: cmp.Or(m.AuthorName, m.Author),
				Narrator: m.NarratorName, Series: m.SeriesName, Seconds: r.Media.Duration, Size: r.Size,
				Podcast: l.podcasts(), Episodes: r.Media.NumEpisodes,
				Ebook: r.Media.EbookFormat, Cover: r.Media.CoverPath != "", Added: r.AddedAt,
				folder: r.RelPath,
			})
		}
	}
	return out, nil
}

// ---- The index ----

// Library is our own Audiobookshelf, with its books kept in memory so that
// searches are instant and never wait for Audiobookshelf.
type Library struct {
	mu      sync.Mutex
	srv     *Server            // nil if none is set up
	stop    context.CancelFunc // stops work for srv
	ctx     context.Context
	idx     *index        // nil until first loaded
	loading chan struct{} // closed when the load in progress ends; nil if none
	began   time.Time     // when we first asked for the list
	due     time.Time     // when to load again
	err     error         // from the last load, if it failed
	details map[string]cachedDetails
	sending chan struct{} // holds one while uploading
	recent  []recentBook  // uploaded, and perhaps not in idx yet
}

type cachedDetails struct {
	d  *Details
	at time.Time
}

type index struct {
	books []Book
	text  []string // what each book is searched by, as normal() gives it
	title []string // normal title
	byID  map[string]int
	tag   func() string // identifies this exact list
}

const (
	indexLifetime   = 5 * time.Minute
	loadTimeout     = 10 * time.Minute // huge libraries on slow machines
	retryLoad       = 20 * time.Second
	detailsLifetime = 2 * time.Minute
)

func newIndex(books []Book) *index {
	x := &index{books: books, text: make([]string, len(books)), title: make([]string, len(books)), byID: make(map[string]int, len(books))}
	x.tag = sync.OnceValue(func() string {
		h := sha256.New()
		json.NewEncoder(h).Encode(books)
		return `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`
	})
	for i := range books {
		b := &books[i]
		x.title[i] = normal(b.Title)
		x.text[i] = " " + normal(strings.Join([]string{b.Title, b.Subtitle, b.Author, b.Narrator, b.Series}, " "))
		x.byID[b.ID] = i
	}
	return x
}

// Set switches to another server (nil for none) and starts loading its books.
func (l *Library) Set(s *Server) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stop != nil {
		l.stop()
	}
	l.srv, l.idx, l.err, l.loading, l.details, l.stop, l.recent = s, nil, nil, nil, nil, nil, nil
	if s != nil {
		l.ctx, l.stop = context.WithCancel(context.Background())
		l.began = time.Now()
		l.loadLocked()
	}
}

// Stale makes the index load again soon, keeping the old one until then.
func (l *Library) Stale(after time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d := time.Now().Add(after); d.Before(l.due) {
		l.due = d
	}
}

func (l *Library) loadLocked() {
	if l.loading != nil {
		return
	}
	done := make(chan struct{})
	l.loading = done
	srv, ctx := l.srv, l.ctx
	go func() {
		ctx, cancel := context.WithTimeout(ctx, loadTimeout)
		defer cancel()
		books, err := srv.allBooks(ctx)
		var idx *index
		if err == nil {
			idx = newIndex(books)
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		defer close(done)
		if l.loading != done {
			return // the server was changed meanwhile
		}
		l.loading, l.err = nil, err
		if err != nil {
			l.due = time.Now().Add(retryLoad)
			return
		}
		l.idx, l.due = idx, time.Now().Add(indexLifetime)
	}()
}

// index returns the current index, however old, and has it refreshed if it's
// due. It only waits if there has never been one.
func (l *Library) index(ctx context.Context) (*Server, *index, error) {
	l.mu.Lock()
	for {
		if l.srv == nil {
			l.mu.Unlock()
			return nil, nil, errNoLibrary
		}
		if time.Now().After(l.due) {
			l.loadLocked()
		}
		if l.idx != nil || l.loading == nil {
			srv, idx, err := l.srv, l.idx, l.err
			l.mu.Unlock()
			if idx != nil {
				err = nil
			}
			return srv, idx, err
		}
		wait := l.loading
		l.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, nil, errors.New("still loading the list of books")
		}
		l.mu.Lock()
	}
}

// known returns the index. Like loadLists, it doesn't wait for a first one that
// has already taken too long.
func (l *Library) known(ctx context.Context) (*index, error) {
	l.mu.Lock()
	began := l.began
	l.mu.Unlock()
	ctx, cancel := context.WithDeadline(ctx, began.Add(listWait))
	defer cancel()
	_, idx, err := l.index(ctx)
	return idx, err
}

// ---- Searching ----

const maxResults = 100

// Search finds books where every word of the query starts some word of the
// title, author, narrator or series, best matches first.
func (l *Library) Search(ctx context.Context, query string) ([]Book, error) {
	_, idx, err := l.index(ctx)
	if err != nil {
		return nil, err
	}
	return idx.search(query), nil
}

func (x *index) search(query string) []Book {
	q := normal(query)
	if q == "" {
		return nil
	}
	want := strings.Fields(q)
	for i := range want {
		want[i] = " " + want[i]
	}
	type hit struct{ rank, i int }
	var hits []hit
next:
	for i, text := range x.text {
		for _, w := range want {
			if !strings.Contains(text, w) {
				continue next
			}
		}
		hits = append(hits, hit{rank(x.title[i], q, want), i})
	}
	slices.SortFunc(hits, func(a, b hit) int {
		return cmp.Or(a.rank-b.rank, strings.Compare(x.title[a.i], x.title[b.i]), a.i-b.i)
	})
	out := make([]Book, min(len(hits), maxResults))
	for i := range out {
		out[i] = x.books[hits[i].i]
	}
	return out
}

// rank says how well a title matches: lower is better.
func rank(title, q string, want []string) int {
	switch {
	case title == q:
		return 0
	case strings.HasPrefix(title, q):
		return 1
	}
	for _, w := range want {
		if !strings.Contains(" "+title, w) {
			return 3
		}
	}
	return 2
}

// normal reduces text to lowercase words separated by single spaces, ignoring
// accents and punctuation.
func normal(s string) string {
	if !norm.NFKD.IsNormalString(s) {
		s = norm.NFKD.String(s)
	}
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r):
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(unicode.ToLower(r))
		case unicode.Is(unicode.Mn, r), r == '\'', r == '’': // accents; don't -> dont
		default:
			space = true
		}
	}
	return b.String()
}

// ---- Files ----

// has reports whether id is one of our books. IDs that friends send must pass
// this before they get anywhere near Audiobookshelf.
func (l *Library) has(ctx context.Context, id string) (*Server, bool, error) {
	srv, idx, err := l.index(ctx)
	if err != nil {
		return nil, false, err
	}
	_, ok := idx.byID[id]
	return srv, ok, nil
}

// OpenFile asks Audiobookshelf for one file of one of our books.
func (l *Library) OpenFile(ctx context.Context, id, file, byteRange string) (*http.Response, error) {
	srv, d, err := l.Details(ctx, id)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(d.Files, func(f BookFile) bool { return f.ID == file }) {
		return nil, errNotFound
	}
	h := http.Header{}
	if byteRange != "" {
		h.Set("Range", byteRange)
	}
	return srv.do(ctx, "GET", "/api/items/"+url.PathEscape(id)+"/file/"+url.PathEscape(file)+"/download", h, nil)
}

// The file types Audiobookshelf treats as audio, ebooks and covers.
var fileTypes = strings.Fields(`m4b mp3 m4a flac opus ogg oga mp4 aac wma aiff aif wav webm webma mka awb caf mpg mpeg
	epub pdf mobi azw3 cbr cbz png jpg jpeg webp`)

const maxFiles = 20000 // the longest podcasts have thousands

// cleanFiles drops files that aren't part of a book and makes every name a
// safe, unique, plain filename. It runs on both ends: on ours because folders
// have to be flattened, and on a friend's because they can't trust us.
func cleanFiles(in []BookFile) []BookFile {
	var out []BookFile
	seen, tried := map[string]bool{}, map[string]int{}
	for _, f := range in {
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(f.Name), "."))
		if !slices.Contains(fileTypes, ext) || f.Size < 0 || f.Size > 1<<40 || f.ID == "" || len(f.ID) > 200 || len(out) == maxFiles {
			continue
		}
		base := cleanName(strings.TrimSuffix(f.Name, path.Ext(f.Name)))
		name, first := base, strings.ToLower(base+"."+ext)
		for i := max(2, tried[first]); seen[strings.ToLower(name+"."+ext)]; i++ {
			name = fmt.Sprintf("%s (%d)", base, i)
			tried[first] = i // all up to here are taken
		}
		f.Name = name + "." + ext
		seen[strings.ToLower(f.Name)] = true
		out = append(out, f)
	}
	return out
}

// Windows treats these names as devices, whatever the extension.
var deviceNames = strings.Fields("con prn aux nul com1 com2 com3 com4 com5 com6 com7 com8 com9 lpt1 lpt2 lpt3 lpt4 lpt5 lpt6 lpt7 lpt8 lpt9")

// cleanName turns any text into something safe as part of a filename on
// every system. "CD1/01" becomes "CD1 - 01", which keeps discs in order.
func cleanName(s string) string {
	s = strings.Trim(strings.ReplaceAll(s, "\\", "/"), "/")
	s = strings.ReplaceAll(s, "/", " - ")
	s = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) || r == unicode.ReplacementChar || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 100 {
		s = string(r[len(r)-100:]) // the end holds the track number
	}
	for len(s) > 200 { // filesystems count bytes
		_, size := firstRune(s)
		s = s[size:]
	}
	s = strings.Trim(s, ". ")
	if first, _, _ := strings.Cut(strings.ToLower(s), "."); slices.Contains(deviceNames, strings.TrimSpace(first)) {
		s = "_" + s
	}
	if s == "" {
		return "untitled"
	}
	return s
}

func firstRune(s string) (rune, int) {
	for i, r := range s {
		if i > 0 {
			return r, i
		}
	}
	return 0, len(s)
}

// ---- Adding books ----

// errSource marks a failure on the friend's side, as opposed to ours.
type errSource struct{ error }

func (e errSource) Unwrap() error { return e.error }

// destination picks the library and folder for a new book.
func (s *Server) destination(ctx context.Context, podcast bool) (library string, folder absFolder, err error) {
	libs, err := s.libraries(ctx)
	if err != nil {
		return "", folder, err
	}
	libs = slices.DeleteFunc(libs, func(l absLibrary) bool { return l.podcasts() != podcast || len(l.Folders) == 0 })
	chosen := s.BookTo
	if podcast {
		chosen = s.PodcastTo
	}
	if len(libs) == 0 {
		if podcast {
			return "", folder, errors.New("your Audiobookshelf has no podcast library to add this to")
		}
		return "", folder, errors.New("your Audiobookshelf has no book library to add this to")
	}
	i := max(0, slices.IndexFunc(libs, func(l absLibrary) bool { return l.ID == chosen }))
	return libs[i].ID, libs[i].Folders[0], nil
}

// uploadTo says where Audiobookshelf should put a new book. It makes the
// folder's name from the author, series and title.
type uploadTo struct{ library, folder, author, series, title string }

// dir is the folder within the library's.
func (to uploadTo) dir(podcast bool) string {
	if podcast {
		return to.title
	}
	return path.Join(to.author, to.series, to.title)
}

// place decides where a book goes. Audiobookshelf treats everything in a folder
// as one book, and before 2.39 it replaced files that were already there.
func (l *Library) place(ctx context.Context, srv *Server, b *Book) (to uploadTo, err error) {
	library, folder, err := srv.destination(ctx, b.Podcast)
	if err != nil {
		return to, err
	}
	to = uploadTo{library, folder.ID, folderName(b.Author, 120), folderName(seriesName(b.Series), 120), cmp.Or(folderName(b.Title, 120), "untitled")}
	if to.author == "" {
		to.series = "" // or it would take that for the author
	}
	another := l.anotherVersion(ctx, b)
	for {
		dir := to.dir(b.Podcast)
		taken, inside, err := srv.taken(ctx, folder.FullPath, dir)
		switch {
		case err != nil:
			return to, err
		case !taken:
			return to, nil
		case inside && to.series != "":
			to.series = "" // its first book has the same name, so this would be inside that
		case another != "" && to.title != another:
			to.title = another
		default:
			return to, fmt.Errorf("your Audiobookshelf already has a folder for this, called %s", dir)
		}
	}
}

// saved reports whether an upload to dir that we got no answer to was saved. It
// returns an error while that isn't clear.
func (l *Library) saved(ctx context.Context, srv *Server, b *Book, dir string) (bool, error) {
	_, folder, err := srv.destination(ctx, b.Podcast)
	if err != nil {
		return false, err
	}
	if taken, _, err := srv.taken(ctx, folder.FullPath, dir); err != nil || !taken {
		return false, err
	}
	l.Stale(0)
	_, idx, err := l.index(ctx)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(idx.books, func(o Book) bool { return o.Podcast == b.Podcast && strings.EqualFold(o.folder, dir) }) {
		return true, nil
	}
	return false, fmt.Errorf("%w, called %s. Look for it there before you try again", errSaving, dir)
}

// recentBook is one we uploaded at that time. After a while, idx knows better.
type recentBook struct {
	Book
	at time.Time
}

const recently = 10 * time.Minute

// anotherVersion is a title for b that keeps it apart from what we have, if all
// of that is known to be something else: read by someone else, or an ebook. It's
// empty if b may be what we have.
func (l *Library) anotherVersion(ctx context.Context, b *Book) string {
	_, idx, err := l.index(ctx)
	if err != nil || b.Podcast || !b.hasAudio() {
		return ""
	}
	l.mu.Lock()
	recent := l.recent
	l.mu.Unlock()
	have := slices.Clone(idx.books)
	title, author, reader := normal(b.Title), normal(b.Author), normal(b.Narrator)
	var ebook, audio bool
	for _, u := range recent {
		if time.Since(u.at) < recently {
			have = append(have, u.Book)
		}
	}
	for i := range have {
		if o := &have[i]; normal(o.Title) != title || normal(o.Author) != author || o.Podcast {
			continue
		} else if !o.hasAudio() {
			ebook = true
		} else if r := normal(o.Narrator); r == "" || reader == "" || r == reader {
			return ""
		} else {
			audio = true
		}
	}
	switch {
	case reader != "" && (audio || ebook):
		return folderName(b.Title, 70) + " {" + folderName(b.Narrator, 40) + "}" // Audiobookshelf looks for the narrator there
	case ebook:
		return folderName(b.Title, 100) + " (audiobook)"
	}
	return ""
}

// taken reports whether a folder exists, or would be inside another book's.
func (s *Server) taken(ctx context.Context, folder, dir string) (taken, inside bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// Audiobookshelf before 2.20 wants filepath instead of the others.
	body, err := json.Marshal(map[string]string{"folderPath": folder, "directory": dir, "filepath": strings.TrimRight(folder, "/") + "/" + dir})
	if err != nil {
		return false, false, err
	}
	res, err := s.do(ctx, "POST", "/api/filesystem/pathexists", http.Header{"Content-Type": {"application/json"}}, bytes.NewReader(body))
	if err != nil {
		return false, false, fmt.Errorf("%w: %w", errAway, err)
	}
	defer res.Body.Close()
	var v struct {
		Exists           bool
		LibraryItemTitle *string
	}
	switch res.StatusCode {
	case http.StatusOK:
		err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&v)
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		err = fmt.Errorf("%w: it replied %s", errAway, res.Status)
	case http.StatusForbidden:
		err = errNoUpload
	default:
		err = fmt.Errorf("Audiobookshelf couldn't check for this book (%s)", res.Status)
	}
	return v.Exists, v.LibraryItemTitle != nil, err
}

var errNoUpload = errors.New("your Audiobookshelf API key's user isn't allowed to upload")

// newEpisodes leaves out the files of a podcast that our copy has already, and
// says where that copy is. It returns nil if we don't have the podcast.
func (l *Library) newEpisodes(ctx context.Context, b *Book, files []BookFile) ([]BookFile, *uploadTo, error) {
	_, idx, err := l.index(ctx)
	if err != nil {
		return nil, nil, err
	}
	if !b.Podcast {
		return files, nil, nil
	}
	i := slices.IndexFunc(idx.books, func(o Book) bool { return itemKey(&o) == itemKey(b) })
	same := i >= 0
	if !same {
		// Audiobookshelf may have named it after the tags in its files.
		name := folderName(b.Title, 120)
		i = slices.IndexFunc(idx.books, func(o Book) bool { return o.Podcast && strings.EqualFold(o.folder, name) })
	}
	if i < 0 {
		return files, nil, nil
	}
	l.mu.Lock()
	delete(l.details, idx.books[i].ID) // another transfer may have just added some
	l.mu.Unlock()
	srv, d, err := l.Details(ctx, idx.books[i].ID)
	if err != nil {
		return nil, nil, err
	}
	var me struct{ Permissions struct{ Update *bool } }
	if err := srv.getJSON(ctx, "/api/me", &me); err != nil {
		return nil, nil, err
	}
	if me.Permissions.Update != nil && !*me.Permissions.Update {
		return nil, nil, errors.New("your Audiobookshelf API key's user needs permission to update, to add episodes to a podcast you have")
	}
	var at struct{ LibraryID, FolderID, RelPath string }
	if err := srv.getJSON(ctx, "/api/items/"+url.PathEscape(idx.books[i].ID), &at); err != nil {
		return nil, nil, err
	}
	if at.RelPath == "" || at.RelPath != folderName(at.RelPath, 120) {
		return nil, nil, errors.New("Audiobookshelf can't add episodes to this podcast's folder, because of the folder's name")
	}
	have := map[string]bool{}
	for _, f := range uploadNames(d.Files) {
		have[strings.ToLower(f.Name)] = true
	}
	if !same && !slices.ContainsFunc(files, func(f BookFile) bool {
		return audioTypes[fileType(f.Name)] != "" && have[strings.ToLower(f.Name)]
	}) {
		return files, nil, nil // another podcast with the same name
	}
	more := false
	files = slices.DeleteFunc(slices.Clone(files), func(f BookFile) bool {
		old := have[strings.ToLower(f.Name)]
		more = more || !old && audioTypes[fileType(f.Name)] != ""
		return old
	})
	if !more {
		return nil, nil, errHaveAll
	}
	return files, &uploadTo{library: at.LibraryID, folder: at.FolderID, title: at.RelPath}, nil
}

// folderName is how Audiobookshelf would write s as a folder's name, but cut
// shorter. It may be empty.
func folderName(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r) || r == unicode.ReplacementChar || strings.ContainsRune(`/?<>\:*|"`, r):
			return -1
		}
		return r
	}, strings.Replace(norm.NFC.String(s), ":", " - ", 1))
	s = strings.Join(strings.Fields(s), " ")
	units := 0
	for i, r := range s {
		units += utf16.RuneLen(r) // Audiobookshelf counts these, and filesystems count bytes
		if units > limit || i+utf8.RuneLen(r) > limit*5/3 {
			s = s[:i]
			break
		}
	}
	s = strings.Trim(s, ". ") // it skips folders that start with a dot
	if first, _, _ := strings.Cut(strings.ToLower(s), "."); slices.Contains(deviceNames, first) {
		s = "_" + s
	}
	return s
}

// arriving is where a book goes until all of it is here.
type arriving struct {
	dir  string                                   // for this book only
	from string                                   // the source
	open func(f BookFile, at int64) io.ReadCloser // starts fetching a file, from at
	got  func(here, total int64)                  // hears how many bytes we already had
}

// Add uploads a book. It waits until all of the files are here: Audiobookshelf
// allows five minutes for an upload, and if a file pauses for one minute, it
// saves the book without it. Files that are complete stay in in.dir, so that
// trying again doesn't fetch them again.
func (l *Library) Add(ctx context.Context, b Book, files []BookFile, in arriving) error {
	l.mu.Lock()
	srv := l.srv
	if l.sending == nil {
		l.sending = make(chan struct{}, 1)
	}
	sending := l.sending
	l.mu.Unlock()
	if srv == nil {
		return errNoLibrary
	}
	all := uploadNames(files)
	if !b.Podcast { // the names of episodes say which ones we have
		all = numbered(all, folderName(b.Title, 120))
	}
	files = all
	sentTo, wasSent := in.sentTo()
	if sentTo != "" {
		saved, err := l.saved(ctx, srv, &b, sentTo)
		if errors.Is(err, errSaving) {
			in.got(1, 1)
		}
		if saved || err != nil {
			return err
		}
	}
	var to uploadTo
	var known bool // whether it goes with a podcast we have
	where := func() error {
		left, at, err := l.newEpisodes(ctx, &b, all)
		if err != nil {
			return err
		}
		fetched := map[string]bool{} // the second time
		for _, f := range files {
			fetched[f.Name] = true
		}
		files = slices.DeleteFunc(slices.Clone(left), func(f BookFile) bool { return !fetched[f.Name] })
		if known = at != nil; known {
			to = *at
			return nil
		}
		to, err = l.place(ctx, srv, &b)
		return err
	}
	err := where() // before fetching it for nothing
	if wasSent && errors.Is(err, errHaveAll) {
		return nil
	}
	if err != nil {
		return err
	}

	err = in.fetch(files)
	var fromFriend errSource
	if errors.As(err, &fromFriend) {
		return fromFriend
	}
	if err != nil {
		return fmt.Errorf("couldn't save this on the way to your Audiobookshelf: %w", err)
	}

	// One at a time, or two recordings of a book could choose the same folder.
	select {
	case sending <- struct{}{}:
		defer func() { <-sending }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := where(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	sent := make(chan error, 1)
	go func() {
		err := func() error {
			if !b.Podcast {
				part, err := mw.CreateFormFile("about", "metadata.opf")
				if err != nil {
					return err
				}
				if _, err := part.Write(about(&b)); err != nil {
					return err
				}
			}
			for i, f := range files {
				part, err := mw.CreateFormFile(fmt.Sprint(i), f.Name)
				if err != nil {
					return err
				}
				src, err := os.Open(filepath.Join(in.dir, f.Name))
				if err != nil {
					return err
				}
				_, err = io.Copy(part, src)
				src.Close()
				if err != nil {
					return err
				}
			}
			// These come last because Audiobookshelf before 2.38 saves what it
			// has if we stop partway. Without them, it refuses.
			for _, kv := range [][2]string{
				{"title", to.title}, {"author", to.author}, {"series", to.series}, {"library", to.library}, {"folder", to.folder},
			} {
				if err := mw.WriteField(kv[0], kv[1]); err != nil {
					return err
				}
			}
			dir := to.dir(b.Podcast)
			if known {
				dir = ""
			}
			if err := in.setSentTo(dir); err != nil {
				return err
			}
			return mw.Close()
		}()
		pw.CloseWithError(err)
		sent <- err
	}()
	res, err := srv.doWith(uploadClient, ctx, "POST", "/api/upload", http.Header{"Content-Type": {mw.FormDataContentType()}}, pr)
	pr.Close() // unblocks the sender if Audiobookshelf answered early
	serr := <-sent
	if err != nil {
		return fmt.Errorf("couldn't send this to your Audiobookshelf: %w: %w", errAway, err)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		if serr != nil {
			return fmt.Errorf("your Audiobookshelf may have saved only part of this: %w", serr)
		}
		// Audiobookshelf takes a moment to notice new files, or longer when
		// it's busy.
		l.mu.Lock()
		l.recent = slices.DeleteFunc(slices.Clone(l.recent), func(o recentBook) bool { return time.Since(o.at) > recently })
		l.recent = append(l.recent, recentBook{b, time.Now()})
		l.mu.Unlock()
		l.Stale(15 * time.Second)
		time.AfterFunc(time.Minute, func() { l.Stale(0) })
		return nil
	case http.StatusForbidden:
		return fmt.Errorf("%w here, or Audiobookshelf can't write to the folder. Adding to a podcast you have also needs permission to update", errNoUpload)
	case http.StatusConflict:
		if wasSent && known {
			return errSaving // we never heard that it was saved, and it isn't listed yet
		}
		return errors.New("your Audiobookshelf already has files for this book")
	case http.StatusRequestTimeout:
		return errors.New("sending this to your Audiobookshelf took longer than the five minutes it allows")
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return fmt.Errorf("couldn't send this to your Audiobookshelf: %w: it replied %s", errAway, res.Status)
	default:
		return fmt.Errorf("your Audiobookshelf refused the upload (%s)", res.Status)
	}
}

// uploadNames changes names that Audiobookshelf would change. It takes names to
// be the same if they only differ in spaces or in how accents are written.
func uploadNames(files []BookFile) []BookFile {
	files = slices.Clone(files)
	for i := range files {
		files[i].Name = strings.Join(strings.Fields(norm.NFC.String(files[i].Name)), " ")
	}
	return cleanFiles(files)
}

var firstNumber = regexp.MustCompile(`\d{1,4}`)

// numbered puts track numbers in front of the names of a book's audio files, if
// they wouldn't be played in the right order without. Audiobookshelf goes by the
// first number in a name if the tags don't help, and cleanName may have cut it off.
// It may remove the title from the name first, but not if that looks like the
// number of a book in a series.
func numbered(files []BookFile, title string) []BookFile {
	files = slices.Clone(files)
	var tracks []*BookFile
	for i := range files {
		if files[i].Track > 0 {
			tracks = append(tracks, &files[i])
		}
	}
	slices.SortStableFunc(tracks, func(a, b *BookFile) int { return a.Track - b.Track })
	sorted := func(remove string) bool {
		last := -1
		for _, f := range tracks {
			name := strings.Replace(strings.TrimSuffix(f.Name, path.Ext(f.Name)), remove, "", 1)
			n, err := strconv.Atoi(firstNumber.FindString(name))
			if err != nil || n <= last {
				return false
			}
			last = n
		}
		return true
	}
	if len(tracks) > 1 && !(sorted("") && sorted(title)) {
		// If the book is called 1, it should remove that from here, and not from
		// the track number.
		first := ""
		if _, err := strconv.Atoi(title); err == nil && len(title) <= 4 {
			first = title + " - "
		}
		for i, f := range tracks {
			f.Name = fmt.Sprintf("%s%03d - %s", first, i+1, f.Name)
		}
	}
	return files
}

// about is a metadata.opf for Audiobookshelf. It would otherwise go by the tags
// in the files, which may differ, and then people would lose their place because
// it looks like another book. A metadata.json would undo corrections that people
// make in Audiobookshelf whenever it scans the book again.
func about(b *Book) []byte {
	var o bytes.Buffer
	text := func(before, s, after string) {
		if s != "" {
			o.WriteString(before)
			xml.EscapeText(&o, []byte(s))
			o.WriteString(after + "\n")
		}
	}
	o.WriteString(xml.Header + `<package xmlns="http://www.idpf.org/2007/opf" version="2.0">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
`)
	text("<dc:title>", b.Title, "</dc:title>")
	text("<dc:subtitle>", b.Subtitle, "</dc:subtitle>")
	for _, name := range strings.Split(b.Author, ", ") {
		text(`<dc:creator opf:role="aut">`, name, "</dc:creator>")
	}
	for _, name := range strings.Split(b.Narrator, ", ") {
		text(`<dc:creator opf:role="nrt">`, name, "</dc:creator>")
	}
	first, _, _ := strings.Cut(b.Series, ", ")
	series := seriesName(first)
	text(`<meta name="calibre:series" content="`, series, `"/>`)
	text(`<meta name="calibre:series_index" content="`, strings.TrimPrefix(first[len(series):], " #"), `"/>`)
	o.WriteString("</metadata>\n</package>\n")
	return o.Bytes()
}

// sentTo says whether all of the book was sent before, but perhaps not saved, and
// to which folder. That's empty for one we already had.
func (in *arriving) sentTo() (string, bool) {
	b, err := os.ReadFile(filepath.Join(in.dir, "sent to")) // can't be a file's name, as those have an extension
	return string(b), err == nil
}

func (in *arriving) setSentTo(dir string) error {
	return os.WriteFile(filepath.Join(in.dir, "sent to"), []byte(dir), 0o600)
}

// partly is where part of a file is kept. The name says exactly which file it's
// from, so that two different ones are never joined.
func (in *arriving) partly(f BookFile) string {
	return filepath.Join(in.dir, fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s\n%s\n%d\n%v", in.from, f.ID, f.Size, f.Seconds))))
}

// fetch saves files under their names, except those that are there already.
func (in *arriving) fetch(files []BookFile) error {
	if err := os.MkdirAll(in.dir, 0o700); err != nil {
		return err
	}
	var here, total int64
	var missing []BookFile
	for _, f := range files {
		total += f.Size
		if st, err := os.Stat(filepath.Join(in.dir, f.Name)); err == nil && st.Size() == f.Size {
			here += f.Size
			continue
		}
		missing = append(missing, f)
		if st, err := os.Stat(in.partly(f)); err == nil && st.Size() <= f.Size {
			here += st.Size()
		}
	}
	in.got(here, total)
	buf := make([]byte, 256<<10)
	for _, f := range missing {
		if err := in.fetchOne(f, buf); err != nil {
			return err
		}
	}
	return nil
}

func (in *arriving) fetchOne(f BookFile, buf []byte) error {
	// If the computer loses power, what's in here can't be trusted.
	writing := filepath.Join(in.dir, "writing")
	os.Remove(writing)
	var at int64
	if st, err := os.Stat(in.partly(f)); err == nil && st.Size() <= f.Size && move(in.partly(f), writing) == nil {
		at = st.Size()
	}
	dst, err := os.OpenFile(writing, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = dst.Truncate(at) // Windows may not have let us remove an old one
	if err == nil {
		_, err = dst.Seek(at, io.SeekStart)
	}
	if err != nil {
		dst.Close()
		return err
	}
	src := in.open(f, at)
	err = copyFrom(dst, src, buf)
	src.Close()
	if werr := cmp.Or(dst.Sync(), dst.Close()); werr != nil {
		dst.Close()
		return werr
	}
	if err != nil {
		move(writing, in.partly(f)) // if this fails, it starts over
		return err
	}
	return move(writing, filepath.Join(in.dir, f.Name))
}

func move(from, to string) error {
	return insist(func() error { return os.Rename(from, to) })
}

// copyFrom copies src to dst, marking errors that came from src.
func copyFrom(dst io.Writer, src io.Reader, buf []byte) error {
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errSource{err}
		}
	}
}

// seriesName keeps the first series and drops its number: "Dune #1, X" -> "Dune".
func seriesName(s string) string {
	s, _, _ = strings.Cut(s, ", ")
	if i := strings.LastIndex(s, " #"); i > 0 {
		s = s[:i]
	}
	return s
}
