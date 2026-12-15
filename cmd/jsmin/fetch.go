package main

import (
	"fmt"
	"io"
	"math"
	"time"

	"jsmin/internal/fetch"
	"jsmin/internal/ingest"
	"jsmin/internal/scope"
	"jsmin/internal/store"
)

type fetchReport struct {
	importReport
	Plan       bool              `json:"plan"`
	Candidates []fetch.Candidate `json:"candidates"`
	Blocked    int               `json:"blocked_by_scope"`
	Results    []fetch.Result    `json:"results,omitempty"`
	Rounds     int               `json:"rounds"`
}

// fetchCmd (P6, opt-in): GET the chunks and sourcemaps stored code names, in scope only.
// With plan it only lists them; nothing leaves the machine. stop (may be nil) ends the run
// between two requests; progress (may be nil) sees each file done and the files planned so far.
func fetchCmd(st *store.Store, role, proxy string, plan bool, delay time.Duration, limit int, stop <-chan struct{},
	progress func(done, planned int), w io.Writer, asJSON bool) (fetchReport, error) {
	rep := fetchReport{importReport: importReport{Source: "fetch", Role: role, Partial: []string{}}, Plan: plan, Candidates: []fetch.Candidate{}}
	if len(st.Scope) == 0 {
		return rep, fmt.Errorf("project has no scope: fetch needs `jsmin init --scope`")
	}
	c, err := scope.Client(st.Scope, proxy)
	if err != nil {
		return rep, err
	}
	before, err := refresh(st) // an analyzer upgrade lands as its own import, not in this one
	if err != nil {
		return rep, err
	}
	rep.EntitiesBefore = len(before)
	tried := map[string]bool{}
	// Fetched chunks can name further chunks: a few rounds, never past limit downloads.
	for round := 1; ; round++ {
		srcs, known, err := st.Sources("js", "html", "json")
		if err != nil {
			return rep, err
		}
		var fs []fetch.Source
		for _, s := range srcs {
			if b, err := st.Blob(s.Hash); err == nil {
				fs = append(fs, fetch.Source{URL: s.URL, Body: b, First: s.First})
			}
		}
		for u := range tried {
			known[u] = math.MaxInt64 // asked in this run
		}
		cands, blocked := fetch.Candidates(fs, known, st.Scope)
		rep.Blocked += blocked
		if room := limit - len(tried); len(cands) > room {
			rep.Partial = append(rep.Partial, fmt.Sprintf("%d candidates over --max %d not fetched", len(cands)-room, limit))
			cands = cands[:max(room, 0)]
		}
		rep.Candidates = append(rep.Candidates, cands...)
		if plan || len(cands) == 0 {
			break
		}
		if round > 3 {
			rep.Candidates = rep.Candidates[:len(rep.Candidates)-len(cands)]
			rep.Partial = append(rep.Partial, fmt.Sprintf("%d named file(s) left after 3 rounds: run fetch again", len(cands)))
			break
		}
		rep.Rounds = round
		if rep.ImportID == 0 {
			if rep.ImportID, err = st.BeginImport("fetch", role); err != nil {
				return rep, err
			}
		}
		if !asJSON {
			fmt.Fprintf(w, "round %d: fetching %d file(s)\n", rep.Rounds, len(cands))
		}
		// The import id keeps two runs in one second apart: each run's sighting must be stored.
		session := fmt.Sprintf("fetch-%s-%d", time.Now().UTC().Format("20060102T150405"), rep.ImportID)
		var putErr error
		stopped := false
		fetch.Get(c, cands, delay, ingest.Classify, func(r fetch.Result) bool {
			tried[r.URL] = true
			rep.Entries++
			outcome := r.Skip
			if outcome == "" {
				outcome = "ok"
			}
			if putErr = st.MarkFetched(r.URL, outcome, time.Now().Unix()); putErr != nil {
				return false
			}
			if r.Body != nil {
				rep.InScope++
				if putErr = rep.put(st, r.Kind, r.Body, true, store.Sighting{Role: role, Sector: "web", Source: "fetch",
					Session: session, URL: r.URL, Method: "GET", SeenAt: time.Now().Unix(), ImportID: rep.ImportID}); putErr != nil {
					return false
				}
			}
			rep.Results = append(rep.Results, r)
			if progress != nil {
				progress(rep.Entries, len(rep.Candidates))
			}
			select {
			case <-stop:
				stopped = true
				return false
			default:
				return true
			}
		})
		if putErr != nil {
			return rep, putErr
		}
		if stopped {
			rep.Partial = append(rep.Partial, fmt.Sprintf("stopped after %d file(s)", rep.Entries))
			break
		}
	}
	if plan && !asJSON {
		for _, c := range rep.Candidates {
			fmt.Fprintf(w, "%s  (%s, from %s)\n", c.URL, c.Reason, c.From)
		}
		fmt.Fprintf(w, "%d candidate(s), %d blocked by scope; nothing was sent (--yes to fetch)\n", len(rep.Candidates), rep.Blocked)
	}
	if plan || rep.ImportID == 0 {
		return rep, nil
	}
	if err := rep.finish(st); err != nil {
		return rep, err
	}
	return rep, st.SetImportInfo(rep.ImportID, rep)
}
