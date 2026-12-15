package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jsmin/internal/model"
)

func ids(t *testing.T, d map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, e := range d["entities"].([]any) {
		m := e.(map[string]any)
		out[m["kind"].(string)+" "+m["identity"].(string)] = m
	}
	return out
}

func TestLedger(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "app.x.com")
	const a, adm = "endpoint https://app.x.com/api/a", "endpoint https://app.x.com/api/admin/users"
	appJS := harEntry{"GET", "https://app.x.com/static/app.js", "application/javascript", `axios.post("/api/a",{x:1})`}

	jsmin(t, "import", writeHAR(t, "1.har", []harEntry{appJS}), "--project", "p", "--role", "anon")
	n, code := jsmin(t, "new", "--project", "p")
	if ids(t, n)[a] == nil || code != exitReview {
		t.Fatalf("first import: /api/a should be new (exit 1): %v", n)
	}

	adminJS := harEntry{"GET", "https://app.x.com/static/admin.js", "application/javascript", `fetch("/api/admin/users",{method:"DELETE"})`}
	jsmin(t, "import", writeHAR(t, "2.har", []harEntry{appJS, adminJS}), "--project", "p", "--role", "admin")
	n, _ = jsmin(t, "new", "--project", "p")
	if got := ids(t, n); got[adm] == nil || got[a] != nil {
		t.Fatalf("second import: only the admin endpoint is new: %v", keys(got))
	}
	r, _ := jsmin(t, "roles", "--project", "p", "--high", "admin", "--low", "anon")
	if got := ids(t, r); got[adm] == nil || got[a] != nil {
		t.Fatalf("role diff: %v", keys(got))
	}

	// Ignored is hidden...
	jsmin(t, "ignore", "https://app.x.com/api/admin/users", "--kind", "endpoint", "--project", "p", "--note", "known")
	l, _ := jsmin(t, "list", "--project", "p")
	if ids(t, l)[adm] != nil {
		t.Fatal("ignored entity still listed")
	}
	// ...until its attrs change, even from a chunk with a new hash.
	adminJS2 := harEntry{"GET", "https://app.x.com/static/admin.v2.js", "application/javascript",
		`fetch("/api/admin/users",{method:"DELETE"});axios.put("/api/admin/users",{})`}
	imp, _ := jsmin(t, "import", writeHAR(t, "3.har", []harEntry{adminJS2}), "--project", "p", "--role", "admin")
	if num(imp, "changed_entities") < 1 {
		t.Errorf("import should report a changed entity: %v", imp)
	}
	c, _ := jsmin(t, "changed", "--project", "p")
	e := ids(t, c)[adm]
	if e == nil || e["status"] != "ignored" {
		t.Fatalf("changed must surface the ignored entity: %v", keys(ids(t, c)))
	}
	if ms := e["attrs"].(map[string]any)["methods"].([]any); len(ms) != 2 {
		t.Errorf("methods now %v", ms)
	}
	if prev := e["prev_attrs"].(map[string]any)["methods"].([]any); len(prev) != 1 || prev[0] != "DELETE" {
		t.Errorf("prev attrs %v", prev)
	}
	l, _ = jsmin(t, "list", "--project", "p")
	if ids(t, l)[adm] == nil {
		t.Error("ignored entity with changed attrs must be listed again")
	}

	// Analyzer upgrade: everything is recomputed from assets, first_seen does not move,
	// and new/changed "since last" still answer for the user's last real import (the
	// automatic reanalyze import brings nothing in, so it must not become "last").
	firstBefore := ids(t, l)[a]["first_seen"]
	before := map[string]string{}
	for _, cmd := range []string{"new", "changed"} {
		d, _ := jsmin(t, cmd, "--project", "p")
		before[cmd] = strings.Join(keys(ids(t, d)), ",")
	}
	if before["changed"] == "" {
		t.Fatal("changed before upgrade should hold the admin endpoint")
	}
	old := model.AnalyzerVersion
	model.AnalyzerVersion = "test-next"
	defer func() { model.AnalyzerVersion = old }()
	l2, _ := jsmin(t, "list", "--project", "p")
	if got := ids(t, l2)[a]; got == nil || got["first_seen"] != firstBefore {
		t.Fatalf("first_seen moved after analyzer upgrade: %v -> %v", firstBefore, got)
	}
	for _, cmd := range []string{"new", "changed"} {
		if d, _ := jsmin(t, cmd, "--project", "p"); strings.Join(keys(ids(t, d)), ",") != before[cmd] {
			t.Errorf("%s after upgrade: %v, before: %v", cmd, keys(ids(t, d)), before[cmd])
		}
	}
	// Re-importing the same file brings nothing new: "last" stays on the import that did.
	jsmin(t, "import", writeHAR(t, "3b.har", []harEntry{adminJS2}), "--project", "p", "--role", "admin")
	if d, _ := jsmin(t, "changed", "--project", "p"); strings.Join(keys(ids(t, d)), ",") != before["changed"] {
		t.Errorf("changed after an empty re-import: %v", keys(ids(t, d)))
	}

	// Export for atz.
	dir := t.TempDir()
	jsmin(t, "export", "--project", "p", "--format", "openapi", "--out", filepath.Join(dir, "o.json"))
	var doc map[string]any
	b, _ := os.ReadFile(filepath.Join(dir, "o.json"))
	if err := json.Unmarshal(b, &doc); err != nil || doc["openapi"] != "3.0.3" {
		t.Fatalf("openapi: %v %s", err, b)
	}
	if s := doc["servers"].([]any)[0].(map[string]any)["url"]; s != "https://app.x.com" {
		t.Errorf("servers %v", s)
	}
	ops := doc["paths"].(map[string]any)["/api/admin/users"].(map[string]any)
	if ops["delete"] == nil || ops["put"] == nil {
		t.Errorf("ops %v", ops)
	}
	jsmin(t, "export", "--project", "p", "--format", "wordlist", "--out", filepath.Join(dir, "w.txt"))
	if w, _ := os.ReadFile(filepath.Join(dir, "w.txt")); !strings.Contains(string(w), "/api/a\n") {
		t.Errorf("wordlist %q", w)
	}
	rep, _ := jsmin(t, "report", "--project", "p", "--out", filepath.Join(dir, "r.html"))
	if h, err := os.ReadFile(rep["path"].(string)); err != nil || !strings.Contains(string(h), "/api/admin/users") {
		t.Errorf("report: %v", err)
	}
}

