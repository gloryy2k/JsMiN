package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"jsmin/internal/model"
)

// Vuln is one advisory OSV knows for a package version (`jsmin vulns`). Display only:
// it never enters attrs, rank or the ledger (CLAUDE.md §2 #5).
type Vuln struct {
	ID       string   `json:"id"`
	Aliases  []string `json:"aliases,omitempty"` // CVE-…
	Summary  string   `json:"summary,omitempty"`
	Severity string   `json:"severity,omitempty"` // GitHub advisory LOW | MODERATE | HIGH | CRITICAL
	Fixed    []string `json:"fixed,omitempty"`    // versions OSV lists as fixed for this package
	Version  string   `json:"version,omitempty"`  // the lib version it was found for (set on entities)
}

// VulnLookup is one cached answer, shared by every project: the same question is never asked twice.
type VulnLookup struct {
	CheckedAt int64  `json:"checked_at"`
	Vulns     []Vuln `json:"vulns"`
}

// npmNames: lib names jsmin gives that are not the npm package OSV knows.
var npmNames = map[string]string{"angular": "@angular/core", "vue.js": "vue"}

var (
	reNPM   = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)
	reMaven = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*:[a-z0-9][a-z0-9_.-]*$`) // group:artifact (Android libs)
)

// Package is the OSV ecosystem and package to ask about for a lib; name "" when there is none.
func Package(lib string) (eco, name string) {
	if strings.Contains(lib, ":") {
		if reMaven.MatchString(lib) {
			return "Maven", lib
		}
		return "", ""
	}
	if n, ok := npmNames[lib]; ok {
		return "npm", n
	}
	if lib == "fontawesome" || !reNPM.MatchString(lib) { // "FA" marks several packages: no single answer
		return "", ""
	}
	return "npm", lib
}

// VulnKey: the cache key of a lookup.
func VulnKey(pkg, version string) string { return pkg + "@" + version }

var vulnMu sync.Mutex

func vulnCachePath() string { return filepath.Join(Home(), "osv-cache.json") }

// VulnCache reads the shared cache; a missing or broken file is an empty cache (it is only a cache).
func VulnCache() map[string]VulnLookup {
	vulnMu.Lock()
	defer vulnMu.Unlock()
	return readVulnCache()
}

func readVulnCache() map[string]VulnLookup {
	c := map[string]VulnLookup{}
	if b, err := os.ReadFile(vulnCachePath()); err == nil {
		json.Unmarshal(b, &c)
	}
	return c
}

// SaveVulns merges answers into the cache (written to a temporary file, then renamed into place).
func SaveVulns(add map[string]VulnLookup) error {
	vulnMu.Lock()
	defer vulnMu.Unlock()
	c := readVulnCache()
	for k, v := range add {
		c[k] = v
	}
	b, err := json.MarshalIndent(c, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		return err
	}
	tmp := vulnCachePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, vulnCachePath())
}

// attachVulns puts the cached advisories on lib entities; versions never asked go to VulnsUnchecked.
func attachVulns(es []Entity) {
	var c map[string]VulnLookup
	for i := range es {
		e := &es[i]
		_, pkg := Package(e.Identity)
		if e.Kind != model.Lib || pkg == "" {
			continue
		}
		if c == nil {
			c = VulnCache()
		}
		for _, v := range anyStrings(e.Attrs["versions"]) {
			if v == "" {
				continue
			}
			l, ok := c[VulnKey(pkg, v)]
			if !ok {
				e.VulnsUnchecked = append(e.VulnsUnchecked, v)
				continue
			}
			for _, x := range l.Vulns {
				x.Version = v
				e.Vulns = append(e.Vulns, x)
			}
		}
		sort.SliceStable(e.Vulns, func(a, b int) bool { return sevRank(e.Vulns[a].Severity) > sevRank(e.Vulns[b].Severity) })
	}
}

// anyStrings: a set attr as findings build it ([]string) or as it comes back from the DB ([]any).
func anyStrings(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		var out []string
		for _, s := range x {
			if s, ok := s.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func sevRank(s string) int {
	switch s {
	case "CRITICAL":
		return 4
	case "HIGH":
		return 3
	case "MODERATE", "MEDIUM":
		return 2
	case "LOW":
		return 1
	}
	return 0
}
