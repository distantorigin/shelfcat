package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// This makes Shelfcat look like an Audiobookshelf server, so that ordinary
// Audiobookshelf apps can use it. What they see is the catalogue: everyone's
// books as one library. Books are fetched from friends as they're played.
//
// Unlike the page, this listens on the network. Everything needs a login,
// except covers and playing files, whose addresses can't be guessed.

// The Audiobookshelf version whose API this follows.
const absVersion = "3.0.1"

const appsPort = 13391

type obj = map[string]any

type appServer struct {
	n    *Node
	mux  *http.ServeMux
	used atomic.Int64 // when an app last asked for something, in Unix ms

	mu       sync.Mutex
	srv      *http.Server // nil if off
	addr     string
	sessions map[string]*playSession
	sockets  map[*socket]struct{}
	tries    chan struct{} // limits guessing at passwords
	browsing sync.Map      // by login ID, whether the library they last looked at is from friends
}

// playSession is one book being played by one app.
type playSession struct {
	id, login, device string
	item              *item
	episode           string
	epTitle           string
	duration          float64
	tracks            []string // file IDs
	from              float64  // where it started
	player            string
	started           time.Time
	reply             obj // what we said when it started; never changed

	// Guarded by appServer.mu.
	updated  time.Time
	current  float64
	listened float64
}

func newAppServer(n *Node) *appServer {
	a := &appServer{n: n, sessions: map[string]*playSession{}, sockets: map[*socket]struct{}{}, tries: make(chan struct{}, 4)}
	mux := http.NewServeMux()
	a.mux = mux
	open := func(pattern string, h http.HandlerFunc) { mux.HandleFunc(pattern, h) }
	// user wraps handlers that need a login.
	user := func(pattern string, h func(http.ResponseWriter, *http.Request, *Login)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			token := r.URL.Query().Get("token")
			if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
				token = t
			}
			l := a.byToken("access", token)
			if l == nil {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			a.used.Store(time.Now().UnixMilli())
			h(w, r, l)
		})
	}

	open("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("This is a Shelfcat server for Audiobookshelf apps.\nAdd this address in the app, then log in with the name and password you were given.\n"))
	})
	open("GET /ping", func(w http.ResponseWriter, r *http.Request) { send(w, obj{"success": true}) })
	open("GET /healthcheck", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("OK")) })
	open("GET /status", func(w http.ResponseWriter, r *http.Request) {
		send(w, obj{"app": "audiobookshelf", "serverVersion": absVersion, "isInit": true, "language": "en-us",
			"authMethods": []string{"local"}, "authFormData": obj{"authLoginCustomMessage": nil}})
	})
	open("POST /login", a.login)
	open("POST /auth/refresh", a.refresh)
	open("POST /logout", func(w http.ResponseWriter, r *http.Request) { send(w, obj{}) })
	open("GET /socket.io/", a.socket)
	open("GET /api/items/{id}/cover", a.cover)
	open("GET /public/session/{id}/track/{index}", a.track)

	user("POST /api/authorize", func(w http.ResponseWriter, r *http.Request, l *Login) { send(w, a.welcome(r.Context(), l)) })
	user("GET /api/me", func(w http.ResponseWriter, r *http.Request, l *Login) { send(w, a.user(l)) })

	user("GET /api/libraries", func(w http.ResponseWriter, r *http.Request, l *Login) {
		v, libs := n.View(r.Context()), []obj{}
		for _, k := range a.sections(v) {
			libs = append(libs, a.library(v, k))
		}
		send(w, obj{"libraries": libs})
	})
	a.libraryRoutes(user)

	user("GET /api/items/{id}", a.getItem)
	user("POST /api/items/batch/get", a.getItems)
	user("GET /api/items/{id}/download", a.download)
	user("POST /api/items/{id}/play", a.play)
	user("POST /api/items/{id}/play/{episode}", a.play)
	user("GET /api/items/{id}/file/{file}", a.file)
	user("GET /api/items/{id}/file/{file}/download", a.file)
	user("GET /api/items/{id}/ebook", a.file)
	user("GET /api/items/{id}/ebook/{file}", a.file)
	user("GET /api/podcasts/{id}/episode/{episode}", a.getEpisode)
	user("GET /api/session/{id}", a.getSession)
	user("POST /api/session/{id}/sync", a.syncSession)
	user("POST /api/session/{id}/close", a.syncSession)
	user("POST /api/session/local", a.offlineSession)
	user("POST /api/session/local-all", a.offlineSessions)
	a.meRoutes(user)
	return a
}

