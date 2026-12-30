package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tailscale.com/types/key"
)

func TestSearchCombinesEveryone(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, page := start(t, newDir(t, reg))
	alice, _ := start(t, newDir(t, reg))
	carol, _ := start(t, newDir(t, reg))
	dave, _ := start(t, newDir(t, reg)) // shares nothing
	one := map[string][]byte{"a.mp3": randomBytes(100)}
	mine := newFakeABS(t, fakeBook{"m1", "Emma", "Jane Austen", "", one, 0})
	share(t, me, mine)
	share(t, alice, newFakeABS(t,
		fakeBook{"a1", "Persuasion", "Jane Austen", "Pat Reader", one, 0},
		fakeBook{"a2", "Émma", "JANE AUSTEN", "", one, 0},
		fakeBook{"a3", "Dracula", "Bram Stoker", "", one, 0}))
	share(t, carol, newFakeABS(t,
		fakeBook{"c1", "Persuasion", "Jane Austen", "Pat Reader", one, 0},
		fakeBook{"c2", "Persuasion", "Jane Austen", "Someone Else", one, 0}))
	pair(t, alice, me, "alice", "me")
	pair(t, carol, me, "carol", "me")
	pair(t, dave, me, "dave", "me")

	r := me.SearchAll(context.Background(), "austen")
	if r.Asked != 3 || r.Failed != 0 || r.Own != nil {
		t.Errorf("asked %d, failed %d, own %v", r.Asked, r.Failed, r.Own)
	}
	var got []string
	for _, b := range r.Results {
		got = append(got, fmt.Sprintf("%s/%s mine=%v x%d", strings.Fields(normal(b.Title))[0], b.Narrator, b.Mine, len(b.Sources)))
	}
	want := []string{"emma/ mine=true x1", "persuasion/Pat Reader mine=false x2", "persuasion/Someone Else mine=false x1"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}

	html := page.get(t, "/?q=pat+persu")
	for _, s := range []string{"1 result.", "read by Pat Reader", "more than one place", "Add to my library", "3 of 3 friends searched"} {
		if !strings.Contains(html, s) {
			t.Errorf("results page is missing %q", s)
		}
	}
	if visible := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(html[strings.Index(html, "<main>"):], ""); strings.Contains(visible, "alice") || strings.Contains(visible, "carol") {
		t.Error("results page says who has the book")
	}
}

func TestAddAndDownload(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, page := start(t, newDir(t, reg))
	alice, _ := start(t, newDir(t, reg))
	big, small := randomBytes(24<<20), randomBytes(3000)
	mine := newFakeABS(t)
	share(t, me, mine)
	share(t, alice, newFakeABS(t,
		fakeBook{"b1", "Two Discs", "An Author", "", map[string][]byte{
			"CD1/01.mp3": big, "CD2/01.mp3": small, "cover.jpg": small, "notes.exe": small}, 0},
		fakeBook{"b2", "One File", "An Author", "", map[string][]byte{"one.m4b": small}, 0}))
	pair(t, alice, me, "alice", "me")

	form := url.Values{"title": {"Two Discs"}, "author": {"An Author"}, "source": append([]string{"alice/gone"}, sourcesOf(t, me, "two discs")...)}
	page.post(t, "/add", form)
	eventually(t, "the transfer", 30*time.Second, func() bool {
		return strings.Contains(page.get(t, "/transfers"), "Added to your library")
	})
	u := mine.uploaded()[0]
	if u.fields["title"] != "Two Discs" || u.fields["author"] != "An Author" || u.fields["library"] != "lib" || u.fields["folder"] != "fold" {
		t.Errorf("uploaded with %v", u.fields)
	}
	want := map[string][]byte{"CD1 - 01.mp3": big, "CD2 - 01.mp3": small, "cover.jpg": small}
	if len(u.files) != len(want) {
		t.Errorf("uploaded %d files, want %d", len(u.files), len(want))
	}
	for name, data := range want {
		if !bytes.Equal(u.files[name], data) {
			t.Errorf("%s is wrong or missing", name)
		}
	}

	res, body := page.post(t, "/download", form)
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil || len(zr.File) != 3 {
		t.Fatalf("zip: %v, %s", err, res.Header.Get("Content-Disposition"))
	}
	for _, f := range zr.File {
		rc, _ := f.Open()
		if b, err := io.ReadAll(rc); err != nil || !bytes.Equal(b, want[f.Name]) {
			t.Errorf("zipped %s is wrong: %v", f.Name, err)
		}
	}
	res, body = page.post(t, "/download", url.Values{"title": {"x"}, "source": sourcesOf(t, me, "one file")})
	if !bytes.Equal(body, small) || !strings.Contains(res.Header.Get("Content-Disposition"), "one.m4b") {
		t.Error("single-file download is wrong")
	}
}

