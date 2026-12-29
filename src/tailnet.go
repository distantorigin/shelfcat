package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/envknob"
	"tailscale.com/tsnet"
)

// Shelfcat can join someone's Tailscale network as a machine of its own. The
// page and the server for apps are then reachable from their other devices,
// wherever those are, without opening anything to the local network or the
// internet. This has nothing to do with the tunnels between friends.

const tailnetHost = "shelfcat"

type tailnet struct {
	s       *web
	control string // the sign-in server, if not Tailscale's own

	mu     sync.Mutex
	ts     *tsnet.Server // nil if off
	err    error         // why it's off, if it should be on
	asked  time.Time     // when we last asked for a sign-in link
	closed bool
}

type tailnetStatus struct {
	On      bool
	SignIn  string // where to sign in, if that's needed
	Host    string // our name there, once we're connected
	Problem string
}

func (t *tailnet) dir() string { return filepath.Join(t.s.n.dir, "tailscale") }

// start joins in the background; status tells how it's going.
func (t *tailnet) start() (err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ts != nil || t.closed {
		return nil
	}
	defer func() { t.err = err }()
	envknob.SetNoLogsNoSupport() // or its logs would be sent to Tailscale
	n := t.s.n
	ts := &tsnet.Server{Dir: t.dir(), Hostname: tailnetHost, ControlURL: t.control, Logf: n.logf,
		UserLogf: func(string, ...any) {}} // has sign-in links in it
	if err := ts.Start(); err != nil {
		return err
	}
	apps := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !n.state().Apps.On {
			http.Error(w, "Connecting from apps is turned off in Shelfcat", http.StatusForbidden)
			return
		}
		n.apps.ServeHTTP(w, r)
	})
	for port, h := range map[int]http.Handler{80: t.s, appsPort: apps} {
		ln, err := ts.Listen("tcp", fmt.Sprintf(":%d", port))
		if err != nil {
			ts.Close()
			return err
		}
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
		go srv.Serve(ln) // ends when ts closes
	}
	t.ts, t.asked = ts, time.Now() // starting asks for one if needed
	return nil
}

func (t *tailnet) client() (*local.Client, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ts == nil {
		return nil, t.err
	}
	return t.ts.LocalClient()
}

func (t *tailnet) status(ctx context.Context) (out tailnetStatus) {
	if !t.s.n.state().Tailnet {
		return out
	}
	out.On = true
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := t.client()
	if err != nil {
		out.Problem = "Couldn't start: " + err.Error()
	}
	if c == nil {
		return out
	}
	st, err := c.StatusWithoutPeers(ctx)
	if err != nil {
		out.Problem = err.Error()
		return out
	}
	switch st.BackendState {
	case "Running":
		if st.Self != nil {
			out.Host = strings.TrimSuffix(st.Self.DNSName, ".")
		}
		if out.Host == "" && len(st.TailscaleIPs) > 0 {
			out.Host = st.TailscaleIPs[0].String()
		}
	case "NeedsMachineAuth":
		out.Problem = "An administrator of your Tailscale network has to approve Shelfcat in Tailscale's admin console."
	case "NeedsLogin":
		if out.SignIn = st.AuthURL; out.SignIn == "" && t.askAgain() {
			c.StartLoginInteractive(ctx)
		}
	}
	return out
}

// askAgain says whether to ask for another sign-in link, such as when the last
// sign-in has run out. Asking while one is on its way would leave us listed as
// two machines with the same address.
func (t *tailnet) askAgain() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Since(t.asked) < 30*time.Second {
		return false
	}
	t.asked = time.Now()
	return true
}

// connect joins, and waits a little for there to be something to show.
func (t *tailnet) connect(ctx context.Context) error {
	if err := t.start(); err != nil {
		return err
	}
	if err := t.s.n.update(func(st *State) error { st.Tailnet = true; return nil }); err != nil {
		return err
	}
	for range 40 {
		if st := t.status(ctx); st.SignIn != "" || st.Host != "" || st.Problem != "" {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return nil
}

// disconnect signs out and forgets the machine's keys.
func (t *tailnet) disconnect(ctx context.Context) error {
	if c, _ := t.client(); c != nil {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := c.Logout(ctx); err != nil {
			t.s.n.logf("signing out of Tailscale: %v", err)
		}
	}
	t.stop(false)
	if err := t.s.n.update(func(st *State) error { st.Tailnet = false; return nil }); err != nil {
		return err
	}
	if err := insist(func() error { return os.RemoveAll(t.dir()) }); err != nil {
		return errors.New("disconnected, but couldn't delete the folder " + t.dir())
	}
	return nil
}

// stop closes the connection. With forGood, start won't open it again.
func (t *tailnet) stop(forGood bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = t.closed || forGood
	if t.ts != nil {
		t.ts.Close()
		t.ts = nil
	}
	t.err = nil
}

func (s *web) changeTailnet(w http.ResponseWriter, r *http.Request) {
	var err error
	notice := ""
	switch r.PostFormValue("do") {
	case "connect":
		err = s.tail.connect(r.Context())
	case "disconnect":
		// The reply may have to get out through what we're about to close.
		if s.tail.isHost(r) {
			err = errors.New("open this page without Tailscale to disconnect from it")
			break
		}
		err = s.tail.disconnect(r.Context())
		notice = "Disconnected from Tailscale. Shelfcat may still be listed in Tailscale's admin console, where you can remove it."
	}
	if err != nil {
		s.settingsPage(w, r, "", "Tailscale: "+err.Error())
		return
	}
	s.settingsPage(w, r, notice, "")
}

// isHost says whether a request came to us over Tailscale.
func (t *tailnet) isHost(r *http.Request) bool {
	host := hostOf(r)
	if host == tailnetHost {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ts == nil {
		return false
	}
	v4, v6 := t.ts.TailscaleIPs()
	return host == v4.String() || host == v6.String() || strings.HasPrefix(host, tailnetHost+".") || strings.HasPrefix(host, tailnetHost+"-")
}
