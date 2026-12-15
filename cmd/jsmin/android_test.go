package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func copyAPKs(t *testing.T) string {
	dir := t.TempDir()
	for _, f := range []string{"sample.apk", "split_config.arm64_v8a.apk"} {
		b, err := os.ReadFile(filepath.Join("../../testdata/android", f))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, f), b, 0o600)
	}
	return filepath.Join(dir, "sample.apk")
}

func importAPK(t *testing.T, apk string, extra ...string) (map[string]any, int) {
	var out, errb bytes.Buffer
	code := run(append([]string{"import", apk, "--project", "p", "--role", "user", "--json"}, extra...), &out, &errb)
	var env map[string]any
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("%v: %s %s", err, out.String(), errb.String())
	}
	return env["data"].(map[string]any), code
}

func TestAndroidWithoutJadx(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "api.acme-mobile.com")
	r, code := importAPK(t, copyAPKs(t), "--jadx", filepath.Join(t.TempDir(), "nope"))
	partial := strings.Join(anyStrs(r["partial"]), "\n")
	if code != exitPartial || !strings.Contains(partial, "Java/Kotlin code not analyzed") || !strings.Contains(partial, "Hermes") {
		t.Fatalf("missing jadx and the Hermes split must be reported as partial (exit 2): code=%d %q", code, partial)
	}
	l, _ := jsmin(t, "list", "--project", "p", "--all")
	got := ids(t, l)
	for _, want := range []string{"endpoint ?/api/rn/profile", "endpoint ?/api/cordova/notes", "endpoint https://api.acme-mobile.com/v3/feed"} {
		if got[want] == nil {
			t.Errorf("missing %s; have %v", want, keys(got))
		}
	}
	if e := got["endpoint ?/api/rn/profile"]; e != nil && strings.Join(anyStrs(e["sectors"]), ",") != "android" {
		t.Errorf("sector %v", e["sectors"])
	}
}

func TestAndroidWithJadx(t *testing.T) {
	if os.Getenv("JSMIN_JADX") == "" {
		t.Skip("set JSMIN_JADX to a jadx(-gui) folder to run")
	}
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "api.acme-mobile.com")
	r, _ := importAPK(t, copyAPKs(t))
	for _, p := range anyStrs(r["partial"]) {
		if !strings.Contains(p, "Hermes") {
			t.Errorf("unexpected partial: %s", p)
		}
	}
	l, _ := jsmin(t, "list", "--project", "p", "--all")
	got := ids(t, l)
	for id, method := range map[string]string{
		"endpoint ?/api/v2/admin/users/{}/role": "POST", "endpoint ?/api/v2/admin/export": "GET", "endpoint ?/api/v2/admin/users/{}": "DELETE",
	} {
		e := got[id]
		if e == nil {
			t.Errorf("missing %s; have %v", id, keys(got))
			continue
		}
		if ms := anyStrs(e["attrs"].(map[string]any)["methods"]); len(ms) != 1 || ms[0] != method {
			t.Errorf("%s methods %v", id, ms)
		}
	}
	if got["param ?/api/v2/admin/export ⟶ format"] == nil || got["host staging-api.acme-mobile.com"] == nil {
		t.Errorf("params/host: %v", keys(got))
	}
	raw, _ := json.Marshal(l)
	if !bytes.Contains(raw, []byte("AKIAIOSFODNN7EXAMPLE")) {
		t.Error("secret value not shown raw in list (§10: no masking)")
	}
	nsec := 0
	for k := range got {
		if strings.HasPrefix(k, "secret ") {
			nsec++
		}
	}
	if nsec != 1 {
		t.Errorf("secrets %d", nsec)
	}
}

func TestMaskScanImport(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	jsmin(t, "init", "p", "--scope", "api.acme.com")
	p := filepath.Join(t.TempDir(), "scan.json")
	os.WriteFile(p, []byte(`{"schema_version":"1","command":"scan","ok":true,"data":{"manifest":{"package":"com.acme"},"endpoints":["api.acme.com","staging.acme.com"],"framework":{"kind":"java","coverage":"supported"}}}`), 0o600)
	jsmin(t, "import", p, "--project", "p")
	l, _ := jsmin(t, "list", "--project", "p", "--all", "--kind", "host")
	if got := ids(t, l); got["host api.acme.com"] == nil || got["host staging.acme.com"] == nil {
		t.Fatalf("%v", keys(got))
	}
}
