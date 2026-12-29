package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Doc-vs-code drift checks. They are mechanical and cheap: a doc that names a file, a link, an
// environment variable, an HTTP route or a test script that does not exist fails here, so the docs
// cannot silently fall behind a rename. They cannot tell whether a sentence is still true; that is
// what review is for. When one fails, fix the doc (or, for an example name on purpose, the
// allow-lists below).

// docsExamples are names the docs use as examples, not as files of this repository.
var docsExamples = map[string]bool{
	"pasted.py": true, "wordcount/core.py": true, "core.py": true,
}

// docsRoutesNotBuilt are routes the docs mention only to say they do not exist.
var docsRoutesNotBuilt = map[string]bool{
	"/v1/images/edits": true,
}

type repoFiles struct {
	root string
	all  map[string]bool // slash paths relative to root
	base map[string]bool // base names
	code string          // concatenated source (tests included), scripts and workflows
	docs []string        // markdown files that are checked
}

func loadRepoFiles(t *testing.T) *repoFiles {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "README.md")); err != nil {
		t.Skip("not run from a full checkout")
	}
	r := &repoFiles{root: root, all: map[string]bool{}, base: map[string]bool{}}
	var code strings.Builder
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch rel {
			case ".git", "vendor", "node_modules", "testing/e2e/run":
				return filepath.SkipDir
			}
			return nil
		}
		r.all[rel] = true
		r.base[d.Name()] = true
		ext := filepath.Ext(rel)
		if strings.HasPrefix(rel, "docs/") {
			return nil
		}
		switch ext {
		case ".go", ".sh", ".py", ".yml", ".yaml", ".ps1", ".js":
			b, err := os.ReadFile(p)
			if err == nil {
				code.Write(b)
				code.WriteByte('\n')
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.code = code.String()
	for rel := range r.all {
		if strings.HasSuffix(rel, ".md") && (!strings.Contains(rel, "/") || strings.HasPrefix(rel, "docs/") || strings.HasPrefix(rel, "testing/")) {
			if strings.HasPrefix(rel, "docs/plans/") || strings.HasPrefix(rel, "docs/images/") {
				continue
			}
			r.docs = append(r.docs, rel)
		}
	}
	sort.Strings(r.docs)
	return r
}

func (r *repoFiles) read(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDocsLinksResolve(t *testing.T) {
	r := loadRepoFiles(t)
	link := regexp.MustCompile(`\]\(([^)#\s]+)(?:#[^)]*)?\)`)
	for _, doc := range r.docs {
		for _, m := range link.FindAllStringSubmatch(r.read(t, doc), -1) {
			l := m[1]
			if strings.HasPrefix(l, "http") || strings.HasPrefix(l, "mailto:") {
				continue
			}
			target := filepath.ToSlash(filepath.Join(filepath.Dir(doc), l))
			if !r.all[target] && !r.all[strings.TrimSuffix(target, "/")+"/"] {
				// a link to a folder is fine when something lives in it
				isDir := false
				for f := range r.all {
					if strings.HasPrefix(f, strings.TrimSuffix(target, "/")+"/") {
						isDir = true
						break
					}
				}
				if !isDir {
					t.Errorf("%s: link to %q goes nowhere", doc, l)
				}
			}
		}
	}
}

func TestDocsNamedFilesExist(t *testing.T) {
	r := loadRepoFiles(t)
	name := regexp.MustCompile("`([A-Za-z0-9_./-]+\\.(?:go|js|py|sh|ps1|yml))`")
	for _, doc := range r.docs {
		for _, m := range name.FindAllStringSubmatch(r.read(t, doc), -1) {
			n := strings.TrimPrefix(m[1], "./")
			if docsExamples[n] {
				continue
			}
			if r.all[n] || r.all["cmd/outpost/"+n] || r.all[filepath.ToSlash(filepath.Join(filepath.Dir(doc), n))] {
				continue
			}
			if !strings.Contains(n, "/") && r.base[n] {
				continue
			}
			t.Errorf("%s names `%s`, which is not in the repository", doc, n)
		}
	}
}

func TestDocsEnvVarsExist(t *testing.T) {
	r := loadRepoFiles(t)
	env := regexp.MustCompile(`\bOUTPOST_[A-Z0-9_]+\b`)
	inCode := map[string]bool{} // collected once: a search of all the code for each name took minutes under the race detector
	for _, v := range env.FindAllString(r.code, -1) {
		inCode[v] = true
	}
	for _, doc := range r.docs {
		seen := map[string]bool{}
		for _, v := range env.FindAllString(r.read(t, doc), -1) {
			if seen[v] || strings.HasSuffix(v, "_") {
				continue
			}
			seen[v] = true
			if !inCode[v] {
				t.Errorf("%s mentions %s, which no code or script reads", doc, v)
			}
		}
	}
}

// routeParam is a path parameter in a route pattern; its name is not part of the route.
var routeParam = regexp.MustCompile(`\{[^}]*\}`)

// servedRoutes reads the route patterns the program registers: every quoted path in the Go
// source that is not a test, with parameter names taken out. Tests, the web UI, scripts and
// mocks do not count: a route only they still name is not served.
func servedRoutes(t *testing.T, r *repoFiles) []string {
	t.Helper()
	lit := regexp.MustCompile(`"(?:(?:GET|POST|PUT|DELETE|PATCH) )?(/[^"\s]*)"`)
	seen := map[string]bool{}
	for rel := range r.all {
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(rel, "testing/") {
			continue
		}
		for _, m := range lit.FindAllStringSubmatch(r.read(t, rel), -1) {
			seen[strings.TrimRight(routeParam.ReplaceAllString(m[1], "{}"), "/")] = true
		}
	}
	var out []string
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// docRouteServed says whether a route named in the docs is one of the served patterns, whatever
// the parameters are called. A pattern mounted under a prefix counts (`/api/tags` in the docs
// is served as /ollama/api/tags).
func docRouteServed(route string, served []string) bool {
	n := routeParam.ReplaceAllString(route, "{}")
	for _, p := range served {
		if p == n || strings.HasSuffix(p, n) {
			return true
		}
	}
	return false
}

func TestDocsRoutesExist(t *testing.T) {
	r := loadRepoFiles(t)
	served := servedRoutes(t, r)
	route := regexp.MustCompile("`(?:GET |POST |PUT |DELETE |PATCH )?(/(?:api|v1)/[A-Za-z0-9_/{}.-]*)`")
	for _, doc := range r.docs {
		if doc == "docs/ROADMAP.md" {
			continue // history: rows name routes that later moved
		}
		seen := map[string]bool{}
		for _, m := range route.FindAllStringSubmatch(r.read(t, doc), -1) {
			p := strings.TrimRight(m[1], "/.")
			if seen[p] || docsRoutesNotBuilt[p] || strings.HasSuffix(m[1], "...") {
				continue
			}
			seen[p] = true
			if !docRouteServed(p, served) {
				t.Errorf("%s mentions route %s, which the code does not serve", doc, p)
			}
		}
	}
}

// GB-1: the check used to pass any route whose first segment exists. A route that was renamed
// or removed must be reported, also when a longer or shorter one with the same start is served.
func TestDocsRouteCheckSeesAGoneRoute(t *testing.T) {
	served := servedRoutes(t, loadRepoFiles(t))
	for route, want := range map[string]bool{
		"/api/chats/{id}/messages":      true,
		"/api/chats/{chat}/messages":    true, // the parameter's name does not matter
		"/api/tags":                     true, // served under /ollama
		"/api/chats/{id}/no-such-route": false,
		"/api/chats/{id}/message":       false, // the start of a served route is not a route
		"/api/{id}/no-such-route":       false,
		"/api/no-such-route":            false,
		"/v1/no-such-route":             false,
	} {
		if got := docRouteServed(route, served); got != want {
			t.Errorf("docRouteServed(%s) = %v, want %v", route, got, want)
		}
	}
}

func TestE2EScriptsAreDocumented(t *testing.T) {
	r := loadRepoFiles(t)
	readme := r.read(t, "testing/README.md")
	for f := range r.all {
		if strings.HasPrefix(f, "testing/e2e/") && strings.HasSuffix(f, ".py") && strings.Count(f, "/") == 2 {
			if !strings.Contains(readme, "`"+filepath.Base(f)) {
				t.Errorf("testing/README.md has no row for %s", f)
			}
		}
	}
}

// A browser script in no list of run_all.sh is never run, so it goes stale unseen (eighteen had by 2026-12-22).
func TestE2EScriptsAreRun(t *testing.T) {
	notTests := map[string]bool{"pwlaunch.py": true, "manynodes.py": true, "mock_claude.py": true, "mock_hf.py": true, "mock_github.py": true, "fake_llama_server.py": true, "rigreset.py": true, "whofixed.py": true,
		"bigpool.py":       true, // needs real llama.cpp programs and a model: realpool.sh, a job of its own in e2e.yml
		"shots.py":         true, // retakes the README screenshots
		"upgrade_drill.py": true, // has a workflow of its own
		"mixed_drill.py":   true} // upgrade_drill.py runs it
	r := loadRepoFiles(t)
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s*scripts="([^"]*)"$`).FindAllStringSubmatch(r.read(t, "testing/run_all.sh"), -1) {
		for _, f := range strings.Fields(m[1]) {
			listed[f] = true
		}
	}
	for f := range r.all {
		if b := filepath.Base(f); strings.HasPrefix(f, "testing/e2e/") && strings.HasSuffix(f, ".py") && strings.Count(f, "/") == 2 && !listed[b] && !notTests[b] {
			t.Errorf("%s is in no scripts= list of testing/run_all.sh, so nothing runs it", f)
		}
	}
	for f := range listed {
		if strings.HasSuffix(f, ".py") && !r.all["testing/e2e/"+f] {
			t.Errorf("testing/run_all.sh runs %s, which does not exist", f)
		}
	}
}

