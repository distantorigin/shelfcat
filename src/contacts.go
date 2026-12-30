package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"tailscale.com/types/key"
)

// ---- How fast things go to and from each friend ----

// meter measures how fast things are going by right now, in one direction. It
// never sends anything itself.
type meter struct {
	mu    sync.Mutex
	marks [meterSpan]struct{ second, bytes int64 }
}

// meterSpan is how many seconds a speed is worked out over, counting the one
// we're in. Fewer would make it jump about.
const meterSpan = 3

func (m *meter) add(n int, now time.Time) {
	second := now.Unix()
	m.mu.Lock()
	defer m.mu.Unlock()
	at := &m.marks[second%meterSpan]
	if at.second != second {
		at.second, at.bytes = second, 0
	}
	at.bytes += int64(n)
}

// get returns the speed in bytes a second, or 0 if nothing is going by.
func (m *meter) get(now time.Time) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var bytes int64
	for _, at := range m.marks {
		if ago := now.Unix() - at.second; ago >= 0 && ago < meterSpan {
			bytes += at.bytes
		}
	}
	return float64(bytes) / (meterSpan - 1 + float64(now.Nanosecond())/1e9)
}

// ---- What we remember about each friend ----

// contact is what has gone between us and one friend.
type contact struct {
	down, up       meter
	received, sent atomic.Int64 // bytes, ever
	seen           atomic.Int64 // when they were last online, in Unix seconds; 0 if never
}

func (c *contact) gotBytes(n int, now time.Time) {
	c.down.add(n, now)
	c.received.Add(int64(n))
}

func (c *contact) sentBytes(n int, now time.Time) {
	c.up.add(n, now)
	c.sent.Add(int64(n))
}

// contactOf returns the record for a friend's key. n.mu must be held.
func (n *Node) contactOf(k key.NodePublic) *contact {
	c := n.contacts[k]
	if c == nil {
		c = &contact{}
		n.contacts[k] = c
	}
	return c
}

// Contact is a contact as shown to people.
type Contact struct {
	Down, Up       float64 // bytes a second, right now
	Received, Sent int64
	Seen           time.Time // zero if never
	Closed         bool      // they have closed stacks
}

// Contacts describes what has gone between us and each friend, by name.
func (n *Node) Contacts() map[string]Contact {
	n.mu.Lock()
	defer n.mu.Unlock()
	now, out := time.Now(), map[string]Contact{}
	for _, f := range n.st.Friends {
		c := n.contactOf(f.Theirs)
		v := Contact{Down: c.down.get(now), Up: c.up.get(now), Received: c.received.Load(), Sent: c.sent.Load(), Closed: n.closed[f.Theirs]}
		if at := c.seen.Load(); at > 0 {
			v.Seen = time.Unix(at, 0)
		}
		out[f.Name] = v
	}
	return out
}

const contactsFile = "friends.json"

// savedContact is a friend in that file. Speeds aren't worth keeping.
type savedContact struct{ Received, Sent, Seen int64 }

// loadContacts reads what was saved. It's only for show, so if that fails, we
// start again from nothing.
func (n *Node) loadContacts() {
	var saved map[key.NodePublic]savedContact
	b, err := readFile(filepath.Join(n.dir, contactsFile))
	if err == nil {
		err = json.Unmarshal(b, &saved)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		n.logf("reading what we remember about friends: %v", err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, f := range n.st.Friends {
		c := n.contactOf(f.Theirs)
		c.received.Store(saved[f.Theirs].Received)
		c.sent.Store(saved[f.Theirs].Sent)
		c.seen.Store(saved[f.Theirs].Seen)
	}
}

func (n *Node) saveContacts() {
	n.mu.Lock()
	out := map[key.NodePublic]savedContact{}
	for _, f := range n.st.Friends {
		c := n.contactOf(f.Theirs)
		out[f.Theirs] = savedContact{c.received.Load(), c.sent.Load(), c.seen.Load()}
	}
	n.mu.Unlock()
	if err := writeJSON(n.dir, contactsFile, out); err != nil {
		n.logf("saving what we remember about friends: %v", err)
	}
}

// ---- In words ----

func amountText(bytes float64) string {
	switch {
	case bytes < 1<<20:
		return fmt.Sprintf("%d KB", int(bytes/(1<<10)))
	case bytes < 1<<30:
		return fmt.Sprintf("%.1f MB", bytes/(1<<20))
	}
	return fmt.Sprintf("%.1f GB", bytes/(1<<30))
}

func agoText(at, now time.Time) string {
	if at.IsZero() {
		return "Never"
	}
	count := func(n int, what string) string {
		if n == 1 {
			return "1 " + what + " ago"
		}
		return fmt.Sprintf("%d %ss ago", n, what)
	}
	switch d := now.Sub(at); {
	case d < time.Minute:
		return "Just now"
	case d < time.Hour:
		return count(int(d.Minutes()), "minute")
	case d < 24*time.Hour:
		return count(int(d.Hours()), "hour")
	default:
		return count(int(d.Hours()/24), "day")
	}
}
