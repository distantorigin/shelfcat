package main

import (
	"archive/zip"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// The web server is the whole user interface. It listens on loopback unless
// told otherwise. Pages need the username and password in signin.go, and
// anything that changes something also needs a secret token from the page.

const tokenHeader = "X-Shelfcat-Token"

// control tells other shelfcat commands how to reach the running one.
type control struct {
	Addr  string
	Token string
}

type apiRequest struct {
	Name string `json:",omitempty"`
	Link string `json:",omitempty"`
}

type apiFriend struct {
	Name    string
	Online  bool
	Pending bool // invited, hasn't joined yet
}

type apiResponse struct {
	Error   string      `json:",omitempty"`
	Link    string      `json:",omitempty"`
	Friends []apiFriend `json:",omitempty"`
}

type web struct {
	n          *Node
	addr       string
	token      string                 // for commands
	pageToken  atomic.Pointer[string] // in every form on our pages
	setupToken string                 // in the form that chooses the login
	tries      chan struct{}          // limits guessing at the password
	mux        *http.ServeMux
	quit       chan struct{} // gets a value when someone asks us to stop
	tail       *tailnet
	// service means something like Docker starts and stops us, on a computer
	// that people reach over the network.
	container bool // in Docker, or something like it
	service   bool
	options   []string // to start with at login
}

// startWeb starts the local web server and advertises it to other commands.
func startWeb(n *Node, addr string) (*web, func(), error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	s := &web{n: n, addr: reachable(ln.Addr()), token: rand.Text(), setupToken: rand.Text(), tries: make(chan struct{}, 2),
		options: []string{"--dir=" + n.dir}, mux: http.NewServeMux(), quit: make(chan struct{}, 1), service: os.Getenv("SHELFCAT_SERVICE") != "", container: inContainer()}
	s.tail = &tailnet{s: s}
	s.newPageToken()
	if err := writeJSON(n.dir, "control.json", control{s.addr, s.token}); err != nil {
		ln.Close()
		return nil, nil, err
	}
	s.mux.HandleFunc("POST /api/{method}", s.api)
	s.mux.HandleFunc("GET /{$}", s.home)
	s.mux.HandleFunc("GET /friends", func(w http.ResponseWriter, r *http.Request) { s.friendsPage(w, r, "", "") })
	s.mux.HandleFunc("GET /transfers", func(w http.ResponseWriter, r *http.Request) { s.transfersPage(w, "") })
	s.mux.HandleFunc("GET /settings", func(w http.ResponseWriter, r *http.Request) { s.settingsPage(w, r, "", "") })
	s.mux.HandleFunc("GET /play/{id}", s.playPage)
	s.mux.HandleFunc("GET /play.js", script("play.js"))
	s.mux.HandleFunc("GET /friends.js", script("friends.js"))
	s.mux.HandleFunc("GET /transfers.js", script("transfers.js"))
	s.mux.HandleFunc("GET /settings.js", script("settings.js"))
	s.mux.HandleFunc("GET /play/{id}/cover", s.n.apps.cover)
	s.mux.HandleFunc("GET /play/{id}/{file}", s.playFile)
	s.form("/invite", s.invite)
	s.form("/join", s.join)
	s.form("/remove", s.remove)
	s.form("/settings", s.saveSettings)
	s.form("/add", s.add)
	s.form("/download", s.download)
	s.form("/listened", s.listened)
	s.form("/transfers", s.changeTransfer)
	s.form("/privacy", s.savePrivacy)
	s.form("/keep", s.saveKeep)
	s.mux.HandleFunc("GET /apps", func(w http.ResponseWriter, r *http.Request) { s.appsPage(w, r, "", "", nil) })
	s.form("/apps", s.changeApps)
	s.form("/startup", s.saveStartup)
	s.form("/updates", s.saveUpdates)
	s.mux.HandleFunc("GET /setup", s.setupPage)
	s.mux.HandleFunc("POST /setup", s.setup)
	s.mux.HandleFunc("GET /login", s.loginPage)
	s.mux.HandleFunc("POST /login", s.login)
	s.form("/signout", s.signOut)
	s.form("/account", s.changeLogin)
	s.form("/tailscale", s.changeTailnet)
	// Reloading the address of a form that had a problem doesn't send it again.
	for form, page := range map[string]string{
		"/invite": "/friends", "/join": "/friends", "/remove": "/friends", "/add": "/transfers", "/download": "/", "/listened": "/", "/signout": "/", "/stop": "/",
		"/privacy": "/settings?tab=privacy", "/tailscale": "/settings?tab=tailscale", "/keep": "/settings?tab=server", "/startup": "/settings", "/updates": "/settings", "/account": "/settings",
	} {
		s.mux.Handle("GET "+form, http.RedirectHandler(page, http.StatusSeeOther))
	}
	s.form("/stop", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, "stopped", page{Title: "Stopped"})
		s.stop()
	})
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute}
	go srv.Serve(ln)
	if n.state().Tailnet {
		go s.tail.start()
	}
	return s, func() { s.tail.stop(true); srv.Close() }, nil
}

