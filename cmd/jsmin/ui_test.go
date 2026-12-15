package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"jsmin/internal/store"
)

// uiDo sends one request to the dashboard handler the way the page does (our Host and Origin).
func uiDo(t *testing.T, u *uiServer, method, path string, body any, hdr map[string]string) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	r := httptest.NewRequest(method, path, rd)
	r.Host = u.addr
	if method != http.MethodGet {
		r.Header.Set("Origin", "http://"+u.addr)
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		if v == "" {
			r.Header.Del(k)
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	u.ServeHTTP(w, r)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func uiProjectWithData(t *testing.T) *uiServer {
	t.Helper()
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "app.x.com")
	jsmin(t, "import", writeHAR(t, "a.har", []harEntry{{"GET", "https://app.x.com/app.js", "application/javascript",
		`axios.post("/api/users?name="+a+"&role="+b);fetch("/api/admin/export?fmt=csv",{method:"DELETE"})`}}), "--project", "p", "--role", "admin")
	return newUIServer("7811")
}

// The gate: no token, so Host, Origin and JSON are what keep other pages and rebinding out.
func TestUIGate(t *testing.T) {
	u := uiProjectWithData(t)
	r := httptest.NewRequest("GET", "/api/projects", nil)
	r.Host = "evil.example:7811" // DNS rebinding: a page on evil.example resolved to 127.0.0.1
	w := httptest.NewRecorder()
	u.ServeHTTP(w, r)
	if w.Code != http.StatusMisdirectedRequest {
		t.Errorf("foreign Host: %d", w.Code)
	}
	r = httptest.NewRequest("GET", "/", nil)
	r.Host = "localhost:7811"
	w = httptest.NewRecorder()
	u.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self'") || !strings.Contains(w.Body.String(), "app.js") {
		t.Errorf("page: %d csp %q", w.Code, w.Header().Get("Content-Security-Policy"))
	}
	body := map[string]any{"items": []any{map[string]string{"kind": "endpoint", "identity": "https://app.x.com/api/users"}}, "status": "ignored"}
	if c, _ := uiDo(t, u, "POST", "/api/p/p/triage", body, map[string]string{"Origin": ""}); c != http.StatusForbidden {
		t.Errorf("write without Origin: %d", c)
	}
	if c, _ := uiDo(t, u, "POST", "/api/p/p/triage", body, map[string]string{"Origin": "http://evil.example"}); c != http.StatusForbidden {
		t.Errorf("write from another page: %d", c)
	}
	if c, _ := uiDo(t, u, "POST", "/api/p/p/triage", body, map[string]string{"Content-Type": "text/plain"}); c != http.StatusUnsupportedMediaType {
		t.Errorf("form-style write (no preflight): %d", c)
	}
	if c, _ := uiDo(t, u, "POST", "/api/p/p/upload?file=a.har", []byte("x"), map[string]string{"Content-Type": "text/plain"}); c != http.StatusUnsupportedMediaType {
		t.Errorf("upload without the marker header: %d", c)
	}
	if c, out := uiDo(t, u, "POST", "/api/p/p/triage", body, nil); c != 200 || out["updated"].(float64) != 1 {
		t.Errorf("good write: %d %v", c, out)
	}
}

