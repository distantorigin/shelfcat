package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewerVersion(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b string
		want bool
	}{{"0.2", "0.1", true}, {"0.10", "0.9", true}, {"1.0", "0.9.9", true}, {"0.1.1", "0.1", true},
		{"0.1", "0.1", false}, {"0.1.0", "0.1", false}, {"0.1", "0.2", false}, {"", "0.1", false}} {
		if got := newerVersion(c.a, c.b); got != c.want {
			t.Errorf("%q newer than %q: %v", c.a, c.b, got)
		}
	}
	if !versionTag.MatchString("v" + version) {
		t.Errorf("version.txt says %q, which can't be released", version)
	}
}

func TestNewestVersion(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status     int
		body, want string
		fails      bool
	}{
		{200, `{"tag_name":"v0.2","html_url":"https://example.com"}`, "0.2", false},
		{404, `{"message":"Not Found"}`, "", false}, // nothing released yet
		{403, `{"message":"rate limit"}`, "", true},
		{200, `<html>Sign in to this Wi-Fi`, "", true},
		{200, `{"tag_name":"v9/../../evil"}`, "", true},
		{200, `{"tag_name":"nightly"}`, "", true},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			io.WriteString(w, c.body)
		}))
		got, err := newestVersion(t.Context(), s.URL)
		s.Close()
		if got != c.want || (err != nil) != c.fails {
			t.Errorf("%d %s: %q, %v", c.status, c.body, got, err)
		}
	}
}

func TestUpdateNotice(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	var tag atomic.Value
	tag.Store("v" + version)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != "Shelfcat" {
			t.Errorf("we called ourselves %q", got)
		}
		asked.Add(1)
		io.WriteString(w, `{"tag_name":"`+tag.Load().(string)+`"}`)
	}))
	defer github.Close()

	n, s := start(t, newDir(t, testRelay(t)))
	n.updates.url = github.URL // before anything asks
	go n.watchUpdates(n.ctx)
	const box = `aria-describedby="updateshelp" checked`
	want(t, "at first", s.get(t, "/settings"), box)
	set := func(on string) string {
		_, b := s.post(t, "/updates", url.Values{"updates": {on}})
		return string(b)
	}

	set("1")
	eventually(t, "it to ask", 10*time.Second, func() bool { return asked.Load() == 1 })
	if strings.Contains(s.get(t, "/"), "is available") {
		t.Error("it offers the version we have")
	}
	tag.Store("v99.1")
	set("1")
	eventually(t, "a notice", 10*time.Second, func() bool { return strings.Contains(s.get(t, "/"), "Shelfcat 99.1 is available") })
	want(t, "settings", s.get(t, "/settings"), "Shelfcat 99.1 is available", projectURL+"/releases/tag/v99.1", "install.md#update-shelfcat")

	// Turned off, it says nothing, and doesn't ask.
	before := asked.Load()
	if page := set(""); strings.Contains(page, "is available") || strings.Contains(page, box) || !n.state().NoUpdates {
		t.Error("it's still on")
	}
	for range 3 { // the first has been dealt with once the third fits
		n.updates.now <- struct{}{}
	}
	if got := asked.Load(); got != before {
		t.Errorf("it asked %d more times", got-before)
	}
}
