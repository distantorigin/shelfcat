package main

import (
	"cmp"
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
		page, limit := pageOf(r)
		send(w, obj{"episodes": []any{}, "limit": limit, "page": page})
	})
	lib("/narrators", func(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool) {
		out := []obj{}
		for _, g := range narrators(v.in(podcasts, "")) {
			out = append(out, obj{"id": url.QueryEscape(base64.StdEncoding.EncodeToString([]byte(g.name))), "name": g.name, "numBooks": len(g.items)})
		}
		send(w, obj{"narrators": out})
	})
	lib("/stats", a.libraryStats)
	lib("/series/{id}", func(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool) {
		a.oneSeries(w, r, l, v)
	})
	// Nobody can make these here, so there aren't any.
	user("GET /api/collections", func(w http.ResponseWriter, r *http.Request, l *Login) { send(w, obj{"collections": []any{}}) })
	user("GET /api/playlists", func(w http.ResponseWriter, r *http.Request, l *Login) { send(w, obj{"playlists": []any{}}) })

	user("GET /api/series/{id}", func(w http.ResponseWriter, r *http.Request, l *Login) {
		a.oneSeries(w, r, l, a.n.View(r.Context()))
	})
	user("GET /api/authors/{id}", func(w http.ResponseWriter, r *http.Request, l *Login) {
		for _, g := range a.authors(a.n.View(r.Context()).in(false, "")) {
			if g.id == r.PathValue("id") {
				o := a.authorJSON(g)
				o["libraryItems"] = a.listJSON(g.items)
				if strings.Contains(r.FormValue("include"), "series") {
					in := []obj{}
					for _, s := range a.series(a.n.View(r.Context()).in(false, "sequence")) {
						s.items = slices.DeleteFunc(s.items, func(it *item) bool { return !slices.Contains(g.items, it) })
						if len(s.items) > 0 {
							in = append(in, obj{"id": s.id, "name": s.name, "items": a.seriesItems(s.items)})
						}
					}
					o["series"] = in
				}
				send(w, o)
				return
			}
		}
		http.Error(w, "Not found", http.StatusNotFound)
	})
}

