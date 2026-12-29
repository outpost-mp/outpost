package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSuggestCommands(t *testing.T) {
	for name, c := range map[string]struct {
		files       map[string]string
		setup, test string
	}{
		"go":                   {map[string]string{"go.mod": "module x", "a_test.go": "package x"}, "go mod download", "go vet ./... && go test ./..."},
		"node with packages":   {map[string]string{"package.json": `{"scripts":{"test":"jest"},"devDependencies":{"jest":"1"}}`, "package-lock.json": "{}"}, "npm ci", "npm test"},
		"node without scripts": {map[string]string{"package.json": `{}`}, "", ""},
		"npm's placeholder":    {map[string]string{"package.json": `{"scripts":{"test":"echo \"Error: no test specified\" && exit 1"},"dependencies":{"a":"1"}}`}, "", ""},
		"node and pytest":      {map[string]string{"package.json": `{"dependencies":{"a":"1"}}`, "package-lock.json": "{}", "tests/test_a.py": "import pytest\n"}, "npm ci && pip install pytest", "python3 -m pytest -q"},
		"pytest":               {map[string]string{"tests/test_a.py": "import pytest\n", "requirements.txt": "x"}, "pip install -r requirements.txt pytest", "python3 -m pytest -q"},
		"unittest":             {map[string]string{"tests/test_a.py": "import unittest\n"}, "", "python3 -m unittest discover -s tests"},
		"make":                 {map[string]string{"Makefile": "all:\n\ttrue\ntest: all\n\ttrue\n"}, "", "make test"},
		"nothing to go by":     {map[string]string{"README.md": "hi", "Makefile": "test := 1\n"}, "", ""},
	} {
		dir := t.TempDir()
		for f, body := range c.files {
			p := filepath.Join(dir, filepath.FromSlash(f))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if setup, test := suggestCommands(dir); setup != c.setup || test != c.test {
			t.Errorf("%s: suggestCommands = %q, %q; want %q, %q", name, setup, test, c.setup, c.test)
		}
	}
}
