package store

import (
	"testing"

	"jsmin/internal/model"
)

// Invariant #3: evidence that does not point at real bytes is dropped, and so is a finding
// left with none — the guard against fabricated (e.g. AI-made) findings.
func TestSaveAnalysisDropsFabricatedEvidence(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	s, err := Init("p", []string{"app.x.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	body := []byte(`fetch("/api/real")`)
	h := Hash(body)
	if _, err := s.PutAsset(Asset{Hash: h, Size: len(body), Kind: "js", HasBody: true}, body); err != nil {
		t.Fatal(err)
	}
	real := model.NewEvidence(h, body, 7, 9, "t") // "/api/real"
	fake := model.Evidence{Asset: h, Offset: 0, Length: 9, Snippet: "/api/fake", Extractor: "t"}
	kept, dropped, err := s.SaveAnalysis(h, model.AnalyzerVersion, []model.Finding{
		{Kind: model.Endpoint, Identity: "/api/real", Evidence: []model.Evidence{real, fake}},
		{Kind: model.Endpoint, Identity: "/api/fake", Evidence: []model.Evidence{fake}},
	})
	if err != nil || kept != 1 || dropped != 1 {
		t.Fatalf("kept=%d dropped=%d err=%v", kept, dropped, err)
	}
	es, _ := s.Entities()
	if len(es) != 1 || len(es[0].Evidence) != 1 || es[0].Evidence[0].Snippet != "/api/real" {
		t.Fatalf("%+v", es)
	}
}

func TestInScopeAndProjectName(t *testing.T) {
	s := &Store{Scope: []string{"app.x.com", "*.y.com"}}
	for host, want := range map[string]bool{"app.x.com": true, "APP.X.COM:443": true, "x.com": false,
		"api.y.com": true, "y.com": false, "evily.com": false, "a.b.y.com": true} {
		if s.InScope(host) != want {
			t.Errorf("InScope(%q) != %v", host, want)
		}
	}
	for _, bad := range []string{"", "..", "../x", `a\b`, "a/b", ".hidden"} {
		if _, err := projectDir(bad); err == nil {
			t.Errorf("project name %q accepted", bad)
		}
	}
}

func TestInitScopeKeepsHostnames(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	s, err := Init("p", []string{" https://App.X.com/login ", "127.0.0.1:3000", "*.api.x.com", "[::1]:8080"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want := []string{"app.x.com", "127.0.0.1", "*.api.x.com", "::1"}
	for i, h := range want {
		if i >= len(s.Scope) || s.Scope[i] != h {
			t.Fatalf("scope %v want %v", s.Scope, want)
		}
	}
	if !s.InScope("127.0.0.1:3000") || !s.InScope("v2.api.x.com") {
		t.Error("normalized scope does not match")
	}
}