func TestOpenAPIPathParams(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "app.x.com")
	jsmin(t, "import", writeHAR(t, "1.har", []harEntry{{"GET", "https://app.x.com/a.js", "application/javascript",
		"const u=x=>fetch(`/api/users/${x}/files/${y}`)"}}), "--project", "p")
	d, _ := jsmin(t, "export", "--project", "p", "--format", "openapi")
	var doc map[string]any
	json.Unmarshal([]byte(d["document"].(string)), &doc)
	p := doc["paths"].(map[string]any)["/api/users/{p1}/files/{p2}"]
	if p == nil {
		t.Fatalf("paths %v", doc["paths"])
	}
	op := p.(map[string]any)["get"].(map[string]any)
	if len(op["parameters"].([]any)) != 2 || !strings.Contains(strings.Join(anyStrs(op["tags"]), ","), "method-unknown") {
		t.Errorf("op %v", op)
	}
}

func anyStrs(v any) []string {
	var out []string
	for _, s := range v.([]any) {
		out = append(out, s.(string))
	}
	return out
}

// /api/user-profile and /api/user/profile flatten to the same name: ids must stay unique.
func TestOpenAPIUniqueOperationIDs(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "app.x.com")
	jsmin(t, "import", writeHAR(t, "1.har", []harEntry{{"GET", "https://app.x.com/a.js", "application/javascript",
		`axios.get("/api/user-profile");axios.get("/api/user/profile");`}}), "--project", "p")
	d, _ := jsmin(t, "export", "--project", "p", "--format", "openapi")
	var doc map[string]any
	json.Unmarshal([]byte(d["document"].(string)), &doc)
	ids := map[string]bool{}
	for _, item := range doc["paths"].(map[string]any) {
		for _, op := range item.(map[string]any) {
			id := op.(map[string]any)["operationId"].(string)
			if ids[id] {
				t.Errorf("duplicate operationId %s", id)
			}
			ids[id] = true
		}
	}
	if len(ids) != 2 {
		t.Errorf("want 2 operations, got %v", ids)
	}
}

// The read that triggers the reanalyze after an upgrade must already show the attrs it changed.
func TestChangedOnFirstReadAfterUpgrade(t *testing.T) {
	home := t.TempDir()
	t.Setenv("JSMIN_HOME", home)
	jsmin(t, "init", "p", "--scope", "app.x.com")
	jsmin(t, "import", writeHAR(t, "1.har", []harEntry{{"GET", "https://app.x.com/static/app.js", "application/javascript",
		`axios.post("/api/a",{x:1})`}}), "--project", "p", "--role", "anon")

	// Stand-in for a smarter analyzer: the same asset now yields another method.
	filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if b, _ := os.ReadFile(p); err == nil && !d.IsDir() && strings.Contains(string(b), "axios.post(") {
			os.WriteFile(p, []byte(strings.Replace(string(b), "axios.post(", "axios.put( ", 1)), 0o600)
		}
		return nil
	})
	old := model.AnalyzerVersion
	model.AnalyzerVersion = "test-next"
	defer func() { model.AnalyzerVersion = old }()
	c, _ := jsmin(t, "changed", "--project", "p")
	if ids(t, c)["endpoint https://app.x.com/api/a"] == nil {
		t.Fatalf("first read after upgrade must list the changed endpoint: %v", keys(ids(t, c)))
	}
	// An import right after an upgrade counts the entities that were there, not 0.
	model.AnalyzerVersion = "test-next-2"
	r, _ := jsmin(t, "import", writeHAR(t, "2.har", []harEntry{{"GET", "https://app.x.com/static/b.js", "application/javascript",
		`fetch("/api/b")`}}), "--project", "p", "--role", "anon")
	if r["entities_before"].(float64) == 0 || r["new_entities"].(float64) != 1 {
		t.Errorf("import after upgrade: before %v new %v", r["entities_before"], r["new_entities"])
	}
}

