package fetch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The real benchmark bundles, as if served from their sites: candidates must be the
// chunks and maps they name, all on the in-scope host, none of them API paths.
func TestCandidatesOnCorpus(t *testing.T) {
	for app, entry := range map[string]string{"crapi": "static/js", "juice": ""} {
		dir := filepath.Join("../../testdata/benchmark/corpus", app, entry)
		ents, _ := os.ReadDir(dir)
		var srcs []Source
		known := map[string]int64{}
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".js") {
				b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
				u := "https://app.test/" + strings.TrimPrefix(entry+"/"+e.Name(), "/")
				srcs = append(srcs, Source{URL: u, Body: b})
				known[u] = 1
			}
		}
		cands, blocked := Candidates(srcs, known, []string{"app.test"})
		t.Logf("%s: %d sources, %d candidates, %d blocked", app, len(srcs), len(cands), blocked)
		for i, c := range cands {
			if i < 6 {
				t.Logf("  %s (%s)", c.URL, c.Reason)
			}
			if !strings.HasPrefix(c.URL, "https://app.test/") || strings.Contains(c.URL, "/api/") {
				t.Errorf("bad candidate %s", c.URL)
			}
		}
		if app == "crapi" && len(cands) != 2 { // the two .map files its bundles name
			t.Errorf("crapi: %d candidates", len(cands))
		}
	}
}

func TestCandidatesFromHTML(t *testing.T) {
	html := `<script src="main.js" type="module"></script><script src="/a/b.js"></script>
<link rel="modulepreload" href="chunk-X1.js"><link rel="stylesheet" href="styles.css">
<script src="//cdn.other.com/x.js"></script><script src="https://evil.test/y.js"></script>`
	cands, blocked := Candidates([]Source{{URL: "https://app.test/shop/", Body: []byte(html)}}, nil, []string{"app.test"})
	var got []string
	for _, c := range cands {
		got = append(got, c.URL)
	}
	want := "https://app.test/a/b.js https://app.test/shop/chunk-X1.js https://app.test/shop/main.js"
	if strings.Join(got, " ") != want || blocked < 2 {
		t.Fatalf("%v blocked %d", got, blocked)
	}
}

func TestCandidatesNextVite(t *testing.T) {
	srcs := []Source{
		// Next.js webpack runtime: named chunks ({id:name}[e]||e) and plain ids.
		{URL: "https://app.test/_next/static/chunks/webpack-1a.js", Body: []byte(
			`d.u=function(e){return"static/chunks/"+(({272:"polyfills",401:"admin"})[e]||e)+"."+({401:"0a1b2c3d",58:"9f8e7d6c"})[e]+".js"}`)},
		{URL: "https://app.test/_next/static/BUILD1/_buildManifest.js", Body: []byte(
			`self.__BUILD_MANIFEST={__rewrites:{beforeFiles:[]},"/admin":["static/chunks/pages/admin-0a1b.js"],sortedPages:["/admin"]};`)},
		// Vite: import() is module-relative, __vitePreload deps are base-relative.
		{URL: "https://app.test/assets/index-abc.js", Body: []byte(
			`const A=()=>__vitePreload(()=>import("./Admin-x1.js"),__VITE_IS_MODERN__?["assets/Admin-x1.js","assets/Admin-x1.css"]:void 0);`)},
		{URL: "https://app.test/.vite/manifest.json", Body: []byte(
			`{"index.html":{"file":"assets/index-abc.js","dynamicImports":["src/Admin.tsx"]},"src/Admin.tsx":{"file":"assets/Settings-q9.js"}}`)},
	}
	cands, _ := Candidates(srcs, map[string]int64{"https://app.test/assets/index-abc.js": 1}, []string{"app.test"})
	var got []string
	for _, c := range cands {
		got = append(got, c.URL)
	}
	want := []string{
		"https://app.test/_next/static/chunks/58.9f8e7d6c.js", // an id without a name uses the id
		"https://app.test/_next/static/chunks/admin.0a1b2c3d.js",
		"https://app.test/_next/static/chunks/pages/admin-0a1b.js",
		"https://app.test/assets/Admin-x1.js",
		"https://app.test/assets/Settings-q9.js",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
