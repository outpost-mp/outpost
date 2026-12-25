//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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
	// Only a chosen test: what it does not notice keeps the word of all tests, and their record stays.
	record, _ := os.ReadFile(filepath.Join(r.out, "tests.json"))
	if err := (&runner{out: r.out, only: regexp.MustCompile("^TestPrice$")}).run("./...", want, 0, 1, 2, true, false); err != nil || lines() != before+missed {
		t.Fatalf("retry with a chosen test: %v, tried %d, want %d", err, lines()-before, missed)
	}
	if now, err := r.results(); err != nil || !slices.Equal(now, all) {
		t.Errorf("a chosen test that notices nothing new changed the results: %v\n%v\n%v", err, now, all)
	}
	if now, _ := os.ReadFile(filepath.Join(r.out, "tests.json")); string(now) != string(record) {
		t.Error("the record of all tests was replaced")
	}
	before = lines()
	if err := (&runner{out: r.out, only: regexp.MustCompile("Unused")}).run("./...", want, 0, 1, 2, true, false); err != nil || lines() != before+missed {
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

// -since: only the lines that differ from where this tree left the other branch.
func TestChangedLines(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	git := func(args ...string) {
		t.Helper()
		if b, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.local"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "base")
	write("go.mod", "module tiny\n\ngo 1.24\n")
	write("a.go", "package tiny\n\nvar a = 1\n\nvar b = 2\n")
	write("gone.go", "package tiny\n\nvar z = 1\n")
	git("add", ".")
	git("commit", "-qm", "one")
	git("checkout", "-qb", "work")
	write("a.go", "package tiny\n\nvar a = 1\n\nvar b = 3\nvar c = 4\n")
	git("commit", "-qam", "two")
	git("checkout", "-q", "base") // moves on: not a change of this tree
	write("a.go", "package tiny\n\nvar a = 9\n\nvar b = 2\n")
	git("commit", "-qam", "three")
	git("checkout", "-q", "work")
	write("a.go", "package tiny // not committed\n\nvar a = 1\n\nvar b = 3\nvar c = 4\n")
	write("n\u00e9w.go", "package tiny\n\nvar n = 1")
	if err := os.Remove("gone.go"); err != nil {
		t.Fatal(err)
	}
	got, err := changedLines("base")
	if err != nil {
		t.Fatal(err)
	}
	var list []string
	for l := range got {
		list = append(list, l)
	}
	slices.Sort(list)
	if want := []string{"a.go:1", "a.go:5", "a.go:6", "n\u00e9w.go:1", "n\u00e9w.go:2", "n\u00e9w.go:3"}; !slices.Equal(list, want) {
		t.Errorf("%q, want %q", list, want)
	}
	if _, err := changedLines("no-such-branch"); err == nil {
		t.Error("an unknown branch gave no error")
	}
	f, err := newFilter("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.lines = got
	if !f.match(mutant{File: "a.go", Line: 5}) || f.match(mutant{File: "a.go", Line: 3}) || f.match(mutant{File: "b.go", Line: 5}) {
		t.Error("the filter does not go by the changed lines")
	}
}
