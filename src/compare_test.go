package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestSameAsAudiobookshelf sends the same requests to a real Audiobookshelf
// and to a Shelfcat that shares it, and compares what they say. It needs what
// TestRealAudiobookshelf does.
func TestSameAsAudiobookshelf(t *testing.T) {
	if os.Getenv("SHELFCAT_TEST_ABS") == "" {
		t.Skip("SHELFCAT_TEST_ABS isn't set")
	}
	t.Parallel()
	var podcasts string
	real := startRealABS(t, func(books, private string) {
		dir := filepath.Join(books, "Jane Austen", "Highbury", "Vol 1 - Emma {Nora Day}")
		makeAudio(t, filepath.Join(dir, "Emma 1.mp3"), "Emma", "Jane Austen")
		makeAudio(t, filepath.Join(dir, "Emma 2.mp3"), "Emma", "Jane Austen")
		makeAudio(t, filepath.Join(books, "Ann Lee", "Zebra", "Zebra.mp3"), "Zebra", "Ann Lee")
		podcasts = filepath.Join(filepath.Dir(books), "podcasts")
		makeAudio(t, filepath.Join(podcasts, "A Show", "First.mp3"), "A Show", "Host")
	})
	_, v := real.call(real.admin, "POST", "/api/libraries", obj{"name": "Podcasts", "mediaType": "podcast", "folders": []obj{{"fullPath": podcasts}}})
	show := v["id"].(string)
	_, v = real.call(real.admin, "GET", "/api/libraries", nil)
	for i := range count(v["libraries"]) {
		if l := at(v, "libraries", i); at(l, "name") == "Private" {
			real.call(real.admin, "DELETE", "/api/libraries/"+at(l, "id").(string), nil)
		}
	}
	real.call(real.admin, "POST", "/api/libraries/"+show+"/scan", nil)
	eventually(t, "the podcast to be scanned", time.Minute, func() bool {
		_, v := real.call(real.admin, "GET", "/api/libraries/"+show+"/items", nil)
		return count(v["results"]) == 1
	})
	_, v = real.call(real.admin, "GET", "/api/me", nil)
	_, v = real.call(real.admin, "POST", "/api/api-keys", obj{"name": "all", "userId": v["id"], "isActive": true})
	n, _ := start(t, newDir(t, testRelay(t)))
	if err := n.SetServer(t.Context(), &Server{URL: real.url, Key: at(v, "apiKey", "apiKey").(string)}); err != nil {
		t.Fatal(err)
	}
	ours := newPhone(t, n, "reader")
	real.call(real.admin, "POST", "/api/users", obj{"username": "reader", "password": "pw", "type": "user", "isActive": true, "permissions": obj{
		"download": true, "update": false, "delete": false, "upload": false, "accessAllLibraries": true, "accessAllTags": true, "accessExplicitContent": true}})
	theirs := &phone{t: t, base: real.url, token: real.login("reader")}

	var diffs []string
	note := func(where, format string, args ...any) {
		if d := where + ": " + fmt.Sprintf(format, args...); !slices.Contains(diffs, d) {
			diffs = append(diffs, d)
		}
	}
	// Each side has IDs of its own, so requests are made from names for them.
	ids := [2]map[string]string{{}, {}}
	ask := func(method, path string, body any) (out [2]any) {
		var codes [2]int
		var kinds [2]string
		var same any // ours, with the real one's IDs
		for i, p := range []*phone{theirs, ours} {
			fill := func(s string) string {
				for k, id := range ids[i] {
					s = strings.ReplaceAll(s, "{"+k+"}", id)
				}
				return s
			}
			var b any
			if body != nil {
				j, _ := json.Marshal(body)
				json.Unmarshal([]byte(fill(string(j))), &b)
			}
			res := p.do(method, fill(path), b, "Content-Type", "application/json")
			codes[i], kinds[i] = res.StatusCode, res.Header.Get("Content-Type")
			data, _ := io.ReadAll(res.Body)
			json.Unmarshal(data, &out[i])
			if i == 1 { // so that things with IDs of their own can be compared
				for k, id := range ids[1] {
					data = []byte(strings.ReplaceAll(string(data), id, ids[0][k]))
				}
				json.Unmarshal(data, &same)
			}
		}
		where := method + " " + path
		if codes[0] != codes[1] {
			note(where, "status %d, not %d", codes[1], codes[0])
		} else if codes[0] == http.StatusOK {
			if a, b := strings.Split(kinds[0], ";")[0], strings.Split(kinds[1], ";")[0]; a != b {
				note(where, "type %s, not %s", b, a)
			}
			compare(func(path, format string, args ...any) { note(where+" "+path, format, args...) }, "", out[0], same)
		}
		return out
	}
	learn := func(name string, got [2]any, path ...any) {
		for i := range 2 {
			id, ok := at(got[i], path...).(string)
			if !ok {
				t.Fatalf("no ID for %s in %v", name, got[i])
			}
			ids[i][name] = id
		}
	}
	// named finds things in a list by name, because the order can differ.
	named := func(got [2]any, list string, key string, want string, name string) {
		for i := range 2 {
			l, _ := at(got[i], list).([]any)
			for _, e := range l {
				e := e.(obj)
				title, _ := at(e, "media", "metadata", "title").(string)
				if e[key] == want || title == want {
					ids[i][name] = e["id"].(string)
				}
			}
			if ids[i][name] == "" {
				t.Fatalf("no %s in %v", want, l)
			}
		}
	}

	ask("GET", "/ping", nil)
	ask("GET", "/status", nil)
	ask("GET", "/api/me", nil)
	ask("POST", "/api/authorize", nil)
	libs := ask("GET", "/api/libraries", nil)
	named(libs, "libraries", "mediaType", "podcast", "shows")
	for i := range 2 {
		for _, l := range at(libs[i], "libraries").([]any) {
			if name := at(l, "name"); name == "Books" || name == "Everyone's books" {
				ids[i]["lib"] = at(l, "id").(string)
			}
		}
	}
	named(ask("GET", "/api/libraries/{lib}/items?sort=media.metadata.title&limit=10&minified=1", nil), "results", "", "Emma", "emma")
	named(ask("GET", "/api/libraries/{lib}/items?sort=media.metadata.title", nil), "results", "", "Zebra", "zebra")
	named(ask("GET", "/api/libraries/{shows}/items", nil), "results", "", "A Show", "show")
	named(ask("GET", "/api/libraries/{lib}/authors", nil), "authors", "name", "Jane Austen", "author")
	named(ask("GET", "/api/libraries/{lib}/series?limit=10", nil), "results", "name", "Highbury", "series")
	learn("ep", ask("GET", "/api/items/{show}?expanded=1", nil), "media", "episodes", 0, "id")
	learn("ino", ask("GET", "/api/items/{emma}?expanded=1&include=progress", nil), "media", "tracks", 0, "ino")

	// Listening, so that there's something to show below.
	device := obj{"deviceId": "test", "clientName": "Test"}
	learn("session", ask("POST", "/api/items/{emma}/play", obj{"deviceInfo": device, "mediaPlayer": "test", "supportedMimeTypes": []string{"audio/mpeg"}}), "id")
	ask("GET", "/api/session/{session}", nil)
	ask("POST", "/api/session/{session}/sync", obj{"currentTime": 30, "timeListened": 30, "duration": 120})
	ask("POST", "/api/session/{session}/close", obj{"currentTime": 40, "timeListened": 10, "duration": 120})
	learn("session", ask("POST", "/api/items/{show}/play/{ep}", obj{"deviceInfo": device, "mediaPlayer": "test"}), "id")
	ask("POST", "/api/session/{session}/close", obj{"currentTime": 20, "timeListened": 20, "duration": 60})
	now := time.Now().UnixMilli()
	offline := obj{"id": "6f0b5e0e-7d0b-4a51-9f0e-0123456789ab", "libraryItemId": "{zebra}", "mediaType": "book", "displayTitle": "Zebra", "duration": 60,
		"playMethod": 3, "mediaPlayer": "test", "deviceInfo": device, "date": time.Now().Format(time.DateOnly), "dayOfWeek": time.Now().Weekday().String(),
		"startTime": 0, "currentTime": 15, "timeListening": 15, "startedAt": now - 60000, "updatedAt": now}
	ask("POST", "/api/session/local-all", obj{"deviceInfo": device, "sessions": []obj{offline}})
	ask("POST", "/api/me/item/{emma}/bookmark", obj{"time": 12, "title": "Here"})

	for i := range 2 { // filters have IDs in base64
		for _, k := range []string{"author", "series"} {
			ids[i][k+"64"] = url.QueryEscape(base64.StdEncoding.EncodeToString([]byte(ids[i][k])))
		}
	}
	for _, path := range []string{
		"/api/me", "/api/me/progress", "/api/me/progress/{emma}", "/api/me/progress/{show}/{ep}", "/api/me/items-in-progress",
		"/api/me/bookmarks", "/api/me/bookmarks/{emma}", "/api/me/listening-sessions", "/api/me/listening-stats",
		"/api/me/item/listening-sessions/{emma}", "/api/me/item/listening-sessions/{show}/{ep}",
		"/api/me/stats/year/" + time.Now().Format("2006"),
		"/api/libraries?include=stats", "/api/libraries/{lib}", "/api/libraries/{lib}?include=filterdata", "/api/libraries/{lib}/filterdata",
		"/api/libraries/{lib}/items?filter=authors.{author64}&sort=media.metadata.title", "/api/libraries/{lib}/items?filter=series.{series64}&minified=1",
		"/api/libraries/{lib}/items?sort=addedAt&desc=1&limit=1&page=0&collapseseries=1", "/api/libraries/{lib}/items?filter=progress.aW4tcHJvZ3Jlc3M%3D&sort=media.metadata.title",
		"/api/libraries/{lib}/personalized", "/api/libraries/{shows}/personalized", "/api/libraries/{lib}/search?q=emma", "/api/libraries/{shows}/search?q=show",
		"/api/libraries/{lib}/search?q=austen", "/api/libraries/{lib}/series/{series}?include=progress", "/api/libraries/{lib}/authors?limit=10&page=0",
		"/api/libraries/{lib}/narrators", "/api/libraries/{lib}/stats", "/api/libraries/{lib}/collections?minified=1", "/api/libraries/{lib}/playlists",
		"/api/libraries/{shows}/recent-episodes?limit=50&page=0", "/api/libraries/{shows}/podcast-titles", "/api/libraries/{shows}/stats",
		"/api/series/{series}?include=progress", "/api/authors/{author}?include=items,series", "/api/authors/{author}", "/api/collections", "/api/playlists",
		"/api/items/{emma}", "/api/items/{emma}?expanded=1&include=progress,rssfeed,downloads", "/api/items/{show}", "/api/podcasts/{show}/episode/{ep}",
		"/api/items/{emma}/file/{ino}", "/api/items/{emma}/file/{ino}/download", "/api/items/{emma}/cover", "/api/authors/{author}/image", "/api/items/{emma}/ebook",
		// Things that aren't there.
		"/api/items/00000000-0000-0000-0000-000000000000", "/api/me/progress/{nothing}", "/api/collections/nothing", "/api/playlists/nothing",
		"/api/libraries/nothing/items", "/api/authors/nothing", "/api/series/nothing", "/api/session/nothing", "/nothing", "/api/nothing",
	} {
		ask("GET", path, nil)
	}
	ask("POST", "/api/items/batch/get", obj{"libraryItemIds": []string{"{emma}"}})
	ask("POST", "/api/items/batch/get", obj{})
	ask("PATCH", "/api/me/progress/{zebra}", obj{"isFinished": true})
	ask("PATCH", "/api/me/progress/batch/update", []obj{{"libraryItemId": "{zebra}", "currentTime": 5, "duration": 60}})
	ask("PATCH", "/api/me/item/{emma}/bookmark", obj{"time": 12, "title": "There"})
	ask("DELETE", "/api/me/item/{emma}/bookmark/12", nil)
	for i, p := range []*phone{theirs, ours} { // this one wants the place's own ID
		ids[i]["place"] = p.json("GET", "/api/me/progress/"+ids[i]["emma"], nil)["id"].(string)
	}
	ask("GET", "/api/me/progress/{place}/remove-from-continue-listening", nil)
	ask("GET", "/api/me/series/{series}/remove-from-continue-listening", nil)
	ask("GET", "/api/me/series/{series}/readd-to-continue-listening", nil)

	theirs.token, ours.token = "wrong", "wrong"
	ask("GET", "/api/me", nil)
	ask("GET", "/api/items/{emma}/file/{ino}", nil)
	theirs.token, ours.token = "", ""
	ask("GET", "/api/libraries", nil)
	ask("POST", "/login", obj{"username": "reader", "password": "wrong"})
	ask("POST", "/auth/refresh", nil)

	for _, d := range diffs {
		if !slices.ContainsFunc(meantToDiffer, func(re *regexp.Regexp) bool { return re.MatchString(d) }) {
			t.Error(d)
		}
	}
}