// The server only receives: no HTTP client lives in ui.go (invariant #1, CLAUDE.md §10).
func TestUINoOutboundClient(t *testing.T) {
	src, err := os.ReadFile("ui.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"http.Client", "http.Get(", "http.Post", "http.Head(", "NewRequest", "DefaultClient", "DefaultTransport", "net.Dial"} {
		if bytes.Contains(src, []byte(bad)) {
			t.Errorf("ui.go uses %s", bad)
		}
	}
}

func TestUITriageNoteAndHistory(t *testing.T) {
	u := uiProjectWithData(t)
	id := map[string]string{"kind": "endpoint", "identity": "https://app.x.com/api/users"}
	uiDo(t, u, "POST", "/api/p/p/triage", map[string]any{"items": []any{id}, "status": "seen", "note": "checked in atz"}, nil)
	uiDo(t, u, "POST", "/api/p/p/triage", map[string]any{"items": []any{id}, "status": "ignored"}, nil)
	c, out := uiDo(t, u, "GET", "/api/p/p/entity?kind=endpoint&identity="+id["identity"], nil, nil)
	if c != 200 {
		t.Fatalf("entity: %d %v", c, out)
	}
	e := out["entity"].(map[string]any)
	if e["status"] != "ignored" || e["note"] != "checked in atz" {
		t.Errorf("status alone must keep the note: %v %v", e["status"], e["note"])
	}
	if len(out["params"].([]any)) != 2 || len(out["evidence"].([]any)) == 0 {
		t.Errorf("params %v evidence %d", out["params"], len(out["evidence"].([]any)))
	}
	if c, _ := uiDo(t, u, "POST", "/api/p/p/triage", map[string]any{"items": []any{id, id}, "status": "seen", "note": "x"}, nil); c != 400 {
		t.Errorf("one note for several items must be refused: %d", c)
	}

	// attrs change in a later import: history has both, data shows the import and roles
	jsmin(t, "import", writeHAR(t, "b.har", []harEntry{{"GET", "https://app.x.com/app2.js", "application/javascript", `axios.put("/api/users",{})`}}), "--project", "p", "--role", "anon")
	_, out = uiDo(t, u, "GET", "/api/p/p/entity?kind=endpoint&identity="+id["identity"], nil, nil)
	if h := out["history"].([]any); len(h) != 2 {
		t.Errorf("history %v", h)
	}
	_, d := uiDo(t, u, "GET", "/api/p/p/data", nil, nil)
	ims := d["imports"].([]any)
	if len(ims) != 2 || ims[0].(map[string]any)["changed"].(float64) < 1 || ims[1].(map[string]any)["new_entities"].(float64) < 1 {
		t.Errorf("imports %v", ims)
	}
	if info, _ := ims[0].(map[string]any)["info"].(map[string]any); info["role"] != "anon" {
		t.Errorf("import info keeps the role: %v", ims[0])
	}
	if rs := d["roles"].([]any); len(rs) != 2 {
		t.Errorf("roles %v", rs)
	}
}

func TestUIScopePreviewApply(t *testing.T) {
	u := uiProjectWithData(t)
	c, out := uiDo(t, u, "POST", "/api/p/p/scope", map[string]any{"hosts": []string{"other.x.com"}, "apply": false}, nil)
	// app.x.com leaves scope: its relative paths no longer resolve to it, so they get new identities
	if c != 200 || out["leave_scope"].(float64)+out["new_identity"].(float64) < 1 || out["applied"] != false {
		t.Fatalf("preview %d %v", c, out)
	}
	st, _ := store.Open("p")
	if strings.Join(st.Scope, ",") != "app.x.com" {
		t.Errorf("preview changed the scope: %v", st.Scope)
	}
	st.Close()
	if c, _ := uiDo(t, u, "POST", "/api/p/p/scope", map[string]any{"hosts": []string{}, "apply": true}, nil); c != 400 {
		t.Errorf("empty scope accepted: %d", c)
	}
	uiDo(t, u, "POST", "/api/p/p/scope", map[string]any{"hosts": []string{"app.x.com", "api.x.com"}, "apply": true}, nil)
	st, _ = store.Open("p")
	defer st.Close()
	if strings.Join(st.Scope, ",") != "app.x.com,api.x.com" {
		t.Errorf("scope after apply: %v", st.Scope)
	}
}

func TestUIExportSelected(t *testing.T) {
	u := uiProjectWithData(t)
	c, out := uiDo(t, u, "POST", "/api/p/p/export", map[string]any{"format": "params", "which": "selected", "identities": []string{"https://app.x.com/api/users"}}, nil)
	if c != 200 {
		t.Fatalf("%d %v", c, out)
	}
	if got := strings.Fields(out["content"].(string)); strings.Join(got, ",") != "name,role" {
		t.Errorf("selected endpoint's params: %v", got)
	}
	_, out = uiDo(t, u, "POST", "/api/p/p/export", map[string]any{"format": "openapi", "which": "all"}, nil)
	if !strings.Contains(out["content"].(string), "/api/admin/export") || out["filename"] != "p-openapi.json" {
		t.Errorf("openapi %v", out["filename"])
	}
	if c, _ := uiDo(t, u, "POST", "/api/p/p/export", map[string]any{"format": "openapi", "which": "role"}, nil); c != 400 {
		t.Errorf("role export without roles: %d", c)
	}
}

func TestUIAnalysisFiles(t *testing.T) {
	u := uiProjectWithData(t)
	dir := analysisDir("p")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "2026-12-15-js-analyze.md"), []byte("### [1] endpoint https://app.x.com/api/users\nbody"), 0o600)
	os.WriteFile(filepath.Join(dir, "bfla.json"), []byte("{}"), 0o600)
	_, out := uiDo(t, u, "GET", "/api/p/p/analysis", nil, nil)
	if fs := out["files"].([]any); len(fs) != 1 || len(out["other"].([]any)) != 1 {
		t.Errorf("list %v", out)
	}
	if c, out := uiDo(t, u, "GET", "/api/p/p/analysis/2026-12-15-js-analyze.md", nil, nil); c != 200 || !strings.Contains(out["text"].(string), "[1] endpoint") {
		t.Errorf("read %d %v", c, out)
	}
	for _, bad := range []string{"..%2Fjsmin.db", "..%2F..%2Fp%2Fanalysis%2F2026-12-15-js-analyze.md", "bfla.json", ".hidden.md"} {
		if c, _ := uiDo(t, u, "GET", "/api/p/p/analysis/"+bad, nil, nil); c == 200 {
			t.Errorf("%s served", bad)
		}
	}
	if c, _ := uiDo(t, u, "GET", "/api/p/..%2F..%2Fx/analysis", nil, nil); c != 404 {
		t.Errorf("project name as a path: %d", c)
	}
}

