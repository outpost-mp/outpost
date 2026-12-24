package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// realPBKDF2Iter is what the program starts with: package variables are set before TestMain lowers it for the tests.
var realPBKDF2Iter = pbkdf2Iter

// The tests hash passwords with few rounds; the real program must not. OWASP asks for at least 600,000 rounds of
// PBKDF2-SHA256, and no code outside the tests may set the number.
func TestPasswordRoundsInTheRealProgram(t *testing.T) {
	if realPBKDF2Iter < 600000 {
		t.Errorf("the program hashes passwords with %d rounds, want at least 600000", realPBKDF2Iter)
	}
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no source files found: %v", err)
	}
	change := regexp.MustCompile(`&pbkdf2Iter\b|\bpbkdf2Iter\s*(?:[-+*/%&|^]|<<|>>|&\^)?=[^=]|\bpbkdf2Iter\s*(?:\+\+|--|,.*[^=!<>]=[^=])`)
	declared := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if !strings.Contains(line, "pbkdf2Iter") {
				continue
			}
			if line == "var pbkdf2Iter = 600000" {
				declared++
			} else if change.MatchString(line) {
				t.Errorf("%s changes the number of password rounds: %s", f, strings.TrimSpace(line))
			}
		}
	}
	if declared != 1 {
		t.Errorf("found %d plain declarations of pbkdf2Iter, want 1", declared)
	}
}
