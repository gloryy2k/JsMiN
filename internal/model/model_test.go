package model

import (
	"slices"
	"testing"
)

// Two entities built from one decoded finding share its maps and evidence array:
// merging into one must not change the other.
func TestMergeDoesNotAlias(t *testing.T) {
	f := Finding{Attrs: map[string]any{"methods": []string{"GET"}}, Observations: map[string]any{},
		Evidence: make([]Evidence, 1, 4)}
	a, b := f, f
	a = Merge(a, Finding{Attrs: map[string]any{"methods": []string{"POST"}, "params": []string{"q"}},
		Evidence: []Evidence{{Asset: "x", Offset: 1}}})
	b = Merge(b, Finding{Evidence: []Evidence{{Asset: "y", Offset: 2}}})
	if ms, _ := Strings(f.Attrs["methods"]); !slices.Equal(ms, []string{"GET"}) || f.Attrs["params"] != nil {
		t.Errorf("shared attrs changed: %v", f.Attrs)
	}
	if a.Evidence[1].Asset != "x" || b.Evidence[1].Asset != "y" {
		t.Errorf("evidence overwritten: a=%v b=%v", a.Evidence, b.Evidence)
	}
}
