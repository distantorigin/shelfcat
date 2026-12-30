package main

import (
	"net/http"
	"slices"
	"strconv"
	"time"
)

// ---- Places, bookmarks and statistics ----

func (a *appServer) meRoutes(user func(string, func(http.ResponseWriter, *http.Request, *Login))) {
	places := a.n.places
	user("GET /api/me/progress", func(w http.ResponseWriter, r *http.Request, l *Login) {
		send(w, obj{"mediaProgress": a.user(l)["mediaProgress"]})
	})
	get := func(w http.ResponseWriter, r *http.Request, l *Login) {
		p, ok := places.get(l.ID, r.PathValue("id"), r.PathValue("episode"))
		if !ok {
			a.refuse(w, errNotFound)
			return
		}
		send(w, p.forApps(l.ID))
	}
	user("GET /api/me/progress/{id}", get)
	user("GET /api/me/progress/{id}/{episode}", get)
	user("GET /api/me/progress/{id}/remove-from-continue-listening", func(w http.ResponseWriter, r *http.Request, l *Login) {
		places.change(l.ID, func(rec *Listener) {
			if p := rec.Progress[r.PathValue("id")]; p != nil {
				p.Hidden = true
			}
		})
		send(w, a.user(l))
	})
	update := func(w http.ResponseWriter, r *http.Request, l *Login) {
		var u progressUpdate
		if !receive(w, r, &u) {
			return
		}
		u.LibraryItemID, u.EpisodeID = r.PathValue("id"), r.PathValue("episode")
		if err := a.setProgress(r, l, u); err != nil {
			a.refuse(w, err)
			return
		}
		w.Write([]byte("OK"))
	}
	user("PATCH /api/me/progress/{id}", update)
	user("PATCH /api/me/progress/{id}/{episode}", update)
	user("PATCH /api/me/progress/batch/update", func(w http.ResponseWriter, r *http.Request, l *Login) {
		var us []progressUpdate
		if !receive(w, r, &us) {
			return
		}
		for _, u := range us[:min(len(us), 1000)] {
			if err := a.setProgress(r, l, u); err != nil {
				a.n.logf("updating a place: %v", err)
			}
		}
		w.Write([]byte("OK"))
	})
	user("DELETE /api/me/progress/{id}", func(w http.ResponseWriter, r *http.Request, l *Login) {
		places.change(l.ID, func(rec *Listener) { rec.discard(r.PathValue("id"), time.Now()) })
		a.tell(l.ID, "user_updated", a.user(l))
		w.Write([]byte("OK"))
	})
	user("GET /api/me/items-in-progress", func(w http.ResponseWriter, r *http.Request, l *Login) {
		_, limit := pageOf(r)
		if limit == 0 {
			limit = 25
		}
		v, items := a.n.View(r.Context()), []obj{}
		for _, p := range places.all(l.ID) {
			if p.started() && !p.Finished && len(items) < limit {
				items = append(items, a.progressItem(v, p))
			}
		}
		send(w, obj{"libraryItems": items})
	})

	mark := func(w http.ResponseWriter, r *http.Request, l *Login) {
		var b struct {
			Time  *float64
			Title string
		}
		if !receive(w, r, &b) {
			return
		}
		if b.Time == nil || b.Title == "" {
			http.Error(w, "Invalid bookmark", http.StatusBadRequest)
			return
		}
		out := Bookmark{r.PathValue("id"), shorten(b.Title, 1000), clampSeconds(*b.Time), time.Now().UnixMilli()}
		places.change(l.ID, func(rec *Listener) {
			for i := range rec.Bookmarks {
				if o := &rec.Bookmarks[i]; o.LibraryItemID == out.LibraryItemID && o.Time == out.Time {
					o.Title = out.Title
					out = *o
					return
				}
			}
			if len(rec.Bookmarks) < 10000 {
				rec.Bookmarks = append(rec.Bookmarks, out)
			}
		})
		a.tell(l.ID, "user_updated", a.user(l))
		send(w, out)
	}
	user("POST /api/me/item/{id}/bookmark", mark)
	user("PATCH /api/me/item/{id}/bookmark", mark)
	user("DELETE /api/me/item/{id}/bookmark/{time}", func(w http.ResponseWriter, r *http.Request, l *Login) {
		at, err := strconv.ParseFloat(r.PathValue("time"), 64)
		if err != nil {
			http.Error(w, "Invalid time", http.StatusBadRequest)
			return
		}
		places.change(l.ID, func(rec *Listener) {
			rec.Bookmarks = slices.DeleteFunc(rec.Bookmarks, func(b Bookmark) bool { return b.LibraryItemID == r.PathValue("id") && b.Time == at })
		})
		a.tell(l.ID, "user_updated", a.user(l))
		w.Write([]byte("OK"))
	})

	bookmarks := func(w http.ResponseWriter, r *http.Request, l *Login) {
		out, id := []Bookmark{}, r.PathValue("id")
		places.with(l.ID, func(rec *Listener) {
			for _, b := range rec.Bookmarks {
				if id == "" || b.LibraryItemID == id {
					out = append(out, b)
				}
			}
		})
		send(w, obj{"bookmarks": out})
	}
	user("GET /api/me/bookmarks", bookmarks)
	user("GET /api/me/bookmarks/{id}", bookmarks)

	// We don't suggest the next in a series, so there's nothing to hide.
	series := func(w http.ResponseWriter, r *http.Request, l *Login) { send(w, a.user(l)) }
	user("GET /api/me/series/{id}/remove-from-continue-listening", series)
	user("GET /api/me/series/{id}/readd-to-continue-listening", series)

	user("GET /api/me/stats/year/{year}", func(w http.ResponseWriter, r *http.Request, l *Login) {
		year, err := strconv.Atoi(r.PathValue("year"))
		if err != nil || year < 2000 || year > 9999 {
			http.Error(w, "Invalid year", http.StatusBadRequest)
			return
		}
		var out obj
		places.with(l.ID, func(rec *Listener) { out = rec.year(year) })
		send(w, out)
	})
	user("GET /api/me/listening-stats", func(w http.ResponseWriter, r *http.Request, l *Login) {
		week, items := map[string]float64{}, obj{}
		var total, today float64
		var days map[string]float64
		recent := []obj{}
		places.with(l.ID, func(rec *Listener) {
			total, days = rec.dayTotals()
			for _, s := range slices.Backward(rec.Sessions) {
				if len(recent) < 10 {
					recent = append(recent, a.sittingJSON(l, s))
				}
			}
			for id, h := range rec.Books {
				b := Book{Title: h.Title, Author: h.Author}
				if i := slices.IndexFunc(rec.Sessions, func(s *sitting) bool { return s.Item == id }); i >= 0 {
					b = rec.Sessions[i].Book
				}
				items[id] = obj{"id": id, "timeListening": h.Seconds, "mediaMetadata": a.heardJSON(b)}
			}
		})
		for d, s := range days {
			if t, err := time.Parse(time.DateOnly, d); err == nil {
				week[t.Weekday().String()] += s
			}
		}
		today = days[time.Now().Format(time.DateOnly)]
		send(w, obj{"totalTime": total, "items": items, "days": days, "dayOfWeek": week, "today": today, "recentSessions": recent})
	})
	sessions := func(w http.ResponseWriter, r *http.Request, l *Login) {
		id, episode := r.PathValue("id"), r.PathValue("episode")
		page, _ := strconv.Atoi(r.FormValue("page"))
		per, _ := strconv.Atoi(r.FormValue("itemsPerPage"))
		if per <= 0 {
			per = 10
		}
		page, per = max(0, min(page, maxSittings)), min(per, maxSittings)
		out, total := []obj{}, 0
		places.with(l.ID, func(rec *Listener) {
			for _, s := range slices.Backward(rec.Sessions) {
				if id != "" && (s.Item != id || s.Episode != episode) {
					continue
				}
				if total >= page*per && len(out) < per {
					out = append(out, a.sittingJSON(l, s))
				}
				total++
			}
		})
		send(w, obj{"total": total, "numPages": (total + per - 1) / per, "page": page, "itemsPerPage": per, "sessions": out})
	}
	user("GET /api/me/listening-sessions", sessions)
	user("GET /api/me/item/listening-sessions/{id}", sessions)
	user("GET /api/me/item/listening-sessions/{id}/{episode}", sessions)
}

