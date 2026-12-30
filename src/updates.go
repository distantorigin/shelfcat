package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// This tells people about new versions. It never downloads one: installing it
// is up to them.

const (
	projectURL  = "https://github.com/distantorigin/shelfcat"
	releasesURL = "https://api.github.com/repos/distantorigin/shelfcat/releases/latest"
	updateEvery = 24 * time.Hour
	updateRetry = time.Hour
	// updateDelay lets the network come up first after logging in.
	updateDelay = time.Minute
)

type updates struct {
	url string        // where to ask; "" means never
	now chan struct{} // to ask without waiting

	mu     sync.Mutex
	latest string // the newest version we've heard of
}

// watchUpdates asks for the newest version now and then.
func (n *Node) watchUpdates(ctx context.Context) {
	wait := updateDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		case <-n.updates.now:
		}
		wait = updateEvery
		if n.state().NoUpdates {
			continue
		}
		latest, err := newestVersion(ctx, n.updates.url)
		if err != nil {
			n.logf("looking for a new version: %v", err)
			wait = updateRetry
			continue
		}
		n.updates.mu.Lock()
		n.updates.latest = latest
		n.updates.mu.Unlock()
	}
}

// NewVersion is a version newer than this one, or "" if we don't know of any.
func (n *Node) NewVersion() string {
	n.updates.mu.Lock()
	latest := n.updates.latest
	n.updates.mu.Unlock()
	if n.state().NoUpdates || !newerVersion(latest, version) {
		return ""
	}
	return latest
}

func (n *Node) SetUpdates(on bool) error {
	err := n.update(func(st *State) error {
		st.NoUpdates = !on
		return nil
	})
	if err == nil && on {
		select {
		case n.updates.now <- struct{}{}:
		default: // it's about to ask anyway
		}
	}
	return err
}

// newestVersion returns "" if nothing has been released.
func newestVersion(ctx context.Context, url string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", err
	}
	// GitHub wants a name. Our version is nobody's business.
	req.Header.Set("User-Agent", "Shelfcat")
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return "", nil
	default:
		return "", fmt.Errorf("the answer was %s", res.Status)
	}
	var release struct {
		Tag string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&release); err != nil {
		return "", err
	}
	// It goes in links on the page, so it has to look like one of ours.
	if !versionTag.MatchString(release.Tag) {
		return "", fmt.Errorf("%.40q isn't a version", release.Tag)
	}
	return release.Tag[1:], nil
}

var versionTag = regexp.MustCompile(`^v\d{1,6}(\.\d{1,6}){1,2}$`)

// newerVersion compares numbers, so 0.10 is newer than 0.9.
func newerVersion(a, b string) bool {
	x, y := versionNumbers(a), versionNumbers(b)
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func versionNumbers(v string) (out [3]int) {
	for i, part := range strings.SplitN(v, ".", 3) {
		out[i], _ = strconv.Atoi(part)
	}
	return out
}