// usageCommands takes the commands for people out of the usage text in main.go: the word after
// "outpost" on each line, and the client commands listed with bars between them.
func usageCommands(t *testing.T, r *repoFiles) []string {
	t.Helper()
	src := r.read(t, "cmd/outpost/main.go")
	_, src, ok := strings.Cut(src, "\nfunc usageTo(")
	text, _, ok2 := strings.Cut(src, "\n}\n")
	if !ok || !ok2 {
		t.Fatal("usageTo() not found in main.go")
	}
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s+outpost ((?:[a-z-]+ \| )*[a-z-]+)`).FindAllStringSubmatch(text, -1) {
		for _, c := range strings.Split(m[1], " | ") {
			seen[c] = true
		}
	}
	var out []string
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// Every command that usage() lists is in the user docs.
func TestTopLevelCommandsAreDocumented(t *testing.T) {
	r := loadRepoFiles(t)
	cmds := usageCommands(t, r)
	if all := " " + strings.Join(cmds, " ") + " "; len(cmds) < 20 || !strings.Contains(all, " launch ") || !strings.Contains(all, " doctor ") {
		t.Fatalf("the usage text is not read as expected: %v", cmds)
	}
	var docs strings.Builder
	for _, d := range r.docs {
		if strings.HasPrefix(d, "docs/") || d == "README.md" {
			docs.WriteString(r.read(t, d))
		}
	}
	for _, c := range cmds {
		if !regexp.MustCompile(`outpost(\.exe|-linux-amd64)? ` + c + `\b`).MatchString(docs.String()) {
			t.Errorf("no page under docs/ documents `outpost %s`", c)
		}
	}
}
