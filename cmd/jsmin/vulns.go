package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"slices"

	"jsmin/internal/model"
	"jsmin/internal/scope"
	"jsmin/internal/store"
)

const scopeOSV = scope.OSVQuery

type vulnLookup struct {
	Lib       string `json:"lib"`
	Ecosystem string `json:"ecosystem"`
	Package   string `json:"package"`
	Version   string `json:"version"`
	Vulns     int    `json:"vulns"`
	Error     string `json:"error,omitempty"`
}

type vulnsReport struct {
	Plan    bool         `json:"plan"`
	Lookups []vulnLookup `json:"lookups"`
	Skipped []string     `json:"skipped"` // libs with no version or no npm/Maven name: nothing to ask
	Found   int          `json:"vulns_found"`
	Partial []string     `json:"partial"`
}

// osvLookup asks OSV about one package version (ecosystem npm or Maven). Tests replace it: no network in tests.
var osvLookup = func(eco, pkg, version string) ([]store.Vuln, error) {
	c := scope.LookupClient()
	var out []store.Vuln
	token := ""
	for page := 0; page < 10; page++ {
		q := map[string]any{"package": map[string]string{"name": pkg, "ecosystem": eco}, "version": version}
		if token != "" {
			q["page_token"] = token
		}
		b, _ := json.Marshal(q)
		resp, err := c.Post(scope.OSVQuery, "application/json", bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("osv: HTTP %d", resp.StatusCode)
		}
		vs, next, err := parseOSV(body, eco, pkg)
		if err != nil {
			return nil, err
		}
		out = append(out, vs...)
		if token = next; token == "" {
			return out, nil
		}
	}
	return out, fmt.Errorf("osv: more than 10 pages for %s@%s", pkg, version)
}

// parseOSV reads one /v1/query answer. Fixed: every "fixed" event of the ranges for this package.
// shortcut: lists all fixed versions of the advisory, not only the first after the version found;
// picking one needs per-ecosystem version ordering.
func parseOSV(body []byte, eco, pkg string) ([]store.Vuln, string, error) {
	var r struct {
		Vulns []struct {
			ID       string   `json:"id"`
			Summary  string   `json:"summary"`
			Aliases  []string `json:"aliases"`
			Database struct {
				Severity string `json:"severity"`
			} `json:"database_specific"`
			Affected []struct {
				Package struct{ Ecosystem, Name string } `json:"package"`
				Ranges  []struct {
					Events []struct {
						Fixed string `json:"fixed"`
					} `json:"events"`
				} `json:"ranges"`
			} `json:"affected"`
		} `json:"vulns"`
		Next string `json:"next_page_token"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, "", fmt.Errorf("osv: %w", err)
	}
	var out []store.Vuln
	for _, v := range r.Vulns {
		x := store.Vuln{ID: v.ID, Summary: v.Summary, Aliases: v.Aliases, Severity: v.Database.Severity}
		for _, a := range v.Affected {
			if a.Package.Ecosystem != eco || a.Package.Name != pkg {
				continue
			}
			for _, rg := range a.Ranges {
				for _, e := range rg.Events {
					if e.Fixed != "" && !slices.Contains(x.Fixed, e.Fixed) {
						x.Fixed = append(x.Fixed, e.Fixed)
					}
				}
			}
		}
		out = append(out, x)
	}
	return out, r.Next, nil
}

// vulnsCmd (opt-in, §2 #1): look up the project's lib versions in OSV. Only the package name
// and version leave the machine. plan lists them and sends nothing; answers are cached for every
// project, so without again a version is asked once. stop/progress as in fetchCmd.
func vulnsCmd(st *store.Store, plan, again bool, stop <-chan struct{}, progress func(done, total int),
	w io.Writer, asJSON bool) (rep vulnsReport, err error) { // named: the deferred cache save reports into rep
	rep = vulnsReport{Plan: plan, Lookups: []vulnLookup{}, Skipped: []string{}, Partial: []string{}}
	es, err := st.Entities()
	if err != nil {
		return rep, err
	}
	seen := map[string]bool{}
	for _, e := range es {
		if e.Kind != model.Lib {
			continue
		}
		eco, pkg := store.Package(e.Identity)
		var vs []string
		for _, v := range strs(e.Attrs["versions"]) {
			if v != "" {
				vs = append(vs, v)
			}
		}
		if pkg == "" || len(vs) == 0 {
			rep.Skipped = append(rep.Skipped, e.Identity)
			continue
		}
		if !again {
			vs = e.VulnsUnchecked
		}
		for _, v := range vs {
			if !seen[store.VulnKey(pkg, v)] {
				seen[store.VulnKey(pkg, v)] = true
				rep.Lookups = append(rep.Lookups, vulnLookup{Lib: e.Identity, Ecosystem: eco, Package: pkg, Version: v})
			}
		}
	}
	if plan {
		if !asJSON {
			for _, l := range rep.Lookups {
				fmt.Fprintf(w, "%s %s@%s  (lib %s)\n", l.Ecosystem, l.Package, l.Version, l.Lib)
			}
			fmt.Fprintf(w, "%d lookup(s); nothing was sent (--yes to ask %s: only package name + version leave the machine)\n", len(rep.Lookups), scope.OSVQuery)
		}
		return rep, nil
	}
	got := map[string]store.VulnLookup{}
	defer func() { // what was asked stays cached even when a later lookup fails or Stop is pressed
		if len(got) > 0 {
			if err := store.SaveVulns(got); err != nil {
				rep.Partial = append(rep.Partial, "cache not saved: "+err.Error())
			}
		}
	}()
	for i := range rep.Lookups {
		l := &rep.Lookups[i]
		vs, err := osvLookup(l.Ecosystem, l.Package, l.Version)
		if err != nil {
			l.Error = err.Error()
			rep.Partial = append(rep.Partial, fmt.Sprintf("%s@%s: %v", l.Package, l.Version, err))
		} else {
			got[store.VulnKey(l.Package, l.Version)] = store.VulnLookup{CheckedAt: time.Now().Unix(), Vulns: vs}
			l.Vulns = len(vs)
			rep.Found += len(vs)
		}
		if !asJSON {
			fmt.Fprintf(w, "%s@%s: %d advisories %s\n", l.Package, l.Version, l.Vulns, l.Error)
		}
		if progress != nil {
			progress(i+1, len(rep.Lookups))
		}
		select {
		case <-stop:
			rep.Partial = append(rep.Partial, fmt.Sprintf("stopped after %d of %d lookups", i+1, len(rep.Lookups)))
			return rep, nil
		default:
		}
	}
	return rep, nil
}
