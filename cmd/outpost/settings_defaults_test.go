package main

import (
	"encoding/json"
	"testing"
)

// The Settings page marks a setting as changed when it differs from settingsDefaults, so on a fresh
// controller every marked setting must read exactly its default: otherwise a new install shows "Changed"
// on fields nobody touched.
func TestSettingsDefaultsMatchAFreshView(t *testing.T) {
	c := stubController(t, "", "", "")
	c.settings = defaultSettings()
	view := c.settingsView()
	// Compare as JSON, the form the page sees (numbers and booleans the same on both sides).
	vb, _ := json.Marshal(view)
	var got map[string]any
	json.Unmarshal(vb, &got)
	defs, ok := got["defaults"].(map[string]any)
	if !ok || len(defs) < 20 {
		t.Fatalf("defaults missing from the view: %v", got["defaults"])
	}
	for k, want := range defs {
		have, ok := got[k]
		if !ok {
			t.Errorf("default %q has no setting of that name in the view", k)
			continue
		}
		if hb, _ := json.Marshal(have); string(hb) != defJSON(want) {
			t.Errorf("fresh %q is %s, default says %s", k, hb, defJSON(want))
		}
	}
}

func defJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
