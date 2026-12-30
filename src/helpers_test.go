package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/xml"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/key"
)

func quiet(string, ...any) {}

// testRelay runs a relay on this machine, so tests need no internet.
func testRelay(t testing.TB) *tailcfg.DERPRegion {
	t.Helper()
	return integration.RunDERPAndSTUN(t, quiet, "127.0.0.1").Regions[1]
}

func start(t testing.TB, dir string) (*Node, *web) {
	t.Helper()
	n, err := startNode(dir, quiet, nodeOptions{appsAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	s, stop, err := startWeb(n, "127.0.0.1:0")
	if err != nil {
		n.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); n.Close() })
	return n, s
}

func newDir(t testing.TB, reg *tailcfg.DERPRegion) string {
	t.Helper()
	dir := t.TempDir()
	st := &State{Key: key.NewNode(), PSK: tailcat.NewPresharedKey(), Region: reg,
		Page: &PageLogin{Name: "tester", Salt: randomBytes(16), Hash: randomBytes(32)}} // no password matches
	if err := st.save(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// ---- A pretend Audiobookshelf ----

// readOPF reads a metadata.opf as Audiobookshelf does.
func readOPF(t testing.TB, data []byte) map[string][]string {
	if len(data) == 0 {
		return nil
	}
	var v struct {
		Metadata struct {
			Title    string `xml:"title"`
			Subtitle string `xml:"subtitle"`
			Creators []struct {
				Role string `xml:"role,attr"`
				Name string `xml:",chardata"`
			} `xml:"creator"`
			Meta []struct {
				Name    string `xml:"name,attr"`
				Content string `xml:"content,attr"`
			} `xml:"meta"`
		} `xml:"metadata"`
	}
	if err := xml.Unmarshal(data, &v); err != nil {
		t.Errorf("metadata.opf: %v", err)
	}
	out := map[string][]string{"title": {v.Metadata.Title}, "subtitle": {v.Metadata.Subtitle}}
	for _, c := range v.Metadata.Creators {
		out[c.Role] = append(out[c.Role], c.Name)
	}
	for _, m := range v.Metadata.Meta {
		out[m.Name] = append(out[m.Name], m.Content)
	}
	return out
}

// into is where a book arrives in tests of Library.Add.
func into(dir string, open func(BookFile) io.ReadCloser) arriving {
	return arriving{dir, "ann/x", func(f BookFile, _ int64) io.ReadCloser { return open(f) }, func(int64, int64) {}}
}

type fakeBook struct {
	id, title, author, narrator string
	files                       map[string][]byte // by relative path
	episodes                    int               // more than 0 makes it a podcast
}

type upload struct {
	fields map[string]string
	files  map[string][]byte
	about  map[string][]string // what's in metadata.opf
}

type fakeABS struct {
	*httptest.Server
	mu      sync.Mutex
	paths   []string
	uploads []upload
	folders []string                  // where books are
	user    string                    // whose key it is
	places  map[string]map[string]any // that user's progress, by book ID
	// tweak, if set before sharing, can change how a book is listed.
	tweak   func(id string, item, media, metadata map[string]any)
	seconds map[string]float64 // how long each file is, by item, or for all of them with ""
	// before, if set, may answer a request itself by returning true.
	before func(w http.ResponseWriter, r *http.Request) bool
}

func (a *fakeABS) intercept(f func(w http.ResponseWriter, r *http.Request) bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.before = f
}

func (a *fakeABS) uploaded() []upload {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.uploads)
}

const fakeKey = "test-key"

func (a *fakeABS) fileSeconds(id string) float64 {
	return cmp.Or(a.seconds[id], a.seconds[""], 60)
}

func newFakeABS(t testing.TB, books ...fakeBook) *fakeABS {
	t.Helper()
	a := &fakeABS{user: "sharer", places: map[string]map[string]any{}}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) { json.NewEncoder(w).Encode(v) }
	type m = map[string]any
	mux.HandleFunc("GET /api/libraries", func(w http.ResponseWriter, r *http.Request) {
		reply(w, m{"libraries": []m{
			{"id": "pods", "name": "Podcasts", "mediaType": "podcast", "folders": []m{{"id": "podfold", "fullPath": "/pods"}}},
			{"id": "lib", "name": "Books", "mediaType": "book", "folders": []m{{"id": "fold", "fullPath": "/books"}}},
			{"id": "lib2", "name": "More", "mediaType": "book", "folders": []m{{"id": "fold2", "fullPath": "/more"}}}}})
	})
	mux.HandleFunc("GET /api/libraries/{lib}/items", func(w http.ResponseWriter, r *http.Request) {
		out := []m{}
		for _, b := range books {
			if want := map[bool]string{true: "pods", false: "lib"}[b.episodes > 0]; r.PathValue("lib") != want {
				continue
			}
			size := 0
			for _, f := range b.files {
				size += len(f)
			}
			meta := m{"title": b.title, "authorName": b.author, "narratorName": b.narrator}
			length := 0.0
			for name := range b.files {
				if strings.HasSuffix(name, ".mp3") {
					length += a.fileSeconds(b.id)
				}
			}
			media := m{"duration": cmp.Or(length, 3600), "numEpisodes": b.episodes, "metadata": meta}
			item := m{"id": b.id, "size": size, "media": media}
			if a.tweak != nil {
				a.tweak(b.id, item, media, meta)
			}
			out = append(out, item)
		}
		reply(w, m{"results": out})
	})
	find := func(id string) fakeBook {
		return books[slices.IndexFunc(books, func(b fakeBook) bool { return b.id == id })]
	}
	mux.HandleFunc("GET /api/items/{id}", func(w http.ResponseWriter, r *http.Request) {
		var out []m
		b := find(r.PathValue("id"))
		tracks, episodes := []m{}, []m{}
		for _, name := range slices.Sorted(maps.Keys(b.files)) {
			ino := "ino-" + name
			out = append(out, m{"ino": ino, "metadata": m{"relPath": name, "size": len(b.files[name])}})
			if audio := (m{"ino": ino, "duration": a.fileSeconds(b.id)}); strings.HasSuffix(name, ".mp3") && b.episodes > 0 {
				episodes = append(episodes, m{"title": strings.TrimSuffix(name, ".mp3"), "audioFile": audio, "publishedAt": 1700000000000})
			} else if strings.HasSuffix(name, ".mp3") {
				tracks = append(tracks, audio)
			}
		}
		lib, folder := "lib", "fold"
		if b.episodes > 0 {
			lib, folder = "pods", "podfold"
		}
		reply(w, m{"libraryId": lib, "folderId": folder, "relPath": b.title, "libraryFiles": out, "media": m{"tracks": tracks, "episodes": episodes,
			"chapters": []m{{"id": 0, "start": 0, "end": 30, "title": "One"}},
			"metadata": m{"description": "<p>A <b>book</b></p><script>alert(1)</script>", "publishedYear": "1999", "genres": []string{"Fiction"}}}})
	})
	mux.HandleFunc("GET /api/items/{id}/cover", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("\x89PNG\r\n\x1a\n" + r.PathValue("id")))
	})
	mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		reply(w, m{"username": a.user, "mediaProgress": slices.Collect(maps.Values(a.places))})
	})
	mux.HandleFunc("PATCH /api/me/progress/{id}", func(w http.ResponseWriter, r *http.Request) {
		p := m{}
		json.NewDecoder(r.Body).Decode(&p)
		p["libraryItemId"], p["id"] = r.PathValue("id"), "place-"+r.PathValue("id")
		a.mu.Lock()
		defer a.mu.Unlock()
		// This follows Audiobookshelf's MediaProgress.applyProgressUpdate.
		old := a.places[r.PathValue("id")]
		if old == nil {
			p["lastUpdate"], p["isFinished"] = float64(time.Now().UnixMilli()), p["isFinished"] == true
			a.places[r.PathValue("id")] = p
			return
		}
		place := old["currentTime"]
		if p["isFinished"] == false && old["isFinished"] == true {
			delete(p, "currentTime")
			old["currentTime"] = 0.0
		}
		maps.Copy(old, p)
		if old["isFinished"] == true && p["currentTime"] != nil && p["currentTime"] != place {
			old["isFinished"] = false
		}
	})
	mux.HandleFunc("DELETE /api/me/progress/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		id := strings.TrimPrefix(r.PathValue("id"), "place-") // Audiobookshelf wants the place's own ID here
		if a.places[id] == nil || id == r.PathValue("id") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(a.places, id)
	})
	mux.HandleFunc("GET /api/items/{id}/file/{ino}/download", func(w http.ResponseWriter, r *http.Request) {
		data := find(r.PathValue("id")).files[strings.TrimPrefix(r.PathValue("ino"), "ino-")]
		http.ServeContent(w, r, "x", time.Time{}, bytes.NewReader(data))
	})
	mux.HandleFunc("POST /api/filesystem/pathexists", func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Directory, FolderPath string }
		json.NewDecoder(r.Body).Decode(&q)
		a.mu.Lock()
		defer a.mu.Unlock()
		if slices.Contains(a.folders, q.Directory) {
			reply(w, m{"exists": true})
		} else if up := path.Dir(q.Directory); slices.Contains(a.folders, up) || slices.Contains(a.folders, path.Dir(up)) {
			reply(w, m{"exists": true, "libraryItemTitle": "It"})
		} else {
			reply(w, m{"exists": false})
		}
	})
	mux.HandleFunc("POST /api/upload", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 28); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		u := upload{map[string]string{}, map[string][]byte{}, nil}
		for k, v := range r.MultipartForm.Value {
			u.fields[k] = v[0]
		}
		for _, fhs := range r.MultipartForm.File {
			f, _ := fhs[0].Open()
			u.files[fhs[0].Filename], _ = io.ReadAll(f)
			f.Close()
		}
		u.about = readOPF(t, u.files["metadata.opf"])
		delete(u.files, "metadata.opf")
		a.mu.Lock()
		a.uploads = append(a.uploads, u)
		a.mu.Unlock()
	})
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.paths = append(a.paths, r.URL.Path)
		before := a.before
		a.mu.Unlock()
		if before != nil && before(w, r) {
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+fakeKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(a.Close)
	return a
}

