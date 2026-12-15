package analyze

import (
	"encoding/json"
	"regexp"
	"strings"

	"jsmin/internal/model"
)

const ver = `(\d+\.\d+\.\d+[0-9A-Za-z.\-]*)` // no "_": pnpm appends _peerdeps

// libSig names a library from a marker its build keeps. With anchor set, version only counts in a
// file that also carries the anchor (React's `version="18.3.1"` alone says nothing).
type libSig struct {
	name    string // "" = take the name from capture group 1
	anchor  *regexp.Regexp
	version *regexp.Regexp // last capture group = version
}

// Rule data (analyzer version bumps when it changes). Advisories come later, from `jsmin vulns` (OSV).
var libSigs = []libSig{
	{name: "angular", version: regexp.MustCompile("ng-version[\"'`]\\s*,\\s*[\"'`]" + ver)},
	{name: "react", anchor: regexp.MustCompile(`@license React\b`), version: regexp.MustCompile(`\bversion\s*[=:]\s*["']` + ver + `["']`)},
	{name: "react-dom", version: regexp.MustCompile(`\bversion:"` + ver + `",rendererPackageName:"react-dom"`)}, // DevTools hook, React 16-19
	{name: "jquery", version: regexp.MustCompile(`jQuery (?:JavaScript Library )?v` + ver + `|\bjquery\s*:\s*["']` + ver)},
	{name: "fontawesome", version: regexp.MustCompile(`\bFA "` + ver + `"`)},
	// Generic banners: /*! lodash v4.17.21 */, /*!\n * Vue.js v2.6.14, @license Lodash v4.17.21.
	{version: regexp.MustCompile(`(?:/\*!|@license)\s*(?:\*\s*)?([A-Za-z][\w.\-]*)\s+v` + ver)},
}

func libs(hash string, body []byte) []model.Finding {
	var fs []model.Finding
	for _, s := range libSigs {
		var ms [][]int
		if s.anchor == nil {
			ms = s.version.FindAllSubmatchIndex(body, -1)
		} else if anchor := s.anchor.FindIndex(body); anchor != nil {
			// shortcut: nearest version after the anchor; a bundle may put another module's
			// version= in between. Upgrade to a per-module window if that shows up.
			m := s.version.FindSubmatchIndex(body[anchor[0]:])
			if m == nil {
				fs = append(fs, libFinding(s.name, "", hash, body, anchor[0], anchor[1], 0.6))
				continue
			}
			for i := range m {
				if m[i] >= 0 {
					m[i] += anchor[0]
				}
			}
			ms = [][]int{m}
		}
		for _, m := range ms {
			name, v := s.name, ""
			for g := len(m)/2 - 1; g >= 1; g-- { // jquery has two alternatives: take the one that matched
				if m[2*g] >= 0 {
					v = string(body[m[2*g]:m[2*g+1]])
					break
				}
			}
			if name == "" {
				name = string(body[m[2]:m[3]])
			}
			fs = append(fs, libFinding(name, v, hash, body, m[0], m[1], 0.8))
		}
	}
	return fs
}

// reModule: a package path in a sourcemap, with the version pnpm writes into it when present.
var reModule = regexp.MustCompile(`node_modules/(?:\.pnpm/(?:@[\w.\-]+\+)?[\w.\-]+@` + ver + `[^/]*/node_modules/)?((?:@[\w.\-]+/)?[\w.\-]+)`)

// mapLibs lists the packages a sourcemap was built from.
func mapLibs(hash string, body []byte) []model.Finding {
	var m struct {
		Sources []string `json:"sources"`
	}
	if json.Unmarshal(body, &m) != nil {
		return nil
	}
	var fs []model.Finding
	seen := map[string]bool{}
	for _, src := range m.Sources {
		sm := reModule.FindStringSubmatch(src)
		if sm == nil || seen[sm[2]+"@"+sm[1]] {
			continue
		}
		seen[sm[2]+"@"+sm[1]] = true
		q, _ := json.Marshal(src) // locate the path as the map spells it
		off := strings.Index(string(body), string(q))
		if off < 0 {
			continue
		}
		fs = append(fs, libFinding(sm[2], sm[1], hash, body, off, off+len(q), 0.6))
	}
	return fs
}

func libFinding(name, version, hash string, body []byte, start, end int, conf float64) model.Finding {
	return model.Finding{
		Kind: model.Lib, Identity: strings.ToLower(name),
		Attrs:    map[string]any{"versions": set(version)},
		Evidence: []model.Evidence{model.NewEvidence(hash, body, start, end-start, "lib:signature")},
		Sources:  []string{"lib"}, Confidence: conf, Interest: 0.1,
	}
}
