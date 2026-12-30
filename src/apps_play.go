package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

// ---- Playing ----

func (a *appServer) play(w http.ResponseWriter, r *http.Request, l *Login) {
	var req struct {
		DeviceInfo  obj
		MediaPlayer string
	}
	if !receive(w, r, &req) {
		return
	}
	a.n.catchUp(r.Context())
	it, err := a.find(r, l)
	var o *openItem
	epID := r.PathValue("episode")
	if err == nil {
		playable := func(o *openItem) bool {
			_, ok := a.n.episode(o, epID)
			return ok || epID == "" && len(o.tracks()) > 0
		}
		only := a.inPlace(l, it)
		if o, err = a.n.openWhere(r.Context(), only, playable); errors.Is(err, errUnavailable) && only != it && len(only.sources) < len(it.sources) {
			http.Error(w, "Whoever has the recording you were listening to can't be reached right now. To start another one from the beginning, discard your progress first", http.StatusServiceUnavailable)
			return
		}
	}
	if err != nil {
		a.refuse(w, err)
		return
	}
	now := time.Now()
	s := &playSession{id: rand.Text() + rand.Text(), login: l.ID, item: it, episode: epID, started: now, updated: now}
	s.device, _ = req.DeviceInfo["deviceId"].(string)
	tracks, total := o.trackList()
	chapters, title := o.chaptersJSON(), it.Title
	if epID != "" {
		e, _ := a.n.episode(o, epID)
		f := o.file(e.File)
		tracks, total, chapters, title = []obj{o.trackJSON(f, 1, 0)}, f.Seconds, []obj{}, e.Title
		s.epTitle = e.Title
	}
	for _, t := range tracks {
		s.tracks = append(s.tracks, t["ino"].(string))
	}
	s.duration = total
	if p, ok := a.n.places.get(l.ID, it.ID, epID); ok && !p.Finished {
		s.current = p.Current
		if total > 0 && p.Current > total {
			s.current = 0
		}
	}

	s.from, s.player = s.current, shorten(req.MediaPlayer, 100)

	device := obj{"id": s.id, "userId": l.ID, "deviceId": s.device, "manufacturer": "", "model": "", "sdkVersion": 0, "clientVersion": ""}
	for _, k := range []string{"manufacturer", "model", "sdkVersion", "clientVersion", "clientName", "deviceName"} {
		if v, ok := req.DeviceInfo[k]; ok && v != nil {
			device[k] = v
		}
	}
	item := a.expandedJSON(o)
	s.reply = obj{
		"id": s.id, "userId": l.ID, "libraryId": item["libraryId"], "libraryItemId": it.ID, "bookId": it.ID, "episodeId": orNil(epID),
		"mediaType": mediaType(it.Podcast), "mediaMetadata": item["media"].(obj)["metadata"], "chapters": chapters,
		"displayTitle": title, "displayAuthor": it.Author, "coverPath": item["media"].(obj)["coverPath"], "duration": total,
		"playMethod": 0, "mediaPlayer": req.MediaPlayer, "deviceInfo": device, "serverVersion": absVersion,
		"date": now.Format(time.DateOnly), "dayOfWeek": now.Weekday().String(), "timeListening": 0, "startTime": s.current,
		"currentTime": s.current, "startedAt": now.UnixMilli(), "updatedAt": now.UnixMilli(), "audioTracks": tracks, "libraryItem": item,
	}

	a.mu.Lock()
	for id, old := range a.sessions {
		if old.login == l.ID && old.device == s.device && s.device != "" || now.Sub(old.updated) > 36*time.Hour {
			delete(a.sessions, id)
		}
	}
	a.sessions[s.id] = s
	a.mu.Unlock()
	send(w, s.reply)
}

func (a *appServer) session(r *http.Request, l *Login) *playSession {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s := a.sessions[r.PathValue("id")]; s != nil && s.login == l.ID {
		return s
	}
	return nil
}

