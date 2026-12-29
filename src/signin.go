package main

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The page has one username and password, chosen by whoever opens it first.
// The commands don't use it: they read their own token from control.json.

// PageLogin is what we keep of them. People choose this password themselves,
// so unlike those for apps, it gets a slow hash.
type PageLogin struct {
	Name       string
	Salt, Hash []byte
}

const (
	signedInFor  = 30 * 24 * time.Hour
	signInCookie = "shelfcat"
	minPassword  = 8
	hashRounds   = 600_000
)

func newPageLogin(name, password, again string) (*PageLogin, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "" || utf8.RuneCountInString(name) > 50:
		return nil, errors.New("type a username of up to 50 characters")
	case utf8.RuneCountInString(password) < minPassword:
		return nil, errors.New("use a password of at least " + strconv.Itoa(minPassword) + " characters")
	case password != again:
		return nil, errors.New("the two passwords aren't the same")
	}
	p := &PageLogin{Name: name, Salt: make([]byte, 16)}
	rand.Read(p.Salt)
	p.Hash = p.hash(password)
	return p, nil
}

func (p *PageLogin) hash(password string) []byte {
	h, err := pbkdf2.Key(sha256.New, password, p.Salt, hashRounds, sha256.Size)
	if err != nil {
		panic(err) // only for impossible sizes
	}
	return h
}

func (p *PageLogin) matches(name, password string) bool {
	right := subtle.ConstantTimeCompare(p.hash(password), p.Hash) == 1
	return right && strings.EqualFold(strings.TrimSpace(name), p.Name)
}

// signature vouches for a cookie. It depends on the password's hash, so
// choosing a new one signs everyone out.
func (s *web) signature(p *PageLogin, expires string) string {
	raw := s.n.state().Key.Raw32()
	mac := hmac.New(sha256.New, raw[:])
	mac.Write([]byte("shelfcat page sign-in\x00" + expires + "\x00"))
	mac.Write(p.Salt)
	mac.Write(p.Hash)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *web) cookie(p *PageLogin) *http.Cookie {
	expires := strconv.FormatInt(time.Now().Add(signedInFor).Unix(), 10)
	return &http.Cookie{Name: signInCookie, Value: expires + "." + s.signature(p, expires), Path: "/",
		MaxAge: int(signedInFor.Seconds()), HttpOnly: true, SameSite: http.SameSiteLaxMode}
}

func (s *web) setCookie(w http.ResponseWriter, r *http.Request, p *PageLogin) {
	c := s.cookie(p)
	c.Secure = r.Header.Get("X-Forwarded-Proto") == "https"
	http.SetCookie(w, c)
}

// signedIn says how much longer a request's cookie is good for, if it is.
func (s *web) signedIn(r *http.Request, p *PageLogin) (time.Duration, bool) {
	for _, c := range r.CookiesNamed(signInCookie) {
		expires, sig, _ := strings.Cut(c.Value, ".")
		at, err := strconv.ParseInt(expires, 10, 64)
		if err != nil || !hmac.Equal([]byte(sig), []byte(s.signature(p, expires))) {
			continue
		}
		if left := time.Until(time.Unix(at, 0)); left > 0 {
			return left, true
		}
	}
	return 0, false
}

// admit lets a request through to the pages, or answers it.
func (s *web) admit(w http.ResponseWriter, r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		return true // has a token of its own
	}
	p := s.n.state().Page
	if p == nil {
		// Until there's a login, stop websites from pointing their own domain
		// at us (DNS rebinding). They can't do that with an address.
		if host := hostOf(r); host != "localhost" && net.ParseIP(host) == nil {
			http.Error(w, "Open this page by its address, such as http://192.168.1.20:13390, to set it up. After that, names work too.", http.StatusForbidden)
			return false
		}
		return r.URL.Path == "/setup" || s.sendTo(w, r, "/setup")
	}
	if r.URL.Path == "/login" {
		return true
	}
	left, ok := s.signedIn(r, p)
	if !ok {
		to := "/login"
		if r.URL.Path != "/" || r.URL.RawQuery != "" {
			to += "?next=" + url.QueryEscape(r.URL.RequestURI())
		}
		return s.sendTo(w, r, to)
	}
	if left < signedInFor/2 && r.URL.Path != "/signout" {
		s.setCookie(w, r, p)
	}
	return true
}

