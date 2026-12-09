package main

import (
	"encoding/json"
	"io/fs"
	"path"
	"strings"
	"testing"
)

// The web app manifest makes "Add to Home Screen" open Outpost without the address bar. It must parse, be linked from
// index.html, and every icon it names must be in the embedded UI.
func TestWebManifestAndIcons(t *testing.T) {
	static, err := fs.Sub(webFS, "web")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := fs.ReadFile(static, "manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Name, StartURL, Display string
		Icons                   []struct{ Src, Sizes, Type string }
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Name == "" || m.Display != "standalone" || len(m.Icons) == 0 {
		t.Fatalf("manifest incomplete: %+v", m)
	}
	idx, _ := fs.ReadFile(static, "index.html")
	if !strings.Contains(string(idx), `rel="manifest" href="manifest.json"`) {
		t.Error("index.html does not link the manifest")
	}
	for _, ic := range m.Icons {
		if _, err := fs.Stat(static, path.Clean(ic.Src)); err != nil {
			t.Errorf("icon %s: %v", ic.Src, err)
		}
	}
}
