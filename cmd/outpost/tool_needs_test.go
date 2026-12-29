package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func repoWith(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for f, text := range files {
		writeAt(t, filepath.Join(dir, f), text)
	}
	return dir
}

func TestProjectToolVersions(t *testing.T) {
	for _, tc := range []struct {
		files map[string]string
		want  string
	}{
		{map[string]string{"go.mod": "module x\n\ngo 1.27.5\n\nrequire a v1.99.0\n"}, "go 1.27.5 go.mod"},
		{map[string]string{"go.mod": "module x\r\ngo 1.26 // old\r\ntoolchain go1.27.2\r\n"}, "go 1.27.2 go.mod"},
		{map[string]string{"go.mod": "module x\ngo 1.9\n", "tools/go.mod": "module y\ngo 1.10\n", "a/testdata/go.mod": "module z\ngo 1.99\n"}, "go 1.10 tools/go.mod"},
		{map[string]string{"go.mod": "module x\n"}, ""},
		{map[string]string{".nvmrc": "v22.3.1\n"}, "node 22.3.1 .nvmrc"},
		{map[string]string{".nvmrc": "lts/iron\n"}, ""},
		{map[string]string{"package.json": `{"engines":{"node":">=20.1"}}`}, "node 20.1 package.json"},
		{map[string]string{"package.json": `{"engines":{"node":"^18 || ^20"}}`}, "node 18 package.json"},
		{map[string]string{"package.json": `{"engines":`}, ""},
		{map[string]string{".python-version": "3.13\n", "pyproject.toml": "[project]\nrequires-python = \">=3.11,<4\"\n"}, "python 3.13 .python-version"},
		{map[string]string{"pyproject.toml": "[project]\nrequires-python = '>= 3.12'\n"}, "python 3.12 pyproject.toml"},
	} {
		var got []string
		for _, w := range projectToolVersions(repoWith(t, tc.files)) {
			got = append(got, w.tool+" "+w.version+" "+w.file)
		}
		if s := strings.Join(got, ", "); s != tc.want {
			t.Errorf("%v: %q, want %q", tc.files, s, tc.want)
		}
	}
}

func TestScriptTools(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"testing/all.sh": "#!/bin/sh\n# openscad is not needed\nset -e\nx=$(gofmt -l .)\nif ! python3 -c 'import x'; then\n\texit 1\nfi\nfor f in web/*.js; do node --check \"$f\"; done\nCGO_ENABLED=0 go build ./... &\n",
		"Makefile":       "CC = gcc\ntest: deps\n\t@go test ./...\n\t-zip -r x.zip .\n",
		"blob":           "\x00go build\n",
		"check.sh":       "cd \"$(dirname \"$0\")\"\nsh testing/all.sh fast\nzip -r x.zip .\nsh check.sh\n",
		"r.sh":           "race() {\n\tgotest -race\n}\ngo vet ./...\n",
	})
	os.Symlink("/etc/profile", filepath.Join(repo, "link.sh"))
	for cmd, want := range map[string][]string{
		"sh testing/all.sh fast":        {"go", "python", "node"},
		"X=1 bash -e ./testing/all.sh":  {"go", "python", "node"},
		"./testing/all.sh && echo done": {"go", "python", "node"},
		"make test":                     {"go", "zip"},
		"sh check.sh":                   {"zip", "go", "python", "node"},
		"sh r.sh race":                  {"go", "gcc"},
		"sh r.sh trace":                 {"go"},
		"sh missing.sh":                 nil,
		"sh ../../etc/profile":          nil,
		"sh /etc/profile":               nil,
		"sh link.sh":                    nil,
		"./blob":                        nil,
		"sh":                            nil,
		"go test ./...":                 nil,
	} {
		if got := scriptTools(repo, cmd); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", cmd, got, want)
		}
	}
}

