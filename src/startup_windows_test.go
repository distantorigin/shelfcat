package main

import (
	"crypto/rand"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

func TestStartAtLogin(t *testing.T) {
	// A key of our own, so the real one isn't touched.
	old := runKey
	runKey = `Software\shelfcat-test-` + rand.Text()
	defer func() {
		registry.DeleteKey(registry.CURRENT_USER, runKey)
		runKey = old
	}()
	if startsAtLogin() {
		t.Fatal("on before it was turned on")
	}
	if err := setStartAtLogin(true, startOptions(`C:\some folder\x`, 8000, "0.0.0.0", ":13391")); err != nil || !startsAtLogin() {
		t.Fatalf("turning it on: %v", err)
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if v, _, _ := k.GetStringValue(runName); !strings.HasSuffix(v, `" "--dir=C:\some folder\x" "--port=8000" "--listen=0.0.0.0" up`) {
		t.Errorf("command: %s", v)
	}
	// The box on the page.
	_, s := start(t, newDir(t, testRelay(t)))
	want(t, "while on", s.get(t, "/settings"), `name="on" value="1" checked`)
	if _, b := s.post(t, "/startup", url.Values{}); !strings.Contains(string(b), "won't start by itself") && !strings.Contains(string(b), "won&#39;t start by itself") || startsAtLogin() {
		t.Errorf("turning it off from the page: %s", b)
	}
	_, b := s.post(t, "/startup", url.Values{"on": {"1"}})
	want(t, "turning it on from the page", string(b), "will start in the background")
	if !startsAtLogin() {
		t.Error("the box did nothing")
	}
	for range 2 {
		if err := setStartAtLogin(false, nil); err != nil || startsAtLogin() {
			t.Fatalf("turning it off: %v", err)
		}
	}
}