func inContainer() bool {
	for _, name := range []string{"/.dockerenv", "/run/.containerenv"} { // Docker's and Podman's
		if _, err := os.Stat(name); err == nil {
			return true
		}
	}
	return false
}

// reachable is where this computer finds us, if we listen on a.
func reachable(a net.Addr) string {
	t := a.(*net.TCPAddr)
	if t.IP.IsUnspecified() {
		return fmt.Sprintf("127.0.0.1:%d", t.Port)
	}
	return t.String()
}

func (s *web) url() string {
	host, port, _ := net.SplitHostPort(s.addr)
	if net.ParseIP(host).IsLoopback() {
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, port) + "/"
}

func (s *web) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	if s.admit(w, r) {
		s.mux.ServeHTTP(w, r)
	}
}

// form handles a POST from one of our own pages, which all carry the token.
func (s *web) form(path string, h http.HandlerFunc) {
	s.mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
		if subtle.ConstantTimeCompare([]byte(r.PostFormValue("token")), []byte(*s.pageToken.Load())) != 1 {
			http.Error(w, "This page is out of date. Go back, reload it and try again.", http.StatusForbidden)
			return
		}
		h(w, r)
	})
}

// ---- Commands ----

func (s *web) api(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(tokenHeader)), []byte(s.token)) != 1 {
		http.Error(w, "missing token", http.StatusForbidden)
		return
	}
	var req apiRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var res apiResponse
	var err error
	switch r.PathValue("method") {
	case "status":
	case "stop":
		defer s.stop()
	case "friends":
		res.Friends = s.friends()
	case "invite":
		res.Link, err = s.n.Invite(req.Name)
	case "join":
		err = s.n.Join(r.Context(), req.Link, req.Name)
	case "remove":
		err = s.n.Remove(req.Name)
	case "reset-login":
		err = s.forgetLogin()
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		res = apiResponse{Error: err.Error()}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

func (s *web) friends() []apiFriend {
	s.n.mu.Lock()
	defer s.n.mu.Unlock()
	var out []apiFriend
	for _, f := range s.n.st.Friends {
		out = append(out, apiFriend{Name: f.Name, Online: s.n.online[f.Name]})
	}
	for _, i := range s.n.st.Invites {
		if time.Now().Before(i.Expires) {
			out = append(out, apiFriend{Name: i.Name, Pending: true})
		}
	}
	return out
}

func (s *web) stop() {
	time.AfterFunc(300*time.Millisecond, func() { // let the reply out first
		select {
		case s.quit <- struct{}{}:
		default:
		}
	})
}

func (s *web) hasServer() bool {
	return s.n.state().Server != nil
}

// ---- Pages ----

type page struct {
	Title  string
	Out    bool   // not signed in, so there's nowhere to go
	Token  string // filled in by render, except before there's a login
	Notice string // something that worked
	Error  string // something that didn't
	Update string // a newer version, filled in by render
	Data   any
}

func (s *web) render(w http.ResponseWriter, tmpl string, p page) {
	if !p.Out {
		p.Token = *s.pageToken.Load()
		p.Update = s.n.NewVersion()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := pages.ExecuteTemplate(w, tmpl, p); err != nil {
		s.n.logf("page: %v", err)
	}
}

// allowScript lets the page we're about to send run the one script tag in its
// template, which carries the nonce, and lets that ask Shelfcat for things.
func allowScript(w http.ResponseWriter) (nonce string) {
	nonce = rand.Text()
	h := w.Header()
	h.Set("Content-Security-Policy", h.Get("Content-Security-Policy")+"; connect-src 'self'; script-src 'nonce-"+nonce+"'")
	return nonce
}

func script(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		b, _ := pageFiles.ReadFile("pages/" + name)
		w.Write(b)
	}
}

func (s *web) home(w http.ResponseWriter, r *http.Request) {
	type data struct {
		Query           string
		Others          bool // leaving out our own
		Searched        bool
		HasServer       bool
		Friends, Online int
		SearchResults
	}
	d := data{Query: strings.TrimSpace(r.FormValue("q")), HasServer: s.hasServer()}
	d.Others = d.HasServer && r.FormValue("others") != ""
	for _, f := range s.friends() {
		if !f.Pending {
			d.Friends++
		}
		if f.Online {
			d.Online++
		}
	}
	p := page{Title: "Search"}
	if d.Query != "" {
		d.Searched = true
		d.SearchResults = s.n.search(r.Context(), d.Query, d.Others)
		s.n.playable(r.Context(), d.Results)
		p.Title = d.Query + ", search results"
		if d.Own != nil {
			p.Error = "Your own library couldn't be searched: " + d.Own.Error()
		}
	}
	p.Data = d
	s.render(w, "home", p)
}

// friendRow is a friend, or an unused invite, in the table on the page.
type friendRow struct {
	apiFriend
	Books, Down, Up, Received, Sent, Seen string
}

func (s *web) friendsPage(w http.ResponseWriter, r *http.Request, link, problem string) {
	ctx := r.Context()
	if r.URL.Query().Has("live") { // friends.js asks every second, so don't wait for lists of books
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		cancel()
	}
	sharing, contacts := s.n.Sharing(ctx), s.n.Contacts()
	var rows []friendRow
	for _, f := range s.friends() {
		c := contacts[f.Name]
		row := friendRow{apiFriend: f, Down: amountText(c.Down) + "/s", Up: amountText(c.Up) + "/s",
			Received: amountText(float64(c.Received)), Sent: amountText(float64(c.Sent)), Seen: agoText(c.Seen, time.Now())}
		books, ok := sharing[f.Name]
		switch {
		case c.Closed: // so any that are listed came through them
			row.Books = strings.TrimSuffix("Search only. "+shared{others: books.others}.String(), ". ")
		case ok:
			row.Books = cmp.Or(books.String(), "0 books")
		}
		if f.Online {
			row.Seen = "Now"
		}
		rows = append(rows, row)
	}
	d := struct {
		Link       string
		Friends    []friendRow
		Nonce      string
		Code, Name string // to try again with
	}{Link: link, Friends: rows, Nonce: allowScript(w)}
	if problem != "" && r.URL.Path == "/join" {
		d.Code, d.Name = r.PostFormValue("link"), r.PostFormValue("name")
	}
	s.render(w, "friends", page{Title: "Friends", Error: problem, Data: d})
}

func (s *web) invite(w http.ResponseWriter, r *http.Request) {
	link, err := s.n.Invite(tidyName(r.PostFormValue("name")))
	if err != nil {
		s.friendsPage(w, r, "", err.Error())
		return
	}
	s.friendsPage(w, r, link, "")
}

func (s *web) join(w http.ResponseWriter, r *http.Request) {
	// Leaving the page halfway mustn't use up the code for nothing.
	if err := s.n.Join(context.WithoutCancel(r.Context()), r.PostFormValue("link"), tidyName(r.PostFormValue("name"))); err != nil {
		s.friendsPage(w, r, "", err.Error())
		return
	}
	http.Redirect(w, r, "/friends", http.StatusSeeOther)
}

func (s *web) remove(w http.ResponseWriter, r *http.Request) {
	if err := s.n.Remove(r.PostFormValue("name")); err != nil {
		s.friendsPage(w, r, "", err.Error())
		return
	}
	http.Redirect(w, r, "/friends", http.StatusSeeOther)
}

// tidyName lets people type "Aunt Bea" for aunt-bea.
func tidyName(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), "-")
}