func waitJob(t *testing.T, u *uiServer, project string) uiJob {
	t.Helper()
	for i := 0; i < 400; i++ {
		u.mu.Lock()
		j := *u.jobs[project]
		u.mu.Unlock()
		if !j.Running {
			return j
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("job did not end")
	return uiJob{}
}

func TestUIUploadAndOneJob(t *testing.T) {
	u := uiProjectWithData(t)
	up := map[string]string{"X-Jsmin-Upload": "1", "Content-Type": "application/octet-stream"}
	if c, _ := uiDo(t, u, "POST", "/api/p/p/upload?file=run.exe", []byte("MZ"), up); c != 400 {
		t.Errorf("an .exe upload: %d", c)
	}
	har, _ := os.ReadFile(writeHAR(t, "c.har", []harEntry{{"GET", "https://app.x.com/c.js", "application/javascript", `fetch("/api/uploaded")`}}))
	c, out := uiDo(t, u, "POST", "/api/p/p/upload?file=c.har&role=customer", har, up)
	if c != 200 || out["kind"] != "import" {
		t.Fatalf("upload %d %v", c, out)
	}
	j := waitJob(t, u, "p")
	if j.Error != "" || j.Result.(importReport).NewEntities < 1 {
		t.Errorf("upload import: %+v", j)
	}
	st, _ := store.Open("p")
	ims, _ := st.Imports()
	st.Close()
	if !strings.Contains(string(ims[0].Info), `"upload":"c.har"`) {
		t.Errorf("upload keeps the dropped name: %s", ims[0].Info)
	}
	if false {
		t.Errorf("upload import: %+v", j)
	}
	if m, _ := filepath.Glob(filepath.Join(os.TempDir(), "jsmin-upload-*", "upload.har")); len(m) != 0 {
		t.Errorf("uploaded copy left behind: %v", m)
	}

	// One write job per project; the second waits for the first.
	release := make(chan struct{})
	if _, err := u.start("p", "test", "Holding", false, func(*uiJob, <-chan struct{}) (any, error) { <-release; return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if c, _ := uiDo(t, u, "POST", "/api/p/p/import", map[string]any{"path": t.TempDir()}, nil); c != http.StatusConflict {
		t.Errorf("second job on the same project: %d", c)
	}
	if c, _ := uiDo(t, u, "POST", "/api/p/p/scope", map[string]any{"hosts": []string{"x.com"}, "apply": true}, nil); c != http.StatusConflict {
		t.Errorf("scope change during a job: %d", c)
	}
	if c, _ := uiDo(t, u, "POST", "/api/jobs/stop", map[string]any{"project": "p"}, nil); c != 400 {
		t.Errorf("stopping a job that cannot stop: %d", c)
	}
	close(release)
	waitJob(t, u, "p")
}

// Stop from the dashboard ends fetch after the file in hand, and says so.
func TestFetchStop(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.Write([]byte(`fetch("/api/x")`))
	}))
	defer srv.Close()
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "127.0.0.1")
	jsmin(t, "import", writeHAR(t, "a.har", []harEntry{{"GET", srv.URL + "/app.js", "application/javascript",
		`import("./a.js");import("./b.js");import("./c.js");import("./d.js")`}}), "--project", "p")
	st, err := store.Open("p")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	stop := make(chan struct{})
	var seen [][2]int
	rep, err := fetchCmd(st, "fetch", "", false, 0, 200, stop, func(done, planned int) {
		seen = append(seen, [2]int{done, planned})
		if done == 1 {
			close(stop)
		}
	}, io.Discard, true)
	if err != nil {
		t.Fatal(err)
	}
	if hits != 1 || len(seen) != 1 || seen[0] != [2]int{1, 4} {
		t.Errorf("hits %d progress %v", hits, seen)
	}
	if !strings.Contains(strings.Join(rep.Partial, ";"), "stopped after 1") {
		t.Errorf("partial %v", rep.Partial)
	}
}