// needsRig is a cluster of Linux nodes with these tools ("go 1.27.3*": * is one that Outpost installed), where an install
// works at once. newest is the Go that go.dev offers.
func needsRig(t *testing.T, newest string, nodes map[string]string, files map[string]string) (c *Controller, tk *Task, installs *[]string) {
	t.Helper()
	c = chatController(t)
	c.nodes = map[string]*NodeRec{}
	conns := map[string]*nodeConn{}
	for id, tools := range nodes {
		h := &Hello{Shell: "sh", OS: "linux", Arch: "amd64"}
		for _, s := range strings.Split(tools, ",") {
			if name, ver, _ := strings.Cut(strings.TrimSpace(s), " "); name != "" {
				h.Tools = append(h.Tools, ToolInfo{Name: name, Version: strings.TrimSuffix(ver, "*"), Managed: strings.HasSuffix(ver, "*")})
			}
		}
		c.nodes[id], conns[id] = &NodeRec{ID: id, Name: id, ExecEnabled: true, Hello: h}, &nodeConn{}
	}
	setConns(c, conns)
	data := goTarball(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Trim(r.URL.Path, "/") == "" {
			fmt.Fprintf(w, `[{"version":"go%s","stable":true,"files":[{"filename":"go%s.linux-amd64.tar.gz","os":"linux","arch":"amd64","sha256":"%x","size":%d,"kind":"archive"}]}]`, newest, newest, sha256.Sum256(data), len(data))
			return
		}
		w.Write(data)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_GO_DL", srv.URL)
	was := sendToolInstall
	installs = &[]string{}
	sendToolInstall = func(_ *nodeConn, id string, ti ToolInstall) error {
		*installs = append(*installs, id+" "+ti.Tool+" "+ti.Version)
		c.mu.Lock()
		defer c.mu.Unlock()
		h := *c.nodes[id].Hello
		h.Tools = nil
		for _, x := range c.nodes[id].Hello.Tools {
			if x.Name != ti.Tool {
				h.Tools = append(h.Tools, x)
			}
		}
		h.Tools = append(h.Tools, ToolInfo{Name: ti.Tool, Version: ti.Version, Managed: true})
		c.nodes[id].Hello = &h
		return nil
	}
	t.Cleanup(func() { sendToolInstall = was })
	dir := t.TempDir()
	return c, &Task{ID: "t1", dir: dir, repo: repoWith(t, files)}, installs
}

// holdNodeJS gives the controller a Node.js archive to hand out.
func holdNodeJS(t *testing.T, c *Controller) {
	t.Helper()
	was := nodeJSPins["linux/amd64"]
	p := filepath.Join(c.toolchainDir("node"), was.file)
	writeAt(t, p, "node")
	nodeJSPins["linux/amd64"] = uvPin{was.file, uvFileSum(p)}
	t.Cleanup(func() { nodeJSPins["linux/amd64"] = was })
}

func taskLog(tk *Task) string {
	tk.mu.Lock()
	defer tk.mu.Unlock()
	var b strings.Builder
	for _, e := range tk.Events {
		b.WriteString(e.Text + "\n")
	}
	return b.String()
}

func TestNodesForCommand(t *testing.T) {
	gomod := map[string]string{"go.mod": "module x\ngo 1.27.5\n", "check.sh": "go vet ./...\nnode --check a.js\nzip -r a.zip .\n"}
	for name, tc := range map[string]struct {
		newest   string
		nodes    map[string]string
		cmd      string
		want     string // nodes
		installs string
		log      string
	}{
		"a node has the version":           {"1.28.0", map[string]string{"a": "go 1.27.3*", "b": "go 1.27.10"}, "go test ./...", "b", "", ""},
		"none has it":                      {"1.28.0", map[string]string{"a": "go 1.27.3", "b": "go 1.27.3*"}, "go test ./...", "b", "b go 1.28.0", "asks for Go 1.27.5 and no node that runs commands has it; installing 1.28.0 on b"},
		"no Go at all":                     {"1.28.0", map[string]string{"a": "python 3.12"}, "go test ./...", "a", "a go 1.28.0", "This task needs Go"},
		"the newest is too old":            {"1.27.4", map[string]string{"a": "go 1.27.3*"}, "go test ./...", "a", "", "go.mod asks for Go 1.27.5, and the newest on a node that runs commands is 1.27.3. Go downloads"},
		"a version nobody could read":      {"1.28.0", map[string]string{"a": "go"}, "go test ./...", "a", "", ""},
		"another command":                  {"1.28.0", map[string]string{"a": "go 1.27.3*"}, "echo hi", "a", "", ""},
		"a script":                         {"1.28.0", map[string]string{"a": "go 1.27.3*,node 26.1,zip 3", "b": "go 1.27.5"}, "sh check.sh", "a", "a go 1.28.0", ""},
		"a script with a tool nobody has":  {"1.28.0", map[string]string{"a": "go 1.27.5"}, "sh check.sh", "a", "a node " + nodeJSVersion, "also uses zip, which no node"},
		"a command with a tool nobody has": {"1.28.0", map[string]string{"a": "go 1.27.5"}, "zip x y", "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			c, tk, installs := needsRig(t, tc.newest, tc.nodes, gomod)
			if strings.Contains(tc.installs, "node ") {
				holdNodeJS(t, c)
			}
			var ids []string
			for _, id := range []string{"a", "b"} {
				if tc.nodes[id] != "" {
					ids = append(ids, id)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			for range 2 { // the second time nothing is installed or said again
				got, missing := c.nodesForCommand(ctx, tk, ids, tc.cmd)
				if strings.Join(got, " ") != tc.want || (missing != "") != (tc.want == "") {
					t.Errorf("%v (missing %q), want %q\n%s", got, missing, tc.want, taskLog(tk))
				}
			}
			if s := strings.Join(*installs, ", "); s != tc.installs {
				t.Errorf("installed %q, want %q", s, tc.installs)
			}
			if log := taskLog(tk); strings.Count(log, tc.log) != 1 && tc.log != "" || tc.log == "" && strings.Contains(log, "asks for Go 1.27.5, and") {
				t.Error(log)
			}
		})
	}
}

// What failed is not tried, or told, again for the task's next command; a task that waits for another one's install can
// be stopped, and one that needs none does not wait.
func TestToolInstallsDoNotRepeatOrBlock(t *testing.T) {
	c, tk, installs := needsRig(t, "1.28.0", map[string]string{"a": "python 3.12"}, map[string]string{"check.sh": "go vet ./...\n"})
	sendToolInstall = func(_ *nodeConn, id string, ti ToolInstall) error {
		*installs = append(*installs, id)
		return errors.New("no room")
	}
	for range 3 {
		if got, _ := c.nodesForCommand(shortCtx(t), tk, []string{"a"}, "sh check.sh"); len(got) != 1 {
			t.Fatal(got)
		}
	}
	if log := taskLog(tk); len(*installs) != 1 || strings.Count(log, "no room") != 1 || strings.Count(log, "also uses go") != 1 {
		t.Errorf("%v\n%s", *installs, log)
	}
	autoToolMu.Lock()
	defer autoToolMu.Unlock()
	if got, _ := c.nodesForCommand(shortCtx(t), tk, []string{"a"}, "python3 x.py"); len(got) != 1 {
		t.Fatal(got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	c.nodesForCommand(ctx, tk, []string{"a"}, "go vet ./...")
}

// A tool in use is replaced only when the command that uses it has ended.
func TestAToolIsNotReplacedUnderACommand(t *testing.T) {
	n := &Node{dataDir: t.TempDir()}
	dir := n.toolchainDir()
	fresh, final, old := filepath.Join(dir, "new"), filepath.Join(dir, "go"), filepath.Join(dir, ".go-old")
	writeAt(t, filepath.Join(fresh, "v"), "1")
	n.toolUse.RLock()
	if err := n.swapTool(fresh, final, old); err != nil { // the first install is in nobody's way
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(fresh, "v"), "2")
	was := toolSwapWait
	toolSwapWait = 300 * time.Millisecond
	defer func() { toolSwapWait = was }()
	if err := n.swapTool(fresh, final, old); err == nil || !strings.Contains(err.Error(), "commands were running") {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(final, "v")); string(b) != "1" {
		t.Fatalf("replaced under the command: %s", b)
	}
	n.toolUse.RUnlock()
	if err := n.swapTool(fresh, final, old); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(final, "v")); string(b) != "2" || exists(old) || exists(fresh) {
		t.Fatalf("%s", b)
	}
}
