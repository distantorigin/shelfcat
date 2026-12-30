package main

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMeter(t *testing.T) {
	t.Parallel()
	var s contact
	at := time.Unix(1e9, 0)
	says := func(what, want string) {
		t.Helper()
		if got := "Down " + amountText(s.down.get()) + "/s, up " + amountText(s.up.get()) + "/s"; got != want {
			t.Errorf("%s: got %q, want %q", what, got, want)
		}
	}
	says("at first", "Down 0 KB/s, up 0 KB/s")
	for range 100 { // checking who's online
		s.down.add(500, at)
		at = at.Add(45 * time.Second)
	}
	says("small things", "Down 0 KB/s, up 0 KB/s")

	send := func(m *meter, each int, d time.Duration) {
		for end := at.Add(d); at.Before(end); at = at.Add(100 * time.Millisecond) {
			m.add(each, at)
		}
	}
	send(&s.down, 200_000, 12*time.Second)
	if speed := s.down.get(); speed < 1_990_000 || speed > 2_010_000 {
		t.Errorf("downloading: %v", speed)
	}
	says("downloading", "Down 1.9 MB/s, up 0 KB/s")
	send(&s.down, 50_000, 12*time.Second)
	if speed := s.down.get(); speed < 490_000 || speed > 550_000 {
		t.Errorf("after slowing down: %v", speed)
	}
	send(&s.up, 100_000, 3*time.Second)
	at = at.Add(time.Minute)
	s.up.add(500, at) // doesn't replace the last real one
	if s.down.get() == 0 {
		t.Error("forgot the last download")
	}
	if up := s.up.get(); up < 990_000 || up > 1_100_000 {
		t.Errorf("a minute later: %v", up)
	}
	(*meter)(nil).add(1, at) // connections to people who aren't friends
}

func TestContactsInWords(t *testing.T) {
	t.Parallel()
	for bytes, want := range map[float64]string{0: "0 KB", 300 << 10: "300 KB", 5 << 19: "2.5 MB", 3 << 29: "1.5 GB"} {
		if got := amountText(bytes); got != want {
			t.Errorf("%v: got %q, want %q", bytes, got, want)
		}
	}
	now := time.Unix(1e9, 0)
	for ago, want := range map[time.Duration]string{30 * time.Second: "Just now", 90 * time.Second: "1 minute ago", 59 * time.Minute: "59 minutes ago",
		25 * time.Hour: "1 day ago", 5 * time.Hour: "5 hours ago", 400 * 24 * time.Hour: "400 days ago", -time.Hour: "Just now"} {
		if got := agoText(now.Add(-ago), now); got != want {
			t.Errorf("%v: got %q, want %q", ago, got, want)
		}
	}
	if got := agoText(time.Time{}, now); got != "Never" {
		t.Errorf("never: %q", got)
	}
}

// The table shows each friend, asks before removing one, and what it says
// survives a restart.
func TestFriendsTable(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	dir := newDir(t, reg)
	me, err := startNode(dir, quiet, nodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ann, _ := start(t, newDir(t, reg))
	pair(t, ann, me, "ann", "me")
	f := me.state().Friends[0]
	me.mu.Lock()
	c := me.contactOf(f.Theirs)
	me.mu.Unlock()
	c.sent.Add(5 << 30)
	me.Close()
	want(t, "the file", string(must(os.ReadFile(filepath.Join(dir, contactsFile)))), `"Sent": 53`)

	me, page := start(t, dir)
	eventually(t, "ann", 40*time.Second, func() bool { return strings.Contains(page.get(t, "/friends"), "<td>Online</td><td>Now</td>") })
	want(t, "a friend", page.get(t, "/friends"), `<th scope="row">ann</th>`, "<td>5.0 GB</td>", `popovertarget="remove-ann"`, `<dialog popover id="remove-ann"`, "Remove ann?")
	me.mu.Lock()
	me.contactOf(f.Theirs).seen.Store(time.Now().Add(-3 * time.Hour).Unix())
	me.online["ann"] = false
	me.mu.Unlock()
	want(t, "offline", page.get(t, "/friends"), "<td>Offline</td><td>3 hours ago</td>")

	_, b := page.post(t, "/invite", url.Values{"name": {"bob"}})
	want(t, "an invite", string(b), `<th scope="row">bob</th>`, "hasn't joined yet", "Cancel invite")
	if strings.Contains(string(b), "remove-bob") {
		t.Error("it asks before cancelling an invite")
	}

	// A damaged file is no reason not to start.
	os.WriteFile(filepath.Join(dir, contactsFile), []byte("{oops"), 0o600)
	me.loadContacts()
	if got := me.Contacts()["ann"].Sent; got != 0 {
		t.Errorf("read %d from a damaged file", got)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
