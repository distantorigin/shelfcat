package main

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"tailscale.com/ipn/store/mem"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
)

// fakeTailscale is a Tailscale network of our own, with a device on it.
func fakeTailscale(t *testing.T) (*testcontrol.Server, string, *http.Client) {
	control := &testcontrol.Server{
		DERPMap:        integration.RunDERPAndSTUN(t, quiet, "127.0.0.1"),
		DNSConfig:      &tailcfg.DNSConfig{Proxied: true},
		MagicDNSDomain: "example.ts.net",
		Logf:           quiet,
	}
	control.HTTPTestServer = httptest.NewServer(control)
	t.Cleanup(control.HTTPTestServer.Close)
	at := control.HTTPTestServer.URL
	phone := &tsnet.Server{Dir: t.TempDir(), Store: new(mem.Store), Ephemeral: true, Hostname: "phone", ControlURL: at, UserLogf: quiet}
	t.Cleanup(func() { phone.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if _, err := phone.Up(ctx); err != nil {
		t.Fatal(err)
	}
	control.RequireAuth = true // from now on, as Tailscale does
	return control, at, &http.Client{Transport: &http.Transport{DialContext: phone.Dial, DisableKeepAlives: true}, Timeout: 10 * time.Second}
}

var signInLink = regexp.MustCompile(`<a href="([^"]+)" target="_blank"`)

func fetch(t *testing.T, c *http.Client, url string) (status int, page string) {
	t.Helper()
	eventually(t, url, 40*time.Second, func() bool {
		res, err := c.Get(url)
		if err != nil {
			return false
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		status, page = res.StatusCode, string(b)
		return err == nil
	})
	return status, page
}

func TestTailscale(t *testing.T) {
	t.Parallel()
	control, at, phone := fakeTailscale(t)
	n, s := start(t, newDir(t, testRelay(t)))
	s.tail.control = at
	want(t, "at first", s.get(t, "/settings"), "Connect to Tailscale")

	_, b := s.post(t, "/tailscale", url.Values{"do": {"connect"}})
	m := signInLink.FindStringSubmatch(string(b))
	if m == nil {
		t.Fatalf("nowhere to sign in:\n%s", b)
	}
	if !control.CompleteAuth(html.UnescapeString(m[1])) {
		t.Fatalf("%s isn't a sign-in link", m[1])
	}
	const host = "http://shelfcat.example.ts.net"
	eventually(t, "it to connect", 40*time.Second, func() bool { return strings.Contains(s.get(t, "/settings"), host+"</strong>") })

	if got := control.NumNodes(); got != 2 {
		t.Errorf("there are %d machines, not just the phone and Shelfcat", got)
	}
	// The page works there, and needs signing in like anywhere else.
	ip4, _ := s.tail.ts.TailscaleIPs()
	if code, page := fetch(t, phone, "http://"+ip4.String()+"/friends"); code != 200 || !strings.Contains(page, "Sign in to Shelfcat") {
		t.Errorf("the page over Tailscale: %d\n%s", code, page)
	}
	// Apps only get through once that's turned on.
	apps := "http://" + ip4.String() + ":13391/ping"
	if code, _ := fetch(t, phone, apps); code != 403 {
		t.Errorf("apps, while turned off: %d", code)
	}
	if err := n.SetApps(true); err != nil {
		t.Fatal(err)
	}
	if code, page := fetch(t, phone, apps); code != 200 || !strings.Contains(page, "success") {
		t.Errorf("apps, once turned on: %d %s", code, page)
	}
	// Nothing else on this computer can be reached that way, even if it's
	// listening on every address.
	other, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	_, otherPort, _ := net.SplitHostPort(other.Addr().String())
	_, pagePort, _ := net.SplitHostPort(s.addr)
	dial := phone.Transport.(*http.Transport).DialContext
	var wg sync.WaitGroup
	for _, port := range []string{otherPort, pagePort, "22", "135", "139", "443", "445", "3389", "5252", "8080", "13378", "13390"} {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			if c, err := dial(ctx, "tcp", net.JoinHostPort(ip4.String(), port)); err == nil {
				c.Close()
				t.Errorf("port %s is open over Tailscale", port)
			}
		})
	}
	wg.Wait()
	want(t, "the address for apps", s.get(t, "/apps"), "Anywhere, on devices with your Tailscale", host+":13391")

	// Disconnecting through Tailscale would cut off its own reply. Anywhere
	// else it works, whatever name people use for us.
	disconnect := func(c *http.Client, at string) string {
		req, _ := http.NewRequest("POST", at+"/tailscale", strings.NewReader(url.Values{"do": {"disconnect"}, "token": {*s.pageToken.Load()}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(s.cookie(n.state().Page))
		req.Host = "shelfcat.home.lan"
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	want(t, "disconnecting over Tailscale", disconnect(phone, "http://"+ip4.String()), "open this page without Tailscale")
	want(t, "disconnecting", disconnect(http.DefaultClient, strings.TrimSuffix(s.url(), "/")), "Disconnected from Tailscale", "Connect to Tailscale")
	if _, err := os.Stat(filepath.Join(n.dir, "tailscale")); !os.IsNotExist(err) || n.state().Tailnet {
		t.Errorf("something is left: %v", err)
	}
	if _, err := phone.Get(apps); err == nil {
		t.Error("still reachable after disconnecting")
	}
}

// It connects again after a restart, as the same machine and without another
// sign-in. This runs Shelfcat as a separate program.
func TestTailscaleAfterRestart(t *testing.T) {
	control, at, phone := fakeTailscale(t)
	t.Setenv("TS_CONTROL_URL", at)
	dir := newDir(t, testRelay(t))
	st, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Tailnet = true
	st.save(dir)
	page := func() string { // read the way someone signed in does
		var c controlFile
		if json.Unmarshal(mustRead(t, dir, "control.json"), &c) != nil {
			return ""
		}
		return (&web{n: &Node{st: st}, addr: c.Addr}).get(t, "/settings")
	}
	const host = "http://shelfcat.example.ts.net</strong>"

	_, done := up(t, dir)
	var link string
	eventually(t, "a sign-in link", 40*time.Second, func() bool {
		if m := signInLink.FindStringSubmatch(page()); m != nil {
			link = html.UnescapeString(m[1])
		}
		return link != ""
	})
	control.CompleteAuth(link)
	eventually(t, "it to connect", 40*time.Second, func() bool { return strings.Contains(page(), host) })
	machines := control.NumNodes()
	if _, _, code := run(t, dir, "stop"); code != 0 {
		t.Fatal("couldn't stop it")
	}
	<-done

	up(t, dir)
	eventually(t, "it to connect again", 40*time.Second, func() bool { return strings.Contains(page(), host) })
	if got := control.NumNodes(); got != machines {
		t.Errorf("there are %d machines after a restart, not %d", got, machines)
	}
	if code, _ := fetch(t, phone, "http://shelfcat/login"); code != 200 {
		t.Errorf("by its short name: %d", code)
	}
}

type controlFile = control