// meantToDiffer has the differences that are fine, and why.
var meantToDiffer = func() (out []*regexp.Regexp) {
	for _, s := range []string{
		// IDs, times and made-up paths.
		`\.(id|ino|userId|\w*ItemId|libraryId|mediaId|folderId|bookId|authorId|podcastId|episodeId|deviceId|userDefaultLibraryId|ItemIds\[\]): [\w-]+, not `,
		`libraryItemIds\[\]: .+, not `,
		`\.(path|relPath|fullPath|contentUrl|coverPath|filterBy|ipAddress): `,
		`(At|Ms|lastSeen|lastUpdate|LastUpdate|lastScan\w*|scanVersion|accessToken|refreshToken): `,
		`\.Source: |clientVersion: `,
		// Lists don't say more than whether there's audio. Finding out would
		// mean asking a friend about every book.
		`\.(numTracks|numAudioFiles|numAudioTracks|numChapters|numFiles): \d+, not \d+`,
		`/search\?.*\.(tracks|audioFiles|chapters|episodes|libraryFiles|libraryItemId): `,
		`\{shows\}/.*(\.episodes|podcast-titles|duration|totalDuration|numEpisodes|size): `,
		`\{shows\}/personalized (: has|\[\]\.(type|label|labelStringKey|entities\[\]\.recentEpisode): )`,
		// The search looks at authors too, and finds what Audiobookshelf doesn't.
		`q=austen \.book: has 1, not 0`,
		// What only matters to whoever runs a server.
		`[sS]ettings\.|\.(autoDownloadSchedule|maxNewEpisodesToDownload): `,
		`\{lib\}.* \.?(library)?\.?name: |libraries\[\]\.(name|icon|stats\.\w+): |displayOrder: `,
		`authLoginCustomMessage: null, should be like $`,
		// Details of the files that friends don't send.
		`metaTags\.|\.(timeBase|channels|channelLayout|bitRate|format|manuallyVerified|trackNumFromFilename|discNumFromFilename|codec|recentEpisode\.audioFile): `,
		// We don't move "A" and "The" to the end.
		`titleIgnorePrefix: `,
		// We never convert files, and remember less about devices.
		`\.playMethod: |deviceInfo\.\w+: |POST /api/items/\{show\}/play/\{ep\} \.audioTracks`,
		// Audiobookshelf counts these when it feels like it, and still says 1
		// after someone starts a finished book again.
		`(author|series|book)Count: \d+, not 0`,
		`mediaProgress\[\]\.progress: 0\.0833\d+, not 1`,
		`seriesHideFromContinueListening: `,
		// It leaves these out for books in a series on the home page.
		`books\[\]\.media\.metadata\.(authorName|authorNameLF|seriesName): .+, not $`,
		// There's no website.
		`GET /nothing: `,
	} {
		out = append(out, regexp.MustCompile(s))
	}
	return out
}()

