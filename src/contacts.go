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

// meter works out a speed from what goes by, in one direction. It never sends
// anything itself, so it knows nothing until there's been something to measure.
type meter struct {
	mu          sync.Mutex
	start, last time.Time // of the current stretch
	bytes       int64
	speed       float64 // bytes a second, in the last stretch worth measuring
}

const (
	stretch       = 5 * time.Second
	worthClocking = 256 << 10 // bytes; checking who is online says nothing about speed
)

func (m *meter) add(n int, now time.Time) {
	if m == nil || n <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case now.Sub(m.last) > stretch:
		m.settle()
		m.start, m.bytes = now, 0
	case now.Sub(m.start) > stretch:
		m.settle()
		m.start, m.bytes = m.last, int64(n)
	default:
		m.bytes += int64(n)
	}
	// What starts a stretch isn't counted, as we don't know how long it took.
	m.last = now
}

// settle works out the speed so far. mu must be held.
func (m *meter) settle() {
	if m.bytes >= worthClocking {
		m.speed = float64(m.bytes) / max(m.last.Sub(m.start), 200*time.Millisecond).Seconds()
	}
}

// get returns the latest speed, or 0 if there isn't one.
func (m *meter) get() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.speed == 0 || m.last.Sub(m.start) > time.Second {
		m.settle() // or it has only just begun, and the last one says more
	}
	return m.speed
}

// ---- What we remember about each friend ----

// contact is what has gone between us and one friend.
type contact struct {
	down, up meter
	sent     atomic.Int64 // bytes, ever
	seen     atomic.Int64 // when they were last online, in Unix seconds; 0 if never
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
	Down, Up float64 // bytes a second
	Sent     int64
	Seen     time.Time // zero if never
	Closed   bool      // they have closed stacks
}

// Contacts describes what has gone between us and each friend, by name.
func (n *Node) Contacts() map[string]Contact {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := map[string]Contact{}
	for _, f := range n.st.Friends {
		c := n.contactOf(f.Theirs)
		v := Contact{Down: c.down.get(), Up: c.up.get(), Sent: c.sent.Load(), Closed: n.closed[f.Theirs]}
		if at := c.seen.Load(); at > 0 {
			v.Seen = time.Unix(at, 0)
		}
		out[f.Name] = v
	}
	return out
}

const contactsFile = "friends.json"

// savedContact is a friend in that file. Speeds aren't worth keeping.
type savedContact struct{ Sent, Seen int64 }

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
		c.sent.Store(saved[f.Theirs].Sent)
		c.seen.Store(saved[f.Theirs].Seen)
	}
}

func (n *Node) saveContacts() {
	n.mu.Lock()
	out := map[key.NodePublic]savedContact{}
	for _, f := range n.st.Friends {
		c := n.contactOf(f.Theirs)
		out[f.Theirs] = savedContact{c.sent.Load(), c.seen.Load()}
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
