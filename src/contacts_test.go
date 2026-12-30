package main

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"tailscale.com/types/key"
)

func TestMeter(t *testing.T) {
	t.Parallel()
	var m meter
	at := time.Unix(1e9, 0)
	about := func(what string, want float64) {
		t.Helper()
		if got := m.get(at); got < want*.9 || got > want*1.1 {
			t.Errorf("%s: got %v, want about %v", what, got, want)
		}
	}
	send := func(each int, d time.Duration) {
		for end := at.Add(d); at.Before(end); at = at.Add(100 * time.Millisecond) {
			m.add(each, at)
		}
	}
	about("at first", 0)
	send(200_000, 12*time.Second)
	about("downloading", 2_000_000)
	at = at.Add(time.Second)
	if speed := m.get(at); speed == 0 || speed > 1_500_000 {
		t.Errorf("a second after stopping: %v", speed)
	}
	at = at.Add(2 * time.Second)
	about("after stopping", 0)
	send(50_000, 5500*time.Millisecond)
	about("a slower one, partway through a second", 500_000)
	at = at.Add(-time.Hour)
	about("after the clock goes back", 0)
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
	c.received.Add(7 << 30)
	me.Close()
	want(t, "the file", string(must(os.ReadFile(filepath.Join(dir, contactsFile)))), `"Sent": 53`, `"Received": 75`)

	me, page := start(t, dir)
	eventually(t, "ann", 40*time.Second, func() bool { return strings.Contains(page.get(t, "/friends"), "<td>Online</td><td>Now</td>") })
	want(t, "a friend", page.get(t, "/friends"), `<th scope="row">ann</th>`, "<td>7.0 GB</td><td>5.0 GB</td>", `popovertarget="remove-ann"`, `<dialog popover id="remove-ann"`, "Remove ann?")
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

	// While something is coming in, it says how fast.
	eventually(t, "a speed", 10*time.Second, func() bool {
		me.mu.Lock()
		me.contactOf(f.Theirs).gotBytes(20<<20, time.Now())
		me.mu.Unlock()
		return regexp.MustCompile(`<td>\d+\.\d MB/s</td><td>0 KB/s</td>`).MatchString(page.get(t, "/friends?live"))
	})
	want(t, "the script tag", page.get(t, "/friends"), `src="/friends.js" defer></script>`)
	want(t, "the script", page.get(t, "/friends.js"), "fetch('/friends?live'")

	// Earlier versions didn't save what we received.
	old := must(json.Marshal(map[key.NodePublic]map[string]int64{f.Theirs: {"Sent": 9, "Seen": 1}}))
	os.WriteFile(filepath.Join(dir, contactsFile), old, 0o600)
	me.loadContacts()
	if got := me.Contacts()["ann"]; got.Sent != 9 || got.Received != 0 {
		t.Errorf("read %+v from an old file", got)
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
