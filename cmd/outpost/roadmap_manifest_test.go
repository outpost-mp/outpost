package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The lab "features" stage (testing/lab_suite.py) maps every roadmap item to what tests it. The numbered table in
// docs/ROADMAP.md is frozen (its rows are keyed in testing/features/manifest.json); new items are one file each in
// docs/roadmap/<slug>.md whose front matter holds the same mapping, so parallel PRs never edit the same line.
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
	stages := map[string]bool{"smoke": true, "inspect": true, "update": true, "pool": true, "share": true, "chaos": true, "benchmark": true, "attack": true}
	validate := func(k string, checks, e2e, stg []string, manual string) {
		if len(checks)+len(e2e)+len(stg) == 0 && strings.TrimSpace(manual) == "" {
			t.Errorf("%s has no check and no manual reason", k)
		}
		for _, c := range checks {
			if !ids[c] {
				t.Errorf("%s names unknown check %q (testing/lab_checks)", k, c)
			}
		}
		for _, e := range e2e {
			if _, err := os.Stat(filepath.Join(root, "testing", "e2e", e)); err != nil {
				t.Errorf("%s names missing e2e script %s", k, e)
			}
		}
		for _, s := range stg {
			if !stages[s] {
				t.Errorf("%s names unknown stage %q", k, s)
			}
		}
	}
	for _, k := range keys {
		r, ok := man.Rows[k]
		if !ok {
			t.Errorf("roadmap table row %s has no manifest entry. The numbered table is frozen: do not add rows; add docs/roadmap/<name>.md instead (see docs/roadmap/README.md)", k)
			continue
		}
		validate("manifest row "+k, r.Checks, r.E2E, r.Stages, r.Manual)
	}
	items, _ := filepath.Glob(filepath.Join(root, "docs", "roadmap", "*.md"))
	nItems := 0
	for _, f := range items {
		name := filepath.Base(f)
		if name == "README.md" {
			continue
		}
		nItems++
		slug := strings.TrimSuffix(name, ".md")
		if !regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`).MatchString(slug) {
			t.Errorf("docs/roadmap/%s: file name must be a lowercase-hyphen slug", name)
		}
		b, _ := os.ReadFile(f)
		fm := parseItemFrontMatter(string(b))
		if fm == nil {
			t.Errorf("docs/roadmap/%s: missing front matter (--- block with title, status, size)", name)
			continue
		}
		for _, req := range []string{"title", "status", "size"} {
			if strings.TrimSpace(fm[req]) == "" {
				t.Errorf("docs/roadmap/%s: front matter lacks %s", name, req)
			}
		}
		validate("roadmap item "+slug, splitList(fm["checks"]), splitList(fm["e2e"]), splitList(fm["stages"]), fm["manual"])
	}
	t.Logf("%d legacy rows, %d named items", len(keys), nItems)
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

// parseItemFrontMatter reads the "key: value" lines between the leading --- lines of a docs/roadmap item file.
// testing/lab_suite.py parses the same format; keep them in step.
func parseItemFrontMatter(s string) map[string]string {
	if !strings.HasPrefix(s, "---\n") {
		return nil
	}
	end := strings.Index(s[4:], "\n---")
	if end < 0 {
		return nil
	}
	fm := map[string]string{}
	for _, line := range strings.Split(s[4:4+end], "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			fm[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return fm
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
