package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestFetch(t *testing.T) {
	var mu sync.Mutex
	var hits []string
	var outHits int
	out := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mu.Lock(); outHits++; mu.Unlock() }))
	defer out.Close()
	evil := strings.Replace(out.URL, "127.0.0.1", "localhost", 1) + "/evil.js"
	files := map[string]string{
		"/static/js/42.abc123.chunk.js":     `fetch("/api/lazy/admin",{method:"DELETE"});` + "\n//# sourceMappingURL=42.abc123.chunk.js.map",
		"/static/js/42.abc123.chunk.js.map": `{"version":3,"sources":["src/a.ts"],"sourcesContent":["fetch(\"/api/from/map\")"],"mappings":""}`,
		"/lazy-B1.js":                       `fetch("/api/lazy/b1")`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if b, ok := files[r.URL.Path]; ok {
			w.Write([]byte(b))
			return
		}
		w.Write([]byte("<!doctype html><html></html>")) // SPA fallback
	}))
	defer srv.Close()

	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "127.0.0.1")
	app := `var u=n.p+"static/js/"+e+"."+{42:"abc123"}[e]+".chunk.js";import("./lazy-B1.js");import("./missing-C2.js");` +
		`var x="` + evil + `";fetch("/api/users.json")`
	har, _ := json.Marshal(map[string]any{"log": map[string]any{"entries": []any{map[string]any{
		"startedDateTime": "2026-12-01T10:00:00.000Z",
		"request":         map[string]any{"method": "GET", "url": srv.URL + "/app.js", "headers": []any{}},
		"response":        map[string]any{"status": 200, "content": map[string]any{"mimeType": "application/javascript", "text": app}},
	}}}})
	p := filepath.Join(t.TempDir(), "a.har")
	os.WriteFile(p, har, 0o600)
	jsmin(t, "import", p, "--project", "p")

	if code := run([]string{"fetch", "--project", "p"}, &bytes.Buffer{}, &bytes.Buffer{}); code != exitPartial || len(hits) != 0 {
		t.Fatalf("fetch without --plan/--yes must refuse and send nothing: code %d hits %v", code, hits)
	}
	plan, code := jsmin(t, "fetch", "--project", "p", "--plan")
	if len(hits) != 0 || code != exitReview {
		t.Fatalf("--plan sent requests %v (code %d)", hits, code)
	}
	var planned []string
	for _, c := range plan["candidates"].([]any) {
		planned = append(planned, c.(map[string]any)["url"].(string))
	}
	want := []string{srv.URL + "/lazy-B1.js", srv.URL + "/missing-C2.js", srv.URL + "/static/js/42.abc123.chunk.js"}
	if strings.Join(planned, " ") != strings.Join(want, " ") || plan["blocked_by_scope"].(float64) < 1 {
		t.Fatalf("plan %v blocked %v", planned, plan["blocked_by_scope"])
	}

	res, _ := jsmin(t, "fetch", "--project", "p", "--yes", "--delay", "0s")
	if outHits != 0 {
		t.Fatalf("out-of-scope host was reached")
	}
	for _, h := range hits {
		if !strings.HasPrefix(h, "GET ") || strings.Contains(h, "/api/") {
			t.Errorf("request that fetch must never send: %s", h)
		}
	}
	if len(hits) != 4 { // 3 named + the sourcemap the chunk names (round 2)
		t.Errorf("hits %v", hits)
	}
	if res["rounds"].(float64) < 2 {
		t.Errorf("rounds %v", res["rounds"])
	}
	l, _ := jsmin(t, "list", "--project", "p", "--all")
	got := ids(t, l)
	for _, id := range []string{"endpoint " + srv.URL + "/api/lazy/admin", "endpoint " + srv.URL + "/api/lazy/b1", "endpoint " + srv.URL + "/api/from/map"} {
		if got[id] == nil {
			t.Errorf("missing %s; have %v", id, keys(got))
		}
	}
	if e := got["endpoint "+srv.URL+"/api/lazy/admin"]; e != nil && strings.Join(anyStrs(e["roles"]), ",") != "fetch" {
		t.Errorf("roles %v", e["roles"])
	}
	// Second run: everything known, nothing sent.
	n := len(hits)
	jsmin(t, "fetch", "--project", "p", "--yes", "--delay", "0s")
	if len(hits) != n {
		t.Errorf("refetched: %v", hits[n:])
	}

	// New release, same file names: the page that names lazy-B1.js changed, so it is asked
	// again (CLAUDE.md §7 lab ledger); the SPA-fallback name and unchanged chunk are not.
	mu.Lock()
	files["/lazy-B1.js"] = `fetch("/api/lazy/b2")`
	mu.Unlock()
	har2 := bytes.Replace(har, []byte(`import(\"./lazy-B1.js\");`), []byte(`import(\"./lazy-B1.js\");/*v2*/`), 1)
	if bytes.Equal(har2, har) {
		t.Fatal("har2 not changed")
	}
	os.WriteFile(p, har2, 0o600)
	jsmin(t, "import", p, "--project", "p")
	n = len(hits)
	jsmin(t, "fetch", "--project", "p", "--yes", "--delay", "0s")
	if strings.Join(hits[n:], " ") != "GET /lazy-B1.js GET /static/js/42.abc123.chunk.js" {
		t.Errorf("after a new release: %v", hits[n:])
	}
	if l, _ := jsmin(t, "list", "--project", "p", "--all"); ids(t, l)["endpoint "+srv.URL+"/api/lazy/b2"] == nil {
		t.Error("endpoint of the new release not found")
	}
	n = len(hits)
	jsmin(t, "fetch", "--project", "p", "--yes", "--delay", "0s")
	if len(hits) != n {
		t.Errorf("refetched again: %v", hits[n:])
	}
}