func (a *appServer) getSession(w http.ResponseWriter, r *http.Request, l *Login) {
	s := a.session(r, l)
	if s == nil {
		a.refuse(w, errNotFound)
		return
	}
	out := maps.Clone(s.reply)
	a.mu.Lock()
	out["currentTime"], out["timeListening"], out["updatedAt"] = s.current, s.listened, s.updated.UnixMilli()
	a.mu.Unlock()
	send(w, out)
}

// syncSession hears from an app every few seconds while it plays, and when
// it closes the player.
func (a *appServer) syncSession(w http.ResponseWriter, r *http.Request, l *Login) {
	s := a.session(r, l)
	if s == nil {
		a.refuse(w, errNotFound)
		return
	}
	var u struct{ CurrentTime, TimeListened, Duration *float64 }
	closing := strings.HasSuffix(r.URL.Path, "/close")
	if err := json.NewDecoder(r.Body).Decode(&u); err != nil && !closing {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	now := time.Now()
	a.mu.Lock()
	s.updated = now
	if u.CurrentTime != nil {
		s.current = clampSeconds(*u.CurrentTime)
	}
	if u.TimeListened != nil {
		s.listened += clampSeconds(*u.TimeListened)
	}
	sat := sitting{ID: s.id, Episode: s.episode, EpTitle: s.epTitle, Player: s.player, Duration: s.duration, From: s.from, To: s.current, Started: s.started.UnixMilli()}
	if closing {
		delete(a.sessions, s.id)
	}
	a.mu.Unlock()
	if u.CurrentTime != nil {
		length := &s.duration
		if s.duration == 0 {
			length = u.Duration
		}
		p := a.progress(l, s.item, s.episode, s.epTitle, progressUpdate{CurrentTime: u.CurrentTime, Duration: length}, now)
		if u.TimeListened != nil {
			a.n.places.change(l.ID, func(rec *Listener) { rec.sat(s.item, sat, *u.TimeListened, now) })
			a.n.keepLiked(l.ID, s.item)
		}
		a.tell(l.ID, "user_item_progress_updated", obj{"id": p["id"], "sessionId": s.id, "deviceDescription": "", "data": p})
	}
	w.Write([]byte("OK"))
}

// progress updates someone's place and returns the new record.
func (a *appServer) progress(l *Login, it *item, episode, epTitle string, u progressUpdate, now time.Time) (out obj) {
	a.n.places.change(l.ID, func(rec *Listener) {
		k := progressKey(it.ID, episode)
		p := rec.Progress[k]
		if p == nil {
			p = &Progress{Item: it.ID, Episode: episode}
			if episode == "" {
				p.Duration = it.Seconds
			}
			rec.Progress[k] = p
		}
		p.Book = it.Book
		if epTitle != "" {
			p.EpTitle = epTitle
		}
		p.apply(u, now.UnixMilli())
		out = p.forApps(l.ID)
	})
	return out
}

// ---- Listening that happened offline ----

type offlineSession struct {
	ID, LibraryItemID, EpisodeID string
	DisplayTitle, MediaPlayer    string
	StartTime, CurrentTime       float64
	TimeListening, Duration      float64
	StartedAt, UpdatedAt         millis
}

func (a *appServer) offlineSession(w http.ResponseWriter, r *http.Request, l *Login) {
	var s offlineSession
	if !receive(w, r, &s) {
		return
	}
	if res := a.syncOffline(r.Context(), l, s); res["success"] != true {
		if s.worthKeeping() {
			a.refuse(w, errUnavailable)
			return
		}
		a.refuse(w, errNotFound)
		return
	}
	send(w, obj{})
}

func (a *appServer) offlineSessions(w http.ResponseWriter, r *http.Request, l *Login) {
	var req struct{ Sessions []offlineSession }
	if !receive(w, r, &req) {
		return
	}
	results, again := []obj{}, false
	for _, s := range req.Sessions {
		res := a.syncOffline(r.Context(), l, s)
		results = append(results, res)
		again = again || res["success"] != true && s.worthKeeping()
	}
	if again {
		a.refuse(w, errUnavailable)
		return
	}
	send(w, obj{"results": results})
}

// worthKeeping reports whether an app should send s again later, if we don't
// know the book. Whoever has it may only be offline. Apps delete all the sessions
// they sent unless the whole request fails; sending the others twice is harmless.
func (s *offlineSession) worthKeeping() bool {
	return s.ID != "" && s.LibraryItemID != "" && time.Since(time.UnixMilli(int64(s.UpdatedAt))) < 30*24*time.Hour
}

// syncOffline takes in a session that an app played from a downloaded copy.
// Apps may send the same session again, with a new total.
func (a *appServer) syncOffline(ctx context.Context, l *Login, s offlineSession) obj {
	old, had := a.n.places.get(l.ID, s.LibraryItemID, s.EpisodeID)
	var hint *Book
	if had {
		hint = &old.Book
	}
	it := a.n.Item(ctx, s.LibraryItemID, hint)
	if had && !it.covers(&old.Book) {
		it = a.n.catalog.newItem(old.Book, itemKey(&old.Book))
	}
	if it == nil || s.ID == "" {
		return obj{"id": s.ID, "success": false, "error": "Media item not found"}
	}
	at := time.UnixMilli(int64(s.UpdatedAt))
	if s.UpdatedAt <= 0 || at.After(time.Now()) {
		at = time.Now()
	}
	newer := old.Updated <= at.UnixMilli()
	if !had {
		// If it was sent before, the place has been discarded since.
		a.n.places.with(l.ID, func(rec *Listener) {
			newer = !slices.ContainsFunc(rec.Offline, func(h heard) bool { return h.ID == s.ID && h.Seconds >= clampSeconds(s.TimeListening) })
		})
	}
	if newer {
		u := progressUpdate{CurrentTime: &s.CurrentTime, Duration: &s.Duration, LastUpdate: millis(at.UnixMilli()), StartedAt: s.StartedAt}
		title := ""
		if s.EpisodeID != "" {
			title = shorten(s.DisplayTitle, 500)
		}
		p := a.progress(l, it, s.EpisodeID, title, u, time.Now())
		a.tell(l.ID, "user_item_progress_updated", obj{"id": p["id"], "data": p})
	}
	a.n.places.change(l.ID, func(rec *Listener) {
		total := clampSeconds(s.TimeListening)
		i := slices.IndexFunc(rec.Offline, func(h heard) bool { return h.ID == s.ID })
		// It may have been streamed whenever there was a connection. Android then
		// sends all of the time, and the iPhone app only the rest.
		known := 0.0
		if j := slices.IndexFunc(rec.Sessions, func(o *sitting) bool { return o.ID == s.ID }); j >= 0 {
			known = rec.Sessions[j].Seconds
		}
		if i < 0 {
			rec.Offline = append(rec.Offline, heard{ID: shorten(s.ID, 100), Rest: total < known || known > 0 && s.MediaPlayer == "AVPlayer"})
			rec.Offline = rec.Offline[max(0, len(rec.Offline)-500):]
			i = len(rec.Offline) - 1
		}
		o := &rec.Offline[i]
		before := o.Seconds
		if !o.Rest {
			before = max(before, known)
		}
		o.Seconds = max(o.Seconds, total)
		sat := sitting{ID: shorten(s.ID, 100), Episode: s.EpisodeID, Duration: clampSeconds(s.Duration), From: clampSeconds(s.StartTime), To: clampSeconds(s.CurrentTime), Started: int64(s.StartedAt)}
		if s.EpisodeID != "" {
			sat.EpTitle = shorten(s.DisplayTitle, 500)
		}
		sat.Player = shorten(s.MediaPlayer, 100)
		rec.sat(it, sat, total-before, at)
	})
	a.n.keepLiked(l.ID, it)
	return obj{"id": s.ID, "success": true, "progressSynced": newer}
}
