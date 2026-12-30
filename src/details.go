package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// seconds is how long a book is, or 0 if some of its audio doesn't say.
func (d *Details) seconds() (total float64) {
	for _, f := range d.Files {
		if f.Track > 0 && f.Seconds <= 0 {
			return 0
		}
		if f.Track > 0 {
			total += f.Seconds
		}
	}
	return total
}

// Details is everything about one book that its search result leaves out.
type Details struct {
	Description string          `json:",omitempty"` // simple, safe HTML
	Publisher   string          `json:",omitempty"`
	Year        string          `json:",omitempty"`
	Language    string          `json:",omitempty"`
	Genres      capped[string]  `json:",omitempty"`
	Chapters    capped[Chapter] `json:",omitempty"`
	Episodes    capped[Episode] `json:",omitempty"`
	Files       capped[BookFile]
}

// capped is a list that only takes in so much, so that a friend can't fill our
// memory with one that is short to write.
type capped[T any] []T

func (c *capped[T]) UnmarshalJSON(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	if t, err := d.Token(); err != nil || t != json.Delim('[') {
		return err // null is an empty list
	}
	for d.More() && len(*c) < maxFiles {
		var v T
		if err := d.Decode(&v); err != nil {
			return err
		}
		*c = append(*c, v)
	}
	return nil
}

type Chapter struct {
	Start, End float64
	Title      string
}

type Episode struct {
	Title       string
	Subtitle    string `json:",omitempty"` // simple, safe HTML, like the description
	Description string `json:",omitempty"`
	Season      string `json:",omitempty"`
	Number      string `json:",omitempty"`
	Published   int64  `json:",omitempty"` // Unix milliseconds
	File        string // the ID of its file
}