func (s *web) sendTo(w http.ResponseWriter, r *http.Request, path string) bool {
	if r.Method == "GET" || r.Method == "HEAD" {
		http.Redirect(w, r, path, http.StatusSeeOther)
	} else {
		http.Error(w, "You aren't signed in any more. Go back, reload the page and try again.", http.StatusForbidden)
	}
	return false
}

func hostOf(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		return h
	}
	return strings.Trim(r.Host, "[]")
}

type signInForm struct{ Name, Next string }

func (s *web) setupPage(w http.ResponseWriter, r *http.Request) {
	if s.n.state().Page != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.render(w, "setup", page{Title: "Welcome", Out: true, Token: s.setupToken, Data: signInForm{}})
}

func (s *web) setup(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if subtle.ConstantTimeCompare([]byte(r.PostFormValue("token")), []byte(s.setupToken)) != 1 {
		http.Error(w, "This page is out of date. Go back, reload it and try again.", http.StatusForbidden)
		return
	}
	p, err := newPageLogin(r.PostFormValue("name"), r.PostFormValue("password"), r.PostFormValue("again"))
	if err == nil {
		err = s.n.update(func(st *State) error {
			if st.Page != nil {
				return errors.New("someone has just set this up; reload the page to sign in")
			}
			st.Page = p
			return nil
		})
	}
	if err != nil {
		s.render(w, "setup", page{Title: "Welcome", Out: true, Error: err.Error(), Token: s.setupToken, Data: signInForm{Name: r.PostFormValue("name")}})
		return
	}
	s.setCookie(w, r, p)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *web) loginPage(w http.ResponseWriter, r *http.Request) {
	next, p := ownPage(r.FormValue("next")), s.n.state().Page
	if p == nil {
		s.sendTo(w, r, "/setup")
		return
	}
	if _, ok := s.signedIn(r, p); ok {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	s.render(w, "login", page{Title: "Sign in", Out: true, Data: signInForm{Next: next}})
}

func (s *web) login(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	f := signInForm{r.PostFormValue("name"), ownPage(r.PostFormValue("next"))}
	p := s.n.state().Page
	if p == nil { // forgotten since the page was opened
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	problem, status := "", http.StatusUnauthorized
	if done, ok := acquire(r.Context(), s.tries, 10*time.Second); !ok {
		problem, status = "Too many people are trying to sign in. Wait a moment and try again.", http.StatusTooManyRequests
	} else {
		if !p.matches(f.Name, r.PostFormValue("password")) {
			problem = "That username and password don't match."
			time.Sleep(500 * time.Millisecond) // while holding on, to slow down guessing
		}
		done()
	}
	if problem != "" {
		w.WriteHeader(status)
		s.render(w, "login", page{Title: "Sign in", Out: true, Error: problem, Data: f})
		return
	}
	s.setCookie(w, r, p)
	http.Redirect(w, r, f.Next, http.StatusSeeOther)
}

// ownPage makes sure that signing in never leads to another website.
func ownPage(next string) string {
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, `\`) {
		return "/"
	}
	return next
}

func (s *web) signOut(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: signInCookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// changeLogin replaces the username and password, for someone signed in.
func (s *web) changeLogin(w http.ResponseWriter, r *http.Request) {
	old := s.n.state().Page
	done, ok := acquire(r.Context(), s.tries, 10*time.Second)
	if !ok {
		s.settingsPage(w, r, "", "Too many people are trying to sign in. Wait a moment and try again.")
		return
	}
	defer done()
	if old == nil || !old.matches(old.Name, r.PostFormValue("current")) {
		time.Sleep(500 * time.Millisecond)
		s.settingsPage(w, r, "", "That isn't your current password.")
		return
	}
	p, err := newPageLogin(r.PostFormValue("name"), r.PostFormValue("password"), r.PostFormValue("again"))
	if err == nil {
		err = s.n.update(func(st *State) error { st.Page = p; return nil })
	}
	if err != nil {
		s.settingsPage(w, r, "", err.Error())
		return
	}
	s.newPageToken()
	s.setCookie(w, r, p)
	s.settingsPage(w, r, "Saved. Anyone signed in on another device has to sign in again.", "")
}

// forgetLogin makes the page ask for a new username and password.
func (s *web) forgetLogin() error {
	s.newPageToken()
	return s.n.update(func(st *State) error { st.Page = nil; return nil })
}

func (s *web) newPageToken() {
	t := rand.Text()
	s.pageToken.Store(&t)
}
