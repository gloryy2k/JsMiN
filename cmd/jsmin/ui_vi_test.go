package main

import (
	"html"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestUIVietnamese: every English text the page shows has a Vietnamese entry in ui/vi.js, and every entry keeps
// the {slots} of its key (a lost slot would drop data from the sentence).
func TestUIVietnamese(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	vi := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^\s+("(?:[^"\\]|\\.)*"):\s*("(?:[^"\\]|\\.)*"),$`).FindAllStringSubmatch(read("ui/vi.js"), -1) {
		k, err1 := strconv.Unquote(m[1])
		v, err2 := strconv.Unquote(m[2])
		if err1 != nil || err2 != nil {
			t.Fatalf("cannot read entry %s", m[0])
		}
		if _, dup := vi[k]; dup {
			t.Errorf("vi.js: %q twice", k)
		}
		vi[k] = v
	}
	if len(vi) < 400 {
		t.Fatalf("read only %d entries from vi.js", len(vi))
	}
	slot := regexp.MustCompile(`\{\w+\}`)
	for k, v := range vi {
		a, b := slot.FindAllString(k, -1), slot.FindAllString(v, -1)
		slices.Sort(a)
		slices.Sort(b)
		if !slices.Equal(a, b) {
			t.Errorf("vi.js %q: slots %v, Vietnamese has %v", k, a, b)
		}
	}

	var keys []string
	js := read("ui/app.js")
	for _, m := range regexp.MustCompile(`\bTX?\(\s*(?:"((?:[^"\\]|\\.)*)"|'([^']*)')`).FindAllStringSubmatch(js, -1) {
		k := m[2]
		if m[1] != "" || m[2] == "" {
			k, _ = strconv.Unquote(`"` + m[1] + `"`)
		}
		keys = append(keys, k)
	}
	for _, m := range regexp.MustCompile(`\bT\(([^()]*\?[^()]*)\)`).FindAllStringSubmatch(js, -1) { // T(cond ? "a" : "b")
		for _, q := range regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`).FindAllStringSubmatch(m[1], -1) {
			keys = append(keys, q[1])
		}
	}
	page := read("ui/index.html")
	page = page[strings.Index(page, "</svg>"):]
	letters := regexp.MustCompile(`[A-Za-z]{2}`)
	for _, m := range regexp.MustCompile(`>([^<>]+)<`).FindAllStringSubmatch(page, -1) {
		if s := strings.TrimSpace(html.UnescapeString(m[1])); letters.MatchString(s) {
			keys = append(keys, s)
		}
	}
	for _, m := range regexp.MustCompile(`(?:placeholder|title|aria-label)="([^"]*)"`).FindAllStringSubmatch(page, -1) {
		keys = append(keys, html.UnescapeString(m[1]))
	}
	stay := map[string]bool{"jsmin": true, "VI": true, "Web": true, "Android": true, "Tiếng Việt / English": true, "127.0.0.1:8080": true,
		`E:\engagements\client\history.xml`: true, "client-web": true, "app.example.com, *.api.example.com": true}
	if len(keys) < 300 {
		t.Fatalf("found only %d texts in app.js and index.html", len(keys))
	}
	for _, k := range keys {
		if _, ok := vi[k]; !ok && !stay[k] {
			t.Errorf("no Vietnamese for %q", k)
		}
	}
}
