package main

import (
	"bytes"
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// fields reads the hidden fields of the first form after some text on a page.
func fields(t *testing.T, page, after string) url.Values {
	t.Helper()
	i := strings.Index(page, after)
	if i < 0 {
		t.Fatalf("%q isn't on the page:\n%s", after, page)
	}
	form, _, _ := strings.Cut(page[i:], "</form>")
	v := url.Values{}
	for _, m := range regexp.MustCompile(`type="hidden" name="(\w+)" value="([^"]*)"`).FindAllStringSubmatch(form, -1) {
		v.Add(m[1], html.UnescapeString(m[2]))
	}
	return v
}

func want(t *testing.T, what, page string, texts ...string) {
	t.Helper()
	for _, s := range texts {
		if !strings.Contains(html.UnescapeString(page), s) {
			t.Errorf("%s: %q is missing from:\n%s", what, s, page[max(0, strings.Index(page, "<main>")):])
		}
	}
}

// Two people who have never used it go from nothing to sharing a book, using
// only the pages. Each gives Shelfcat a key to their own Audiobookshelf; neither
// has an account on the other's.
func TestFirstTimeSetup(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	_, ann := start(t, newDir(t, reg))
	_, bee := start(t, newDir(t, reg))
	data := randomBytes(200 << 10)
	annABS := newFakeABS(t, fakeBook{"b", "Emma", "Jane Austen", "", oneFile(data), 0})
	beeABS := newFakeABS(t)

	want(t, "first visit", ann.get(t, "/"), "haven't added any friends", "Connect your Audiobookshelf")
	for page, abs := range map[*web]*fakeABS{ann: annABS, bee: beeABS} {
		// Pasted text often has spaces around it, and a slash at the end.
		_, b := page.post(t, "/settings", url.Values{"url": {" " + abs.URL + "/ "}, "key": {" " + fakeKey + " "}})
		want(t, "connecting Audiobookshelf", string(b), "Connected.")
	}

	_, b := ann.post(t, "/invite", url.Values{"name": {"Aunt Bea"}})
	want(t, "invite", string(b), "aunt-bea", "hasn't joined yet", "It works once, within a day", "Enter a code you were sent")
	link := regexp.MustCompile(`shelfcat:[\w-]+`).FindString(string(b))
	if strings.Contains(ann.get(t, "/friends"), link) {
		t.Error("the link is shown again later")
	}
	res, b := bee.post(t, "/join", url.Values{"link": {"  " + link + "\n"}, "name": {"Ann"}})
	if res.Request.URL.Path != "/friends" {
		t.Fatalf("joining: %s", b)
	}
	eventually(t, "both to be online", 40*time.Second, func() bool {
		return strings.Contains(ann.get(t, "/"), "1 of 1 friend online") && strings.Contains(bee.get(t, "/"), "1 of 1 friend online")
	})

	page := bee.get(t, "/?q=emma")
	want(t, "results", page, "1 result.", "By Jane Austen", "Add to my library")
	_, b = bee.post(t, "/add", fields(t, page, `<h2>Emma</h2>`))
	want(t, "transfers", string(b), "Emma")
	eventually(t, "the book", 30*time.Second, func() bool { return strings.Contains(bee.get(t, "/transfers"), "Added to your library") })
	if u := beeABS.uploaded(); len(u) != 1 || u[0].fields["title"] != "Emma" || len(u[0].files) != 1 {
		t.Errorf("Audiobookshelf got %v", u)
	} else {
		for _, got := range u[0].files {
			if !bytes.Equal(got, data) {
				t.Error("the book arrived damaged")
			}
		}
	}

	// The link is used up, and says so.
	_, b = bee.post(t, "/join", url.Values{"link": {link}, "name": {"again"}})
	want(t, "used link", string(b), `role="alert"`)
	_, b = bee.post(t, "/join", url.Values{"link": {"https://example.com"}, "name": {"x"}})
	want(t, "wrong link", string(b), "isn't a complete invite code")

	if _, b := ann.post(t, "/remove", url.Values{"name": {"aunt-bea"}}); !strings.Contains(string(b), "Nobody yet") {
		t.Errorf("after removing: %s", b)
	}
	_, b = ann.post(t, "/remove", url.Values{"name": {"nobody"}})
	want(t, "removing nobody", string(b), "don't have a friend or invite")
	if r := bee.n.SearchAll(context.Background(), "emma"); len(r.Results) != 0 {
		t.Errorf("still found after being removed: %+v", r.Results)
	}
}

// The script saves some settings by itself, and only wants to know how it
// went. Without it, there are buttons.
func TestSettingsByThemselves(t *testing.T) {
	t.Parallel()
	n, s := start(t, newDir(t, testRelay(t)))
	share(t, n, newFakeABS(t))
	change := func(path string, v url.Values) (int, string) {
		t.Helper()
		v.Set("token", *s.pageToken.Load())
		req, _ := http.NewRequest("POST", s.url()+path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "text/plain")
		res, err := s.signedInDo(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if kind := res.Header.Get("Content-Type"); !strings.HasPrefix(kind, "text/plain") {
			t.Errorf("%s: answered with %s", path, kind)
		}
		return res.StatusCode, string(b)
	}
	if c, b := change("keep", url.Values{"after": {"120"}}); c != 200 || b != "Saved." || n.state().KeepAfter != 120 {
		t.Errorf("saving: %d %q", c, b)
	}
	if c, b := change("keep", url.Values{"after": {"7"}}); c != 422 || b != "choose one of the times in the list" || n.state().KeepAfter != 120 {
		t.Errorf("a time that isn't in the list: %d %q", c, b)
	}
	if c, b := change("privacy", url.Values{"seewide": {"1"}, "hideip": {"1"}}); c != 200 || !strings.Contains(b, "when you restart Shelfcat") || !n.state().HideIP {
		t.Errorf("hiding the address: %d %q", c, b)
	}

	page := s.get(t, "/settings?tab=privacy")
	want(t, "the page", page, `data-tab="privacy"`, `src="/settings.js"`)
	auto := regexp.MustCompile(`(?s)<form [^>]*data-auto>.*?</form>`).FindAllString(page, -1)
	if len(auto) < 2 {
		t.Fatalf("%d forms save by themselves", len(auto))
	}
	for _, f := range auto {
		if !strings.Contains(f, `<noscript><div class="row"><button>Save</button></div></noscript>`) || strings.Count(f, "<button") != 1 {
			t.Errorf("without the script, this can't be saved, or with it, there's a button: %s", f)
		}
	}
	for _, m := range regexp.MustCompile(`<a href="#(\w+)">`).FindAllStringSubmatch(page, -1) {
		want(t, "a tab", page, `<section id="`+m[1]+`">`)
	}
	if a, b := strings.Count(page, "<section "), strings.Count(page, "</section>"); a != 4 || b != 4 {
		t.Errorf("%d sections begin and %d end", a, b)
	}
	_, b := s.post(t, "/account", url.Values{"current": {"wrong"}})
	want(t, "after a mistake", string(b), `data-tab="general"`, `role="alert"`)
	want(t, "script", s.get(t, "/settings.js"), "tablist")
}

func TestSettingsPage(t *testing.T) {
	t.Parallel()
	n, s := start(t, newDir(t, testRelay(t)))
	abs := newFakeABS(t)
	if _, b := s.post(t, "/settings", url.Values{"url": {abs.URL}, "key": {fakeKey}}); !strings.Contains(string(b), "Add books to") {
		t.Fatalf("no choice of library: %s", b)
	}

	// An empty key means the saved one, but only for the same address:
	// otherwise a mistyped address would be sent the key.
	_, b := s.post(t, "/keep", url.Values{"after": {"60"}, "bookto": {"lib2"}})
	want(t, "choosing a library", string(b), "Saved.", `value="lib2" selected`, `value="60" selected`)
	_, b = s.post(t, "/settings", url.Values{"url": {abs.URL}, "key": {""}})
	want(t, "keeping the key", string(b), "Connected.", `value="lib2" selected`)
	if got := n.state().Server; got.Key != fakeKey || got.BookTo != "lib2" {
		t.Errorf("saved %+v", got)
	}
	keys := make(chan string, 100)
	other := newFakeABS(t)
	other.intercept(func(w http.ResponseWriter, r *http.Request) bool { keys <- r.Header.Get("Authorization"); return false })
	_, b = s.post(t, "/settings", url.Values{"url": {other.URL}, "key": {""}})
	want(t, "new address without a key", string(b), `role="alert"`)
	for len(keys) > 0 {
		if k := <-keys; strings.Contains(k, fakeKey) {
			t.Error("the saved key was sent to another address")
		}
	}
	if n.state().Server.URL != abs.URL {
		t.Error("settings that don't work replaced ones that do")
	}

	const see, shareOn, direct, hide = `aria-describedby="seehelp" checked`, `aria-describedby="sharehelp" checked`, `aria-describedby="directhelp" checked`, `aria-describedby="hidehelp" checked`
	if page := s.get(t, "/settings"); !strings.Contains(page, see) || strings.Contains(page, shareOn) || strings.Contains(page, direct) || strings.Contains(page, hide) {
		t.Error("at first, only seeing friends of friends should be on")
	}
	_, b = s.post(t, "/privacy", url.Values{"sharewide": {"1"}, "direct": {"1"}, "hideip": {"1"}})
	want(t, "privacy", string(b), "when you restart Shelfcat")
	if st := n.state(); !st.NearOnly || !st.ShareWide || !st.Direct || st.direct() || !st.HideIP {
		t.Errorf("saved near=%v share=%v hide=%v", st.NearOnly, st.ShareWide, st.HideIP)
	}
	page := s.get(t, "/settings")
	want(t, "checked boxes", page, shareOn, direct, hide)
	if strings.Contains(page, see) {
		t.Error("a box that was cleared is still checked")
	}
	if _, b = s.post(t, "/privacy", url.Values{"seewide": {"1"}, "hideip": {"1"}}); strings.Contains(string(b), "when you restart Shelfcat") || n.state().ShareWide || n.state().NearOnly {
		t.Errorf("turning one off: %s", b)
	}

	_, b = s.post(t, "/settings", url.Values{"off": {"1"}})
	want(t, "disconnecting", string(b), "aren't sharing anything", "Not connected")
	if n.state().Server != nil {
		t.Error("the key was kept")
	}

	want(t, "stopping", func() string { _, b := s.post(t, "/stop", url.Values{}); return string(b) }(), "Shelfcat has stopped")
	select {
	case <-s.quit:
	case <-time.After(5 * time.Second):
		t.Error("the stop button did nothing")
	}
}

func TestAppsPage(t *testing.T) {
	t.Parallel()
	n, s := start(t, newDir(t, testRelay(t)))
	do := func(kv ...string) string {
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		_, b := s.post(t, "/apps", v)
		return string(b)
	}
	password := func(page string) string {
		m := regexp.MustCompile(`Password: <strong>([\w-]+)<`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("no password on the page: %s", page)
		}
		return m[1]
	}
	want(t, "off", s.get(t, "/apps"), "Let apps connect")
	want(t, "on", do("do", "on"), "add this server's address", "<strong>http://127.0.0.1:", "Nobody can log in yet")
	page := do("do", "add", "name", " Tris ")
	first := password(page)
	if strings.Contains(s.get(t, "/apps"), first) {
		t.Error("the password is shown again later")
	}
	if strings.Contains(string(mustRead(t, n.dir, "state.json")), first) {
		t.Error("the password itself is saved")
	}
	p := &phone{t: t, base: "http://" + n.apps.addr}
	p.login("Tris", first)

	want(t, "same name", do("do", "add", "name", "TRIS"), "already a login")
	want(t, "no name", do("do", "add", "name", "  "), "type a name")
	if c := p.status("GET", "/api/me", nil); c != 200 {
		t.Errorf("a refused login broke the existing one: %d", c)
	}
	id := fields(t, page, "<h3>Tris</h3>").Get("id")
	second := password(do("do", "reset", "id", id))
	if c := p.status("POST", "/login", obj{"username": "Tris", "password": first}); c != 401 {
		t.Errorf("the old password still works: %d", c)
	}
	p.login("Tris", second)
	want(t, "removing", do("do", "remove", "id", id), "Removed", "Nobody can log in yet")
	if c := p.status("GET", "/api/me", nil); c != 401 {
		t.Errorf("still logged in after being removed: %d", c)
	}
	want(t, "turning off", do("do", "off"), "Let apps connect")
	if _, err := http.Get(p.base + "/ping"); err == nil {
		t.Error("still listening")
	}
}

// Someone with a screen reader can tell what each bar is for, and the page's
// script has what it needs.
func TestTransferProgress(t *testing.T) {
	t.Parallel()
	n, s := start(t, newDir(t, testRelay(t)))
	tr := &Transfer{Wanted: Wanted{Ref: "REF", Book: Book{Title: "Emma"}}}
	tr.ctx, tr.cancel = context.WithCancel(t.Context())
	n.mu.Lock()
	n.transfers = []*Transfer{tr}
	n.mu.Unlock()
	tr.total.Store(300 << 20)

	stage := func(state transferState, done int64, name string, texts ...string) {
		t.Helper()
		tr.set(state, errors.New("no space"))
		tr.done.Store(done)
		page := s.get(t, "/transfers")
		want(t, name, page, append(texts, `id="REF" data-stage="`+name+`"`, `<h2 id="title-REF">Emma</h2>`)...)
		if bar := strings.Contains(page, "<progress"); bar != (name == "copying" || name == "saving") {
			t.Errorf("%s: progress bar: %v", name, bar)
		}
	}
	stage(queued, 0, "queued", "Waiting its turn", "Cancel")
	stage(waiting, 0, "waiting", "to come online")
	stage(copying, 126<<20, "copying", "42% of 300 MB", `<progress max="100" value="42" aria-labelledby="title-REF">`)
	stage(copying, 300<<20-1, "copying", "99% of 300 MB")
	stage(copying, 300<<20, "saving", "Saving to your library", `<progress aria-labelledby="title-REF">`)
	stage(finished, 300<<20, "finished", "Added to your library", `id="clear"`)
	stage(failed, 0, "failed", "Failed: no space", "Try again")
	stage(cancelled, 0, "cancelled", "Cancelled", "Try again")

	req, _ := http.NewRequest("GET", s.url()+"transfers", nil)
	res, err := s.signedInDo(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	nonce := regexp.MustCompile(`<script nonce="(\w{20,})" src="/transfers.js" defer></script>`).FindSubmatch(b)
	if p := res.Header.Get("Content-Security-Policy"); nonce == nil || !strings.HasSuffix(p, "; connect-src 'self'; script-src 'nonce-"+string(nonce[1])+"'") || strings.Contains(p, "media-src") {
		t.Errorf("policy: %s", p)
	}
	want(t, "script", s.get(t, "/transfers.js"), "fetch('/transfers'")
}

func TestTransfersPage(t *testing.T) {
	t.Parallel()
	n, s := start(t, newDir(t, testRelay(t)))
	book := url.Values{"title": {"Lost <b>Book</b>"}, "author": {"Ann"}, "source": {"nobody/x"}}
	_, b := s.post(t, "/add", book)
	want(t, "no library", string(b), "no Audiobookshelf server is set up")
	share(t, n, newFakeABS(t))
	for _, bad := range []url.Values{{"title": {"x"}}, {"source": {"nobody/x"}}} {
		_, b := s.post(t, "/add", bad)
		want(t, "incomplete", string(b), `role="alert"`)
	}

	s.post(t, "/add", book)
	s.post(t, "/add", book) // clicked twice
	if len(n.Transfers()) != 1 {
		t.Errorf("%d transfers after clicking twice", len(n.Transfers()))
	}
	eventually(t, "it to wait", 20*time.Second, func() bool { return strings.Contains(s.get(t, "/transfers"), "Waiting for someone") })
	page := s.get(t, "/transfers")
	if strings.Contains(page, "<b>Book") {
		t.Error("a title is treated as HTML")
	}
	do := func(what string) {
		v := url.Values{"do": {what}}
		if ts := n.Transfers(); len(ts) > 0 {
			v.Set("ref", ts[0].Ref)
		}
		s.post(t, "/transfers", v)
	}
	do("cancel")
	eventually(t, "it to be cancelled", 10*time.Second, func() bool { return strings.Contains(s.get(t, "/transfers"), "Cancelled") })
	want(t, "cancelled", s.get(t, "/transfers"), "Try again", "Clear the ones that have ended")
	do("retry")
	eventually(t, "it to try again", 20*time.Second, func() bool { return strings.Contains(s.get(t, "/transfers"), "Waiting") })
	do("clear")
	if len(n.Transfers()) != 1 {
		t.Error("clearing removed one that hadn't ended")
	}
	do("cancel")
	eventually(t, "it to be cancelled", 10*time.Second, func() bool { return !n.Transfers()[0].Active() })
	do("clear")
	want(t, "cleared", s.get(t, "/transfers"), "will show up here")
	for _, what := range []string{"cancel", "retry", "nonsense"} { // for something that's gone
		if res, _ := s.post(t, "/transfers", url.Values{"do": {what}, "ref": {"gone"}}); res.StatusCode != 200 {
			t.Errorf("%s: %s", what, res.Status)
		}
	}
}

// Every button needs the secret from our own pages, so other websites can't
// press them.
func TestPrivacyInTwoTabs(t *testing.T) {
	t.Parallel()
	n, s := start(t, newDir(t, testRelay(t)))
	old := regexp.MustCompile(`name="was" value="([^"]*)"`).FindStringSubmatch(s.get(t, "/settings"))
	if old == nil {
		t.Fatal("the page doesn't say what it shows")
	}
	s.post(t, "/privacy", url.Values{"was": {old[1]}, "seewide": {"1"}, "hideip": {"1"}}) // in one tab
	s.post(t, "/privacy", url.Values{"was": {old[1]}, "closedstacks": {"1"}})             // in the other
	if st := n.state(); !st.HideIP || !st.ClosedStacks || !st.NearOnly || st.ShareWide || st.Direct {
		t.Errorf("hide address %v, closed stacks %v, only friends %v, share %v, direct %v", st.HideIP, st.ClosedStacks, st.NearOnly, st.ShareWide, st.Direct)
	}
}

func TestEveryButtonNeedsToken(t *testing.T) {
	t.Parallel()
	n, s := start(t, newDir(t, testRelay(t)))
	forms := strings.Fields("/invite /join /remove /settings /add /download /listened /transfers /privacy /keep /apps /startup /updates /stop /signout /account /tailscale")
	var all string
	share(t, n, newFakeABS(t, fakeBook{"b", "Book", "", "", oneFile([]byte("x")), 0}))
	if err := n.SetApps(true); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/", "/?q=book", "/friends", "/transfers", "/apps", "/settings"} {
		all += s.get(t, p)
	}
	for _, m := range regexp.MustCompile(`action="(/\w+)"`).FindAllStringSubmatch(all, -1) {
		if !slices.Contains(forms, m[1]) {
			t.Errorf("this test doesn't know about %s", m[1])
		}
	}
	before := mustRead(t, n.dir, "state.json")
	for _, path := range forms {
		if b := s.get(t, path); !strings.Contains(b, "</html>") {
			t.Errorf("typing the address of %s shows %q", path, b)
		}
		for _, token := range []string{"", "wrong"} {
			req, _ := http.NewRequest("POST", s.url()+path[1:], strings.NewReader(url.Values{"token": {token}, "on": {"1"}, "off": {"1"}, "do": {"off"}, "name": {"x"}}.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			res, err := s.signedInDo(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusForbidden {
				t.Errorf("%s with token %q: %s", path, token, res.Status)
			}
		}
	}
	if !bytes.Equal(before, mustRead(t, n.dir, "state.json")) || len(s.quit) > 0 {
		t.Error("something changed anyway")
	}

	api := func(method, body string) int {
		req, _ := http.NewRequest("POST", s.url()+"api/"+method, strings.NewReader(body))
		req.Header.Set(tokenHeader, s.token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return res.StatusCode
	}
	for body, code := range map[string]int{"{}": 200, "": 400, "{": 400, `"x"`: 400} {
		if got := api("status", body); got != code {
			t.Errorf("command with body %q: %d, want %d", body, got, code)
		}
	}
	if got := api("nonsense", "{}"); got != 404 {
		t.Errorf("unknown command: %d", got)
	}
}

func TestSettingsWhileServerIsAway(t *testing.T) {
	t.Parallel()
	n, s := start(t, newDir(t, testRelay(t)))
	abs := newFakeABS(t)
	share(t, n, abs)
	over := make(chan struct{})
	t.Cleanup(func() { close(over) })
	abs.intercept(func(http.ResponseWriter, *http.Request) bool { <-over; return true })
	began := time.Now()
	want(t, "settings", s.get(t, "/settings"), abs.URL, "taking a while to answer")
	if took := time.Since(began); took > 8*time.Second {
		t.Errorf("took %v", took)
	}
}

func TestFailedJoinKeepsCode(t *testing.T) {
	t.Parallel()
	_, s := start(t, newDir(t, testRelay(t)))
	_, b := s.post(t, "/join", url.Values{"link": {"shelfcat:oops"}, "name": {"Aunt Bea"}})
	want(t, "after failing", string(b), "complete invite code", `value="shelfcat:oops"`, `value="Aunt Bea"`)
	if strings.Contains(s.get(t, "/friends"), "oops") {
		t.Error("the code stayed")
	}
}

// Pages that were open during a restart still work, until the login changes.
func TestPageTokenLastsAsLongAsLogin(t *testing.T) {
	t.Parallel()
	_, s := start(t, newDir(t, testRelay(t)))
	token := func() string { return *s.pageToken.Load() }
	before := token()
	s.newPageToken() // as after a restart
	if token() != before {
		t.Error("a restart changed it")
	}
	if err := s.forgetLogin(); err != nil {
		t.Fatal(err)
	}
	if token() == before {
		t.Error("it outlived the login")
	}
}
