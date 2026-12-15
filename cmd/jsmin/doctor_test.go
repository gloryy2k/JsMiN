package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestDoctor(t *testing.T) {
	t.Setenv("JSMIN_HOME", t.TempDir())
	var out bytes.Buffer
	code := run([]string{"doctor", "--json", "--jadx", filepath.Join(t.TempDir(), "nope")}, &out, &bytes.Buffer{})
	var env struct {
		Data struct{ Checks []check } `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatal(err, out.String())
	}
	got := map[string]bool{}
	for _, c := range env.Data.Checks {
		got[c.Name] = c.OK
	}
	if len(got) != 5 || !got["store"] || got["jadx"] || code != exitReview {
		t.Fatalf("checks %v code %d: a missing jadx must show and exit 1", got, code)
	}
}
