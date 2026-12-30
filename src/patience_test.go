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
