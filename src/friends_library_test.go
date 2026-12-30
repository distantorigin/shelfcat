package main

import (
	"strings"
	"testing"
)

// Apps have a library with only what we don't have ourselves, and searches
// can leave our own books out.
func TestFromFriends(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, page := start(t, newDir(t, reg))
	ann, _ := start(t, newDir(t, reg))
	file := oneFile([]byte("x"))
	mine := newFakeABS(t, fakeBook{"m1", "Both", "Bo Day", "", file, 0}, fakeBook{"m2", "Only Mine", "Me", "", file, 0})
	theirs := newFakeABS(t, fakeBook{"a1", "Both", "Bo Day", "", file, 0}, fakeBook{"a2", "Only Hers", "Bo Day", "", file, 0}, fakeBook{"a3", "Her Show", "", "", file, 1})
	// Hers says more about the book, so a search can find hers and not ours.
	theirs.tweak = func(id string, _, _, meta map[string]any) {
		if id != "a3" {
			meta["seriesName"] = "Saga #" + id[1:]
		}
	}
	p := newPhone(t, me, "Tris")
	names := func() (out []string) {
		libs := p.json("GET", "/api/libraries", nil)["libraries"]
		for i := range count(libs) {
			out = append(out, at(libs, i, "name").(string))
		}
		return out
	}
	share(t, ann, theirs)
	pair(t, ann, me, "ann", "me")
	if got := strings.Join(names(), ", "); got != "Everyone's books, Everyone's podcasts" {
		t.Errorf("without a library of our own: %s", got)
	}
	share(t, me, mine)
	if got := strings.Join(names(), ", "); got != "Everyone's books, Everyone's podcasts, From friends, Podcasts from friends" {
		t.Fatalf("libraries: %s", got)
	}
	libs := p.json("GET", "/api/libraries", nil)["libraries"]
	all, id := p.library(), at(libs, 2, "id").(string)
	friends := "/api/libraries/" + id

	if got := titles(p.json("GET", all+"/items", nil)["results"]); got != "Both, Only Hers, Only Mine" {
		t.Errorf("everything: %s", got)
	}
	list := p.json("GET", friends+"/items", nil)
	if titles(list["results"]) != "Only Hers" || at(list, "results", 0, "libraryId") != id {
		t.Errorf("from friends: %v", list)
	}
	if got := titles(p.json("GET", "/api/libraries/"+at(libs, 3, "id").(string)+"/items", nil)["results"]); got != "Her Show" {
		t.Errorf("podcasts from friends: %s", got)
	}

	// An app stays in the library where it opened the book.
	hers, both := at(list, "results", 0, "id").(string), ""
	in := func(id string) any { return p.json("GET", "/api/items/"+id+"?expanded=1", nil)["libraryId"] }
	p.json("GET", friends, nil)
	if got := in(hers); got != id {
		t.Errorf("opening a book from friends leads to library %v", got)
	}
	usual := strings.TrimPrefix(all, "/api/libraries/")
	both = at(p.json("GET", all+"/items", nil), "results", 0, "id").(string)
	if in(hers) != usual || in(both) != usual {
		t.Error("opening a book from everyone's leads to another library")
	}
	p.json("GET", friends, nil)
	if in(both) != usual {
		t.Error("our own book says it's from friends")
	}
	author := at(p.json("GET", friends+"/authors", nil), "authors", 0)
	if at(author, "name") != "Bo Day" || at(author, "numBooks") != 1.0 {
		t.Errorf("author: %v", author)
	}
	if got := p.json("GET", "/api/authors/"+at(author, "id").(string)+"?include=items", nil); titles(got["libraryItems"]) != "Only Hers" {
		t.Errorf("the author's books: %v", got)
	}

	// Books we've started aren't on the home page for friends' books.
	p.status("PATCH", "/api/me/progress/"+both, obj{"currentTime": 100, "duration": 3600})
	home := p.json("GET", friends+"/personalized", nil)["list"]
	for i := range count(home) {
		if at(home, i, "type") != "book" {
			continue
		}
		if s := titles(at(home, i, "entities")); s != "Only Hers" {
			t.Errorf("shelf %d: %s", i, s)
		}
	}

	hits := func(lib, q string) string {
		b, _ := p.json("GET", lib+"/search?q="+q, nil)["book"].([]any)
		var out []string
		for _, h := range b {
			out = append(out, at(h, "libraryItem", "media", "metadata", "title").(string))
		}
		return strings.Join(out, ", ")
	}
	if got := hits(all, "day"); got != "Both, Only Hers" {
		t.Errorf("searching everything: %s", got)
	}
	if got := hits(friends, "day"); got != "Only Hers" {
		t.Errorf("searching friends: %s", got)
	}

	// The friends page says how much each of them shares.
	want(t, "ann", page.get(t, "/friends"), "<td>2 books, 1 podcast</td>")

	// The page can leave ours out too.
	want(t, "the choice", page.get(t, "/"), "Only show books I don't have")
	want(t, "searching everything", page.get(t, "/?q=day"), "2 results", "already in your library")
	for _, q := range []string{"day", "saga"} {
		got := page.get(t, "/?others=1&q="+q)
		want(t, "searching friends for "+q, got, "1 result", "Only Hers", "are left out", `name="others" value="1" checked`)
		if strings.Contains(got, "already in your library") {
			t.Errorf("%s: our own book is there", q)
		}
	}
	want(t, "a search only hers matches", page.get(t, "/?q=saga"), "2 results", "already in your library")
}

// What friends pass along is counted apart from what's theirs.
func TestSharing(t *testing.T) {
	t.Parallel()
	for want, books := range map[string][]Book{
		"":                                    nil,
		"2 books, 2 podcasts":                 {{}, {Podcast: true}, {}, {Podcast: true}},
		"1 book. Indirect: 1 book, 1 podcast": {{}, {Steps: 1}, {Steps: 2, Podcast: true}},
		"Indirect: 2 books":                   {{Steps: 1}, {Steps: 1}},
	} {
		n := &Node{st: &State{}}
		n.catalog.lists = map[string]*friendList{"ann": {version: 1, books: books}, "new": {}}
		got := n.Sharing(t.Context())
		if len(got) != 1 || got["ann"].String() != want {
			t.Errorf("got %v, want %q", got, want)
		}
	}
}