// A browser path that does not exist fails before an import is opened (no empty "Record" import).
func TestRecordBadChromeNoImport(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "app.x.com")
	st, err := store.Open("p")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := recordSession(st, "anon", "", filepath.Join(t.TempDir(), "no-chrome.exe"), nil, nil, io.Discard, true); err == nil {
		t.Fatal("record with a missing browser must fail")
	}
	if ims, _ := st.Imports(); len(ims) != 0 {
		t.Errorf("imports left behind: %v", ims)
	}
}

// Delete needs the typed name, is refused while a job runs, and removes the whole folder.
func TestUIDeleteProject(t *testing.T) {
	u := uiProjectWithData(t)
	jsmin(t, "init", "q", "--scope", "q.x.com")
	dir := filepath.Join(store.Home(), "projects", "p")
	if c, _ := uiDo(t, u, "POST", "/api/p/p/delete", map[string]any{"confirm": "P"}, nil); c != 400 {
		t.Errorf("wrong confirmation: %d", c)
	}
	if c, _ := uiDo(t, u, "POST", "/api/p/p/delete", map[string]any{"confirm": "p"}, map[string]string{"Origin": "http://evil.example"}); c != http.StatusForbidden {
		t.Errorf("delete from another page: %d", c)
	}
	release := make(chan struct{})
	u.start("p", "test", "Holding", false, func(*uiJob, <-chan struct{}) (any, error) { <-release; return nil, nil })
	if c, _ := uiDo(t, u, "POST", "/api/p/p/delete", map[string]any{"confirm": "p"}, nil); c != http.StatusConflict {
		t.Errorf("delete during a job: %d", c)
	}
	close(release)
	waitJob(t, u, "p")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("refused deletes must leave the project: %v", err)
	}
	if c, out := uiDo(t, u, "POST", "/api/p/p/delete", map[string]any{"confirm": "p"}, nil); c != 200 || out["deleted"] != "p" {
		t.Fatalf("delete: %d %v", c, out)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("folder still there: %v", err)
	}
	ds, _ := os.ReadDir(filepath.Dir(dir))
	if len(ds) != 1 || ds[0].Name() != "q" {
		t.Errorf("left in projects/: %v", ds)
	}
	if c, _ := uiDo(t, u, "POST", "/api/p/p/delete", map[string]any{"confirm": "p"}, nil); c != 404 {
		t.Errorf("deleting twice: %d", c)
	}
	// a half-deleted folder is not listed as a project
	left := filepath.Join(filepath.Dir(dir), ".deleted-p-1")
	os.MkdirAll(left, 0o700)
	os.WriteFile(filepath.Join(left, "jsmin.db"), nil, 0o600)
	if _, out := uiDo(t, u, "GET", "/api/projects", nil, nil); len(out["projects"].([]any)) != 1 {
		t.Errorf("projects %v", out["projects"])
	}
}

