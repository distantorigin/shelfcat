package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

// remote is an http.RoundTripper that goes through the tunnel to one peer.
//
// When a peer restarts, it forgets our tunnel's session keys, and anything we
// send on the old session vanishes without an error. So after a quiet spell
// we check that the peer still answers, and start a new session if not.
type remote struct {
	addr tailcat.Addr
	key  key.NodePrivate
	logf logger.Logf
	from *contact // the friend, or nil if they aren't one
	// lookUp, if set, checks the relay in addr before we connect to it.
	lookUp func(context.Context, tailcat.Addr) (tailcat.Addr, error)

	mu     sync.Mutex // held while checking, so concurrent requests check once
	sess   *session
	closed bool
}

const (
	quietAfter   = 5 * time.Second // silence after which we check before use
	checkTimeout = 4 * time.Second
)

func newRemote(addr tailcat.Addr, k key.NodePrivate, logf logger.Logf) *remote {
	return &remote{addr: addr, key: k, logf: logf}
}

func (r *remote) RoundTrip(req *http.Request) (*http.Response, error) {
	s, err := r.session(req.Context())
	if err != nil {
		return nil, err
	}
	return s.tr.RoundTrip(req)
}

// ask sends a request and checks for errors.
func (r *remote) ask(ctx context.Context, method, path string, header http.Header, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://shelfcat"+path, body)
	if err != nil {
		return nil, err
	}
	if header != nil {
		req.Header = header
	}
	res, err := r.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusPartialContent:
		return res, nil
	case http.StatusNotFound:
		err = errNotFound
	case http.StatusNotModified:
		err = errNotModified
	default:
		err = fmt.Errorf("replied %s", res.Status)
	}
	res.Body.Close()
	return nil, err
}

// session returns a session that isn't known to be dead.
func (r *remote) session(ctx context.Context) (*session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, net.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.sess != nil && !r.sess.alive() {
		r.sess.close()
		r.sess = nil
	}
	if r.sess == nil {
		addr := r.addr
		if r.lookUp != nil {
			var err error
			if addr, err = r.lookUp(ctx, addr); err != nil {
				return nil, err
			}
		}
		r.sess = newSession(addr, r.key, r.logf)
		r.sess.from = r.from
	}
	return r.sess, nil
}

func (r *remote) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.sess != nil {
		r.sess.close()
		r.sess = nil
	}
}

// session is one run of the tunnel to a peer.
type session struct {
	client *tailcat.Client
	from   *contact // or nil if they aren't a friend
	tr     *http.Transport
	heard  atomic.Int64 // when the peer last sent us data, in Unix nanoseconds
	failed atomic.Bool  // a dial failed after the peer had acknowledged us
}

func newSession(addr tailcat.Addr, k key.NodePrivate, logf logger.Logf) *session {
	s := &session{client: &tailcat.Client{Server: addr, Key: k, Logf: logf}}
	s.tr = &http.Transport{
		DialContext:         func(ctx context.Context, _, _ string) (net.Conn, error) { return s.dial(ctx) },
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     30 * time.Second,
		ReadBufferSize:      64 << 10,
		DisableCompression:  true, // pass bodies through untouched
	}
	return s
}

func (s *session) dial(ctx context.Context) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := s.client.Ping(ctx); err != nil { // fails if the peer is offline
		return nil, err
	}
	c, err := s.client.DialTCPPort(ctx, tunPort)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			s.failed.Store(true)
		}
		return nil, err
	}
	s.heard.Store(time.Now().UnixNano())
	return &heardConn{c, s}, nil
}

// alive reports whether the session is usable, asking the peer if we haven't
// heard from it lately. A session that has never connected counts as alive.
func (s *session) alive() bool {
	if s.failed.Load() {
		return false
	}
	heard := s.heard.Load()
	if heard == 0 || time.Since(time.Unix(0, heard)) < quietAfter {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://shelfcat"+helloPath, nil)
	if err != nil {
		return false
	}
	if res, err := s.tr.RoundTrip(req); err == nil {
		res.Body.Close()
		return true
	}
	// A slow, busy link may miss the deadline while other data still flows.
	return s.heard.Load() != heard
}

func (s *session) close() {
	s.tr.CloseIdleConnections() // first, while the tunnel can still say goodbye
	s.client.Close()
}

// heardConn notes when data arrives.
type heardConn struct {
	net.Conn
	s *session
}

func (c *heardConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		now := time.Now()
		c.s.heard.Store(now.UnixNano())
		if c.s.from != nil {
			c.s.from.gotBytes(n, now)
		}
	}
	return n, err
}

// ---- Accepting friends ----

type peerCtxKey struct{}

// peerListener labels each connection with the key the tunnel authenticated.
type peerListener struct {
	net.Listener
	n   *Node
	srv *tailcat.Server
}

func (l *peerListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		k, ok := l.srv.PeerKey(c.RemoteAddr())
		if !ok {
			c.Close()
			continue
		}
		pc := &peerConn{Conn: c, key: k, n: l.n}
		friend, _ := l.n.lookup(k)
		l.n.mu.Lock()
		if friend != nil {
			pc.to = l.n.contactOf(k)
		}
		l.n.conns[pc] = struct{}{}
		l.n.mu.Unlock()
		return pc, nil
	}
}

type peerConn struct {
	net.Conn
	key key.NodePublic
	n   *Node
	to  *contact // or nil if they aren't a friend
}

func (c *peerConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if c.to != nil && n > 0 {
		c.to.sentBytes(n, time.Now())
	}
	return n, err
}

func (c *peerConn) Close() error {
	c.n.mu.Lock()
	delete(c.n.conns, c)
	c.n.mu.Unlock()
	return c.Conn.Close()
}

// disconnect cuts off a peer that lookup no longer recognizes.
func (n *Node) disconnect(k key.NodePublic) {
	n.hangUp(k)
	n.srv.DisconnectClient(k)
}

// hangUp closes a peer's open connections.
func (n *Node) hangUp(k key.NodePublic) {
	n.mu.Lock()
	var cs []*peerConn
	for c := range n.conns {
		if c.key == k {
			cs = append(cs, c)
		}
	}
	n.mu.Unlock()
	for _, c := range cs {
		c.Close()
	}
}
