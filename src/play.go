package main

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Playing on the page, with the browser's own player. It plays one file, and
// links lead to other places in the book. pages/play.js, the only script we
// have, remembers the place and goes from one file to the next.

// playLink is somewhere to jump to: a chapter, a part or an episode.
type playLink struct {
	Title, When string
	Link        string
	Part        int    // for the script: the part to jump to,
	At          string // or the time in the whole book
	Now         bool   // what the player was opened at
}

type player struct {
	*item
	File  string // the ID of what to play, if anything
	At    string // seconds into it
	What  string // which part or episode that is
	Kind  string // what the links are
	Links []playLink
	Next  *playLink // the part after this one
	Parts bool      // whether there are several
	Nonce string    // lets the page run its script, and no other

	script forScript
}

// forScript is what play.js needs to know.
type forScript struct {
	Key    string    `json:"key"`
	Base   string    `json:"base"`
	Files  []string  `json:"files"`
	Starts []float64 `json:"starts"` // null if they aren't known
	Part   int       `json:"part"`   // from 0
	Asked  bool      `json:"asked"`  // for this place, instead of the saved one

	// For reporting how long someone listened.
	Item    string `json:"item"`
	Episode string `json:"episode"`
	Sitting string `json:"sitting"`
	Token   string `json:"token"`
}

func (d player) ForScript() (string, error) {
	b, err := json.Marshal(d.script)
	return string(b), err
}

func (d *player) link(name, value string) string {
	return "/play/" + d.ID + "?" + name + "=" + url.QueryEscape(value)
}

func (s *web) playPage(w http.ResponseWriter, r *http.Request) {
	it, err := s.n.apps.find(r, nil)
	var o *openItem
	if err == nil {
		o, err = s.n.openWhere(r.Context(), it, func(o *openItem) bool { return len(o.tracks())+len(o.Episodes) > 0 })
	}
	if err != nil {
		p := page{Title: "Play", Error: "This can't be played. Whoever has it may have gone offline, or it may have no audio. Try searching for it again."}
		if errors.Is(err, errUnavailable) {
			p.Error = "Nobody who has this can be reached right now. Try again later."
		}
		s.render(w, "play", p)
		return
	}
	// Only this page may load anything, and only from here. The nonce allows
	// the one script tag in the template.
	d := player{item: it, Nonce: rand.Text()}
	d.script = forScript{Key: "place/" + it.ID, Base: "/play/" + it.ID + "/", Asked: r.FormValue("at")+r.FormValue("part") != "",
		Item: it.ID, Sitting: rand.Text(), Token: *s.pageToken.Load()}
	h := w.Header()
	h.Set("Content-Security-Policy", h.Get("Content-Security-Policy")+"; media-src 'self'; img-src 'self'; connect-src 'self'; script-src 'nonce-"+d.Nonce+"'")
	if it.Podcast {
		d.episodes(s.n, o, r.FormValue("episode"))
	} else {
		at, _ := strconv.ParseFloat(r.FormValue("at"), 64)
		part, _ := strconv.Atoi(r.FormValue("part"))
		d.book(o, clampSeconds(at), part)
	}
	s.render(w, "play", page{Title: it.Title, Data: d})
}

// slack allows for a chapter and the file it starts in being rounded
// differently.
const slack = 0.5

// book finds what to play, given either a time in the whole book or a part.
func (d *player) book(o *openItem, at float64, part int) {
	tracks := o.tracks()
	starts, total, timed := make([]float64, len(tracks)), 0.0, true
	for i, f := range tracks {
		starts[i] = total
		total += f.Seconds
		timed = timed && f.Seconds > 0
	}
	if part >= 1 && part <= len(tracks) {
		at = starts[part-1]
	} else {
		if !timed {
			at = 0
		}
		part = 1
		for i := range tracks {
			if timed && starts[i] <= at+slack {
				part = i + 1
			}
		}
	}
	for _, f := range tracks {
		d.script.Files = append(d.script.Files, o.inos[f.ID])
	}
	if d.script.Part = part - 1; timed {
		d.script.Starts = starts
	}
	d.Parts = len(tracks) > 1
	d.File = d.script.Files[part-1]
	d.At = secondsText(max(0, at-starts[part-1]))
	partLink := func(i int) playLink {
		l := playLink{Title: fmt.Sprintf("Part %d of %d", i, len(tracks)), Link: d.link("part", strconv.Itoa(i)), Part: i, Now: i == part}
		if timed {
			l.When = clock(starts[i-1])
		}
		return l
	}
	if len(tracks) > 1 {
		d.What = partLink(part).Title
		if part < len(tracks) {
			next := partLink(part + 1)
			d.Next = &next
		}
	}
	if timed && len(o.Chapters) > 0 {
		d.Kind = "Chapters"
		now := -1
		for i, c := range o.Chapters {
			if c.Start <= at+slack {
				now = i
			}
			d.Links = append(d.Links, playLink{Title: cmp.Or(c.Title, fmt.Sprintf("Chapter %d", i+1)), When: clock(c.Start), Link: d.link("at", secondsText(c.Start)), At: secondsText(c.Start)})
		}
		if now >= 0 {
			d.Links[now].Now = true
		}
	} else if len(tracks) > 1 {
		d.Kind = "Parts"
		for i := range tracks {
			d.Links = append(d.Links, partLink(i+1))
		}
	}
}

