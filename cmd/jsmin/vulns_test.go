package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jsmin/internal/store"
)

// `jsmin vulns`: plan sends nothing, --yes asks once per package version (cached across runs),
// a failed lookup is partial and stays unchecked, results show on the lib entity and in the report.
func TestVulns(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	var asked []string
	fail := ""
	old := osvLookup
	defer func() { osvLookup = old }()
	osvLookup = func(eco, pkg, version string) ([]store.Vuln, error) {
		asked = append(asked, pkg+"@"+version)
		if pkg == fail {
			return nil, errors.New("down")
		}
		if pkg == "jquery" {
			return []store.Vuln{{ID: "GHSA-test-low", Severity: "LOW"}, {ID: "GHSA-test-high", Aliases: []string{"CVE-2020-0001"}, Severity: "HIGH", Summary: "XSS"}}, nil
		}
		return nil, nil
	}
	jsmin(t, "init", "p", "--scope", "app.x.com")
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.js"), []byte(`/*! jQuery v1.12.4 | (c) jQuery Foundation */ var a=1;`), 0o600)
	os.WriteFile(filepath.Join(dir, "b.js"), []byte(`x.setAttribute("ng-version","17.3.0"); /** @license React */ var r=1; e.FA "6.5.1"`), 0o600)
	jsmin(t, "import", dir, "--project", "p")

	if code := run([]string{"vulns", "--project", "p"}, &bytes.Buffer{}, &bytes.Buffer{}); code != exitPartial || len(asked) != 0 {
		t.Fatalf("without --plan/--yes: refused, nothing asked (%d, %v)", code, asked)
	}
	d, code := jsmin(t, "vulns", "--project", "p", "--plan")
	if fmt.Sprint(d["lookups"]) == "" || len(d["lookups"].([]any)) != 2 || len(asked) != 0 || code != exitReview {
		t.Fatalf("plan lists jquery + @angular/core, asks nothing: %v %v %d", d["lookups"], asked, code)
	}
	if s := fmt.Sprint(d["skipped"]); !strings.Contains(s, "react") || !strings.Contains(s, "fontawesome") {
		t.Errorf("no version / no npm name are skipped: %s", s)
	}

	fail = "@angular/core"
	_, code = jsmin(t, "vulns", "--project", "p", "--yes")
	if code != exitPartial || len(asked) != 2 {
		t.Fatalf("a failed lookup is partial: %d %v", code, asked)
	}
	fail, asked = "", nil
	d, code = jsmin(t, "vulns", "--project", "p", "--yes")
	if fmt.Sprint(asked) != "[@angular/core@17.3.0]" || code != exitOK || d["vulns_found"].(float64) != 0 {
		t.Fatalf("only the failed one is asked again: %v %d", asked, code)
	}
	asked = nil
	if d, code = jsmin(t, "vulns", "--project", "p", "--yes"); len(asked) != 0 || code != exitOK {
		t.Fatalf("cached: nothing asked again: %v %d", asked, code)
	}
	jsmin(t, "vulns", "--project", "p", "--yes", "--refresh")
	if len(asked) != 2 {
		t.Fatalf("--refresh asks again: %v", asked)
	}

	l, _ := jsmin(t, "list", "--project", "p", "--kind", "lib", "--all")
	got := ids(t, l)
	jq, ng := got["lib jquery"], got["lib angular"]
	if jq == nil || ng == nil {
		t.Fatalf("libs: %v", keys(got))
	}
	vs := jq["vulns"].([]any)
	if len(vs) != 2 || vs[0].(map[string]any)["id"] != "GHSA-test-high" || vs[0].(map[string]any)["version"] != "1.12.4" {
		t.Errorf("advisories on the lib, worst first, with the version: %v", vs)
	}
	if ng["vulns"] != nil || ng["vulns_unchecked"] != nil {
		t.Errorf("angular checked, none known: %v %v", ng["vulns"], ng["vulns_unchecked"])
	}
	// The attrs of the lib do not change: advisories never enter the ledger.
	if c, _ := jsmin(t, "changed", "--project", "p"); c["count"].(float64) != 0 {
		t.Errorf("advisories must not show as changed: %v", c)
	}
	out := filepath.Join(t.TempDir(), "r.html")
	jsmin(t, "report", "--project", "p", "--out", out)
	if b, _ := os.ReadFile(out); !bytes.Contains(b, []byte("CVE-2020-0001")) {
		t.Error("report lists the advisory")
	}
}

// The shape of a real OSV /v1/query answer: fixed versions only from this package's ranges.
func TestParseOSV(t *testing.T) {
	body := []byte(`{"vulns":[{"id":"GHSA-gxr4-xjj5-5px2","summary":"Potential XSS vulnerability in jQuery","aliases":["CVE-2020-11022"],
	"affected":[{"package":{"ecosystem":"npm","name":"jquery","purl":"pkg:npm/jquery"},"ranges":[{"type":"SEMVER","events":[{"introduced":"1.2.0"},{"fixed":"3.5.0"}]}]},
	{"package":{"ecosystem":"NuGet","name":"jQuery"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"1.2.0"},{"fixed":"3.5.0.1"}]}]}],
	"database_specific":{"severity":"MODERATE","cwe_ids":["CWE-79"]}}],"next_page_token":"abc"}`)
	vs, next, err := parseOSV(body, "npm", "jquery")
	if err != nil || next != "abc" || len(vs) != 1 {
		t.Fatalf("%v %q %v", vs, next, err)
	}
	if v := vs[0]; v.ID != "GHSA-gxr4-xjj5-5px2" || v.Severity != "MODERATE" || fmt.Sprint(v.Fixed) != "[3.5.0]" || fmt.Sprint(v.Aliases) != "[CVE-2020-11022]" {
		t.Errorf("parsed: %+v", v)
	}
	if _, _, err := parseOSV([]byte("<html>"), "npm", "jquery"); err == nil {
		t.Error("a non-JSON answer is an error, not zero advisories")
	}
}

// Android libs (from the APK's version files) are asked about as Maven group:artifact.
func TestVulnsMaven(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	t.Setenv("JSMIN_JADX", filepath.Join(t.TempDir(), "none")) // no jadx: the version files need none
	var asked []string
	old := osvLookup
	defer func() { osvLookup = old }()
	osvLookup = func(eco, pkg, version string) ([]store.Vuln, error) {
		asked = append(asked, eco+" "+pkg+"@"+version)
		return []store.Vuln{{ID: "GHSA-maven", Fixed: []string{"1.10.0"}}}, nil
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create("META-INF/androidx.core_core.version")
	w.Write([]byte("1.9.0\n"))
	z.Close()
	apk := filepath.Join(t.TempDir(), "base.apk")
	os.WriteFile(apk, b.Bytes(), 0o600)
	jsmin(t, "init", "p", "--scope", "api.x.com")
	jsmin(t, "import", apk, "--project", "p")
	jsmin(t, "vulns", "--project", "p", "--yes")
	if fmt.Sprint(asked) != "[Maven androidx.core:core@1.9.0]" {
		t.Fatalf("asked: %v", asked)
	}
	l, _ := jsmin(t, "list", "--project", "p", "--kind", "lib", "--all")
	e := ids(t, l)["lib androidx.core:core"]
	if e == nil || fmt.Sprint(e["sectors"]) != "[android]" || fmt.Sprint(e["vulns"].([]any)[0].(map[string]any)["fixed"]) != "[1.10.0]" {
		t.Fatalf("android lib with its advisory: %v", e)
	}
}
