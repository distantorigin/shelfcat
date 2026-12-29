package main

import (
	"archive/zip"
	"bytes"
	"io"
	"mime"
	"testing"
)

// need checks that everything BookPlayer can't do without is there. It gives
// up on a whole reply if one of these is missing or null.
func need(t *testing.T, what string, v any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if at(v, k) == nil {
			t.Errorf("%s has no %s: %v", what, k, v)
		}
	}
}

// TestBookPlayer makes the same requests as BookPlayer for iPhone: signing in,
// browsing, looking at a book, then adding it to stream or to download.
func TestBookPlayer(t *testing.T) {
	t.Parallel()
	reg := testRelay(t)
	me, _ := start(t, newDir(t, reg))
	alice, _ := start(t, newDir(t, reg))
	one, two := randomBytes(300<<10), randomBytes(200<<10)
	share(t, alice, newFakeABS(t,
		fakeBook{"a", "Alone", "Ann Lee", "Nora", oneFile(one), 0},
		fakeBook{"b", "Both: Parts", "Ann Lee", "", map[string][]byte{"CD1/01.mp3": one, "CD1/02.mp3": two}, 0}))
	pair(t, alice, me, "alice", "me")
	p := newPhone(t, me, "Tris")
	if at(p.json("GET", "/ping", nil), "success") != true || at(p.json("GET", "/status", nil), "authMethods", 0) != "local" {
		t.Error("it doesn't look like a server to sign in to")
	}
	// Up to version 6.1, it only looks for the older kind of token.
	pw, err := me.AddLogin("Old")
	if err != nil {
		t.Fatal(err)
	}
	old := at(p.json("POST", "/login", obj{"username": "Old", "password": pw}), "user", "token")
	if old == nil {
		t.Fatal("older versions can't sign in")
	}
	older := &phone{t: t, base: p.base, token: old.(string)}
	if count(older.json("GET", "/api/libraries", nil)["libraries"]) != 1 {
		t.Error("the older kind of token doesn't work")
	}

	lib := at(p.json("GET", "/api/libraries", nil), "libraries", 0)
	need(t, "library", lib, "id", "name", "folders", "displayOrder", "icon", "mediaType", "provider")
	need(t, "folder", at(lib, "folders", 0), "id", "fullPath", "libraryId")
	need(t, "filters", p.json("GET", p.library()+"/filterdata", nil), "authors", "genres", "tags", "series", "narrators", "languages")
	need(t, "collections", p.json("GET", p.library()+"/collections?minified=1", nil), "results")

	list := p.json("GET", p.library()+"/items?limit=20&page=0&sort=media.metadata.title&desc=0", nil)
	if titles(list["results"]) != "Alone, Both: Parts" || list["total"] != 2.0 {
		t.Fatalf("list: %v", list)
	}
	var ids []string
	for i := range 2 {
		id := at(list, "results", i, "id").(string)
		ids = append(ids, id)
		o := p.json("GET", "/api/items/"+id+"?expanded=1", nil)
		need(t, "book", o, "id", "libraryId", "libraryFiles")
		need(t, "file", at(o, "libraryFiles", 0), "ino", "metadata", "fileType")
		need(t, "file", at(o, "libraryFiles", 0, "metadata"), "filename", "ext", "path", "size")
		need(t, "audio", at(o, "media", "audioFiles", 0), "index", "ino", "duration")
	}

	// Adding books asks for them all at once. It skips those without a length
	// or a type of file.
	got := p.json("POST", "/api/items/batch/get", obj{"libraryItemIds": []string{ids[1], "nonsense", ids[0]}})
	if count(got["libraryItems"]) != 2 || titles(got["libraryItems"]) != "Both: Parts, Alone" {
		t.Fatalf("batch: %v", got)
	}
	for i := range 2 {
		it := at(got, "libraryItems", i)
		need(t, "batch book", it, "id", "libraryId", "mediaType")
		need(t, "batch media", at(it, "media"), "duration", "tracks", "chapters")
		need(t, "batch file", at(it, "media", "audioFiles", 0, "metadata"), "filename", "ext")
		if n := count(at(it, "media", "tracks")); n != 2-i {
			t.Errorf("%d tracks in book %d", n, i)
		}
	}
	if res := p.do("POST", "/api/items/batch/get", obj{"libraryItemIds": []string{}}); res.StatusCode != 403 {
		t.Errorf("asking for nothing: %d", res.StatusCode)
	}
	ino := at(got, "libraryItems", 1, "media", "tracks", 0, "ino").(string)
	if b, _ := io.ReadAll(p.do("GET", "/api/items/"+ids[0]+"/file/"+ino, nil).Body); !bytes.Equal(b, one) {
		t.Error("streaming got the wrong thing")
	}

	// One file comes as it is, and several come as a zip file.
	res := p.do("GET", "/api/items/"+ids[0]+"/download", nil)
	if b, err := io.ReadAll(res.Body); err != nil || res.StatusCode != 200 || !bytes.Equal(b, one) {
		t.Errorf("downloaded %d, %d bytes, %v", res.StatusCode, len(b), err)
	}
	res = p.do("GET", "/api/items/"+ids[1]+"/download", nil)
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if _, v, _ := mime.ParseMediaType(res.Header.Get("Content-Disposition")); v["filename"] != "Both_ Parts.zip" {
		t.Errorf("named %q", res.Header.Get("Content-Disposition"))
	}
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil || len(z.File) != 2 {
		t.Fatalf("zip: %v, %v", z, err)
	}
	for i, want := range [][]byte{one, two} {
		f, err := z.File[i].Open()
		if err != nil {
			t.Fatal(err)
		}
		if b, err := io.ReadAll(f); err != nil || !bytes.Equal(b, want) {
			t.Errorf("%s: wrong contents, %v", z.File[i].Name, err)
		}
	}
	if res := p.do("GET", "/api/items/nonsense/download", nil); res.StatusCode != 404 {
		t.Errorf("downloading nonsense: %d", res.StatusCode)
	}

	p.token = "wrong"
	for _, r := range [][2]string{{"POST", "/api/items/batch/get"}, {"GET", "/api/items/" + ids[0] + "/download"}} {
		if res := p.do(r[0], r[1], nil); res.StatusCode != 401 {
			t.Errorf("%s without a login: %d", r[1], res.StatusCode)
		}
	}
}
