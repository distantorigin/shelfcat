package main

import (
	"fmt"
	"sync"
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

// speeds are for one friend.
type speeds struct{ down, up meter }

// speedsOf returns the meters for a friend's key. n.mu must be held.
func (n *Node) speedsOf(k key.NodePublic) *speeds {
	s := n.speeds[k]
	if s == nil {
		s = &speeds{}
		n.speeds[k] = s
	}
	return s
}

// Speeds describes how fast things go to and from each friend.
func (n *Node) Speeds() map[string]string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := map[string]string{}
	for _, f := range n.st.Friends {
		out[f.Name] = n.speedsOf(f.Theirs).String()
	}
	return out
}

func speedText(speed float64) string {
	if speed < 1<<20 {
		return fmt.Sprintf("%d KB/s", int(speed/(1<<10)))
	}
	return fmt.Sprintf("%.1f MB/s", speed/(1<<20))
}

func (s *speeds) String() string {
	return "Down " + speedText(s.down.get()) + ", up " + speedText(s.up.get())
}
