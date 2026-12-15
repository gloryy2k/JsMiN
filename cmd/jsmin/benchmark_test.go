package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jsmin/internal/ingest"
	"jsmin/internal/model"
	"jsmin/internal/norm"
	"jsmin/internal/store"
)

// Invariant #6: extraction may not get worse than testdata/benchmark/baseline.json.
// Only Glory raises the baseline: JSMIN_WRITE_BASELINE=1 go test ./cmd/jsmin -run Benchmark
const benchDir = "../../testdata/benchmark"

type score struct {
	Truth         int     `json:"truth"`
	Found         int     `json:"found"`
	Hit           int     `json:"hit"`
	Recall        float64 `json:"recall"`
	PrecisionAt20 float64 `json:"precision_at_20"`
}

type baseline struct {
	Analyzer string           `json:"analyzer"`
	Apps     map[string]score `json:"apps"`
}

func TestBenchmarkGate(t *testing.T) {
	var truth map[string]any
	raw, err := os.ReadFile(filepath.Join(benchDir, "truth.json"))
	if err != nil {
		t.Skip("no benchmark corpus:", err)
	}
	json.Unmarshal(raw, &truth)
	t.Setenv("JSMIN_HOME", t.TempDir())

	got := baseline{Analyzer: model.AnalyzerVersion, Apps: map[string]score{}}
	for _, app := range []string{"juice", "crapi"} {
		labels := map[string]bool{}
		for _, p := range truth[app].([]any) {
			if _, path, _, ok := norm.Endpoint(p.(string)); ok {
				labels[path] = true
			}
		}
		st, err := store.Init(app, []string{"localhost"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := importPath(st, filepath.Join(benchDir, "corpus", app), "anon", "web", ingest.Options{}); err != nil {
			t.Fatal(err)
		}
		es, err := st.Entities()
		st.Close()
		if err != nil {
			t.Fatal(err)
		}
		s := score{Truth: len(labels)}
		hit := map[string]bool{}
		top := 0
		// Report-only (not gated): method coverage and `?` endpoints duplicated by a real-origin one.
		withMethod, unknown, known := 0, map[string]bool{}, map[string]bool{}
		weakHit, weakN := map[string]bool{}, 0 // weak candidates: hidden by default, not gated (§10)
		for _, e := range es {
			if e.Kind != model.Endpoint {
				continue
			}
			if e.Weak() {
				weakN++
				if p := endpointPath(e.Identity); labels[p] {
					weakHit[p] = true
				}
				if os.Getenv("JSMIN_BENCH_DEBUG") == "2" {
					t.Logf("  %s weak hit=%v %s", app, labels[endpointPath(e.Identity)], e.Identity)
				}
				continue
			}
			s.Found++
			p := endpointPath(e.Identity)
			if len(strs(e.Attrs["methods"])) > 0 {
				withMethod++
			}
			if strings.HasPrefix(e.Identity, "?") {
				unknown[p] = true
			} else {
				known[p] = true
			}
			if s.Found <= 20 && labels[p] {
				top++
			}
			if os.Getenv("JSMIN_BENCH_DEBUG") != "" && (s.Found <= 20 || !labels[p]) {
				t.Logf("  %s #%d hit=%v %s conf=%.2f int=%.2f", app, s.Found, labels[p], e.Identity, e.Confidence, e.Interest)
			}
			if labels[p] {
				hit[p] = true
			}
		}
		s.Hit = len(hit)
		if os.Getenv("JSMIN_BENCH_DEBUG") != "" {
			for l := range labels {
				if !hit[l] {
					t.Logf("  %s MISS %s", app, l)
				}
			}
		}
		s.Recall = float64(s.Hit) / float64(max(1, s.Truth))
		s.PrecisionAt20 = float64(top) / float64(max(1, min(20, s.Found)))
		got.Apps[app] = s
		dup := 0
		for p := range unknown {
			if known[p] {
				dup++
			}
		}
		t.Logf("%s: %+v", app, s)
		t.Logf("%s: with method %d/%d (%.0f%%), `?` duplicating a real origin %d", app, withMethod, s.Found,
			100*float64(withMethod)/float64(max(1, s.Found)), dup)
		for p := range hit {
			weakHit[p] = true
		}
		t.Logf("%s: weak candidates %d (hidden), recall with them %.3f (%d/%d)", app, weakN,
			float64(len(weakHit))/float64(max(1, s.Truth)), len(weakHit), s.Truth)
	}

	bp := filepath.Join(benchDir, "baseline.json")
	if os.Getenv("JSMIN_WRITE_BASELINE") == "1" {
		b, _ := json.MarshalIndent(got, "", "  ")
		if err := os.WriteFile(bp, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Log("baseline written")
		return
	}
	var base baseline
	b, err := os.ReadFile(bp)
	if err != nil {
		t.Fatal("missing baseline.json (first run: JSMIN_WRITE_BASELINE=1)")
	}
	json.Unmarshal(b, &base)
	for app, want := range base.Apps {
		g := got.Apps[app]
		if g.Recall < want.Recall-1e-9 || g.PrecisionAt20 < want.PrecisionAt20-1e-9 {
			t.Errorf("%s regressed: recall %.3f (baseline %.3f), precision@20 %.3f (baseline %.3f)",
				app, g.Recall, want.Recall, g.PrecisionAt20, want.PrecisionAt20)
		} else if g.Recall > want.Recall+1e-9 || g.PrecisionAt20 > want.PrecisionAt20+1e-9 {
			t.Logf("%s improved over baseline: ask Glory to raise it", app)
		}
	}
}
