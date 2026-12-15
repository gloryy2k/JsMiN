package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type harEntry struct{ method, url, mime, body string }

func writeHAR(t *testing.T, name string, es []harEntry) string {
	type hdr struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	var entries []any
	for _, e := range es {
		entries = append(entries, map[string]any{
			"startedDateTime": "2026-12-01T10:00:00.000Z",
			"request":         map[string]any{"method": e.method, "url": e.url, "headers": []hdr{{"Cookie", "sid=SECRETCOOKIE"}}},
			"response":        map[string]any{"status": 200, "content": map[string]any{"mimeType": e.mime, "text": e.body}},
		})
	}
	b, _ := json.Marshal(map[string]any{"log": map[string]any{"entries": entries}})
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func jsmin(t *testing.T, args ...string) (map[string]any, int) {
	var out, errb bytes.Buffer
	code := run(append(args, "--json"), &out, &errb)
	var env map[string]any
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("jsmin %v: not JSON (%v): %s %s", args, err, out.String(), errb.String())
	}
	if env["ok"] != true {
		t.Fatalf("jsmin %v failed: %v", args, env["error"])
	}
	return env["data"].(map[string]any), code
}

func num(m map[string]any, k string) int { return int(m[k].(float64)) }

func TestImportEndToEnd(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "app.x.com")

	appJS := `axios.post("/api/admin/export",{a:1}); const k="AKIAIOSFODNN7EXAMPLE";`
	first := writeHAR(t, "a.har", []harEntry{
		{"GET", "https://app.x.com/", "text/html", `<html><script>fetch("/api/inline")</script></html>`},
		{"GET", "https://app.x.com/static/app.abc123.js", "application/javascript", appJS},
		{"GET", "https://app.x.com/api/users/42", "application/json", `{"id":42,"email":"pii@x.com"}`},
		{"GET", "https://cdn.other.com/lib.js", "application/javascript", `fetch("/api/evil")`},
		{"POST", "https://analytics.other.com/collect", "text/plain", ""},
	})

	r, code := jsmin(t, "import", first, "--project", "p")
	if code != 0 || num(r, "entries") != 5 || num(r, "in_scope") != 3 {
		t.Fatalf("import: code=%d %v", code, r)
	}

	l, _ := jsmin(t, "list", "--project", "p", "--all")
	byID := map[string]map[string]any{}
	for _, e := range l["entities"].([]any) {
		m := e.(map[string]any)
		byID[m["kind"].(string)+" "+m["identity"].(string)] = m
	}
	for _, want := range []string{
		"endpoint https://app.x.com/api/admin/export", // relative path resolved via the JS file's in-scope URL
		"endpoint https://app.x.com/api/inline",       // inline script resolved via its HTML page
		"endpoint https://app.x.com/api/users/{}",     // observed request
		"host app.x.com",
	} {
		if byID[want] == nil {
			t.Errorf("missing %q; have %v", want, keys(byID))
		}
	}
	for id := range byID {
		if strings.Contains(id, "/api/evil") {
			t.Errorf("out-of-scope body was analyzed: %s", id)
		}
	}
	if m := byID["endpoint https://app.x.com/api/admin/export"]; m != nil {
		if ms := m["attrs"].(map[string]any)["methods"].([]any); len(ms) != 1 || ms[0] != "POST" {
			t.Errorf("methods %v", ms)
		}
	}
	raw, _ := json.Marshal(l)
	if !bytes.Contains(raw, []byte("AKIAIOSFODNN7EXAMPLE")) { // shown raw since 2026-12-14 (§10)
		t.Errorf("list must show the secret value: %s", raw)
	}
	if bytes.Contains(raw, []byte("pii@x.com")) { // API response bodies are not analyzed into entities
		t.Errorf("list carries API response data: %s", raw)
	}

	// Same file again: nothing new.
	r2, _ := jsmin(t, "import", first, "--project", "p")
	if num(r2, "new_assets") != 0 || num(r2, "new_sightings") != 0 || num(r2, "entities_after") != num(r2, "entities_before") {
		t.Errorf("re-import added things: %v", r2)
	}

	// Same bundle under a new hashed name: a new sighting, but no new asset and no new entity.
	renamed := writeHAR(t, "b.har", []harEntry{{"GET", "https://app.x.com/static/app.def456.js", "application/javascript", appJS}})
	r3, _ := jsmin(t, "import", renamed, "--project", "p")
	if num(r3, "new_assets") != 1 /* its request head */ || num(r3, "entities_after") != num(r3, "entities_before") {
		t.Errorf("renamed chunk: %v", r3)
	}
}

func keys(m map[string]map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestRoleWarning(t *testing.T) {
	if m := roleWarning("anon", []string{"header Authorization", "cookie .ASPXAUTH"}); !strings.Contains(m, "cookie .ASPXAUTH, header Authorization") {
		t.Errorf("anon with login markers: %q", m)
	}
	if roleWarning("admin", []string{"cookie token"}) != "" || roleWarning("anon", nil) != "" {
		t.Error("a named role, or no markers, is not a warning")
	}
}
