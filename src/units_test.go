package main

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTextHelpers(t *testing.T) {
	t.Parallel()
	numbers := []string{"", "10", "1.5", "b", "2", "1", "a"}
	slices.SortStableFunc(numbers, compareNumbers)
	if got := strings.Join(numbers, " "); got != "1 1.5 2 10  a b" {
		t.Errorf("series order: %q", got)
	}
	for in, want := range map[string]string{"Ann Lee": "Lee, Ann", "Ann Lee, Bo Day": "Lee, Ann, Day, Bo", "Plato": "Plato", "": "", "Mary Ann Poe": "Poe, Mary Ann"} {
		if got := lastFirst(in); got != want {
			t.Errorf("lastFirst(%q) = %q", in, got)
		}
	}
	for in, want := range map[string]string{"Dune #1, X #2": "Dune", "Dune": "Dune", "": "", "#1": "#1", "We're #1 #3": "We're #1"} {
		if got := seriesName(in); got != want {
			t.Errorf("seriesName(%q) = %q", in, got)
		}
	}
	for in, want := range map[float64]string{0: "", 29: "", 30: "1 min", 3569: "59 min", 3570: "1 hr 0 min", 90061: "25 hr 1 min"} {
		if got := lengthText(in); got != want {
			t.Errorf("lengthText(%v) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[int64]string{0: "1 MB", 1 << 20: "1 MB", 1536 << 10: "2 MB", 1 << 30: "1.0 GB", 5 << 29: "2.5 GB"} {
		if got := sizeText(in); got != want {
			t.Errorf("sizeText(%d) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"a.MP3": "audio/mpeg", "a.m4b": "audio/mp4", "a.epub": "application/epub+zip", "a.pdf": "application/pdf",
		"a.mobi": "application/x-mobipocket-ebook", "a.exe": "application/octet-stream", "a": "application/octet-stream"} {
		if got := mimeType(in); got != want {
			t.Errorf("mimeType(%q) = %q", in, got)
		}
	}
	for in, want := range map[string]string{"héllo": "hé…", "hé": "hé", "a\xffb": "ab", "": ""} {
		if got := shorten(in, 2); got != want {
			t.Errorf("shorten(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"  Aunt  Bea ": "aunt-bea", "bob": "bob", "": ""} {
		if got := tidyName(in); got != want {
			t.Errorf("tidyName(%q) = %q", in, got)
		}
	}
}

// A book we want must be findable by the search made from it.
func TestTitleQuery(t *testing.T) {
	t.Parallel()
	for _, b := range []Book{
		{ID: "1", Title: "Emma", Author: "Jane Austen"},
		{ID: "1", Title: "L'Étranger: (Unabridged!)", Author: "Albert Camus"},
		{ID: "1", Title: "戦争と平和", Author: "トルストイ"},
		{ID: "1", Title: strings.Repeat("Very long title ", 60), Author: "Someone"},
	} {
		q := titleQuery(b)
		if len(q) > maxQuery || !utf8.ValidString(q) {
			t.Errorf("query of %d bytes for %q", len(q), b.Title)
		}
		if len(newIndex([]Book{b}).search(q)) != 1 {
			t.Errorf("%q doesn't find %q", q, b.Title)
		}
	}
	if q := titleQuery(Book{Title: strings.Repeat("x", maxQuery+1)}); q != "" {
		t.Errorf("one endless word: %d bytes", len(q))
	}
}

func TestPasswords(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for range 200 {
		p := newPassword()
		if len(p) != 19 || seen[p] {
			t.Fatalf("password %q", p)
		}
		seen[p] = true
		for _, typed := range []string{p, strings.ToUpper(p), strings.ReplaceAll(p, "-", ""), strings.ReplaceAll(p, "-", " "), " " + p + "\n"} {
			if cleanPassword(typed) != p {
				t.Errorf("%q isn't accepted for %q", typed, p)
			}
		}
	}
	if cleanPassword("short") == cleanPassword("shor") || cleanPassword("") != "" {
		t.Error("different passwords are treated as the same")
	}
}
