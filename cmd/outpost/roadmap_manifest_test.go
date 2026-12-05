package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The lab "features" stage (testing/lab_suite.py) maps every roadmap row to what tests it. A new row without a
// manifest entry, or an entry for a row that no longer exists, fails here, so features cannot slip past the suite.
func TestRoadmapRowsHaveManifestEntries(t *testing.T) {
	root := filepath.Join("..", "..")
	road, err := os.ReadFile(filepath.Join(root, "docs", "ROADMAP.md"))
	if err != nil {
		t.Skip("docs/ROADMAP.md not available")
	}
	rowRe := regexp.MustCompile(`(?m)^\| (\d+) \|`)
	seen := map[string]int{}
	var keys []string
	for _, m := range rowRe.FindAllStringSubmatch(string(road), -1) {
		seen[m[1]]++
		k := m[1]
		if seen[m[1]] > 1 {
			k += "#" + string(rune('0'+seen[m[1]]))
		}
		keys = append(keys, k)
	}
	if len(keys) < 60 {
		t.Fatalf("found only %d roadmap rows; did the table format change?", len(keys))
	}
	raw, err := os.ReadFile(filepath.Join(root, "testing", "features", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var man struct {
		Rows map[string]struct {
			Title  string   `json:"title"`
			Checks []string `json:"checks"`
			E2E    []string `json:"e2e"`
			Stages []string `json:"stages"`
			Manual string   `json:"manual"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(raw, &man); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join(root, "testing", "lab_checks", "*.py"))
	idRe := regexp.MustCompile(`@check\("([^"]+)"`)
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for _, m := range idRe.FindAllStringSubmatch(string(b), -1) {
			ids[m[1]] = true
		}
	}
	stages := map[string]bool{"smoke": true, "inspect": true, "update": true, "pool": true}
	for _, k := range keys {
		r, ok := man.Rows[k]
		if !ok {
			t.Errorf("roadmap row %s has no entry in testing/features/manifest.json (add checks, e2e, stages or a manual reason)", k)
			continue
		}
		if len(r.Checks)+len(r.E2E)+len(r.Stages) == 0 && strings.TrimSpace(r.Manual) == "" {
			t.Errorf("manifest row %s has no check and no manual reason", k)
		}
		for _, c := range r.Checks {
			if !ids[c] {
				t.Errorf("manifest row %s names unknown check %q (testing/lab_checks)", k, c)
			}
		}
		for _, e := range r.E2E {
			if _, err := os.Stat(filepath.Join(root, "testing", "e2e", e)); err != nil {
				t.Errorf("manifest row %s names missing e2e script %s", k, e)
			}
		}
		for _, s := range r.Stages {
			if !stages[s] {
				t.Errorf("manifest row %s names unknown stage %q", k, s)
			}
		}
	}
	want := map[string]bool{}
	for _, k := range keys {
		want[k] = true
	}
	for k := range man.Rows {
		if !want[k] {
			t.Errorf("manifest row %s is not in docs/ROADMAP.md any more", k)
		}
	}
}