// compare notes where a reply lacks something that the real one has.
func compare(note func(path, format string, args ...any), path string, want, got any) {
	switch want := want.(type) {
	case nil:
	case obj:
		got, ok := got.(obj)
		if !ok {
			note(path, "should be an object")
			return
		}
		for k, v := range want {
			switch g, ok := got[k]; {
			case v == nil:
			case !ok:
				note(path+"."+k, "missing, should be like %.80v", v)
			case g == nil:
				note(path+"."+k, "null, should be like %.80v", v)
			default:
				compare(note, path+"."+k, v, g)
			}
		}
	case []any:
		got, ok := got.([]any)
		if !ok {
			note(path, "should be a list")
			return
		}
		if len(got) != len(want) {
			note(path, "has %d, not %d", len(got), len(want))
		}
		want, got = slices.Clone(want), slices.Clone(got)
		slices.SortStableFunc(want, func(a, b any) int { return strings.Compare(tag(a), tag(b)) })
		slices.SortStableFunc(got, func(a, b any) int { return strings.Compare(tag(a), tag(b)) })
		for i := range min(len(got), len(want)) {
			compare(note, path+"[]", want[i], got[i])
		}
	default:
		if fmt.Sprintf("%T", got) != fmt.Sprintf("%T", want) {
			note(path, "%v is a %T, not a %T", got, got, want)
		} else if got != want {
			note(path, "%.60v, not %.60v", got, want)
		}
	}
}

// tag says what something in a list is, so that it's compared with the same
// thing. Orders can differ.
func tag(v any) string {
	if kind := at(v, "mediaItemType"); kind != nil {
		return fmt.Sprint(kind, at(v, "duration")) // a saved place; the IDs are random
	}
	for _, path := range [][]any{{"labelStringKey"}, {"media", "metadata", "title"}, {"libraryItem", "media", "metadata", "title"}, {"displayTitle"}, {"mediaType"},
		{"title"}, {"name"}, {"episodeId"}, {"libraryItemId"}} {
		if s, ok := at(v, path...).(string); ok {
			return s
		}
	}
	return ""
}
