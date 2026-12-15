package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jsmin/internal/store"
)

const secretVal = "AKIAIOSFODNN7EXAMPLE"

// P3 gate: no tool result exceeds the byte cap. Since 2026-12-14 (§10) values are raw: every
// tool shows a secret where it occurs, and search finds matches inside it.
func TestMCPCapAndRaw(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "app.x.com")
	var js strings.Builder
	for i := 0; i < 600; i++ { // far more than one result can hold
		fmt.Fprintf(&js, "fetch(\"/api/admin/section-%03d/%s\",{method:\"DELETE\"});\n", i, strings.Repeat("very-long-segment-", 4))
	}
	for i := 0; i < 5; i++ { // more occurrences than the evidence cap (3)
		fmt.Fprintf(&js, "const k%d=\"%s\";\n", i, secretVal)
	}
	jsmin(t, "import", writeHAR(t, "a.har", []harEntry{{"GET", "https://app.x.com/app.js", "application/javascript", js.String()},
		// the same value in another asset: evidence offsets of app.js mean nothing here
		{"GET", "https://app.x.com/cfg.json", "application/json", `{"pad":"` + strings.Repeat("x", 90) + `","key":"` + secretVal + `"}`}}),
		"--project", "p", "--role", "admin")
	st, err := store.Open("p")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	es, _ := st.Entities()
	var secretID, asset string
	for _, e := range es {
		if e.Kind == "secret" {
			secretID, asset = e.Identity, e.Evidence[0].Asset
		}
	}
	if secretID == "" {
		t.Fatal("no secret found")
	}
	var cfg string
	as, _ := st.Assets()
	for _, a := range as {
		switch {
		case strings.HasSuffix(a.URL, "cfg.json"):
			cfg = a.Hash
		case strings.HasSuffix(a.URL, "app.js"):
			asset = a.Hash
		}
	}
	if cfg == "" {
		t.Fatal("cfg.json not stored")
	}

	calls := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	}
	call := func(id int, name string, args map[string]any) string {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		return string(b)
	}
	toolCalls := []string{
		call(10, "summary", nil),
		call(11, "list_entities", map[string]any{"limit": 100, "all": true}),
		call(12, "list_entities", map[string]any{"kind": "secret"}),
		call(13, "get_entity", map[string]any{"kind": "secret", "identity": secretID}),
		call(14, "get_slice", map[string]any{"asset": asset, "offset": 0, "length": 999999}),
		call(15, "get_slice", map[string]any{"asset": asset, "offset": len(js.String()) - 200, "length": 2048}),
		call(16, "get_slice", map[string]any{"asset": asset, "offset": strings.LastIndex(js.String(), secretVal) + 5, "length": 2048}), // starts inside a value
		call(17, "whats_new", map[string]any{"limit": 100}),
		call(18, "role_diff", map[string]any{"high": "admin", "low": "anon", "limit": 100}),
		call(19, "nope", nil),
		call(21, "search_asset", map[string]any{"pattern": "section-0[0-9][0-9]", "limit": 50, "context": 400}),
		call(22, "search_asset", map[string]any{"pattern": "AKIA"}),
		call(23, "search_asset", map[string]any{"pattern": `const k\d=`, "context": 400}),
		call(24, "search_asset", map[string]any{"pattern": "AKIAIOSF[A-Z]"}),
		call(25, "search_asset", map[string]any{"pattern": "("}),
		call(26, "get_slice", map[string]any{"asset": cfg, "offset": 0, "length": 2048}),
		call(27, "search_asset", map[string]any{"pattern": `"key"`, "asset": cfg}),
	}
	in := strings.Join(append(calls, toolCalls...), "\n")
	var out bytes.Buffer
	if err := serveMCP("p", strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}

	resp := map[float64]map[string]any{}
	sc := bufio.NewScanner(&out)
	sc.Buffer(nil, 1<<22)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("bad line %q", sc.Text())
		}
		resp[m["id"].(float64)] = m
	}
	if len(resp) != 2+len(toolCalls) {
		t.Fatalf("got %d responses (notifications must get none)", len(resp))
	}
	tools := resp[2]["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 7 {
		t.Errorf("tools: %d", len(tools))
	}
	text := func(id float64) (string, bool) {
		r := resp[id]["result"].(map[string]any)
		return r["content"].([]any)[0].(map[string]any)["text"].(string), r["isError"] == true
	}
	ids := []float64{10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 21, 22, 23, 24, 25, 26, 27}
	for _, id := range ids {
		s, isErr := text(id)
		if len(s) > mcpMaxResult {
			t.Errorf("call %v returned %d bytes > cap", id, len(s))
		}
		if isErr != (id == 19 || id == 25) {
			t.Errorf("call %v isError=%v: %.200s", id, isErr, s)
		}
	}
	if s, _ := text(11); !strings.Contains(s, "next_offset") {
		t.Error("a list larger than the cap must page")
	}
	if s, _ := text(21); !strings.Contains(s, "next_offset") {
		t.Error("search with many matches must page")
	}
	for _, id := range []float64{13, 15, 22, 23, 24, 26, 27} {
		if s, _ := text(id); !strings.Contains(s, secretVal) {
			t.Errorf("call %v: the raw value must be shown: %.300s", id, s)
		}
	}
	if s, _ := text(16); !strings.Contains(s, secretVal[5:]) || strings.Contains(s, "*") {
		t.Errorf("slice starting inside a value is raw: %.300s", s)
	}
}

