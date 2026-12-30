package main

import (
	"archive/zip"
	"context"
	"html"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- Items ----

// itemJSON describes an item the short way, as lists do.
func (a *appServer) itemJSON(it *item) obj {
	b := it.Book
	var coverPath any
	if b.Cover {
		coverPath = "/shelfcat/" + it.ID + "/cover"
	}
	media := obj{"id": it.ID, "coverPath": coverPath, "tags": []any{}, "size": b.Size}
	if b.Podcast {
		media["metadata"] = obj{"title": b.Title, "titleIgnorePrefix": b.Title, "author": b.Author, "description": nil, "releaseDate": nil,
			"genres": []any{}, "feedUrl": nil, "imageUrl": nil, "itunesPageUrl": nil, "itunesId": nil, "itunesArtistId": nil,
			"explicit": false, "language": nil, "type": "episodic"}
		media["numEpisodes"], media["autoDownloadEpisodes"], media["autoDownloadSchedule"] = b.Episodes, false, nil
		media["lastEpisodeCheck"], media["maxEpisodesToKeep"], media["maxNewEpisodesToDownload"] = 0, 0, 0
	} else {
		media["metadata"] = obj{"title": b.Title, "titleIgnorePrefix": b.Title, "subtitle": orNil(b.Subtitle), "authorName": b.Author,
			"authorNameLF": lastFirst(b.Author), "narratorName": b.Narrator, "seriesName": b.Series, "genres": []any{},
			"publishedYear": nil, "publishedDate": nil, "publisher": nil, "description": nil, "isbn": nil, "asin": nil,
			"language": nil, "explicit": false, "abridged": false}
		tracks := 0
		if it.hasAudio() {
			tracks = 1 // apps only look at whether there are any
		}
		media["numTracks"], media["numAudioFiles"], media["numChapters"] = tracks, tracks, 0
		media["duration"], media["ebookFormat"] = b.Seconds, orNil(b.Ebook)
	}
	return obj{
		"id": it.ID, "ino": it.ID, "oldLibraryItemId": nil, "libraryId": a.libraryID(b.Podcast), "folderId": a.libraryID(b.Podcast),
		"path": "/shelfcat/" + it.ID, "relPath": it.ID, "isFile": false, "mtimeMs": b.Added, "ctimeMs": b.Added, "birthtimeMs": b.Added,
		"addedAt": b.Added, "updatedAt": b.Added, "isMissing": false, "isInvalid": false, "mediaType": mediaType(b.Podcast),
		"media": media, "numFiles": 1, "size": b.Size,
	}
}

func orNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func fileMeta(it *item, f BookFile) obj {
	return obj{"filename": f.Name, "ext": "." + fileType(f.Name), "path": "/shelfcat/" + it.ID + "/" + f.Name, "relPath": f.Name,
		"size": f.Size, "mtimeMs": it.Added, "ctimeMs": it.Added, "birthtimeMs": it.Added}
}

func (o *openItem) audioJSON(f BookFile, index int) obj {
	return obj{"index": index, "ino": o.inos[f.ID], "metadata": fileMeta(o.item, f), "addedAt": o.Added, "updatedAt": o.Added,
		"format": fileType(f.Name), "duration": f.Seconds, "codec": fileType(f.Name), "mimeType": mimeType(f.Name),
		"exclude": false, "chapters": []any{}, "metaTags": obj{}}
}

func (o *openItem) trackJSON(f BookFile, index int, offset float64) obj {
	t := o.audioJSON(f, index)
	t["title"], t["startOffset"] = f.Name, offset
	t["contentUrl"] = "/api/items/" + o.ID + "/file/" + o.inos[f.ID]
	return t
}

func (o *openItem) trackList() (list []obj, total float64) {
	list = []obj{}
	for i, f := range o.tracks() {
		list = append(list, o.trackJSON(f, i+1, total))
		total += f.Seconds
	}
	return list, total
}

func (o *openItem) chaptersJSON() []obj {
	out := []obj{}
	for i, c := range o.Chapters {
		out = append(out, obj{"id": i, "start": c.Start, "end": c.End, "title": c.Title})
	}
	return out
}

func (a *appServer) episodeJSON(o *openItem, e Episode, index int) obj {
	f := o.file(e.File)
	return obj{
		"libraryItemId": o.ID, "podcastId": o.ID, "id": o.episodeIDs[index-1], "oldEpisodeId": nil, "index": index,
		"season": e.Season, "episode": e.Number, "episodeType": "full", "title": e.Title, "subtitle": e.Subtitle,
		"description": e.Description, "enclosure": nil, "guid": nil, "pubDate": nil, "chapters": []any{},
		"publishedAt": e.Published, "addedAt": e.Published, "updatedAt": e.Published, "duration": f.Seconds, "size": f.Size,
		"audioFile": o.audioJSON(f, 1), "audioTrack": o.trackJSON(f, 1, 0),
	}
}

func (o *openItem) file(id string) BookFile {
	for _, f := range o.Files {
		if f.ID == id {
			return f
		}
	}
	return BookFile{}
}

// expandedJSON describes an item in full.
func (a *appServer) expandedJSON(o *openItem) obj {
	out := a.itemJSON(o.item)
	media := out["media"].(obj)
	meta := media["metadata"].(obj)
	meta["description"], meta["descriptionPlain"] = orNil(o.Description), orNil(strings.ReplaceAll(html.UnescapeString(o.Description), "<br>", "\n"))
	meta["genres"], meta["language"] = append([]string{}, o.Genres...), orNil(o.Language)
	media["libraryItemId"] = o.ID
	files := []obj{}
	for _, f := range o.Files {
		kind := "audio"
		if audioTypes[fileType(f.Name)] == "" {
			kind = "image"
			if slices.Contains(ebookTypes, fileType(f.Name)) {
				kind = "ebook"
			}
		}
		files = append(files, obj{"ino": o.inos[f.ID], "metadata": fileMeta(o.item, f), "addedAt": o.Added, "updatedAt": o.Added,
			"isSupplementary": false, "fileType": kind})
	}
	out["libraryFiles"], out["numFiles"], out["lastScan"], out["scanVersion"] = files, len(files), nil, nil
	out["rssFeed"] = nil
	if o.Podcast {
		eps := []obj{}
		for i, e := range o.Episodes {
			eps = append(eps, a.episodeJSON(o, e, i+1))
		}
		media["episodes"], media["numEpisodes"] = eps, len(eps)
		return out
	}

	meta["publisher"], meta["publishedYear"] = orNil(o.Publisher), orNil(o.Year)
	a.addPeople(meta, o.item)
	tracks, total := o.trackList()
	audio := []obj{}
	for i, f := range o.tracks() {
		audio = append(audio, o.audioJSON(f, i+1))
	}
	media["tracks"], media["audioFiles"], media["chapters"] = tracks, audio, o.chaptersJSON()
	media["numTracks"], media["numAudioFiles"], media["numChapters"] = len(tracks), len(tracks), len(o.Chapters)
	media["ebookFile"], media["ebookFormat"] = nil, nil
	if total > 0 {
		media["duration"] = total
	}
	if f, ok := o.ebook(); ok {
		media["ebookFormat"] = fileType(f.Name)
		media["ebookFile"] = obj{"ino": o.inos[f.ID], "metadata": fileMeta(o.item, f), "ebookFormat": fileType(f.Name),
			"addedAt": o.Added, "updatedAt": o.Added}
	}
	return out
}

// addPeople adds the lists that go with the names in a description.
func (a *appServer) addPeople(meta obj, it *item) {
	authors, series := []obj{}, []obj{}
	for _, name := range it.authors {
		authors = append(authors, obj{"id": a.authorID(name), "name": name})
	}
	if it.series != "" {
		series = append(series, a.inSeries(it))
	}
	meta["authors"], meta["narrators"], meta["series"] = authors, append([]string{}, it.narrators()...), series
}

func (a *appServer) inSeries(it *item) obj {
	return obj{"id": a.seriesID(it.series), "name": it.series, "nameIgnorePrefix": it.series, "sequence": orNil(it.number)}
}

func (it *item) narrators() []string {
	return slices.DeleteFunc(strings.Split(it.Narrator, ", "), func(s string) bool { return s == "" })
}

// find looks up the item in a request's path.
func (a *appServer) find(r *http.Request, l *Login) (*item, error) {
	id := r.PathValue("id")
	var hint *Book
	if l != nil {
		a.n.places.with(l.ID, func(rec *Listener) {
			for _, p := range rec.Progress {
				if p.Item == id {
					b := p.Book
					hint = &b
					return
				}
			}
		})
	}
	if it := a.n.Item(r.Context(), id, hint); it != nil {
		return it, nil
	}
	if hint != nil {
		return nil, errUnavailable
	}
	return nil, errNotFound
}

// inPlace returns it with only the recording that someone has a place in. In
// another one, that would be the wrong part of the book.
func (a *appServer) inPlace(l *Login, it *item) *item {
	if p, ok := a.n.places.get(l.ID, it.ID, ""); ok && p.Current > 0 && !p.Finished {
		return it.recording(p.Duration)
	}
	return it
}

// openFor opens the recording that someone has a place in, or else another.
func (a *appServer) openFor(ctx context.Context, l *Login, it *item) (*openItem, error) {
	if only := a.inPlace(l, it); only != it {
		if o, err := a.n.OpenItem(ctx, only); err == nil {
			return o, nil
		}
	}
	return a.n.OpenItem(ctx, it)
}

func (a *appServer) getItem(w http.ResponseWriter, r *http.Request, l *Login) {
	it, err := a.find(r, l)
	var o *openItem
	if err == nil {
		o, err = a.openFor(r.Context(), l, it)
	}
	if err != nil {
		a.refuse(w, err)
		return
	}
	out := a.expandedJSON(o)
	if strings.Contains(r.FormValue("include"), "progress") {
		if p, ok := a.n.places.get(l.ID, it.ID, r.FormValue("episode")); ok {
			out["userMediaProgress"] = p.forApps(l.ID)
		}
	}
	// Apps switch to the library that a book says it's in.
	send(a.inSection(w, section{podcasts: it.Podcast, friends: a.lastSection(l).friends && !it.mine()}), out)
}

// getItems describes several items in full. Like Audiobookshelf, it leaves out
// any that it can't find.
func (a *appServer) getItems(w http.ResponseWriter, r *http.Request, l *Login) {
	var req struct{ LibraryItemIDs []string }
	if !receive(w, r, &req) {
		return
	}
	if len(req.LibraryItemIDs) == 0 || len(req.LibraryItemIDs) > 1000 {
		http.Error(w, "Invalid payload", http.StatusForbidden)
		return
	}
	found := make([]obj, len(req.LibraryItemIDs))
	few := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, id := range req.LibraryItemIDs {
		few <- struct{}{}
		wg.Go(func() {
			defer func() { <-few }()
			if it := a.n.Item(r.Context(), id, nil); it != nil {
				if o, err := a.n.OpenItem(r.Context(), it); err == nil {
					found[i] = a.expandedJSON(o)
				}
			}
		})
	}
	wg.Wait()
	send(w, obj{"libraryItems": append([]obj{}, slices.DeleteFunc(found, func(o obj) bool { return o == nil })...)})
}

func (a *appServer) getEpisode(w http.ResponseWriter, r *http.Request, l *Login) {
	it, err := a.find(r, l)
	var o *openItem
	if err == nil {
		o, err = a.n.OpenItem(r.Context(), it)
	}
	if err != nil {
		a.refuse(w, err)
		return
	}
	i := slices.Index(o.episodeIDs, r.PathValue("episode"))
	if i < 0 {
		a.refuse(w, errNotFound)
		return
	}
	send(w, a.episodeJSON(o, o.Episodes[i], i+1))
}

func (a *appServer) cover(w http.ResponseWriter, r *http.Request) {
	it, err := a.find(r, nil)
	var c cover
	if err == nil {
		c, err = a.n.Cover(r.Context(), it)
	}
	if err != nil {
		if r.Context().Err() == nil {
			a.refuse(w, err)
		}
		return
	}
	w.Header().Set("Content-Type", c.mime)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Write(c.data)
}

// ---- Files ----

func (a *appServer) file(w http.ResponseWriter, r *http.Request, l *Login) {
	it, err := a.find(r, l)
	if err != nil {
		a.refuse(w, err)
		return
	}
	id := r.PathValue("file")
	if id == "" {
		o, err := a.n.openWhere(r.Context(), it, func(o *openItem) bool { _, ok := o.ebook(); return ok })
		if err != nil {
			a.refuse(w, err)
			return
		}
		f, _ := o.ebook()
		id = o.inos[f.ID]
	}
	a.serve(w, r, it, id)
}

// download sends a whole item: the file itself if there's only one, or else a
// zip file.
func (a *appServer) download(w http.ResponseWriter, r *http.Request, l *Login) {
	it, err := a.find(r, l)
	var o *openItem
	if err == nil {
		o, err = a.openFor(r.Context(), l, it)
	}
	if err == nil && len(o.Files) == 0 {
		err = errNotFound
	}
	if err != nil {
		a.refuse(w, err)
		return
	}
	if len(o.Files) == 1 {
		a.serve(w, r, it, o.inos[o.Files[0].ID])
		return
	}
	name, bookID, _ := strings.Cut(o.source, "/")
	src := &source{a.n, name, bookID, nil}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": cleanName(it.Title) + ".zip"}))
	z := zip.NewWriter(w)
	for _, f := range o.Files {
		// Audio doesn't get any smaller, so don't try.
		to, err := z.CreateHeader(&zip.FileHeader{Name: f.Name, Method: zip.Store, Modified: time.UnixMilli(it.Added)})
		if err == nil {
			from := src.file(r.Context(), f)
			_, err = io.Copy(to, from)
			from.Close()
		}
		if err != nil {
			if r.Context().Err() == nil {
				a.n.logf("sending a zip file: %v", err)
				a.n.catalog.distrust(it, o.source)
			}
			panic(http.ErrAbortHandler) // as in serve
		}
	}
	z.Close()
}

// track serves a session's files. Only the app that started it knows its ID.
func (a *appServer) track(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	s := a.sessions[r.PathValue("id")]
	a.mu.Unlock()
	i, err := strconv.Atoi(r.PathValue("index"))
	if s == nil || err != nil || i < 0 || i > len(s.tracks) {
		a.refuse(w, errNotFound)
		return
	}
	a.serve(w, r, s.item, s.tracks[max(0, i-1)]) // podcasts may ask for 0 or 1
}

// serve sends a file from whichever friend has that same file.
func (a *appServer) serve(w http.ResponseWriter, r *http.Request, it *item, id string) {
	o, err := a.n.openWhere(r.Context(), it, func(o *openItem) bool { _, ok := o.files[id]; return ok })
	if err != nil {
		a.refuse(w, err)
		return
	}
	f := o.files[id]
	name, bookID, _ := strings.Cut(o.source, "/")
	src := (&source{a.n, name, bookID, nil}).file(r.Context(), f).(*resumer)
	defer src.Close()
	h := w.Header()
	h.Set("Content-Type", mimeType(f.Name))
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	h.Set("ETag", `"`+id+`"`)
	http.ServeContent(w, r, "", time.Time{}, src)
	if src.failed {
		// Better a broken connection than a file that ends early without
		// anyone noticing. Try someone else's copy next time.
		a.n.catalog.distrust(it, o.source)
		panic(http.ErrAbortHandler)
	}
}
