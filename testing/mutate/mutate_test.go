//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A tiny module is broken in every way the tool knows, with one test that checks some of it.
func TestFindsWhatNoTestNotices(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for name, body := range map[string]string{
		"go.mod": "module tiny\n\ngo 1.24\n",
		"tiny.go": `package tiny

import "errors"

func Price(n, each int) (int, error) {
	if n < 0 || each < 0 {
		return 0, errors.New("negative")
	}
	total := n * each
	if total > 100 { // no test buys this much
		total -= 10
	}
	return total, nil
}

func Unused(a, b int) int { return a + b }

func Loop(n int) (s int) {
	for i := 0; i < n; i++ {
		s += i
	}
	return s
}
`,
		"tiny_test.go": `package tiny

import "testing"

func TestPrice(t *testing.T) {
	if p, err := Price(3, 4); p != 12 || err != nil {
		t.Fatal(p, err)
	}
	if _, err := Price(-1, 4); err == nil {
		t.Fatal("negative count")
	}
	if Loop(3) != 3 {
		t.Fatal("loop")
	}
}
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := newFilter("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	r := &runner{out: t.TempDir()}
	if err := r.run("./...", want, 0, 1, 2, false, false); err != nil {
		t.Fatal(err)
	}
	all, err := r.results()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, x := range all {
		got[x.Op+" "+x.Src] = x.Status
	}
	for what, status := range map[string]string{
		"if-false n < 0 || each < 0":       "killed",
		"or-drop n < 0":                    "killed",
		"or-drop each < 0":                 "untested",
		"arith n * each":                   "killed",
		`ret-noerr errors.New("negative")`: "killed",
		"if-true total > 100":              "killed",
		"if-false total > 100":             "untested",
		"delete total -= 10":               "untested",
		"arith a + b":                      "untested",
		"loop-skip i < n":                  "killed",
		"delete s += i":                    "killed",
	} {
		if got[what] != status {
			t.Errorf("%s: %q, want %q", what, got[what], status)
		}
	}
	if len(all) != len(r.muts) {
		t.Errorf("%d results for %d breaks", len(all), len(r.muts))
	}
	// A second run has nothing left to do. With a test for what went unnoticed, -retry tries only that again.
	lines := func() int {
		b, _ := os.ReadFile(r.resultsFile())
		return strings.Count(string(b), "\n")
	}
	before := lines()
	if err := (&runner{out: r.out}).run("./...", want, 0, 1, 2, false, false); err != nil || lines() != before {
		t.Fatalf("a second run: %v, %d results, then %d", err, before, lines())
	}
	missed := 0
	for _, x := range all {
		if !x.noticed() {
			missed++
		}
	}
	if err := os.WriteFile("more_test.go", []byte("package tiny\n\nimport \"testing\"\n\nfunc TestUnused(t *testing.T) {\n\tif Unused(1, 2) != 3 {\n\t\tt.Fatal()\n\t}\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (&runner{out: r.out}).run("./...", want, 0, 1, 2, true, false); err != nil || lines() != before+missed {
		t.Fatalf("retry: %v, tried %d, want %d", err, lines()-before, missed)
	}
	all, err = r.results()
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range all {
		if x.Op == "arith" && x.Src == "a + b" && x.Status != "killed" {
			t.Errorf("a + b after adding a test: %s", x.Status)
		}
	}
}