// Details describes one of our books in full.
func (l *Library) Details(ctx context.Context, id string) (*Server, *Details, error) {
	srv, ok, err := l.has(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, errNotFound
	}
	l.mu.Lock()
	c, ok := l.details[id]
	l.mu.Unlock()
	if ok && time.Since(c.at) < detailsLifetime {
		return srv, c.d, nil
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	type audio struct {
		Ino      string
		Duration float64
	}
	var v struct {
		LibraryFiles []struct {
			Ino      string
			Metadata struct {
				Filename, RelPath string
				Size              int64
			}
		}
		Media struct {
			Metadata struct {
				Description, Publisher, PublishedYear, Language string
				Genres                                          []string
			}
			Tracks   []audio
			Chapters []Chapter
			Episodes []struct {
				Title, Subtitle, Description, Season, Episode string
				PublishedAt                                   int64
				AudioFile                                     audio
			}
		}
	}
	if err := srv.getJSON(ctx, "/api/items/"+url.PathEscape(id)+"?expanded=1", &v); err != nil {
		return nil, nil, err
	}
	m := v.Media.Metadata
	d := &Details{
		Description: m.Description, Publisher: m.Publisher, Year: m.PublishedYear, Language: m.Language,
		Genres: m.Genres, Chapters: v.Media.Chapters,
	}
	tracks, seconds := map[string]int{}, map[string]float64{}
	for i, t := range v.Media.Tracks {
		tracks[t.Ino], seconds[t.Ino] = i+1, t.Duration
	}
	for _, e := range v.Media.Episodes {
		seconds[e.AudioFile.Ino] = e.AudioFile.Duration
		d.Episodes = append(d.Episodes, Episode{
			Title: e.Title, Subtitle: e.Subtitle, Description: e.Description, Season: e.Season, Number: e.Episode,
			Published: e.PublishedAt, File: e.AudioFile.Ino,
		})
	}
	for _, f := range v.LibraryFiles {
		d.Files = append(d.Files, BookFile{
			ID: f.Ino, Name: cmp.Or(f.Metadata.RelPath, f.Metadata.Filename), Size: f.Metadata.Size,
			Track: tracks[f.Ino], Seconds: seconds[f.Ino],
		})
	}
	d.tidy()

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.srv == srv {
		if l.details == nil || len(l.details) >= 500 {
			l.details = map[string]cachedDetails{}
		}
		l.details[id] = cachedDetails{d, time.Now()}
	}
	return srv, d, nil
}

// tidy makes details safe to use, wherever they came from. It runs on both
// ends, like cleanFiles.
func (d *Details) tidy() {
	d.Files = cleanFiles(d.Files)
	for _, s := range []*string{&d.Publisher, &d.Year, &d.Language} {
		*s = shorten(*s, 300)
	}
	d.Description = safeHTML(d.Description)
	d.Genres = slices.Clone(d.Genres[:min(len(d.Genres), 50)]) // so that the rest can go
	for i := range d.Genres {
		d.Genres[i] = shorten(d.Genres[i], 100)
	}

	d.Chapters = d.Chapters[:min(len(d.Chapters), 5000)]
	for i := range d.Chapters {
		c := &d.Chapters[i]
		c.Title, c.Start = shorten(c.Title, 300), clampSeconds(c.Start)
		c.End = max(c.Start, clampSeconds(c.End))
	}

	files := make(map[string]bool, len(d.Files))
	tracks := map[int]bool{}
	for i := range d.Files {
		f := &d.Files[i]
		f.Seconds = clampSeconds(f.Seconds)
		if f.Track < 0 || tracks[f.Track] || audioTypes[fileType(f.Name)] == "" {
			f.Track = 0
		}
		if f.Track > 0 {
			tracks[f.Track] = true
		}
		files[f.ID] = true
	}
	d.Episodes = slices.DeleteFunc(d.Episodes, func(e Episode) bool { return !files[e.File] || e.Title == "" })
	d.Episodes = d.Episodes[:min(len(d.Episodes), maxFiles)]
	for i := range d.Episodes {
		e := &d.Episodes[i]
		for _, s := range []*string{&e.Title, &e.Season, &e.Number} {
			*s = shorten(*s, 500)
		}
		e.Subtitle, e.Description = safeHTML(e.Subtitle), safeHTML(e.Description)
		e.Published = max(0, e.Published)
	}
}

func clampSeconds(s float64) float64 {
	if !(s >= 0) { // also catches NaN
		return 0
	}
	return min(s, 1e8)
}

func shorten(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

var (
	lineBreakRE = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|li|h[1-6])\s*>`)
	tagRE       = regexp.MustCompile(`(?s)<[^>]*>`)
	manyLinesRE = regexp.MustCompile(`\n\s*\n\s*`)
)

// safeHTML keeps only the text and line breaks. Apps show descriptions as
// HTML, so a friend's must not be able to contain anything else.
func safeHTML(s string) string {
	if len(s) > 100000 {
		s = s[:100000]
	}
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\r", "")
	s = html.UnescapeString(tagRE.ReplaceAllString(lineBreakRE.ReplaceAllString(s, "\n"), ""))
	s = strings.TrimSpace(manyLinesRE.ReplaceAllString(s, "\n\n"))
	return strings.ReplaceAll(html.EscapeString(shorten(s, 10000)), "\n", "<br>")
}

func fileType(name string) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
}

var ebookTypes = strings.Fields("epub pdf mobi azw3 cbr cbz")

// audioTypes gives each audio file type the MIME type Audiobookshelf uses.
var audioTypes = map[string]string{
	"m4b": "audio/mp4", "mp4": "audio/mp4", "m4a": "audio/mp4", "mp3": "audio/mpeg", "flac": "audio/flac",
	"opus": "audio/ogg", "ogg": "audio/ogg", "oga": "audio/ogg", "aac": "audio/aac", "wma": "audio/x-ms-wma",
	"aiff": "audio/x-aiff", "aif": "audio/x-aiff", "wav": "audio/wav", "webm": "audio/webm", "webma": "audio/webm",
	"mka": "audio/x-matroska", "awb": "audio/amr-wb", "caf": "audio/x-caf", "mpg": "audio/mpeg", "mpeg": "audio/mpeg",
}

func mimeType(name string) string {
	t := fileType(name)
	switch t {
	case "epub":
		return "application/epub+zip"
	case "pdf":
		return "application/pdf"
	case "mobi":
		return "application/x-mobipocket-ebook"
	}
	return cmp.Or(audioTypes[t], "application/octet-stream")
}

// ---- Fetching from a friend, or from our own library if name is "" ----

func (n *Node) detailsFrom(ctx context.Context, name, id string) (*Details, error) {
	if name == "" {
		_, d, err := n.lib.Details(ctx, id)
		return d, err
	}
	d := new(Details)
	if err := n.askJSON(ctx, name, bookPath+url.PathEscape(id), d); err != nil {
		return nil, err
	}
	d.tidy()
	return d, nil
}

func (n *Node) openFrom(ctx context.Context, name, id, file, byteRange string) (*http.Response, error) {
	if name == "" {
		return n.lib.OpenFile(ctx, id, file, byteRange)
	}
	return n.ask(ctx, name, bookPath+url.PathEscape(id)+"/"+url.PathEscape(file), rangeHeader(byteRange))
}

func rangeHeader(byteRange string) http.Header {
	h := http.Header{}
	if byteRange != "" {
		h.Set("Range", byteRange)
	}
	return h
}

type cover struct {
	mime string
	data []byte
}

const maxCover = 3 << 20

func (n *Node) coverFrom(ctx context.Context, name, id string) (c cover, err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var res *http.Response
	if name == "" {
		srv, ok, err := n.lib.has(ctx, id)
		if err != nil {
			return c, err
		}
		if !ok {
			return c, errNotFound
		}
		if res, err = srv.do(ctx, "GET", "/api/items/"+url.PathEscape(id)+"/cover?width=400", nil, nil); err != nil {
			return c, err
		}
	} else if res, err = n.ask(ctx, name, bookPath+url.PathEscape(id)+"/cover", nil); err != nil {
		return c, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return c, errNotFound
	}
	if c.data, err = io.ReadAll(io.LimitReader(res.Body, maxCover+1)); err != nil {
		return c, err
	}
	// Go by the content, not by what the other side says it is.
	c.mime = http.DetectContentType(c.data)
	if !slices.Contains([]string{"image/jpeg", "image/png", "image/webp", "image/gif"}, c.mime) {
		return c, errNotFound
	}
	if len(c.data) > maxCover {
		return c, errors.New("cover is too big")
	}
	return c, nil
}
