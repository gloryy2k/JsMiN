// Package model holds the Finding contract every other package reads (CLAUDE.md §4).
package model

import (
	"maps"
	"slices"
	"sort"
)

const (
	SchemaVersion = "1"
	MaxSnippet    = 300
)

// AnalyzerVersion: bump when extraction changes; findings are recomputed from assets.
// A var only so tests can simulate an upgrade.
var AnalyzerVersion = "a15"

type Kind string

const (
	Endpoint Kind = "endpoint"
	Secret   Kind = "secret"
	Param    Kind = "param"
	Route    Kind = "route"
	Lib      Kind = "lib"
	Host     Kind = "host"
	// GraphQLOp: "<query|mutation|subscription> <Name>"; attrs variables, root_fields.
	GraphQLOp Kind = "graphql_op"
)

// Evidence points at real bytes: content(Asset)[Offset:Offset+Length] starts with Snippet.
type Evidence struct {
	Asset     string `json:"asset"`
	Offset    int    `json:"offset"`
	Length    int    `json:"length"`
	Snippet   string `json:"snippet"`
	Extractor string `json:"extractor"`
}

// NewEvidence builds evidence for content[off:off+n], with the snippet capped at MaxSnippet.
func NewEvidence(asset string, content []byte, off, n int, extractor string) Evidence {
	end := off + min(n, MaxSnippet)
	return Evidence{Asset: asset, Offset: off, Length: n, Snippet: string(content[off:end]), Extractor: extractor}
}

// Valid is invariant #3: the evidence must point at bytes that really exist in the asset.
func (e Evidence) Valid(content []byte) bool {
	if e.Offset < 0 || e.Length <= 0 || e.Offset+e.Length > len(content) {
		return false
	}
	return string(content[e.Offset:e.Offset+min(e.Length, MaxSnippet)]) == e.Snippet
}

// Finding is one piece of attack surface found in one asset.
// Attrs take part in "changed"; Observations never do.
type Finding struct {
	Kind         Kind           `json:"kind"`
	Identity     string         `json:"identity"`
	Attrs        map[string]any `json:"attrs"`
	Observations map[string]any `json:"observations,omitempty"`
	Evidence     []Evidence     `json:"evidence"`
	Sources      []string       `json:"sources"`
	Confidence   float64        `json:"confidence"`
	Interest     float64        `json:"interest"`
}

// Key is the entity key inside a project.
func (f Finding) Key() string { return string(f.Kind) + "\x00" + f.Identity }

// Merge folds b into a (same Key): sets are unioned, evidence deduplicated, scores take the max.
// Merge never writes into a's maps or evidence array: the store builds one entity per
// resolved origin from the same decoded finding, so they share them.
func Merge(a, b Finding) Finding {
	a.Evidence = slices.Clip(a.Evidence)
	a.Attrs = mergeMap(a.Attrs, b.Attrs)
	a.Observations = mergeMap(a.Observations, b.Observations)
	for _, e := range b.Evidence {
		dup := false
		for _, x := range a.Evidence {
			if x.Asset == e.Asset && x.Offset == e.Offset {
				dup = true
				break
			}
		}
		if !dup {
			a.Evidence = append(a.Evidence, e)
		}
	}
	a.Sources = Union(a.Sources, b.Sources)
	a.Confidence = max(a.Confidence, b.Confidence)
	a.Interest = max(a.Interest, b.Interest)
	return a
}

func mergeMap(a, b map[string]any) map[string]any {
	a = maps.Clone(a)
	if a == nil {
		a = map[string]any{}
	}
	for k, bv := range b {
		av, ok := a[k]
		if !ok {
			a[k] = bv
			continue
		}
		as, aok := Strings(av)
		bs, bok := Strings(bv)
		if aok && bok {
			a[k] = Union(as, bs)
		}
	}
	return a
}

// Strings accepts []string and the []any that JSON decoding produces.
func Strings(v any) ([]string, bool) {
	switch x := v.(type) {
	case []string:
		return x, true
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			s, ok := e.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

// Union returns the sorted set of a ∪ b without empty strings.
func Union(a, b []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range append(append([]string{}, a...), b...) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