func share(t testing.TB, n *Node, a *fakeABS) {
	t.Helper()
	if err := n.SetServer(context.Background(), &Server{URL: a.URL, Key: fakeKey}); err != nil {
		t.Fatal(err)
	}
}

// pair connects a and b, and waits until each knows the other is online.
func pair(t testing.TB, a, b *Node, nameA, nameB string) {
	t.Helper()
	link, err := a.Invite(nameB)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Join(context.Background(), link, nameA); err != nil {
		t.Fatal(err)
	}
	waitOnline(t, a, nameB)
	waitOnline(t, b, nameA)
}

func waitOnline(t testing.TB, n *Node, name string) {
	t.Helper()
	eventually(t, name+" to be online", 40*time.Second, func() bool {
		return slices.ContainsFunc(n.friendsOnline(), func(f *Friend) bool { return f.Name == name })
	})
}

func eventually(t testing.TB, what string, limit time.Duration, f func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); !f(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

// signedInDo sends a request to the page as someone who has signed in.
func (s *web) signedInDo(req *http.Request) (*http.Response, error) {
	jar, _ := cookiejar.New(nil)
	if p := s.n.state().Page; p != nil {
		jar.SetCookies(req.URL, []*http.Cookie{s.cookie(p)})
	}
	return (&http.Client{Jar: jar}).Do(req)
}

func (s *web) get(t testing.TB, path string) string {
	t.Helper()
	req, _ := http.NewRequest("GET", s.url()+strings.TrimPrefix(path, "/"), nil)
	res, err := s.signedInDo(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (s *web) post(t testing.TB, path string, v url.Values) (*http.Response, []byte) {
	t.Helper()
	v.Set("token", *s.pageToken.Load())
	req, _ := http.NewRequest("POST", s.url()+strings.TrimPrefix(path, "/"), strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := s.signedInDo(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, b
}

// sourcesOf searches and returns where to get the first result.
func sourcesOf(t testing.TB, n *Node, query string) []string {
	t.Helper()
	r := n.SearchAll(context.Background(), query)
	if len(r.Results) == 0 || len(r.Results[0].Sources) == 0 {
		t.Fatalf("nobody has %q: %+v", query, r)
	}
	return r.Results[0].Sources
}

// setWide turns sharing with friends of friends on or off. Seeing what they
// share is on unless a test changes it.
func setWide(t testing.TB, on bool, nodes ...*Node) {
	t.Helper()
	for _, n := range nodes {
		if err := n.update(func(st *State) error { st.ShareWide = on; return nil }); err != nil {
			t.Fatal(err)
		}
		n.checkNow()
	}
}

func mustRead(t testing.TB, dir, name string) []byte {
	t.Helper()
	b, err := readFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}
