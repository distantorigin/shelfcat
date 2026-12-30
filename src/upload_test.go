package main

import (
	"context"
	"net/url"
	"regexp"
	"slices"
	"testing"
	"time"
)

// The ebook and the audiobook can be one result, with both as sources.
func TestAudiobookIsNotTheEbook(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, s := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	mine := newFakeABS(t)
	share(t, me, mine)
	theirs := newFakeABS(t,
		fakeBook{"text", "Emma", "", "", map[string][]byte{"emma.epub": []byte("text")}, 0},
		fakeBook{"audio", "Emma", "", "", map[string][]byte{"emma.m4b": []byte("audio")}, 0})
	theirs.tweak = func(id string, _, media, _ map[string]any) {
		if id == "text" {
			media["duration"], media["ebookFormat"] = 0, "epub"
		}
	}
	share(t, ann, theirs)
	pair(t, ann, me, "ann", "me")
	r := me.SearchAll(context.Background(), "emma").Results[0]
	if len(r.Sources) != 2 {
		t.Fatalf("sources %v", r.Sources)
	}
	page := s.get(t, "/?q=emma")
	form := url.Values{"title": {r.Title}, "source": r.Sources}
	for _, name := range []string{"seconds", "ebook"} {
		m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindSubmatch([]byte(page))
		if m == nil {
			t.Fatalf("the form has no %s", name)
		}
		form.Set(name, string(m[1]))
	}
	for range 2 {
		if _, b := s.post(t, "/download", form); string(b) != "audio" {
			t.Errorf("downloaded %q", b)
		}
		slices.Reverse(form["source"])
	}
	if err := me.StartTransfer(r.Book, r.Sources); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the book", 20*time.Second, func() bool { return len(mine.uploaded()) == 1 })
	if u := mine.uploaded()[0]; u.files["emma.m4b"] == nil {
		t.Errorf("uploaded %q", u.files)
	}
}