// A `?` endpoint from code and the same path observed at the one in-scope origin are one entity;
// the "only the high role called it" signal (§5) survives the merge.
func TestMergeUnknownOrigin(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "app.x.com,api.x.com")
	appJS := harEntry{"GET", "https://app.x.com/main.js", "application/javascript",
		"class W{hostServer=L.hostServer;host=this.hostServer+`/api/w`;get(){return this.http.get(this.host)}}" +
			"class V{hostServer=L.hostServer;host=this.hostServer+`/api/v`;del(){return this.http.delete(this.host)}}"}
	jsmin(t, "import", writeHAR(t, "1.har", []harEntry{appJS}), "--project", "p", "--role", "anon")
	jsmin(t, "ignore", "?/api/w", "--kind", "endpoint", "--project", "p", "--status", "seen", "--note", "checked")
	jsmin(t, "import", writeHAR(t, "2.har", []harEntry{appJS,
		{"GET", "https://app.x.com/api/w?q=1", "application/json", "{}"},
		{"DELETE", "https://app.x.com/api/v", "application/json", "{}"},
		{"DELETE", "https://api.x.com/api/v", "application/json", "{}"}}), "--project", "p", "--role", "customer")

	l, _ := jsmin(t, "list", "--project", "p", "--all")
	got := ids(t, l)
	if got["endpoint ?/api/w"] != nil || got["param ?/api/w ⟶ q"] != nil {
		t.Fatalf("?/api/w must merge into the observed one: %v", keys(got))
	}
	w := got["endpoint https://app.x.com/api/w"]
	if w == nil || w["status"] != "seen" || w["note"] != "checked" {
		t.Fatalf("merged entity keeps the triage of the ? copy: %v", w)
	}
	if !strings.Contains(fmt.Sprint(w["sources"]), "observed") || len(w["evidence"].([]any)) < 2 {
		t.Errorf("merged evidence/sources: %v %v", w["sources"], w["evidence"])
	}
	if fmt.Sprint(w["roles"]) != "[anon customer]" || fmt.Sprint(w["called_by"]) != "[customer]" {
		t.Errorf("roles %v called_by %v", w["roles"], w["called_by"])
	}
	if got["param https://app.x.com/api/w ⟶ q"] == nil {
		t.Error("param of the observed endpoint lost")
	}
	// Two in-scope origins serve /api/v: ambiguous, so the ? copy stays.
	if got["endpoint ?/api/v"] == nil {
		t.Errorf("ambiguous ?/api/v must not merge: %v", keys(got))
	}
	r, _ := jsmin(t, "roles", "--project", "p", "--high", "customer", "--low", "anon")
	if ids(t, r)["endpoint https://app.x.com/api/w"] == nil {
		t.Errorf("called only as customer must stay in role diff: %v", keys(ids(t, r)))
	}
}

// No in-scope origin (code from a folder, endpoints all "?"): a spec without servers[0] is one
// atz refuses whole, so export fails and says --base. Body media type follows the app's.
func TestOpenAPINeedsBaseAndBodyType(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "app.x.com")
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.js"), []byte(`$.ajax({url:"/SV/Save",type:"POST",data:{a:1}});`+
		`$.ajax({url:"/SV/Json",type:"POST",contentType:"application/json",data:JSON.stringify({b:1})});`), 0o600)
	jsmin(t, "import", dir, "--project", "p")
	var out, errb bytes.Buffer
	if code := run([]string{"export", "--project", "p", "--format", "openapi", "--json"}, &out, &errb); code != exitPartial || !strings.Contains(out.String(), "--base") {
		t.Fatalf("export without a base: exit %d %s", code, out.String())
	}
	d, _ := jsmin(t, "export", "--project", "p", "--format", "openapi", "--base", "https://app.x.com/")
	var doc map[string]any
	json.Unmarshal([]byte(d["document"].(string)), &doc)
	if s := doc["servers"].([]any)[0].(map[string]any)["url"]; s != "https://app.x.com" {
		t.Errorf("servers %v", s)
	}
	for p, want := range map[string]string{"/SV/Save": "application/x-www-form-urlencoded", "/SV/Json": "application/json"} {
		item, _ := doc["paths"].(map[string]any)[p].(map[string]any)
		op, _ := item["post"].(map[string]any)
		rb, _ := op["requestBody"].(map[string]any)
		content, _ := rb["content"].(map[string]any)
		if content[want] == nil || len(content) != 1 {
			t.Errorf("%s requestBody %v, want %s", p, rb, want)
		}
	}
}

