package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Temporary files left in releases/ by an interrupted upload or GitHub download are removed at start;
// real releases and anything else stay.
func TestLoadReleasesRemovesLeftoverTempFiles(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	dir := c.releasesDir()
	if err := os.MkdirAll(filepath.Join(dir, "linux-amd64"), 0o700); err != nil {
		t.Fatal(err)
	}
	keep := []string{filepath.Join("linux-amd64", "release.json"), "notes.txt"}
	gone := []string{".upload-123", ".github-456"}
	for _, f := range append(append([]string{}, keep...), gone...) {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(`{"platform":"linux-amd64","version":"1.0.0"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(c.releasePath("linux-amd64"), []byte("program"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.loadReleases()
	for _, f := range gone {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s was not removed", f)
		}
	}
	for _, f := range keep {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s was removed: %v", f, err)
		}
	}
	if c.releases["linux-amd64"] == nil {
		t.Error("the real release was not loaded")
	}
}
