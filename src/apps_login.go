package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// ---- Logging in ----

func hashPassword(p string) []byte { h := sha256.Sum256([]byte("shelfcat login\x00" + p)); return h[:] }

// newPassword is short enough to type on a phone and has 80 random bits.
func newPassword() string {
	p := strings.ToLower(rand.Text()[:16]) // letters and the digits 2 to 7
	return p[:4] + "-" + p[4:8] + "-" + p[8:12] + "-" + p[12:]
}

// cleanPassword forgives how phones like to type things.
func cleanPassword(p string) string {
	p = strings.ToLower(strings.Join(strings.Fields(p), ""))
	p = strings.ReplaceAll(p, "-", "")
	if len(p) != 16 {
		return p
	}
	return p[:4] + "-" + p[4:8] + "-" + p[8:12] + "-" + p[12:]
}

// AddLogin makes a login and returns its password, which isn't kept. If the
// name exists, it gets a new password, which logs out all its apps.
func (n *Node) AddLogin(name string) (password string, err error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 50 || strings.ContainsFunc(name, func(r rune) bool { return r < ' ' }) {
		return "", errors.New("type a name of up to 50 characters")
	}
	password = newPassword()
	return password, n.update(func(st *State) error {
		st.Apps.Logins = slices.Clone(st.Apps.Logins)
		l := &Login{ID: rand.Text(), Name: name, Hash: hashPassword(password)}
		if old := st.Apps.byName(name); old != nil {
			l.ID, l.Name = old.ID, old.Name
			st.Apps.Logins[slices.Index(st.Apps.Logins, old)] = l
			return nil
		}
		st.Apps.Logins = append(st.Apps.Logins, l)
		return nil
	})
}

// RemoveLogin also deletes the places kept for it.
func (n *Node) RemoveLogin(id string) error {
	if err := n.update(func(st *State) error {
		st.Apps.Logins = slices.DeleteFunc(slices.Clone(st.Apps.Logins), func(l *Login) bool { return l.ID == id })
		return nil
	}); err != nil {
		return err
	}
	n.apps.logOut(id)
	n.places.forget(id)
	return n.places.save()
}

// SetApps turns access for apps on or off.
func (n *Node) SetApps(on bool) error {
	if err := n.apps.apply(on, n.appsAddr); err != nil {
		return err
	}
	return n.update(func(st *State) error { st.Apps.On = on; return nil })
}

func (a *appServer) logOut(login string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, s := range a.sessions {
		if s.login == login {
			delete(a.sessions, id)
		}
	}
	for s := range a.sockets {
		if s.login == login {
			s.conn.CloseNow()
		}
	}
}

// token makes a login's token. It stops working when the password changes or
// the login is removed.
func (a *appServer) token(kind string, l *Login) string {
	mac := hmac.New(sha256.New, a.n.catalog.secret)
	mac.Write([]byte("token\x00" + kind + "\x00" + l.ID + "\x00"))
	mac.Write(l.Hash)
	return kind + "." + l.ID + "." + hex.EncodeToString(mac.Sum(nil))
}

func (a *appServer) byToken(kind, token string) *Login {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	l := a.n.state().Apps.byID(parts[1])
	if l == nil || !hmac.Equal([]byte(a.token(kind, l)), []byte(token)) {
		return nil
	}
	return l
}

func (a *appServer) login(w http.ResponseWriter, r *http.Request) {
	var req struct{ Username, Password string }
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		req.Username, req.Password = r.PostFormValue("username"), r.PostFormValue("password")
	} else if !receive(w, r, &req) {
		return
	}
	done, ok := acquire(r.Context(), a.tries, 5*time.Second)
	if !ok {
		http.Error(w, "Too many attempts, try again soon", http.StatusTooManyRequests)
		return
	}
	defer done()
	l := a.n.state().Apps.byName(strings.TrimSpace(req.Username))
	hash := hashPassword(cleanPassword(req.Password))
	if l == nil || subtle.ConstantTimeCompare(l.Hash, hash) != 1 {
		time.Sleep(300 * time.Millisecond)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	a.sendTokens(w, r, l)
}

func (a *appServer) refresh(w http.ResponseWriter, r *http.Request) {
	l := a.byToken("refresh", r.Header.Get("X-Refresh-Token"))
	if l == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	a.sendTokens(w, r, l)
}

func (a *appServer) sendTokens(w http.ResponseWriter, r *http.Request, l *Login) {
	v := a.welcome(r.Context(), l)
	u := v["user"].(obj)
	u["accessToken"], u["refreshToken"] = a.token("access", l), a.token("refresh", l)
	// Audiobookshelf 3 no longer sends this one, but BookPlayer 6.1 and other
	// apps from before then can't sign in without it.
	u["token"] = u["accessToken"]
	send(w, v)
}

func (a *appServer) welcome(ctx context.Context, l *Login) obj {
	return obj{
		"user":                 a.user(l),
		"userDefaultLibraryId": a.libraryID(false),
		"serverSettings": obj{
			"id": "server-settings", "version": absVersion, "buildNumber": 1, "language": "en-us",
			"sortingIgnorePrefix": false, "sortingPrefixes": []string{}, "chromecastEnabled": false,
			"dateFormat": "MM/dd/yyyy", "timeFormat": "HH:mm", "homeBookshelfView": 1, "bookshelfView": 1,
			"podcastEpisodeSchedule": "0 * * * *", "authActiveAuthMethods": []string{"local"}, "logLevel": 2,
			"allowIframe": false, "scannerFindCovers": false,
		},
		"ereaderDevices": []any{},
		"Source":         "shelfcat",
	}
}

func (a *appServer) user(l *Login) obj {
	progress := []obj{}
	for _, p := range a.n.places.all(l.ID) {
		progress = append(progress, p.forApps(l.ID))
	}
	marks := []Bookmark{}
	a.n.places.with(l.ID, func(r *Listener) { marks = append(marks, r.Bookmarks...) })
	return obj{
		"id": l.ID, "username": l.Name, "email": nil, "type": "user", "isActive": true, "isLocked": false,
		"mediaProgress": progress, "bookmarks": marks, "seriesHideFromContinueListening": []any{},
		"lastSeen": time.Now().UnixMilli(), "createdAt": 0, "hasOpenIDLink": false,
		"permissions": obj{"download": true, "update": false, "delete": false, "upload": false, "createEreader": false,
			"accessAllLibraries": true, "accessAllTags": true, "accessExplicitContent": true, "selectedTagsNotAccessible": false},
		"librariesAccessible": []any{}, "itemTagsSelected": []any{},
	}
}
