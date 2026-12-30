package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// These are about friends and libraries that are slow, that have only just
// started, or that send far too much.

// Checking that a tunnel still works mustn't look like a change of settings.
func TestCheckDoesNotForgetSettings(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	hub, _ := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	pair(t, hub, ann, "hub", "ann")
	if err := ann.SetReach(Reach{SeeWide: true, ClosedStacks: true}); err != nil {
		t.Fatal(err)
	}
	knows := func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		k := hub.st.Friends[0].Theirs
		return hub.nearOnly[k] && hub.closed[k]
	}
	eventually(t, "hub to hear", 20*time.Second, knows)
	s, err := ann.remote("hub").session(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s.heard.Store(time.Now().Add(-time.Minute).UnixNano())
	if !s.alive() {
		t.Fatal("hub didn't answer")
	}
	if !knows() {
		t.Error("hub forgot that ann doesn't share further, and that she has closed stacks")
	}
}

// ---- Things that look alike ----

// Someone who pauses for long gives up their place in the queue.
func TestPausedPlayerLetsGo(t *testing.T) {
	t.Parallel()
	ended := make(chan error, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ended <- stream(w, io.LimitReader(zeros{}, 1<<30), 300*time.Millisecond)
	}))
	defer s.Close()
	res, err := http.Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	res.Body.Read(make([]byte, 100))
	select {
	case err := <-ended:
		if err == nil {
			t.Error("it was all taken")
		}
	case <-time.After(10 * time.Second):
		t.Error("still waiting for the player")
	}
}