// A folder that holds an open file cannot be renamed on Windows: Delete then touches nothing.
func TestDeleteInUse(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "x.com")
	note := filepath.Join(analysisDir("p"), "notes.md") // a file that a half-done delete would lose
	os.MkdirAll(filepath.Dir(note), 0o700)
	os.WriteFile(note, []byte("x"), 0o600)
	st, err := store.Open("p") // holds jsmin.db open, as the MCP server or a CLI run would
	if err != nil {
		t.Fatal(err)
	}
	err = store.Delete("p")
	st.Close()
	if err == nil {
		t.Skip("this OS renames folders with open files; nothing to check")
	}
	if _, err := os.Stat(note); err != nil {
		t.Errorf("a refused delete removed files: %v", err)
	}
	if !strings.Contains(err.Error(), "in use") {
		t.Errorf("error should say why: %v", err)
	}
	if err := store.Delete("p"); err != nil {
		t.Errorf("delete once closed: %v", err)
	}
}

// While a recording runs, its sightings are stored but not yet analysed: the overview keeps the
// previous "last import that brought something new" instead of an import with nothing to show yet.
func TestUILastNewWhileRecording(t *testing.T) {
	u := uiProjectWithData(t)
	_, before := uiDo(t, u, "GET", "/api/p/p/data", nil, nil)
	time.Sleep(1100 * time.Millisecond) // imports and jobs are timed in whole seconds
	stored, release := make(chan struct{}), make(chan struct{})
	u.start("p", "record", "Recording as x", true, func(*uiJob, <-chan struct{}) (any, error) {
		st, err := store.Open("p")
		if err != nil {
			return nil, err
		}
		defer st.Close()
		imp, _ := st.BeginImport("record", "x")
		st.PutAsset(store.Asset{Hash: strings.Repeat("ab", 32), Size: 1, Kind: "js", HasBody: true}, []byte("x"))
		st.AddSighting(store.Sighting{Asset: strings.Repeat("ab", 32), Role: "x", URL: "https://app.x.com/b.js", ImportID: imp, Session: "s"})
		close(stored)
		<-release
		return nil, nil
	})
	<-stored
	_, during := uiDo(t, u, "GET", "/api/p/p/data", nil, nil)
	close(release)
	waitJob(t, u, "p")
	_, after := uiDo(t, u, "GET", "/api/p/p/data", nil, nil)
	if during["last_new_import"] != before["last_new_import"] {
		t.Errorf("during a recording last_new_import moved: %v -> %v", before["last_new_import"], during["last_new_import"])
	}
	if after["last_new_import"] == before["last_new_import"] {
		t.Errorf("after the recording ends its import should count: %v", after["last_new_import"])
	}
}