func TestTransferResumesAfterFriendRestarts(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	dir := newDir(t, reg)
	alice, err := startNode(dir, quiet, nodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	me, _ := start(t, newDir(t, reg))
	data := randomBytes(8 << 20)
	abs := newFakeABS(t, fakeBook{"b", "Book", "", "", map[string][]byte{"b.mp3": data}, 0})
	share(t, alice, abs)
	pair(t, alice, me, "alice", "me")

	src, err := me.open(context.Background(), Book{}, sourcesOf(t, me, "book"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	f := src.file(ctx, src.files[0])
	defer f.Close()
	got := make([]byte, 1<<20)
	if _, err := io.ReadFull(f, got); err != nil {
		t.Fatal(err)
	}
	alice.Close()
	start(t, dir)
	time.AfterFunc(quietAfter+time.Second, me.checkNow) // instead of waiting for the regular check
	rest, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("after %d bytes: %v", len(got)+len(rest), err)
	}
	if !bytes.Equal(append(got, rest...), data) {
		t.Error("resumed file is corrupted")
	}
}

func TestInviteWorksOnce(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	a, _ := start(t, newDir(t, reg))
	b, _ := start(t, newDir(t, reg))
	c, _ := start(t, newDir(t, reg))
	link, err := a.Invite("bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Join(context.Background(), link, "me"); err == nil {
		t.Error("joined own invite")
	}

	// Holding an invite must not give access to anything but pairing.
	l, err := parseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	r := newRemote(l.Addr, l.Key, quiet)
	for _, p := range []string{"/", helloPath, searchPath + "?q=a", bookPath + "x"} {
		req, _ := http.NewRequest("GET", "http://x"+p, nil)
		res, err := r.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("unpaired invite holder got %s for %s", res.Status, p)
		}
	}
	r.close()

	if err := b.Join(context.Background(), link, "alice"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Join(ctx, link, "alice"); err == nil {
		t.Error("the same link worked twice")
	}
}

func TestJoinTwice(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	a, _ := start(t, newDir(t, reg))
	b, _ := start(t, newDir(t, reg))
	invite, err := a.Invite("bob")
	if err != nil {
		t.Fatal(err)
	}

	// Alice's side accepts, but Bob's never hears.
	l, _ := parseLink(invite)
	body, _ := json.Marshal(pairRequest{Key: b.joinKey(invite).Public(), Addr: b.srv.TailcatAddr()})
	if _, err := b.pairOnce(t.Context(), l, body, new(pairResponse)); err != nil {
		t.Fatal(err)
	}
	if err := b.Join(t.Context(), invite, "alice"); err != nil {
		t.Fatalf("trying again: %v", err)
	}
	waitOnline(t, a, "bob")
	waitOnline(t, b, "alice")

	if invite, err = a.Invite("bob-again"); err != nil {
		t.Fatal(err)
	}
	if err := b.Join(t.Context(), invite, "alice-again"); err == nil || !strings.Contains(err.Error(), "as alice") {
		t.Errorf("connected twice: %v", err)
	}
	if f := b.state().Friends; len(f) != 1 {
		t.Errorf("%d friends", len(f))
	}
}

// Two people send each other an invite, and both use them.
func TestJoinEachOther(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	a, _ := start(t, newDir(t, reg))
	b, _ := start(t, newDir(t, reg))
	forB, err := a.Invite("bob")
	if err != nil {
		t.Fatal(err)
	}
	forA, err := b.Invite("alice")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() { a.Join(t.Context(), forA, "bob-too") })
	wg.Go(func() { b.Join(t.Context(), forB, "alice-too") })
	wg.Wait()
	for _, n := range []*Node{a, b} {
		for _, f := range n.state().Friends {
			waitOnline(t, n, f.Name)
		}
		if len(n.state().Friends) == 0 {
			t.Error("not connected")
		}
	}
}

func TestInviteExpires(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	a, s := start(t, newDir(t, reg))
	b, _ := start(t, newDir(t, reg))
	code, err := a.Invite("bob")
	if err != nil {
		t.Fatal(err)
	}
	inv := a.state().Invites[0]
	if left := time.Until(inv.Expires); left > 24*time.Hour || left < 24*time.Hour-time.Minute {
		t.Errorf("it lasts %v, not a day", left)
	}
	want(t, "before it expires", s.get(t, "/friends"), "bob")

	old := *inv
	old.Expires = time.Now().Add(-time.Second)
	if err := a.update(func(st *State) error { st.Invites[0] = &old; return nil }); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := b.Join(ctx, code, "alice"); err == nil || len(a.state().Friends) != 0 {
		t.Errorf("an expired invite still works: %v", err)
	}
	if strings.Contains(s.get(t, "/friends"), "bob") {
		t.Error("an expired invite is still listed")
	}
	if _, err := a.Invite("bob"); err != nil {
		t.Errorf("making a new one: %v", err)
	}
}

func TestStrangerIsIgnored(t *testing.T) {
	t.Parallel()
	a, _ := start(t, newDir(t, testRelay(t)))
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	s := newSession(a.srv.TailcatAddr(), key.NewNode(), quiet) // knows the address, has no invite
	defer s.close()
	if _, err := s.dial(ctx); err == nil {
		t.Fatal("a stranger connected")
	}
}

func TestRemoveCutsOffDownloads(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	a, _ := start(t, newDir(t, reg))
	b, _ := start(t, newDir(t, reg))
	share(t, a, newFakeABS(t, fakeBook{"b", "Book", "", "", map[string][]byte{"b.mp3": randomBytes(64 << 20)}, 0}))
	pair(t, a, b, "alice", "bob")
	src, err := b.open(context.Background(), Book{}, sourcesOf(t, b, "book"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	f := src.file(ctx, src.files[0])
	defer f.Close()
	if _, err := io.ReadFull(f, make([]byte, 1<<20)); err != nil {
		t.Fatal(err)
	}
	if up, down := a.Contacts()["bob"], b.Contacts()["alice"]; up.Up == 0 || up.Sent < 1<<20 || up.Seen.IsZero() || down.Down == 0 || down.Received < 1<<20 || up.Received > 1<<20 || down.Sent > 1<<20 {
		t.Errorf("alice remembers %+v and bob remembers %+v", up, down)
	}
	if err := a.Remove("bob"); err != nil {
		t.Fatal(err)
	}
	if n, err := io.Copy(io.Discard, f); err == nil {
		t.Errorf("removed friend finished the download (%d bytes)", n)
	}
	if b.Online(context.Background(), "alice") {
		t.Error("removed friend can still connect")
	}
}

// A friend controls every byte of a request. None of it may reach
// Audiobookshelf except IDs we handed out.
func TestFriendsOnlyReachBooks(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	a, _ := start(t, newDir(t, reg))
	b, _ := start(t, newDir(t, reg))
	abs := newFakeABS(t, fakeBook{"b", "Book", "", "", map[string][]byte{"b.mp3": {1}, "secret.json": {2}}, 0})
	share(t, a, abs)
	pair(t, a, b, "alice", "bob")
	r := b.remote("alice")
	ask := func(method, p string) int {
		t.Helper()
		req, err := http.NewRequest(method, "http://x"+p, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := r.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	_, id, _ := strings.Cut(sourcesOf(t, b, "book")[0], "/")
	if id == "b" {
		t.Error("friends can see our real book IDs")
	}
	if c := ask("GET", bookPath+id+"/ino-b.mp3"); c != 200 {
		t.Fatalf("a real file: %d", c)
	}
	abs.mu.Lock()
	abs.paths = nil
	abs.mu.Unlock()
	for _, p := range []string{
		"/", "/api/users", "/login", "/init", ownPath, ownPath + "pair",
		bookPath + "..%2f..%2fusers", bookPath + "b%2f..%2f..%2fusers", bookPath + "nope", bookPath + "nope/ino-b.mp3", bookPath + "b", bookPath + "b/ino-b.mp3",
	} {
		if c := ask("GET", p); c < 300 {
			t.Errorf("GET %s: %d", p, c)
		}
	}
	for _, p := range []string{bookPath + "b", searchPath, "/api/upload", pairPath} {
		if c := ask("POST", p); c < 300 {
			t.Errorf("POST %s: %d", p, c)
		}
	}
	abs.mu.Lock()
	if len(abs.paths) != 0 {
		t.Errorf("reached Audiobookshelf: %q", abs.paths)
	}
	abs.mu.Unlock()
	for _, f := range []string{"ino-secret.json", "..%2fcover", "nope"} {
		if c := ask("GET", bookPath+id+"/"+f); c != 404 {
			t.Errorf("file %s: %d", f, c)
		}
	}
}

func TestPagesAndProtection(t *testing.T) {
	t.Parallel()
	n, s := start(t, newDir(t, testRelay(t)))
	for path, want := range map[string]string{
		"/": "haven't added any friends", "/friends": "Nobody yet", "/transfers": "will show up here", "/settings": "Not connected"} {
		if html := s.get(t, path); !strings.Contains(html, want) || !strings.Contains(html, "</html>") {
			t.Errorf("%s is broken:\n%s", path, html)
		}
	}
	want(t, "version", s.get(t, "/settings"), "Shelfcat "+version)
	if _, _, page := newBrowser(t, s).open("/login", nil); !strings.Contains(page, "password") || strings.Contains(page, version) {
		t.Errorf("the version shouldn't be on the sign-in page: %s", page)
	}
	if _, b := s.post(t, "/invite", url.Values{"name": {"Aunt Bea"}}); !strings.Contains(string(b), linkPrefix) || !strings.Contains(string(b), "aunt-bea") {
		t.Errorf("invite page: %s", b)
	}
	abs := newFakeABS(t)
	if _, b := s.post(t, "/settings", url.Values{"url": {abs.URL}, "key": {"wrong"}}); !strings.Contains(string(b), "accept the API key") {
		t.Errorf("a wrong key wasn't reported: %s", b)
	}
	_, b := s.post(t, "/settings", url.Values{"url": {abs.URL}, "key": {fakeKey}})
	if !strings.Contains(string(b), "Connected.") || n.state().Server == nil {
		t.Errorf("settings page: %s", b)
	}
	if strings.Contains(string(b), fakeKey) {
		t.Error("the API key is shown on the page")
	}

	for _, tc := range []struct {
		method, host, path, token string
		want                      int
	}{
		{"GET", "localhost", "/", "", 200},
		{"POST", "localhost", "/api/friends", *s.pageToken.Load(), 403},
		{"POST", "localhost", "/api/friends", "", 403},
		{"POST", "localhost", "/api/friends", "wrong", 403},
		{"POST", "localhost", "/api/friends", s.token, 200},
		{"POST", "localhost", "/remove", "", 403},
		{"POST", "localhost", "/settings", "", 403},
		{"POST", "localhost", "/download", "", 403},
	} {
		req, _ := http.NewRequest(tc.method, "http://"+s.addr+tc.path, strings.NewReader("{}"))
		req.Host = tc.host
		req.Header.Set(tokenHeader, tc.token)
		res, err := s.signedInDo(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tc.want {
			t.Errorf("%s %s%s token=%q: got %d, want %d", tc.method, tc.host, tc.path, tc.token, res.StatusCode, tc.want)
		}
	}
}

func TestNamesAndLinks(t *testing.T) {
	t.Parallel()
	st := &State{Friends: []*Friend{{Name: "alice"}}, Invites: []*Invite{{Name: "bob", Expires: time.Now().Add(time.Hour)}}}
	for _, bad := range []string{"", "alice", "bob", "Carol", "a.b", "a/b", "-x", "x-", "a b", strings.Repeat("a", 33)} {
		if st.checkNewName(bad) == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	if err := st.checkNewName("carol-2"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"", "shelfcat:", "shelfcat:e30", "http://example.com", linkPrefix + "!!!"} {
		if _, err := parseLink(bad); err == nil {
			t.Errorf("link %q accepted", bad)
		}
	}
}
