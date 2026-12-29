package main

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"
)

// browser visits the page the way a person's browser does.
type browser struct {
	t    *testing.T
	s    *web
	host string // what's in the address bar, if not the usual
	http.Client
}

func newBrowser(t *testing.T, s *web) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, s: s, Client: http.Client{Jar: jar}}
}

// open returns where it ended up, the status and the page. Forms are sent
// with the token of the page they're on.
func (b *browser) open(path string, form url.Values, header ...string) (string, int, string) {
	b.t.Helper()
	method, body := "GET", io.Reader(nil)
	if form != nil {
		method, body = "POST", strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, strings.TrimSuffix(b.s.url(), "/")+path, body)
	if err != nil {
		b.t.Fatal(err)
	}
	if b.host != "" {
		req.Host = b.host
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for i := 0; i < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := b.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	page, _ := io.ReadAll(res.Body)
	return res.Request.URL.RequestURI(), res.StatusCode, string(page)
}

func freshShelfcat(t *testing.T) (*Node, *web) {
	dir := newDir(t, testRelay(t))
	st, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Page = nil
	st.save(dir)
	return start(t, dir)
}

func login(name, pw string) url.Values { return url.Values{"name": {name}, "password": {pw}} }

func TestFirstVisitChoosesLogin(t *testing.T) {
	t.Parallel()
	n, s := freshShelfcat(t)
	me := newBrowser(t, s)

	for _, path := range []string{"/", "/friends", "/settings", "/login"} {
		if at, _, page := me.open(path, nil); at != "/setup" || strings.Contains(page, "<nav") {
			t.Errorf("%s led to %s:\n%s", path, at, page)
		}
	}
	_, _, page := me.open("/", nil)
	want(t, "first visit", page, "Choose a username and password")
	setup := func(name, pw, again, token string) (string, int, string) {
		return me.open("/setup", url.Values{"name": {name}, "password": {pw}, "again": {again}, "token": {token}})
	}
	token := fields(t, page, "Welcome").Get("token")
	for _, bad := range []struct{ name, pw, again, says string }{
		{"", "long enough", "long enough", "type a username"},
		{"sam", "short", "short", "at least 8"},
		{"sam", "long enough", "long enuogh", "aren't the same"},
	} {
		_, _, page := setup(bad.name, bad.pw, bad.again, token)
		want(t, "a bad choice", page, bad.says)
	}
	if _, code, _ := setup("mallory", "long enough", "long enough", ""); code != 403 {
		t.Errorf("another website could choose the login: %d", code)
	}
	if n.state().Page != nil {
		t.Fatal("a login was saved too soon")
	}
	if at, _, page := setup(" Sam ", "long enough", "long enough", token); at != "/" || !strings.Contains(page, "<nav") {
		t.Fatalf("after choosing: %s\n%s", at, page)
	}
	if b := string(mustRead(t, n.dir, "state.json")); strings.Contains(b, "long enough") {
		t.Error("the password itself is saved")
	}
	// It can't be done twice.
	before := n.state().Page
	setup("mallory", "long enough", "long enough", token)
	if n.state().Page != before {
		t.Error("the login was replaced")
	}
}

func TestSigningIn(t *testing.T) {
	t.Parallel()
	n, s := freshShelfcat(t)
	p, err := newPageLogin("Sam", "correct horse", "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if err := n.update(func(st *State) error { st.Page = p; return nil }); err != nil {
		t.Fatal(err)
	}

	me := newBrowser(t, s)
	for _, path := range strings.Fields("/ /friends /transfers /apps /settings /setup /?q=x /nonsense") {
		at, _, page := me.open(path, nil)
		if !strings.HasPrefix(at, "/login") || strings.Contains(page, "<nav") || strings.Contains(page, *s.pageToken.Load()) {
			t.Errorf("signed out, %s led to %s:\n%s", path, at, page)
		}
	}
	// Even with the right token, buttons need a sign-in.
	for _, path := range strings.Fields("/invite /settings /apps /privacy /account /stop /download") {
		if _, code, _ := me.open(path, url.Values{"token": {*s.pageToken.Load()}, "name": {"x"}, "do": {"on"}}); code != 403 {
			t.Errorf("signed out, the button %s gave %d", path, code)
		}
	}
	for _, bad := range []url.Values{login("Sam", "wrong horse"), login("Max", "correct horse"), login("Sam", ""), login("", "")} {
		if _, code, page := me.open("/login", bad); code != 401 || !strings.Contains(page, "match") {
			t.Errorf("%v: %d", bad, code)
		}
	}

	// It carries on to the page that was asked for, but never to another site.
	at, _, _ := me.open("/?q=two+words", nil)
	v := login("sam ", "correct horse") // capitals and spaces don't matter
	u, _ := url.Parse(at)
	v.Set("next", u.Query().Get("next"))
	if at, code, _ := me.open("/login", v); at != "/?q=two+words" || code != 200 {
		t.Errorf("after signing in: %s, %d", at, code)
	}
	for _, next := range []string{"https://evil.example/", "//evil.example/", `/\evil.example/`, "evil", "", "javascript:alert(1)", "/\t/evil.example", "%zz"} {
		if got := ownPage(next); got != "/" {
			t.Errorf("signing in leads from %q to %q", next, got)
		}
	}
	if at, _, _ := me.open("/login", nil); at != "/" {
		t.Errorf("signed in, the sign-in page leads to %s", at)
	}

	// With a login, other names for this computer work.
	me.host = "nas.example"
	if _, code, _ := me.open("/login", nil); code != 200 {
		t.Errorf("by another name: %d", code)
	}
	me.host = ""

	// Changing it signs other browsers out, but not this one.
	other := newBrowser(t, s)
	other.open("/login", login("Sam", "correct horse"))
	if at, _, _ := other.open("/friends", nil); at != "/friends" {
		t.Fatalf("second browser: %s", at)
	}
	change := func(current string) string {
		_, _, page := me.open("/account", url.Values{"token": {*s.pageToken.Load()}, "current": {current}, "name": {"Sam"}, "password": {"battery staple"}, "again": {"battery staple"}})
		return page
	}
	want(t, "wrong current password", change("nope"), "isn't your current password")
	want(t, "changing it", change("correct horse"), "Saved.")
	if at, _, _ := other.open("/friends", nil); !strings.HasPrefix(at, "/login") {
		t.Error("the other browser is still signed in")
	}
	if at, _, _ := me.open("/friends", nil); at != "/friends" {
		t.Error("changing the password signed me out")
	}
	if at, _, _ := me.open("/signout", url.Values{"token": {*s.pageToken.Load()}}); at != "/login" {
		t.Errorf("signing out leads to %s", at)
	}
	if at, _, _ := me.open("/friends", nil); !strings.HasPrefix(at, "/login") {
		t.Error("still signed in after signing out")
	}
}

func TestSignInCookie(t *testing.T) {
	t.Parallel()
	n, s := start(t, newDir(t, testRelay(t)))
	p := n.state().Page
	good := s.cookie(p).Value
	_, sig, _ := strings.Cut(good, ".")
	for _, v := range []string{"", ".", "x", sig, "99999999999." + sig, good + "0", "1." + s.signature(p, "1")} {
		r, _ := http.NewRequest("GET", s.url(), nil)
		r.AddCookie(&http.Cookie{Name: signInCookie, Value: v})
		if _, ok := s.signedIn(r, p); ok {
			t.Errorf("cookie %q was accepted", v)
		}
	}
	// Another site on the same computer may have set one of the same name.
	r, _ := http.NewRequest("GET", s.url(), nil)
	r.AddCookie(&http.Cookie{Name: signInCookie, Value: "theirs"})
	r.AddCookie(&http.Cookie{Name: signInCookie, Value: good})
	if left, ok := s.signedIn(r, p); !ok || left < signedInFor-time.Minute {
		t.Errorf("a good cookie: %v %v", left, ok)
	}
}

// Until there's a login, websites mustn't get in by pointing their own names
// at this computer.
func TestSetupNeedsAddress(t *testing.T) {
	t.Parallel()
	_, s := freshShelfcat(t)
	b := newBrowser(t, s)
	b.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for host, code := range map[string]int{"localhost": 200, "localhost:13390": 200, "127.0.0.1": 200, "192.168.1.5:13390": 200, "[::1]:13390": 200,
		"evil.example": 403, "localhost.evil.example": 403, "127.0.0.1.evil.example": 403} {
		b.host = host
		if _, got, _ := b.open("/setup", nil); got != code {
			t.Errorf("setting up at %s: %d, want %d", host, got, code)
		}
	}
}

// Over the network, apps can use the address the page was opened at.
func TestAppAddresses(t *testing.T) {
	t.Parallel()
	n, s := start(t, newDir(t, testRelay(t)))
	if err := n.SetApps(true); err != nil {
		t.Fatal(err)
	}
	port := n.apps.address()[strings.LastIndex(n.apps.address(), ":"):]
	ask := func(host string, header ...string) string {
		r, _ := http.NewRequest("GET", "/apps", nil)
		r.Host = host
		for i := 0; i < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		return strings.Join(s.appAddresses(r), " ")
	}
	own := "http://127.0.0.1" + port
	for _, service := range []bool{false, true} {
		s.service = service
		rest := own
		if service {
			rest = ""
		}
		if got := ask("localhost:13390"); got != rest {
			t.Errorf("here, service %v: %q", service, got)
		}
		if got := ask("192.168.1.5:13390"); got != strings.TrimSpace("http://192.168.1.5"+port+" "+rest) {
			t.Errorf("from the network, service %v: %q", service, got)
		}
		if got := ask("books.example", "X-Forwarded-Proto", "https"); got != rest {
			t.Errorf("through a proxy, service %v: %q", service, got)
		}
	}
	want(t, "in Docker", s.get(t, "/apps"), "with port 13391")
	if p := s.get(t, "/settings"); strings.Contains(p, "Stop Shelfcat now") || strings.Contains(p, "when I log in") {
		t.Error("in Docker, the page offers to start and stop Shelfcat")
	}
}
