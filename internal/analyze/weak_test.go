package analyze

import (
	"slices"
	"strings"
	"testing"

	"jsmin/internal/model"
)

// strongAsset: Asset without weak candidates, for tests of the strong rules.
func strongAsset(kind, hash string, body []byte) ([]model.Finding, []Derived) {
	fs, ds := Asset(kind, hash, body)
	var out []model.Finding
	for _, f := range fs {
		if !(len(f.Sources) == 1 && f.Sources[0] == weakSource) {
			out = append(out, f)
		}
	}
	return out, ds
}

func TestWeakCandidates(t *testing.T) {
	src := []byte(`import x from "./components/login/login";const y=require("./lib/util");` +
		`const P={LOGIN:"api/auth/login",TOKEN:"api/auth/v4/user/login-with-token"};` + // constants never called
		"const r=[`./redirect?to=https://example.org`,\"persist/FLUSH\",\"ethers/5.8.0\",\"text/html\",\"dd/MM/yyyy\",\"Edge/\"];" +
		`const u="rpc.example.net/v2",w="/socket.io",k="sk_live_abcdefghijklmnop",j="identity/";` +
		`const L={password:"Password",apiKey:"a1b2c3d4e5f6"};` +
		`fetch("/api/strong",{method:"POST"});const z="/api/strong";`)
	fs, _ := Asset("js", "h", src)
	weak := map[string]bool{}
	for _, f := range fs {
		for _, e := range f.Evidence {
			if !e.Valid(src) {
				t.Errorf("%s: invalid evidence", f.Identity)
			}
		}
		if len(f.Sources) == 1 && f.Sources[0] == weakSource {
			if f.Confidence > 0.2 || len(f.Observations["weak"].([]string)) == 0 {
				t.Errorf("%s: weak needs low confidence and a reason", f.Identity)
			}
			weak[string(f.Kind)+" "+f.Identity] = true
		}
	}
	for _, k := range []string{"endpoint /api/auth/login", "endpoint /api/auth/v4/user/login-with-token", "endpoint /redirect",
		"endpoint https://rpc.example.net/v2", "host rpc.example.net"} {
		if !weak[k] {
			t.Errorf("missing weak %s; got %v", k, weak)
		}
	}
	for k := range weak {
		for _, bad := range []string{"components", "lib/util", "FLUSH", "5.8.0", "text/html", "yyyy", "Edge", "/identity", "/api/strong"} {
			if strings.Contains(k, bad) {
				t.Errorf("noise weak %s", k)
			}
		}
	}
	if f := find(fs, model.Endpoint, "/socket.io"); f == nil {
		t.Error("/socket.io: strong (jsluice literal) or weak, but kept")
	}
	if f := find(fs, model.Endpoint, "/api/strong"); f == nil || slices.Contains(f.Sources, weakSource) {
		t.Error("a strong finding must not be shadowed by its weak copy")
	}
	for k := range weak {
		if strings.Contains(k, "stripe") {
			t.Errorf("a known prefix is a strong rule, not weak: %s", k)
		}
	}
	strong := false
	for _, f := range fs {
		strong = strong || (f.Kind == model.Secret && strings.HasPrefix(f.Identity, "stripesecret:") && f.Sources[0] == "pattern")
	}
	if !strong {
		t.Error("stripe key from the pattern table")
	}
	named := 0
	for k := range weak {
		if strings.HasPrefix(k, "secret named_secret:") {
			named++
		}
	}
	if named != 1 { // apiKey:"a1b2…" yes, password:"Password" (a label) no
		t.Errorf("named secrets: %v", weak)
	}

	html := []byte(`<form action="/account/delete-me" method="post"><a href="./help/faq">x</a><a href="#top">t</a><img src="/img/a.png">`)
	hs, _ := Asset("html", "p", html)
	got := map[string]bool{}
	for _, f := range hs {
		got[f.Identity] = f.Sources[0] == weakSource && f.Evidence[0].Valid(html)
	}
	if !got["/account/delete-me"] || !got["/help/faq"] || len(got) != 2 {
		t.Errorf("html links: %v", got)
	}
}
