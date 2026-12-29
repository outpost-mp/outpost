package main

// What a project's files suggest for its setup and test commands, shown beside the boxes in its settings. Nothing is
// saved and nothing runs: a person picks it up or does not.

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var makeTestTarget = regexp.MustCompile(`(?m)^test[ \t]*:($|[^=])`)

// suggestCommands reads the files in repo. An empty word means the files do not say.
func suggestCommands(repo string) (setup, test string) {
	has := map[string]bool{}
	pytest := false
	for _, f := range listRepo(repo) {
		has[f.Path] = true
		if !pytest && strings.HasSuffix(f.Path, ".py") && isTestFilePath(f.Path) {
			pytest = bytes.Contains(readStart(filepath.Join(repo, filepath.FromSlash(f.Path))), []byte("pytest"))
		}
	}
	test = usualTestCommand(repo)
	switch {
	case has["go.mod"]:
		setup = "go mod download"
	case has["Cargo.toml"]:
		setup = "cargo fetch"
	case has["package.json"]:
		if has["package-lock.json"] {
			setup = "npm ci"
		}
		// With dependencies usualTestCommand says nothing, because the tests need the install first: that is the setup.
		if npmTestScript, _ := npmTests(filepath.Join(repo, "package.json")); test == "" && npmTestScript {
			if test = "npm test"; setup == "" {
				setup = "npm install"
			}
		}
	}
	if test == "" && pytest {
		test = "python3 -m pytest -q"
		pip := "pip install pytest"
		if has["requirements.txt"] {
			pip = "pip install -r requirements.txt pytest"
		}
		if setup != "" {
			pip = setup + " && " + pip // the packages of the other language are needed too
		}
		setup = pip
	}
	if test == "" && has["Makefile"] && makeTestTarget.Match(readStart(filepath.Join(repo, "Makefile"))) {
		test = "make test"
	}
	return setup, test
}

// readStart is the beginning of a file, enough to say what it is for.
func readStart(file string) []byte {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	b := make([]byte, 64<<10)
	n, _ := f.Read(b)
	return b[:n]
}

// handleSuggestCommands: GET /api/projects/{id}/suggested-commands.
func (c *Controller) handleSuggestCommands(w http.ResponseWriter, r *http.Request) {
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	setup, test := suggestCommands(p.repoDir())
	writeJSON(w, 200, map[string]string{"setup_command": setup, "test_command": test})
}
