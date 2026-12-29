package main

import (
	"testing"
	"time"
)

func TestMeter(t *testing.T) {
	t.Parallel()
	var s speeds
	at := time.Unix(1e9, 0)
	says := func(what, want string) {
		t.Helper()
		if got := s.String(); got != want {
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
	for speed, want := range map[float64]string{0: "0 KB/s", 300 << 10: "300 KB/s", 5 << 19: "2.5 MB/s"} {
		if got := speedText(speed); got != want {
			t.Errorf("%v: got %q, want %q", speed, got, want)
		}
	}
	(*meter)(nil).add(1, at) // connections to people who aren't friends
}
