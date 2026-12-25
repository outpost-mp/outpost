package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What .outpostignore hides is out of the reach of an agent's tools, and the agent is told so.
func TestAnAgentIsKeptFromHiddenFiles(t *testing.T) {
	r, a := agentRig(t, func(string) (*ExecOutput, error) { return &ExecOutput{StdoutTail: "ran"}, nil })
	repo := r.task.repoDir()
	for f, text := range map[string]string{
		".outpostignore": "# private\nsecrets/\n*.env\nkeep/*\n!keep/open.txt\ntop/one.txt\n", "secrets/key.txt": "hush", "app.env": "TOKEN=hush",
		"keep/a.txt": "hush", "keep/open.txt": "fine", "src/env.py": "x = 1 # hush is not here", "src/top/one.txt": "fine", "secretsfile.txt": "fine", "top/one.txt": "hush", "top/two.txt": "fine",
		"node_modules/p/index.js": "hush",
	} {
		writeAt(t, filepath.Join(repo, f), text)
	}
	if err := os.Symlink("secrets/key.txt", filepath.Join(repo, "link.txt")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink("secrets", filepath.Join(repo, "ld")); err != nil {
		t.Skip(err)
	}
	const says = "hidden from you by .outpostignore"
	refused := func(name string, args map[string]any) {
		t.Helper()
		if got := a.do(name, args); !strings.HasPrefix(got, "error: ") || !strings.Contains(got, says) || strings.Contains(got, "hush") {
			t.Errorf("%s %v: %s", name, args, got)
		}
	}
	for _, p := range []string{"secrets/key.txt", "./secrets/key.txt", "src/../secrets/key.txt", "app.env", "keep/a.txt", "link.txt", "secrets", "secrets/not-there.txt",
		"../" + filepath.Base(repo) + "/top/one.txt", "top/one.txt"} {
		refused("read_file", map[string]any{"path": p})
	}
	for _, name := range []string{"write_file", "append_file", "edit_file"} {
		refused(name, map[string]any{"path": "app.env", "content": "x", "old_text": "TOKEN=hush", "new_text": "x", "shrink": true})
	}
	refused("write_file", map[string]any{"path": "secrets/new.txt", "content": "x"})
	refused("write_file", map[string]any{"path": "ld/new.txt", "content": "x"})
	refused("list_files", map[string]any{"dir": "secrets"})
	refused("list_files", map[string]any{"dir": "ld"})
	refused("search", map[string]any{"pattern": "hush", "dir": "secrets/"})
	if err := os.Symlink(".outpostignore", filepath.Join(repo, "rules")); err != nil {
		t.Skip(err)
	}
	for _, name := range []string{"write_file", "append_file", "edit_file"} {
		for _, p := range []string{"./.outpostignore", ".OutpostIgnore", "rules"} {
			if got := a.do(name, map[string]any{"path": p, "content": "!secrets/", "old_text": "secrets/", "new_text": "", "shrink": true}); !strings.Contains(got, "only a person changes it") {
				t.Errorf("%s of the list itself as %s: %s", name, p, got)
			}
		}
	}
	if got := a.do("read_file", map[string]any{"path": "node_modules/p/index.js"}); !strings.Contains(got, "never shown to models") {
		t.Errorf("node_modules: %s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "app.env")); string(b) != "TOKEN=hush" {
		t.Errorf("app.env is now %q", b)
	}

	list := a.do("list_files", nil)
	for _, hidden := range []string{"key.txt", "app.env", "a.txt", "node_modules"} {
		if strings.Contains(list, hidden) {
			t.Errorf("%s is listed:\n%s", hidden, list)
		}
	}
	if !strings.Contains(list, "keep/open.txt") || !strings.Contains(list, "secretsfile.txt") || !strings.Contains(list, "hides them from you: 4 files.") {
		t.Errorf("the list is\n%s", list)
	}
	if got := a.do("search", map[string]any{"pattern": "hush"}); strings.Count(got, "hush") != 1 || !strings.Contains(got, "src/env.py") {
		t.Errorf("search: %s", got)
	}
	if got := a.do("search", map[string]any{"pattern": "nowhere"}); !strings.Contains(got, "no matches") || !strings.Contains(got, "4 files") {
		t.Errorf("search without a match: %s", got)
	}
	if got := a.do("read_file", map[string]any{"path": "keep/open.txt"}); got != "fine" {
		t.Errorf("a file shown again by a ! line: %s", got)
	}
	if got := a.do("list_files", map[string]any{"dir": "keep"}); !strings.HasPrefix(got, "keep/open.txt") {
		t.Errorf("a folder with one visible file: %s", got)
	}

	// Commands use the hidden files; only the ones that would just print them are refused.
	for _, cmd := range []string{"cat app.env", "ls && head -n 3 ./secrets/key.txt", "grep -r token secrets/", "cat 'secrets/'*", "sudo cat app.env | sort", "cat < app.env", "FOO=1 grep -n -e TOKEN app.env",
		"sed -n 1,5p top/one.txt", "cat top/one*", `grep -E "TOKEN|x y" app.env`, "grep -c TOKEN app.env", "cd secrets && cat key.txt", "cat -A app.env", "awk '{print $1}' app.env"} {
		refused("run", map[string]any{"command": cmd})
	}
	for _, cmd := range []string{"python3 src/env.py --config app.env", "cat src/env.py", "make deps && cat node_modules/other/package.json", "grep -r x .", "make test",
		"grep -rn foo . | grep -v secrets", "ls -R | grep app.env", "grep -r --exclude-dir secrets foo src", "grep x src/env.py > app.env", "cat top/*",
		"make build && cat app.env", "go2 run ./sort app.env", "cd src && cat top/one.txt", "grep -rne secrets src", "cat src/env.py # not app.env", "grep -q x app.env && make test", "sed -i s/x/y/ app.env && cat src/env.py"} {
		if got := a.do("run", map[string]any{"command": cmd}); got != "exit code 0\nran" {
			t.Errorf("%s: %s", cmd, got)
		}
	}
	if got := a.browse(t.Context(), "secrets/key.txt", nil); !strings.Contains(got, says) {
		t.Errorf("browse: %s", got)
	}
	if got := a.browse(t.Context(), "keep", nil); !strings.Contains(got, "must be a file") {
		t.Errorf("browse a folder: %s", got)
	}
	page := func(address string) string {
		b, _ := json.Marshal(browseResult{URL: address, Text: "hush"})
		return formatBrowseOutput(repo, &ExecOutput{StdoutTail: string(b)}, 4000)
	}
	if got := page("file:///work/job-1/secrets/key.txt?a#b"); !strings.Contains(got, says) || strings.Contains(got, "hush") {
		t.Errorf("a page that led on to a hidden file: %s", got)
	}
	for _, ok := range []string{"file:///work/job-1/src/top/one.txt", "file:///work/job-1/keep/open.txt", "http://127.0.0.1:8000/x"} {
		if got := page(ok); !strings.Contains(got, "hush") {
			t.Errorf("%s: %s", ok, got)
		}
	}
	if got := agentSees(repo, []string{"app.env", "src/env.py"}); len(got) != 1 || got[0] != "src/env.py" {
		t.Errorf("deleted files named to the agent: %v", got)
	}

	// A file that this change deleted stays hidden too.
	r.task.mu.Lock()
	r.task.Status = "running"
	r.task.mu.Unlock()
	if err := os.Remove(filepath.Join(repo, "app.env")); err != nil {
		t.Fatal(err)
	}
	refused("read_file", map[string]any{"path": "app.env"})
}

// Without a .outpostignore nothing changes, but for .git and node_modules.
func TestAnAgentSeesEverythingElse(t *testing.T) {
	repo := t.TempDir()
	writeAt(t, filepath.Join(repo, "x"), "1")
	writeAt(t, filepath.Join(repo, "dir", "x"), "1")
	for _, p := range []string{"", ".", "x", "dir", "dir/x", "new.txt", "../out", "/etc/passwd"} {
		if got := hiddenFile(repo, p); got != "" {
			t.Errorf("%q: %s", p, got)
		}
	}
	if got := listFilesText(repo, ""); strings.Contains(got, "hides") {
		t.Error(got)
	}
	writeAt(t, filepath.Join(repo, ".outpostignore"), "*\n!*.go\n!.outpostignore\n!src/\nx\n")
	writeAt(t, filepath.Join(repo, "src", "a.go"), "package a")
	for p, want := range map[string]bool{"src/a.go": false, "src": false, "x": true, "dir": true} {
		if got := hiddenFile(repo, p); (got != "") != want {
			t.Errorf("%s: %q", p, got)
		}
	}
}

// A fix that comes as file blocks, from the agent or from the single request that stands in for it, is held to the same.
func TestFixBlocksForHiddenFilesAreIgnored(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls++; calls == 2 { // the second round's agent: no tools with this model
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"message":"tools are not supported by this model"}}`))
			return
		}
		w.Write([]byte(`{"content":[{"type":"text","text":"<<<FILE app.env>>>\nx\n<<<END>>>\n<<<FILE .outpostignore>>>\nx\n<<<END>>>\n<<<FILE calc.go>>>\npackage calc\n<<<END>>>"}],"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	c := &Controller{dataDir: t.TempDir()}
	enc, _ := c.encrypt("sk-test")
	c.settings = defaultSettings()
	c.settings.AnthropicKeyEnc = enc
	for round := range 2 {
		tk := agentTask(t, map[string]string{"calc.go": "old", "app.env": "TOKEN", ".outpostignore": "*.env\n"})
		changed, err := c.fixOnce(context.Background(), tk, tk.Plan, "go test ./...", "FAIL", nil, 0)
		if err != nil || len(changed) != 1 || changed[0] != "calc.go" {
			t.Errorf("round %d: changed %v, %v", round, changed, err)
		}
		for f, want := range map[string]string{"app.env": "TOKEN", ".outpostignore": "*.env\n"} {
			if b, _ := os.ReadFile(filepath.Join(tk.repoDir(), f)); string(b) != want {
				t.Errorf("round %d: %s is now %q", round, f, b)
			}
		}
	}
	if calls != 3 {
		t.Errorf("%d requests, want 3: one that ends with blocks, one refused and one without tools", calls)
	}
}
