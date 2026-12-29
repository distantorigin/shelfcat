package main

import (
	"encoding/base64"
	mrand "math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ---- Libraries ----

func (a *appServer) libraryID(podcasts bool) string {
	return a.n.catalog.id("library", strconv.FormatBool(podcasts))
}

func (a *appServer) library(v *view, podcasts bool) obj {
	id := a.libraryID(podcasts)
	name, icon, media := "Everyone's books", "database", "book"
	if podcasts {
		name, icon, media = "Everyone's podcasts", "podcast", "podcast"
	}
	var size int64
	var seconds float64
	items := v.in(podcasts, "")
	for _, it := range items {
		size += it.Size
		seconds += it.Seconds
	}
	return obj{
		"id": id, "name": name, "icon": icon, "mediaType": media, "provider": "google", "displayOrder": 1,
		"folders":  []obj{{"id": id, "fullPath": "/shelfcat", "libraryId": id, "addedAt": 0}},
		"settings": obj{"coverAspectRatio": 1, "disableWatcher": true, "audiobooksOnly": false, "hideSingleBookSeries": false},
		"lastScan": time.Now().UnixMilli(), "createdAt": 0, "lastUpdate": 0,
		"stats": obj{"totalItems": len(items), "totalSize": size, "totalDuration": seconds, "numAudioFiles": len(items)},
	}
}

func (a *appServer) libraryRoutes(user func(string, func(http.ResponseWriter, *http.Request, *Login))) {
	// lib wraps handlers for one library.
	lib := func(path string, h func(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool)) {
		user("GET /api/libraries/{lib}"+path, func(w http.ResponseWriter, r *http.Request, l *Login) {
			for _, podcasts := range []bool{false, true} {
				if r.PathValue("lib") == a.libraryID(podcasts) {
					h(w, r, l, a.n.View(r.Context()), podcasts)
					return
				}
			}
			http.Error(w, "Library not found", http.StatusNotFound)
		})
	}
	empty := func(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool) {
		send(w, paged(r, []any{}, 0))
	}
	lib("", func(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool) {
		if strings.Contains(r.FormValue("include"), "filterdata") {
			send(w, obj{"filterdata": a.filterData(v, podcasts), "issues": 0, "numUserPlaylists": 0, "library": a.library(v, podcasts)})
			return
		}
		send(w, a.library(v, podcasts))
	})
	lib("/filterdata", func(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool) {
		send(w, a.filterData(v, podcasts))
	})
	lib("/items", a.items)
	lib("/personalized", a.shelves)
	lib("/search", a.search)
	lib("/series", func(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool) {
		groups := a.series(v.in(podcasts, "sequence"))
		out := []obj{}
		for _, g := range cut(r, groups) {
			out = append(out, a.seriesJSON(g))
		}
		send(w, paged(r, out, len(groups)))
	})
	lib("/authors", func(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool) {
		groups := a.authors(v.in(podcasts, ""))
		out := []obj{}
		for _, g := range cut(r, groups) {
			out = append(out, a.authorJSON(g))
		}
		p := paged(r, out, len(groups))
		p["authors"] = out // where older apps look
		send(w, p)
	})
	lib("/collections", empty)
	lib("/playlists", empty)
	lib("/recent-episodes", func(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool) {
		send(w, obj{"episodes": []any{}, "limit": 0, "page": 0})
	})

	user("GET /api/series/{id}", func(w http.ResponseWriter, r *http.Request, l *Login) {
		for _, g := range a.series(a.n.View(r.Context()).in(false, "sequence")) {
			if g.id == r.PathValue("id") {
				o, ids := a.seriesJSON(g), []string{}
				done := []string{}
				for _, it := range g.items {
					ids = append(ids, it.ID)
					if p, ok := a.n.places.get(l.ID, it.ID, ""); ok && p.Finished {
						done = append(done, it.ID)
					}
				}
				o["progress"] = obj{"libraryItemIds": ids, "libraryItemIdsFinished": done, "isFinished": len(done) == len(ids)}
				send(w, o)
				return
			}
		}
		http.Error(w, "Not found", http.StatusNotFound)
	})
	user("GET /api/authors/{id}", func(w http.ResponseWriter, r *http.Request, l *Login) {
		for _, g := range a.authors(a.n.View(r.Context()).in(false, "")) {
			if g.id == r.PathValue("id") {
				o := a.authorJSON(g)
				o["libraryItems"] = a.listJSON(g.items)
				send(w, o)
				return
			}
		}
		http.Error(w, "Not found", http.StatusNotFound)
	})
}

func pageOf(r *http.Request) (page, limit int) {
	limit, _ = strconv.Atoi(r.FormValue("limit"))
	page, _ = strconv.Atoi(r.FormValue("page"))
	return min(max(0, page), 1<<20), min(max(0, limit), 1<<20)
}

// cut returns the part of a list that the request asks for.
func cut[T any](r *http.Request, all []T) []T {
	page, limit := pageOf(r)
	if limit == 0 {
		return all
	}
	from := min(page*limit, len(all))
	return all[from:min(from+limit, len(all))]
}

func paged(r *http.Request, results any, total int) obj {
	page, limit := pageOf(r)
	return obj{
		"results": results, "total": total, "limit": limit, "page": page, "offset": page * limit, "sortBy": r.FormValue("sort"),
		"sortDesc": r.FormValue("desc") == "1", "filterBy": r.FormValue("filter"), "minified": r.FormValue("minified") == "1",
		"collapseseries": false, "include": r.FormValue("include"),
	}
}

func (a *appServer) items(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool) {
	order := r.FormValue("sort")
	all := v.in(podcasts, order)
	if f := r.FormValue("filter"); f != "" && f != "all" {
		keep := a.filter(f, l)
		var some []*item
		for _, it := range all {
			if keep(it) {
				some = append(some, it)
			}
		}
		if strings.HasPrefix(f, "series.") && order != "addedAt" {
			slices.SortStableFunc(some, func(a, b *item) int { return compareNumbers(a.number, b.number) })
		}
		all = some
	}
	switch {
	case order == "random":
		all = slices.Clone(all)
		mrand.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
	case r.FormValue("desc") == "1":
		all = slices.Clone(all)
		slices.Reverse(all)
	}
	p := paged(r, a.listJSON(cut(r, all)), len(all))
	p["mediaType"] = mediaType(podcasts)
	send(w, p)
}

func mediaType(podcasts bool) string {
	if podcasts {
		return "podcast"
	}
	return "book"
}

// filter understands Audiobookshelf's filters: a group, a dot, and a value
// in base64. Filters on things we don't know about match nothing.
func (a *appServer) filter(f string, l *Login) func(*item) bool {
	group, enc, _ := strings.Cut(f, ".")
	if s, err := url.PathUnescape(enc); err == nil {
		enc = s
	}
	b, _ := base64.RawStdEncoding.DecodeString(strings.TrimRight(enc, "="))
	value := string(b)
	switch group {
	case "authors":
		return func(it *item) bool {
			return slices.ContainsFunc(it.authors, func(name string) bool { return a.authorID(name) == value })
		}
	case "narrators":
		return func(it *item) bool { return slices.Contains(strings.Split(it.Narrator, ", "), value) }
	case "series":
		if value == "no-series" {
			return func(it *item) bool { return it.series == "" }
		}
		return func(it *item) bool { return it.series != "" && a.seriesID(it.series) == value }
	case "ebooks":
		return func(it *item) bool { return (it.Ebook != "") == (value == "ebook") }
	case "progress":
		by := map[string]Progress{}
		for _, p := range a.n.places.all(l.ID) {
			by[p.Item] = p
		}
		return func(it *item) bool {
			p := by[it.ID]
			switch value {
			case "finished":
				return p.Finished
			case "not-finished":
				return !p.Finished
			case "not-started":
				return !p.started() && !p.Finished
			case "in-progress":
				return p.started() && !p.Finished
			}
			return false
		}
	}
	return func(*item) bool { return false }
}

func (a *appServer) filterData(v *view, podcasts bool) obj {
	items := v.in(podcasts, "")
	names := func(gs []group) []obj {
		out := []obj{}
		for _, g := range gs {
			out = append(out, obj{"id": g.id, "name": g.name})
		}
		return out
	}
	seen, narrators := map[string]bool{}, []string{}
	for _, it := range items {
		for _, s := range strings.Split(it.Narrator, ", ") {
			if s != "" && !seen[s] {
				seen[s] = true
				narrators = append(narrators, s)
			}
		}
	}
	slices.Sort(narrators)
	authors, series := a.authors(items), a.series(items)
	return obj{
		"authors": names(authors), "series": names(series), "narrators": narrators, "genres": []any{}, "tags": []any{},
		"languages": []any{}, "publishers": []any{}, "publishedDecades": []any{}, "bookCount": len(items),
		"authorCount": len(authors), "seriesCount": len(series), "podcastCount": 0, "numIssues": 0, "loadedAt": time.Now().UnixMilli(),
	}
}

// group is a series or an author.
type group struct {
	id, name string
	items    []*item
}

func (a *appServer) authorID(name string) string { return a.n.catalog.id("author", normal(name)) }
func (a *appServer) seriesID(name string) string { return a.n.catalog.id("series", normal(name)) }

func (a *appServer) authors(items []*item) []group {
	return groupBy(items, a.authorID, func(it *item) []string { return it.authors })
}

func (a *appServer) series(items []*item) []group {
	return groupBy(items, a.seriesID, func(it *item) []string {
		if it.series == "" {
			return nil
		}
		return []string{it.series}
	})
}

// groupBy keeps the order of items within each group.
func groupBy(items []*item, id func(string) string, names func(*item) []string) []group {
	at, ids := map[string]int{}, map[string]string{}
	var out []group
	for _, it := range items {
		for _, name := range names(it) {
			k := ids[name]
			if k == "" {
				k = id(name)
				ids[name] = k
			}
			i, ok := at[k]
			if !ok {
				i = len(out)
				at[k] = i
				out = append(out, group{id: k, name: name})
			}
			out[i].items = append(out[i].items, it)
		}
	}
	slices.SortFunc(out, func(a, b group) int { return strings.Compare(normal(a.name), normal(b.name)) })
	return out
}

func (a *appServer) seriesJSON(g group) obj {
	return obj{"id": g.id, "name": g.name, "nameIgnorePrefix": g.name, "description": nil, "libraryId": a.libraryID(false),
		"addedAt": 0, "updatedAt": 0, "books": a.listJSON(g.items), "type": "series"}
}

func (a *appServer) authorJSON(g group) obj {
	return obj{"id": g.id, "name": g.name, "lastFirst": lastFirst(g.name), "asin": nil, "description": nil, "imagePath": nil, "libraryId": a.libraryID(false),
		"addedAt": 0, "updatedAt": 0, "numBooks": len(g.items)}
}

func (a *appServer) listJSON(items []*item) []obj {
	out := make([]obj, len(items))
	for i, it := range items {
		out[i] = a.itemJSON(it)
	}
	return out
}

func (a *appServer) search(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool) {
	query := r.FormValue("q")
	limit, _ := strconv.Atoi(r.FormValue("limit"))
	if limit <= 0 {
		limit = 25 // Audiobookshelf says 12, but this is how apps search everyone
	}
	found := a.n.SearchItems(r.Context(), query, podcasts)
	hits := []obj{}
	for _, it := range found[:min(len(found), limit)] {
		hits = append(hits, obj{"libraryItem": a.itemJSON(it)})
	}
	if podcasts {
		send(w, obj{"podcast": hits, "tags": []any{}, "genres": []any{}, "episodes": []any{}})
		return
	}
	want := strings.Fields(normal(query))
	matches := func(g group) bool {
		name := " " + normal(g.name)
		return len(want) > 0 && !slices.ContainsFunc(want, func(w string) bool { return !strings.Contains(name, " "+w) })
	}
	authors, series, narrators := []obj{}, []obj{}, []obj{}
	for _, g := range a.authors(v.in(false, "")) {
		if matches(g) && len(authors) < limit {
			authors = append(authors, a.authorJSON(g))
		}
	}
	for _, g := range a.series(v.in(false, "sequence")) {
		if matches(g) && len(series) < limit {
			o := a.seriesJSON(g)
			delete(o, "books")
			series = append(series, obj{"series": o, "books": a.listJSON(g.items)})
		}
	}
	byNarrator := groupBy(found, func(s string) string { return s }, func(it *item) []string {
		return slices.DeleteFunc(strings.Split(it.Narrator, ", "), func(s string) bool { return s == "" })
	})
	for _, g := range byNarrator {
		if matches(g) && len(narrators) < limit {
			narrators = append(narrators, obj{"name": g.name, "numBooks": len(g.items)})
		}
	}
	send(w, obj{"book": hits, "narrators": narrators, "tags": []any{}, "genres": []any{}, "series": series, "authors": authors})
}

// shelves is the home page of the apps.
func (a *appServer) shelves(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool) {
	_, limit := pageOf(r)
	if limit == 0 {
		limit = 10
	}
	out := []obj{}
	shelf := func(id, label, key, typ string, entities []obj, total int) {
		if len(entities) > 0 {
			out = append(out, obj{"id": id, "label": label, "labelStringKey": key, "type": typ, "entities": entities, "total": total})
		}
	}
	kind := mediaType(podcasts)
	playing := kind
	if podcasts {
		playing = "episode"
	}

	listen, read, again := []obj{}, []obj{}, []obj{}
	touched := map[string]bool{}
	for _, p := range a.n.places.all(l.ID) {
		touched[p.Item] = true
		if p.Book.Podcast != podcasts || p.Hidden || !(p.started() || p.Finished) {
			continue
		}
		e := a.progressItem(v, p)
		switch {
		case p.Finished:
			again = append(again, e)
		case p.Current == 0:
			read = append(read, e)
		default:
			listen = append(listen, e)
		}
	}
	first := func(s []obj) []obj { return s[:min(len(s), limit)] }
	shelf("continue-listening", "Continue Listening", "LabelContinueListening", playing, first(listen), len(listen))
	shelf("continue-reading", "Continue Reading", "LabelContinueReading", kind, first(read), len(read))

	recent := v.in(podcasts, "addedAt")
	newest := slices.Clone(recent[max(0, len(recent)-limit):])
	slices.Reverse(newest)
	shelf("recently-added", "Recently Added", "LabelRecentlyAdded", kind, a.listJSON(newest), len(recent))

	var fresh []*item
	for _, it := range recent {
		if !touched[it.ID] {
			fresh = append(fresh, it)
		}
	}
	mrand.Shuffle(len(fresh), func(i, j int) { fresh[i], fresh[j] = fresh[j], fresh[i] })
	shelf("discover", "Discover", "LabelDiscover", kind, a.listJSON(fresh[:min(len(fresh), limit)]), len(fresh))
	shelf("listen-again", "Listen Again", "LabelListenAgain", playing, first(again), len(again))
	send(w, out)
}

// progressItem shows something a person has started, even if nobody who has
// it is online right now.
func (a *appServer) progressItem(v *view, p Progress) obj {
	it := v.byID[p.Item]
	if it == nil {
		it = a.n.catalog.newItem(p.Book, itemKey(&p.Book))
	}
	o := a.itemJSON(it)
	o["progressLastUpdate"] = p.Updated
	if p.Episode != "" {
		o["recentEpisode"] = obj{
			"libraryItemId": p.Item, "podcastId": p.Item, "id": p.Episode, "index": 1, "title": p.EpTitle, "duration": p.Duration,
			"season": "", "episode": "", "episodeType": "full", "subtitle": "", "description": "", "pubDate": nil,
			"publishedAt": nil, "chapters": []any{}, "addedAt": p.Started, "updatedAt": p.Updated,
		}
	}
	return o
}