// §10 "thừa còn hơn thiếu": a weak candidate is kept but hidden; --all shows it with its reason.
// A weak constant that a strong rule folded into a full URL in another file is a copy: dropped.
func TestWeakHidden(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "app.x.com")
	jsmin(t, "import", writeHAR(t, "1.har", []harEntry{
		{"GET", "https://app.x.com/consts.js", "application/javascript", `const P={LOGIN:"api/auth/login",OLD:"api/legacy/export"};`},
		{"GET", "https://app.x.com/main.js", "application/javascript", `const og="identity/",sg={LOGIN:"api/auth/login"};fetch(og+sg.LOGIN,{method:"POST"});`},
		{"GET", "https://app.x.com/a.js", "application/javascript", `fetch("/api/a/b",{method:"PUT"})`},
		{"GET", "https://app.x.com/b.js", "application/javascript", `const q="api/a/b";`},
	}), "--project", "p", "--role", "anon")
	l, _ := jsmin(t, "list", "--project", "p")
	if got := ids(t, l); got["endpoint https://app.x.com/api/legacy/export"] != nil || got["endpoint https://app.x.com/identity/api/auth/login"] == nil {
		t.Fatalf("default view: weak hidden, strong shown: %v", keys(got))
	}
	a, _ := jsmin(t, "list", "--project", "p", "--all")
	all := ids(t, a)
	w := all["endpoint https://app.x.com/api/legacy/export"]
	if w == nil || fmt.Sprint(w["sources"]) != "[weak]" || w["observations"].(map[string]any)["weak"] == nil {
		t.Fatalf("--all shows the weak candidate with its reason: %v", keys(all))
	}
	if all["endpoint https://app.x.com/api/auth/login"] != nil {
		t.Error("weak fragment of a folded strong URL must be dropped")
	}
	if ab := all["endpoint https://app.x.com/api/a/b"]; ab == nil || ab["confidence"].(float64) > 0.7+1e-9 {
		t.Errorf("a weak copy is not an independent source: %v", ab)
	}
	n, _ := jsmin(t, "new", "--project", "p")
	if ids(t, n)["endpoint https://app.x.com/api/legacy/export"] != nil {
		t.Error("new: weak hidden by default")
	}
}

// graphql_op: the same operation from code and from a request the app sent is one entity.
func TestGraphQLOpEntity(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "app.x.com")
	har := map[string]any{"log": map[string]any{"entries": []any{
		map[string]any{"startedDateTime": "2026-12-01T10:00:00.000Z",
			"request":  map[string]any{"method": "GET", "url": "https://app.x.com/main.js", "headers": []any{}},
			"response": map[string]any{"status": 200, "content": map[string]any{"mimeType": "application/javascript", "text": `const M="mutation DeleteUser($id:ID!){deleteUser(id:$id){ok}}";`}}},
		map[string]any{"startedDateTime": "2026-12-01T10:00:01.000Z",
			"request": map[string]any{"method": "POST", "url": "https://app.x.com/graphql",
				"headers":  []any{map[string]any{"name": "Content-Type", "value": "application/json"}},
				"postData": map[string]any{"mimeType": "application/json", "text": `{"query":"mutation DeleteUser($id: ID!) { deleteUser(id: $id) { ok } }"}`}},
			"response": map[string]any{"status": 200, "content": map[string]any{"mimeType": "application/json", "text": `{"data":{}}`}}},
	}}}
	b, _ := json.Marshal(har)
	hp := filepath.Join(t.TempDir(), "g.har")
	os.WriteFile(hp, b, 0o600)
	jsmin(t, "import", hp, "--project", "p", "--role", "admin")
	l, _ := jsmin(t, "list", "--project", "p", "--kind", "graphql_op")
	got := ids(t, l)
	e := got["graphql_op mutation DeleteUser"]
	if len(got) != 1 || e == nil || fmt.Sprint(e["sources"]) != "[graphql observed]" || fmt.Sprint(e["called_by"]) != "[admin]" {
		t.Fatalf("one entity from code and traffic: %v %v", keys(got), e)
	}
}