// heardJSON describes something in someone's statistics.
func (a *appServer) heardJSON(b Book) obj {
	if b.Podcast {
		return obj{"title": b.Title, "author": b.Author, "genres": []any{}, "explicit": false, "type": "episodic"}
	}
	meta := obj{"title": b.Title, "authorName": b.Author, "narratorName": b.Narrator, "seriesName": b.Series,
		"genres": []any{}, "explicit": false, "abridged": false}
	a.addPeople(meta, a.n.catalog.newItem(b, itemKey(&b)))
	return meta
}

func (a *appServer) sittingJSON(l *Login, s *sitting) obj {
	title := s.Book.Title
	if s.Episode != "" {
		title = s.EpTitle
	}
	at := time.UnixMilli(s.Updated)
	return obj{
		"id": s.ID, "userId": l.ID, "libraryId": a.libraryID(s.Book.Podcast), "libraryItemId": s.Item, "bookId": orNil(s.Item),
		"episodeId": orNil(s.Episode), "mediaType": mediaType(s.Book.Podcast), "chapters": []any{},
		"mediaMetadata": a.heardJSON(s.Book), "displayTitle": title, "displayAuthor": s.Book.Author, "coverPath": nil, "duration": s.Duration, "playMethod": 0,
		"mediaPlayer": s.Player, "deviceInfo": obj{"id": s.ID, "userId": l.ID, "deviceId": "", "clientName": s.Player}, "serverVersion": absVersion, "date": at.Format(time.DateOnly),
		"dayOfWeek": at.Weekday().String(), "timeListening": s.Seconds, "startTime": s.From, "currentTime": s.To,
		"startedAt": s.Started, "updatedAt": s.Updated,
	}
}

func (a *appServer) setProgress(r *http.Request, l *Login, u progressUpdate) error {
	old, had := a.n.places.get(l.ID, u.LibraryItemID, u.EpisodeID)
	var hint *Book
	if had {
		hint = &old.Book
	}
	it := a.n.Item(r.Context(), u.LibraryItemID, hint)
	if had && !it.covers(&old.Book) {
		it = a.n.catalog.newItem(old.Book, itemKey(&old.Book)) // nobody who has it is online
	}
	if it == nil {
		return errNotFound
	}
	title := old.EpTitle
	if u.EpisodeID != "" && title == "" {
		o, err := a.n.OpenItem(r.Context(), it)
		if err != nil {
			return err
		}
		e, ok := a.n.episode(o, u.EpisodeID)
		if !ok {
			return errNotFound
		}
		title = e.Title
	}
	p := a.progress(l, it, u.EpisodeID, title, u, time.Now())
	if had && u.CurrentTime != nil && u.IsFinished == nil {
		a.n.places.change(l.ID, func(rec *Listener) { rec.moved(it, old) })
		a.n.keepLiked(l.ID, it)
	}
	a.tell(l.ID, "user_item_progress_updated", obj{"id": p["id"], "data": p})
	return nil
}