// episodes lists a podcast's episodes, newest first, and plays the one with
// this ID.
func (d *player) episodes(n *Node, o *openItem, id string) {
	d.Kind = "Episodes"
	if e, ok := n.episode(o, id); ok {
		d.File, d.At, d.What = o.inos[e.File], "0", e.Title
		d.script.Key += "/" + id
		d.script.Episode = id
		d.script.Files = []string{d.File}
	}
	eps := slices.Clone(o.Episodes)
	slices.SortStableFunc(eps, func(a, b Episode) int { return cmp.Compare(b.Published, a.Published) })
	for _, e := range eps {
		eid := n.catalog.episodeID(o.item, e)
		l := playLink{Title: e.Title, Link: d.link("episode", eid), Now: eid == id}
		if e.Published > 0 {
			l.When = time.UnixMilli(e.Published).Format("2 January 2006")
		}
		d.Links = append(d.Links, l)
	}
}

// onPage is who the statistics for listening on the page belong to, if no
// login for apps has the same name as the page's.
const onPage = "page"

func (s *web) listener() string {
	st := s.n.state()
	if st.Page != nil {
		if l := st.Apps.byName(st.Page.Name); l != nil {
			return l.ID
		}
	}
	return onPage
}

// listened hears from play.js how long someone has listened since last time.
// Their place stays in the browser.
func (s *web) listened(w http.ResponseWriter, r *http.Request) {
	number := func(name string) float64 {
		v, _ := strconv.ParseFloat(r.PostFormValue(name), 64)
		return clampSeconds(v)
	}
	it := s.n.Item(r.Context(), r.PostFormValue("item"), nil)
	if it == nil {
		http.NotFound(w, r)
		return
	}
	now := time.Now()
	sat := sitting{ID: shorten(r.PostFormValue("sitting"), 100), Player: "Shelfcat's page", Duration: it.Seconds, To: number("at")}
	seconds := min(number("seconds"), 3600)
	sat.From, sat.Started = max(0, sat.To-seconds), now.Add(-time.Duration(seconds*float64(time.Second))).UnixMilli()
	if id := r.PostFormValue("episode"); id != "" {
		o, err := s.n.OpenItem(r.Context(), it)
		if err != nil {
			s.n.apps.refuse(w, err)
			return
		}
		e, ok := s.n.episode(o, id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		sat.Episode, sat.EpTitle, sat.Duration = id, e.Title, o.file(e.File).Seconds
	}
	s.n.places.change(s.listener(), func(rec *Listener) { rec.sat(it, sat, seconds, now) })
	w.WriteHeader(http.StatusNoContent)
}

func (s *web) playScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	b, _ := pageFiles.ReadFile("pages/play.js")
	w.Write(b)
}

// playFile sends the player its audio, and nothing but audio.
func (s *web) playFile(w http.ResponseWriter, r *http.Request) {
	it, err := s.n.apps.find(r, nil)
	id := r.PathValue("file")
	if err == nil {
		_, err = s.n.openWhere(r.Context(), it, func(o *openItem) bool { return strings.HasPrefix(mimeType(o.files[id].Name), "audio/") })
	}
	if err != nil {
		s.n.apps.refuse(w, err)
		return
	}
	s.n.apps.serve(w, r, it, id)
}

func secondsText(s float64) string { return strconv.FormatFloat(s, 'f', -1, 64) }

// clock writes a time in a book like a player does.
func clock(seconds float64) string {
	t := int(seconds)
	if t < 3600 {
		return fmt.Sprintf("%d:%02d", t/60, t%60)
	}
	return fmt.Sprintf("%d:%02d:%02d", t/3600, t/60%60, t%60)
}