// settingsTab is the part of the settings that a request was about, or "" for
// the first.
func settingsTab(r *http.Request) string {
	switch r.URL.Path {
	case "/privacy", "/tailscale":
		return r.URL.Path[1:]
	case "/account", "/startup":
		return "general"
	case "/keep":
		return "server"
	case "/settings":
		if r.Method == "POST" {
			return "server"
		}
	}
	return r.URL.Query().Get("tab")
}

// applied answers a change that settings.js may have made by itself. It only
// wants to know how that went.
func (s *web) applied(w http.ResponseWriter, r *http.Request, notice string, err error) {
	problem := ""
	if err != nil {
		notice, problem = "", err.Error()
	}
	if r.Header.Get("Accept") != "text/plain" {
		s.settingsPage(w, r, notice, problem)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	io.WriteString(w, notice+problem)
}

func (s *web) settingsPage(w http.ResponseWriter, r *http.Request, notice, problem string) {
	type choice struct {
		Label, Field string
		Options      []absLibrary
		Chosen       string
	}
	d := struct {
		URL                string
		HasServer, HideIP  bool
		SeeWide, ShareWide bool // friends of friends
		ClosedStacks       bool
		Direct             bool
		KeepAfter          int // minutes
		KeepChoices        any
		Service, Startup   bool
		Updates            bool
		Name               string // to sign in with
		Tail               tailnetStatus
		AppsPort           int
		Choices            []choice
		Tab, Nonce         string
	}{Tab: settingsTab(r), Nonce: allowScript(w), URL: r.PostFormValue("url"), Service: s.service, Startup: startsAtLogin(), Tail: s.tail.status(r.Context()), AppsPort: appsPort}
	st := s.n.state()
	d.HasServer, d.HideIP = st.Server != nil, st.HideIP
	d.SeeWide, d.ShareWide, d.Direct = !st.NearOnly, st.ShareWide, st.Direct
	d.ClosedStacks, d.Updates = st.ClosedStacks, !st.NoUpdates
	d.KeepAfter, d.KeepChoices = st.KeepAfter, keepChoices
	if st.Page != nil {
		d.Name = st.Page.Name
	}
	if st.Server != nil {
		d.URL = cmp.Or(d.URL, st.Server.URL)
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second) // people may be here to fix the address
		defer cancel()
		if libs, err := st.Server.libraries(ctx); err == nil {
			books := choice{"Add books to", "bookto", nil, st.Server.BookTo}
			podcasts := choice{"Add podcasts to", "podcastto", nil, st.Server.PodcastTo}
			for _, l := range libs {
				if l.podcasts() {
					podcasts.Options = append(podcasts.Options, l)
				} else {
					books.Options = append(books.Options, l)
				}
			}
			for _, c := range []choice{books, podcasts} {
				if len(c.Options) > 1 {
					d.Choices = append(d.Choices, c)
				}
			}
		} else if errors.Is(err, context.DeadlineExceeded) {
			if notice == "" && problem == "" {
				problem = "Audiobookshelf is taking a while to answer. Reload this page to choose which library to add books to."
			}
		} else if problem == "" {
			problem = err.Error()
		}
	}
	if d.URL == "" {
		d.URL = findABS(r.Context(), s.service, s.container)
	}
	s.render(w, "settings", page{Title: "Settings", Notice: notice, Error: problem, Data: d})
}