func (a *appServer) oneSeries(w http.ResponseWriter, r *http.Request, l *Login, v *view) {
	for _, g := range a.series(v.in(false, "sequence")) {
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
}

// seriesItems lists books with their number in the series they're shown in.
func (a *appServer) seriesItems(items []*item) []obj {
	out := a.listJSON(items)
	for i, it := range items {
		out[i]["media"].(obj)["metadata"].(obj)["series"] = a.inSeries(it)
	}
	return out
}

func (a *appServer) libraryStats(w http.ResponseWriter, r *http.Request, l *Login, v *view, podcasts bool) {
	items, authors := slices.Clone(v.in(podcasts, "")), a.authors(v.in(podcasts, ""))
	var size int64
	var seconds float64
	for _, it := range items {
		size += it.Size
		seconds += it.Seconds
	}
	top := func(what string, value func(*item) float64) []obj {
		slices.SortStableFunc(items, func(a, b *item) int { return cmp.Compare(value(b), value(a)) })
		out := []obj{}
		for _, it := range items[:min(len(items), 10)] {
			out = append(out, obj{"id": it.ID, "title": it.Title, what: value(it)})
		}
		return out
	}
	o := obj{
		"largestItems": top("size", func(it *item) float64 { return float64(it.Size) }),
		"longestItems": top("duration", func(it *item) float64 { return it.Seconds }),
		"totalItems":   len(items), "totalSize": size, "totalDuration": seconds, "numAudioTracks": len(items),
		"totalGenres": 0, "genresWithCount": []any{},
	}
	if !podcasts {
		slices.SortStableFunc(authors, func(a, b group) int { return len(b.items) - len(a.items) })
		most := []obj{}
		for _, g := range authors[:min(len(authors), 10)] {
			most = append(most, obj{"id": g.id, "name": g.name, "count": len(g.items)})
		}
		o["totalAuthors"], o["authorsWithCount"] = len(authors), most
	}
	send(w, o)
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
	f := r.FormValue("filter")
	inSeries := strings.HasPrefix(f, "series.")
	if f != "" && f != "all" {
		keep := a.filter(f, l)
		var some []*item
		for _, it := range all {
			if keep(it) {
				some = append(some, it)
			}
		}
		if inSeries && order != "addedAt" {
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
	list := a.listJSON
	collapse := r.FormValue("collapseseries") == "1" && !podcasts && !inSeries
	if inSeries {
		list = func(items []*item) []obj {
			out := a.listJSON(items)
			for i, it := range items {
				if it.series != "" {
					out[i]["media"].(obj)["metadata"].(obj)["series"] = a.inSeries(it)
				}
			}
			return out
		}
	}
	var whole map[string]group
	if collapse {
		all, whole = a.collapse(all)
	}
	results := list(cut(r, all))
	if collapse {
		for i, it := range cut(r, all) {
			if g, ok := whole[it.ID]; ok {
				ids := []string{}
				for _, b := range g.items {
					ids = append(ids, b.ID)
				}
				results[i]["collapsedSeries"] = obj{"id": g.id, "name": g.name, "nameIgnorePrefix": g.name, "libraryItemIds": ids, "numBooks": len(ids), "sequence": orNil(it.number)}
			}
		}
	}
	p := paged(r, results, len(all))
	p["collapseseries"] = collapse
	p["mediaType"] = mediaType(podcasts)
	send(w, p)
}

// collapse leaves one book for each series, and says which series they stand for.
func (a *appServer) collapse(items []*item) (out []*item, whole map[string]group) {
	whole = map[string]group{}
	series := map[string]group{}
	for _, g := range a.series(items) {
		series[g.id] = g
	}
	for _, it := range items {
		if it.series != "" {
			g, ok := series[a.seriesID(it.series)]
			if !ok {
				continue // its series is there already
			}
			delete(series, g.id)
			whole[it.ID] = g
		}
		out = append(out, it)
	}
	return out, whole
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
	readers := []string{}
	for _, g := range narrators(items) {
		readers = append(readers, g.name)
	}
	authors, series := a.authors(items), a.series(items)
	return obj{
		"authors": names(authors), "series": names(series), "narrators": readers, "genres": []any{}, "tags": []any{},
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

func narrators(items []*item) []group {
	return groupBy(items, func(s string) string { return s }, (*item).narrators)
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
		o := a.itemJSON(it)
		if !podcasts {
			a.addPeople(o["media"].(obj)["metadata"].(obj), it)
		}
		hits = append(hits, obj{"libraryItem": o})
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
	authors, series, readers := []obj{}, []obj{}, []obj{}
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
	for _, g := range narrators(found) {
		if matches(g) && len(readers) < limit {
			readers = append(readers, obj{"name": g.name, "numBooks": len(g.items)})
		}
	}
	send(w, obj{"book": hits, "narrators": readers, "tags": []any{}, "genres": []any{}, "series": series, "authors": authors})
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

	// groups shows the series or authors of the newest books.
	groups := func(id, label, key, typ string, gs []group, show func(group) obj) {
		added := func(g group) (at int64) {
			for _, it := range g.items {
				at = max(at, it.Added)
			}
			return at
		}
		slices.SortStableFunc(gs, func(a, b group) int { return cmp.Compare(added(b), added(a)) })
		var list []obj
		for _, g := range gs[:min(len(gs), limit)] {
			list = append(list, show(g))
		}
		shelf(id, label, key, typ, list, len(gs))
	}
	if !podcasts {
		groups("recent-series", "Recent Series", "LabelRecentSeries", "series", a.series(v.in(false, "sequence")), a.seriesJSON)
	}

	var fresh []*item
	for _, it := range recent {
		if !touched[it.ID] {
			fresh = append(fresh, it)
		}
	}
	mrand.Shuffle(len(fresh), func(i, j int) { fresh[i], fresh[j] = fresh[j], fresh[i] })
	shelf("discover", "Discover", "LabelDiscover", kind, a.listJSON(fresh[:min(len(fresh), limit)]), len(fresh))
	shelf("listen-again", "Listen Again", "LabelListenAgain", playing, first(again), len(again))
	if !podcasts {
		groups("newest-authors", "Newest Authors", "LabelNewestAuthors", "authors", a.authors(recent), a.authorJSON)
	}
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
