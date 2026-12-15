package record

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// tint changes only browser.theme.user_color: the person's logins and settings stay.
func TestTintKeepsPreferences(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "Default", "Preferences")
	if err := tint(dir, "admin"); err != nil { // fresh profile: no Preferences yet
		t.Fatal(err)
	}
	os.WriteFile(p, []byte(`{"profile":{"name":"x"},"browser":{"theme":{"color_variant":1},"show_home_button":true}}`), 0o600)
	if err := tint(dir, "admin"); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	b, _ := os.ReadFile(p)
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	br := got["browser"].(map[string]any)
	th := br["theme"].(map[string]any)
	if th["user_color"] != float64(int32(roleColor("admin"))) || th["color_variant"] != float64(1) ||
		br["show_home_button"] != true || got["profile"].(map[string]any)["name"] != "x" {
		t.Fatalf("preferences: %s", b)
	}
	if roleColor("admin") == roleColor("anon") || roleColor("admin") != roleColor("admin") {
		t.Error("admin and anon must differ; a role keeps its colour")
	}
}