func (s *web) saveSettings(w http.ResponseWriter, r *http.Request) {
	if r.PostFormValue("off") != "" {
		if err := s.n.SetServer(r.Context(), nil); err != nil {
			s.settingsPage(w, r, "", err.Error())
			return
		}
		s.settingsPage(w, r, "Disconnected. You aren't sharing anything now.", "")
		return
	}
	srv := &Server{
		URL: strings.TrimRight(strings.TrimSpace(r.PostFormValue("url")), "/"),
		Key: strings.TrimSpace(r.PostFormValue("key")),
	}
	if old := s.n.state().Server; old != nil && old.URL == srv.URL {
		srv.BookTo, srv.PodcastTo = old.BookTo, old.PodcastTo
		// Never send a saved key to a different address.
		srv.Key = cmp.Or(srv.Key, old.Key)
	}
	if err := s.n.SetServer(r.Context(), srv); err != nil {
		s.settingsPage(w, r, "", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	notice := "Connected. Shelfcat is still making its list of your books; your friends will be able to find them soon."
	if _, idx, err := s.n.lib.index(ctx); err == nil {
		notice = fmt.Sprintf("Connected. Your friends can now find your books. You're sharing %d.", len(idx.books))
	}
	s.settingsPage(w, r, notice, "")
}

func (s *web) saveStartup(w http.ResponseWriter, r *http.Request) {
	on := r.PostFormValue("on") != ""
	if err := setStartAtLogin(on, s.options); err != nil {
		s.applied(w, r, "", fmt.Errorf("Couldn't change that: %w", err))
		return
	}
	notice := "Shelfcat won't start by itself any more."
	if on {
		notice = "Shelfcat will start in the background when you log in to this computer."
	}
	s.applied(w, r, notice, nil)
}

// ---- Apps ----

// appAddress is something to type into an app.
type appAddress struct {
	URL    string
	Where  string // it works
	Public bool
}

// appAddresses lists what to type into an app. If this page was reached over
// the network by a name, apps can use the same one.
func (s *web) appAddresses(r *http.Request) (out []appAddress) {
	_, port, err := net.SplitHostPort(s.n.apps.address())
	if err != nil {
		return nil
	}
	ips := s.n.apps.ips()
	if s.container {
		ips = nil // its own addresses are of no use outside it
	}
	add := func(host, where string, public bool) {
		out = append(out, appAddress{"http://" + net.JoinHostPort(host, port), where, public})
	}
	host, h := hostOf(r), r.Header
	proxied := h.Get("X-Forwarded-For") != "" || h.Get("X-Forwarded-Host") != "" || h.Get("X-Forwarded-Proto") != ""
	if ip, err := netip.ParseAddr(host); err == nil {
		if !proxied && !ip.IsLoopback() {
			ips = sortIPs(append([]netip.Addr{ip}, ips...))
		}
	} else if host != "localhost" && !proxied {
		add(host, "the name you opened this page by", false)
	}
	for _, ip := range ips {
		switch {
		case isPublic(ip):
			add(ip.String(), "public, but not encrypted", true)
		case ip.IsLoopback():
			add(ip.String(), "this computer only", false)
		case isTailscale(ip):
			add(ip.String(), "Tailscale", false)
		default:
			add(ip.String(), "your network", false)
		}
	}
	return out
}

func (s *web) appsPage(w http.ResponseWriter, r *http.Request, notice, problem string, made *madeLogin) {
	st := s.n.state()
	d := struct {
		On        bool
		Addresses []appAddress
		Public    bool
		Logins    []*Login
		Made      *madeLogin
		Tail      string
		Listened  map[string]string // by login ID
		Page      string            // on the page, if that isn't one of the logins
	}{st.Apps.On, s.appAddresses(r), false, st.Apps.Logins, made, "", map[string]string{}, s.listeningText(onPage)}
	d.Public = slices.ContainsFunc(d.Addresses, func(a appAddress) bool { return a.Public })
	for _, l := range st.Apps.Logins {
		d.Listened[l.ID] = s.listeningText(l.ID)
	}
	if host := s.tail.status(r.Context()).Host; host != "" {
		d.Tail = "http://" + net.JoinHostPort(host, strconv.Itoa(appsPort))
		d.Addresses = slices.DeleteFunc(d.Addresses, func(a appAddress) bool { return a.URL == d.Tail })
	}
	if err := s.n.appsErr; err != nil && st.Apps.On && s.n.apps.address() == "" && problem == "" {
		problem = err.Error()
	}
	s.render(w, "apps", page{Title: "Apps", Notice: notice, Error: problem, Data: d})
}

// listeningText sums up someone's statistics, or is empty if there are none.
func (s *web) listeningText(login string) (out string) {
	s.n.places.with(login, func(rec *Listener) {
		if total, _ := rec.dayTotals(); lengthText(total) != "" {
			out = lengthText(total) + " in all, " + cmp.Or(lengthText(rec.recent(7, time.Now())), "none") + " in the last 7 days"
		}
	})
	return out
}

type madeLogin struct{ Name, Password string }

func (s *web) changeApps(w http.ResponseWriter, r *http.Request) {
	var err error
	var notice string
	var made *madeLogin
	switch r.PostFormValue("do") {
	case "on":
		err = s.n.SetApps(true)
	case "off":
		err = s.n.SetApps(false)
	case "add":
		name := strings.TrimSpace(r.PostFormValue("name"))
		if s.n.state().Apps.byName(name) != nil {
			err = fmt.Errorf("there's already a login called %q", name)
			break
		}
		made = &madeLogin{Name: name}
		made.Password, err = s.n.AddLogin(name)
	case "reset":
		if l := s.n.state().Apps.byID(r.PostFormValue("id")); l != nil {
			made = &madeLogin{Name: l.Name}
			made.Password, err = s.n.AddLogin(l.Name)
			s.n.apps.logOut(l.ID)
		}
	case "remove":
		err = s.n.RemoveLogin(r.PostFormValue("id"))
		notice = "Removed, along with their saved places."
	}
	if err != nil {
		s.appsPage(w, r, "", err.Error(), nil)
		return
	}
	s.appsPage(w, r, notice, "", made)
}

func (s *web) savePrivacy(w http.ResponseWriter, r *http.Request) {
	st, was := s.n.state(), strings.Fields(r.PostFormValue("was"))
	on := func(name string, now bool) bool {
		on := r.PostFormValue(name) != ""
		if r.PostForm.Has("was") && on == slices.Contains(was, name) {
			return now // it wasn't changed here, but may have been in another tab
		}
		return on
	}
	reach := Reach{
		SeeWide: on("seewide", !st.NearOnly), ShareWide: on("sharewide", st.ShareWide), ClosedStacks: on("closedstacks", st.ClosedStacks),
		Direct: on("direct", st.Direct), HideIP: on("hideip", st.HideIP),
	}
	changed := reach.HideIP != st.HideIP
	if err := s.n.SetReach(reach); err != nil {
		s.applied(w, r, "", err)
		return
	}
	notice := "Saved."
	if changed {
		notice = "Saved. The change to your IP address setting takes effect when you restart Shelfcat."
	}
	s.applied(w, r, notice, nil)
}

func (s *web) saveUpdates(w http.ResponseWriter, r *http.Request) {
	s.applied(w, r, "Saved.", s.n.SetUpdates(r.PostFormValue("updates") != ""))
}

func (s *web) saveKeep(w http.ResponseWriter, r *http.Request) {
	minutes, err := strconv.Atoi(r.PostFormValue("after"))
	if err != nil || !slices.ContainsFunc(keepChoices, func(c keepChoice) bool { return c.Minutes == minutes }) {
		s.applied(w, r, "", errors.New("choose one of the times in the list"))
		return
	}
	if old := s.n.state().Server; old != nil {
		srv := *old
		// Someone with only one library isn't asked.
		if r.PostForm.Has("bookto") {
			srv.BookTo = r.PostFormValue("bookto")
		}
		if r.PostForm.Has("podcastto") {
			srv.PodcastTo = r.PostFormValue("podcastto")
		}
		if srv != *old {
			err = s.n.SetServer(r.Context(), &srv)
		}
	}
	if err == nil {
		err = s.n.update(func(st *State) error { st.KeepAfter = minutes; return nil })
	}
	s.applied(w, r, "Saved.", err)
}

// findABS looks for an Audiobookshelf on this computer. From inside Docker,
// that's the computer Docker runs on, or a container beside ours. We may not
// notice other kinds of container, but they also set service.
func findABS(ctx context.Context, service, container bool) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	try := []string{"http://localhost:13378", "http://localhost:3333"}
	if docker := []string{"http://audiobookshelf", "http://host.docker.internal:13378"}; container {
		try = docker
	} else if service {
		try = append(try, docker...)
	}
	for _, u := range try {
		req, err := http.NewRequestWithContext(ctx, "GET", u+"/ping", nil)
		if err != nil {
			continue
		}
		res, err := absClient.Do(req)
		if err != nil {
			continue
		}
		var v struct{ Success bool }
		err = json.NewDecoder(io.LimitReader(res.Body, 1<<10)).Decode(&v)
		res.Body.Close()
		if err == nil && v.Success {
			return u
		}
	}
	return ""
}

func bookFromForm(r *http.Request) Book {
	f := r.PostFormValue
	b := Book{Title: f("title"), Subtitle: f("subtitle"), Author: f("author"), Narrator: f("narrator"), Series: f("series"), Podcast: f("podcast") != ""}
	b.Episodes, _ = strconv.Atoi(f("episodes"))
	b.Seconds, _ = strconv.ParseFloat(f("seconds"), 64)
	b.Ebook = f("ebook")
	b.tidy()
	return b
}

func (s *web) add(w http.ResponseWriter, r *http.Request) {
	if err := s.n.StartTransfer(bookFromForm(r), r.PostForm["source"]); err != nil {
		s.transfersPage(w, err.Error())
		return
	}
	http.Redirect(w, r, "/transfers", http.StatusSeeOther)
}

func (s *web) changeTransfer(w http.ResponseWriter, r *http.Request) {
	ref := r.PostFormValue("ref")
	switch r.PostFormValue("do") {
	case "cancel":
		s.n.CancelTransfer(ref)
	case "retry":
		if err := s.n.RetryTransfer(ref); err != nil {
			s.transfersPage(w, err.Error())
			return
		}
	case "clear":
		s.n.ClearTransfers()
	}
	http.Redirect(w, r, "/transfers", http.StatusSeeOther)
}

func (s *web) transfersPage(w http.ResponseWriter, problem string) {
	d := struct {
		Transfers []*Transfer
		Ended     bool
		Nonce     string
	}{Transfers: s.n.Transfers(), Nonce: allowScript(w)}
	for _, t := range d.Transfers {
		d.Ended = d.Ended || !t.Active()
	}
	s.render(w, "transfers", page{Title: "Transfers", Error: problem, Data: d})
}

// download sends a book to the browser: as is if it's one file, else zipped.
func (s *web) download(w http.ResponseWriter, r *http.Request) {
	src, err := s.n.open(r.Context(), bookFromForm(r), r.PostForm["source"])
	if err != nil {
		s.transfersPage(w, err.Error())
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	attach := func(name string) {
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	}
	if len(src.files) == 1 {
		f := src.files[0]
		attach(f.Name)
		h.Set("Content-Length", strconv.FormatInt(f.Size, 10))
		body := src.file(r.Context(), f)
		defer body.Close()
		if _, err := io.Copy(w, body); err != nil {
			panic(http.ErrAbortHandler) // makes the browser report a failed download
		}
		return
	}
	attach(cleanName(r.PostFormValue("title")) + ".zip")
	zw := zip.NewWriter(w)
	for _, f := range numbered(src.files, "") {
		// Stored, not compressed: audio doesn't shrink.
		part, err := zw.CreateHeader(&zip.FileHeader{Name: f.Name, Method: zip.Store})
		if err == nil {
			body := src.file(r.Context(), f)
			_, err = io.Copy(part, body)
			body.Close()
		}
		if err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	if err := zw.Close(); err != nil && !errors.Is(err, context.Canceled) {
		panic(http.ErrAbortHandler)
	}
}

func lengthText(seconds float64) string {
	m := int(seconds+30) / 60
	switch {
	case m == 0:
		return ""
	case m < 60:
		return fmt.Sprintf("%d min", m)
	default:
		return fmt.Sprintf("%d hr %d min", m/60, m%60)
	}
}

//go:embed pages/*.html pages/*.js
var pageFiles embed.FS

var pages = template.Must(template.New("").Funcs(template.FuncMap{
	"size":    sizeText,
	"length":  lengthText,
	"query":   url.QueryEscape,
	"version": func() string { return version },
	"project": func() string { return projectURL },
}).ParseFS(pageFiles, "pages/*.html"))