// One server for every project (registered once in the user-wide config).
func TestMCPMultiProject(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "a", "--scope", "x.com")
	jsmin(t, "init", "b", "--scope", "y.com")
	in := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"summary","arguments":{}}}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_entities","arguments":{}}}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"summary","arguments":{"project":"b"}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"summary","arguments":{"project":"../a"}}}`
	var out bytes.Buffer
	if err := serveMCP("", strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	want := []struct {
		err  bool
		text string
	}{{false, `\"projects\":[\"a\",\"b\"]`}, {true, "project is required"}, {false, `\"project\":\"b\"`}, {true, "project name must match"}}
	for i, w := range want {
		if strings.Contains(lines[i], `"isError":true`) != w.err || !strings.Contains(lines[i], w.text) {
			t.Errorf("call %d: %s", i+1, lines[i])
		}
	}
}

// A secret inside another entity's code (an endpoint called with a key header) is shown raw
// wherever that entity is shown: MCP get_entity, list --json, ledger commands (§10).
func TestSecretShownRaw(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "app.x.com")
	const key = "AKIAIOSFODNN7EXAMPLE"
	js := "const k0=\"" + key + "\";\n" + `fetch("/api/v1/data",{method:"POST",headers:{"X-Key":"` + key + `"}});`
	const qkey = "k3yV4lue9Q" // only ever in a URL query: jsmin must learn it is a secret
	js += "\n" + `fetch("https://app.x.com/api/v1/data?apikey=` + qkey + `");`
	jsmin(t, "import", writeHAR(t, "a.har", []harEntry{{"GET", "https://app.x.com/app.js", "application/javascript", js}}),
		"--project", "p", "--role", "user")

	in := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_entity","arguments":{"kind":"endpoint","identity":"https://app.x.com/api/v1/data"}}}` + "\n"
	var mcp strings.Builder
	serveMCP("p", strings.NewReader(in), &mcp)
	if !strings.Contains(mcp.String(), "X-Key") {
		t.Fatalf("get_entity should return the endpoint's evidence: %.300s", mcp.String())
	}
	for name, got := range map[string]string{"get_entity": mcp.String(), "list": cli(t, "list"), "new": cli(t, "new")} {
		for _, v := range []string{key, qkey} {
			if !strings.Contains(got, v) {
				t.Errorf("%s: %s not shown raw", name, v)
			}
		}
	}
	rep, _ := jsmin(t, "report", "--project", "p", "--out", filepath.Join(t.TempDir(), "r.html"))
	if h, _ := os.ReadFile(rep["path"].(string)); !strings.Contains(string(h), key) {
		t.Error("report must show the secret value")
	}
}

func cli(t *testing.T, args ...string) string {
	var b strings.Builder
	run(append(args, "--project", "p", "--json"), &b, &b)
	return b.String()
}