// ---- Turning it on ----

// apply starts or stops listening, according to the settings.
func (a *appServer) apply(on bool, addr string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if on == (a.srv != nil) {
		return nil
	}
	if !on {
		a.srv.Close()
		for s := range a.sockets {
			s.conn.CloseNow()
		}
		a.srv, a.addr = nil, ""
		return nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("couldn't listen for apps: %w", err)
	}
	a.addr = ln.Addr().String()
	a.srv = &http.Server{Handler: a, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	go a.srv.Serve(ln)
	return nil
}

// address is where we're listening, or "" if we aren't.
func (a *appServer) address() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.addr
}

// ips lists the addresses that other devices may reach us at.
func (a *appServer) ips() []netip.Addr {
	at, err := netip.ParseAddrPort(a.address())
	if err != nil {
		return nil
	}
	if ip := at.Addr().Unmap(); !ip.IsUnspecified() {
		return []netip.Addr{ip}
	}
	var out []netip.Addr
	// The one we use to get out comes first, as it most likely works. This
	// only looks up a route; nothing is sent.
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		out = append(out, c.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap())
		c.Close()
	}
	all, _ := net.Interfaces()
	for _, i := range all {
		if i.Flags&net.FlagUp == 0 || insideOnly.MatchString(i.Name) {
			continue
		}
		addrs, _ := i.Addrs()
		for _, x := range addrs {
			if p, err := netip.ParsePrefix(x.String()); err == nil && (at.Addr().Is6() || p.Addr().Unmap().Is4()) {
				out = append(out, p.Addr().Unmap())
			}
		}
	}
	return sortIPs(out)
}

// insideOnly matches networks for virtual machines and containers, which other
// devices can't reach.
var insideOnly = regexp.MustCompile(`^(docker|br-|veth|virbr|cni|podman|vEthernet \((WSL|Default Switch))`)

func isTailscale(ip netip.Addr) bool {
	return netip.MustParsePrefix("100.64.0.0/10").Contains(ip) || netip.MustParsePrefix("fd7a:115c:a1e0::/48").Contains(ip)
}

func isPublic(ip netip.Addr) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !isTailscale(ip)
}

// sortIPs puts public addresses first, and the long IPv6 ones last.
func sortIPs(ips []netip.Addr) []netip.Addr {
	rank := func(ip netip.Addr) int {
		switch {
		case ip.Is4() && isPublic(ip):
			return 0
		case ip.Is4() && ip.IsPrivate():
			return 1
		case ip.Is4():
			return 2
		case isPublic(ip):
			return 3
		}
		return 4
	}
	var out []netip.Addr
	for _, ip := range ips {
		if ip.IsGlobalUnicast() && !slices.Contains(out, ip) {
			out = append(out, ip)
		}
	}
	slices.SortStableFunc(out, func(a, b netip.Addr) int { return rank(a) - rank(b) })
	return out
}

// Allowed web origins, as in Audiobookshelf: the phone apps.
var appOrigins = []string{"capacitor://localhost", "http://localhost", "https://localhost"}

func (a *appServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	if o := r.Header.Get("Origin"); slices.Contains(appOrigins, o) {
		h.Set("Access-Control-Allow-Origin", o)
		h.Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Range, X-Return-Tokens, X-Refresh-Token")
		h.Set("Vary", "Origin")
		if r.Method == "OPTIONS" {
			return
		}
	}
	// Audiobookshelf also answers under this path.
	if p, ok := strings.CutPrefix(r.URL.Path, "/audiobookshelf"); ok && strings.HasPrefix(p, "/") {
		r2, u := *r, *r.URL
		u.Path, u.RawPath, r2.URL = p, "", &u
		r = &r2
	}
	r.Body = http.MaxBytesReader(w, r.Body, 5<<20)
	a.mux.ServeHTTP(w, r)
}

func send(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func receive(w http.ResponseWriter, r *http.Request, v any) bool {
	err := json.NewDecoder(r.Body).Decode(v)
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
	}
	return err == nil
}

// refuse turns an error into the status an app would expect.
func (a *appServer) refuse(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound):
		http.Error(w, "Not found", http.StatusNotFound)
	case errors.Is(err, errUnavailable):
		http.Error(w, "Nobody who has this is online right now", http.StatusServiceUnavailable)
	default:
		a.n.logf("app request: %v", err)
		http.Error(w, "Something went wrong", http.StatusBadGateway)
	}
}
