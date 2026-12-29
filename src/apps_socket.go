package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// ---- Live updates ----

// socket is an app's Socket.IO connection. Apps show themselves as connected
// while they have one, and learn through it what other devices do.
type socket struct {
	conn  *websocket.Conn
	send  chan string
	login string // guarded by appServer.mu; "" until it has logged in
}

func (a *appServer) socket(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("transport") != "websocket" || r.FormValue("EIO") != "4" {
		http.Error(w, "Only websockets are supported", http.StatusBadRequest)
		return
	}
	// Any origin will do: the token comes in a message, never in a cookie.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	s := &socket{conn: conn, send: make(chan string, 64)}
	a.mu.Lock()
	full := a.srv == nil || len(a.sockets) >= 500
	if !full {
		a.sockets[s] = struct{}{}
	}
	a.mu.Unlock()
	if full {
		return
	}
	defer func() {
		a.mu.Lock()
		delete(a.sockets, s)
		a.mu.Unlock()
	}()

	const every, patience = 25 * time.Second, 20 * time.Second
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		defer conn.CloseNow()
		ping := time.NewTicker(every)
		defer ping.Stop()
		for {
			msg := "2"
			select {
			case <-ctx.Done():
				return
			case <-ping.C:
			case msg = <-s.send:
			}
			wctx, done := context.WithTimeout(ctx, patience)
			err := conn.Write(wctx, websocket.MessageText, []byte(msg))
			done()
			if err != nil {
				return
			}
		}
	}()
	hello, _ := json.Marshal(obj{"sid": rand.Text(), "upgrades": []any{}, "pingInterval": every.Milliseconds(),
		"pingTimeout": patience.Milliseconds(), "maxPayload": 1 << 20})
	s.queue("0" + string(hello))
	for {
		// Something arrives at least as often as we ping.
		rctx, done := context.WithTimeout(ctx, every+patience)
		_, b, err := conn.Read(rctx)
		done()
		if err != nil {
			return
		}
		switch msg := string(b); {
		case strings.HasPrefix(msg, "40"):
			s.queue(`40{"sid":"` + rand.Text() + `"}`)
		case strings.HasPrefix(msg, "41"), msg == "1":
			return
		case strings.HasPrefix(msg, "42"):
			var parts []json.RawMessage
			var event, token string
			if json.Unmarshal(b[2:], &parts) != nil || len(parts) == 0 || json.Unmarshal(parts[0], &event) != nil {
				continue
			}
			switch event {
			case "ping":
				s.emit("pong", nil)
			case "auth":
				if len(parts) > 1 {
					json.Unmarshal(parts[1], &token)
				}
				l := a.byToken("access", token)
				if l == nil {
					s.emit("auth_failed", obj{"message": "Invalid token"})
					continue
				}
				a.mu.Lock()
				s.login = l.ID
				a.mu.Unlock()
				s.emit("init", obj{"userId": l.ID, "username": l.Name})
			}
		}
	}
}

func (s *socket) queue(msg string) {
	select {
	case s.send <- msg:
	default: // too slow to matter
	}
}

func (s *socket) emit(event string, data any) {
	args := []any{event}
	if data != nil {
		args = append(args, data)
	}
	if b, err := json.Marshal(args); err == nil {
		s.queue("42" + string(b))
	}
}

// tell sends an event to all of a person's apps.
func (a *appServer) tell(login, event string, data any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for s := range a.sockets {
		if s.login == login {
			s.emit(event, data)
		}
	}
}
