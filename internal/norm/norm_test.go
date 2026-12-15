package norm

import (
	"encoding/json"
	"os"
	"testing"
)

// Golden cases live in testdata so the normalization table can grow without touching code.
func TestEndpointGolden(t *testing.T) {
	data, err := os.ReadFile("../../testdata/normalize/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		In, Origin, Path string
		Skip             bool
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		origin, path, _, ok := Endpoint(c.In)
		if c.Skip {
			if ok {
				t.Errorf("%q: want skipped, got %q %q", c.In, origin, path)
			}
			continue
		}
		if !ok || origin != c.Origin || path != c.Path {
			t.Errorf("%q: got (%q, %q, ok=%v), want (%q, %q)", c.In, origin, path, ok, c.Origin, c.Path)
		}
	}
}
