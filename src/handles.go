package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"sync"

	"tailscale.com/types/key"
)

// Friends never see real book IDs. Each gets handles that only work for them
// and look the same whether a book is ours or one we're passing along, so a
// handle gives away nothing about where a book is, and two friends can't
// compare handles to find out that they lead to the same place.

// target is what a handle stands for.
type target struct {
	via  key.NodePublic // the friend we got it from, or zero if it's ours
	id   string         // our book's ID, or the handle that friend gave us
	wide bool           // given to a friend on behalf of someone we don't know
}

type handles struct {
	secret []byte

	mu       sync.Mutex
	byFriend map[key.NodePublic]*handleSet
	own      map[key.NodePublic]ownHandles
	onward   map[key.NodePublic]onwardHandles
}

// ownHandles are a friend's handles for every one of our books.
type ownHandles struct {
	idx  *index
	wide bool
	name map[string]target
}

// onwardHandles are a friend's handles for every book we can pass along.
type onwardHandles struct {
	made string
	name map[string]target
}

// handleSet forgets the oldest handles in bulk, so that it can't grow forever.
type handleSet struct{ recent, older map[string]target }

const maxHandles = 5000 // per friend, per generation

// name computes a handle. It's always the same for the same book and friend,
// so handles for our own books still work after a restart.
func (h *handles) name(friend key.NodePublic, t target) string {
	mac := hmac.New(sha256.New, h.secret)
	f, v := friend.Raw32(), t.via.Raw32()
	mac.Write(f[:])
	mac.Write(v[:])
	if t.wide {
		mac.Write([]byte{1})
	} else {
		mac.Write([]byte{0})
	}
	mac.Write([]byte(t.id))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

// issue returns a handle for t that works only for friend.
func (h *handles) issue(friend key.NodePublic, t target) string {
	name := h.name(friend, t)
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.byFriend[friend]
	if s == nil {
		if h.byFriend == nil {
			h.byFriend = map[key.NodePublic]*handleSet{}
		}
		s = &handleSet{recent: map[string]target{}}
		h.byFriend[friend] = s
	}
	if len(s.recent) >= maxHandles {
		s.older, s.recent = s.recent, map[string]target{}
	}
	s.recent[name] = t
	return name
}

func (h *handles) lookup(friend key.NodePublic, name string) (target, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.byFriend[friend]
	if s == nil {
		return target{}, false
	}
	t, ok := s.recent[name]
	if !ok {
		t, ok = s.older[name]
	}
	return t, ok
}

// lookupOwn finds one of our books by a handle we may have issued before we
// last restarted, or as part of the whole list.
func (h *handles) lookupOwn(friend key.NodePublic, name string, idx *index, wide bool) (target, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	o := h.own[friend]
	if o.idx != idx || o.wide != wide {
		o = ownHandles{idx, wide, make(map[string]target, len(idx.books))}
		for _, b := range idx.books {
			t := target{id: b.ID}
			o.name[h.name(friend, t)] = t
			if wide {
				t.wide = true
				o.name[h.name(friend, t)] = t
			}
		}
		if h.own == nil {
			h.own = map[key.NodePublic]ownHandles{}
		}
		h.own[friend] = o
	}
	t, ok := o.name[name]
	return t, ok
}

// lookupOnward does the same for the lists we pass along.
func (h *handles) lookupOnward(friend key.NodePublic, name string, lists []onwardList) (target, bool) {
	made := madeFrom(lists)
	h.mu.Lock()
	defer h.mu.Unlock()
	o := h.onward[friend]
	if o.made != made {
		o = onwardHandles{made, map[string]target{}}
		for _, l := range lists {
			for _, b := range l.books {
				t := target{via: l.via.Theirs, id: b.ID}
				o.name[h.name(friend, t)] = t
			}
		}
		if h.onward == nil {
			h.onward = map[key.NodePublic]onwardHandles{}
		}
		h.onward[friend] = o
	}
	t, ok := o.name[name]
	return t, ok
}

func (h *handles) forget(friend key.NodePublic) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.byFriend, friend)
	delete(h.own, friend)
	delete(h.onward, friend)
}
