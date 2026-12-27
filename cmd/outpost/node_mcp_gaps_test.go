package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"outpost/internal/mcppkg"
	"outpost/internal/netguard"
	"outpost/internal/sandbox"
)

// Gaps found by breaking the code (docs/roadmap/mutation-testing.md, third round): programs as connectors, the
// node's side.

func toolsAre(n *Node, tools ...ToolInfo) {
	n.tools.mu.Lock()
	n.tools.list, n.tools.at = append([]ToolInfo{}, tools...), time.Now().Add(time.Hour)
	n.tools.mu.Unlock()
}

func TestMCPNodeRuntimeForNPM(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
	}
	n := &Node{dataDir: t.TempDir()}
	put := func(root string, npm bool) string {
		t.Helper()
		if err := errors.Join(os.MkdirAll(filepath.Join(root, "bin"), 0o755), os.WriteFile(filepath.Join(root, "bin", "node"), nil, 0o755)); err != nil {
			t.Fatal(err)
		}
		if npm {
			if err := errors.Join(os.MkdirAll(filepath.Join(root, "lib"), 0o755), os.WriteFile(filepath.Join(root, "lib", "npm-cli.js"), nil, 0o755), os.Symlink("../lib/npm-cli.js", filepath.Join(root, "bin", "npm"))); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(root, "bin", "node")
	}
	toolsAre(n)
	var need *errNeedsTool
	if _, err := n.mcpRuntime(mcppkg.NPM); !errors.As(err, &need) || need.tool != "node" {
		t.Errorf("no Node.js: %v", err)
	}
	toolsAre(n, ToolInfo{Name: "node", Path: filepath.Join(n.dataDir, "gone"), Version: "v22.1.0"})
	if _, err := n.mcpRuntime(mcppkg.NPM); !errors.As(err, &need) {
		t.Errorf("a Node.js that is gone: %v", err)
	}
	// One that Outpost installed: its folder is shown, npm is found through its link.
	root := filepath.Join(n.toolchainDir(), "node-22")
	toolsAre(n, ToolInfo{Name: "python", Path: "/usr/bin/python3", Version: "3.12"}, ToolInfo{Name: "node", Path: put(root, true), Version: "v22.1.0"})
	rt, err := n.mcpRuntime(mcppkg.NPM)
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(root)
	want := mcpRT{name: "node 22 linux/" + runtime.GOARCH, mount: real, program: sandbox.SealedRuntime + "/bin/node", path: sandbox.SealedRuntime + "/bin:/usr/bin:/bin", tool: sandbox.SealedRuntime + "/lib/npm-cli.js"}
	if *rt != want {
		t.Errorf("got  %+v\nwant %+v", *rt, want)
	}
	// Without npm it can run programs, but not fetch any.
	toolsAre(n, ToolInfo{Name: "node", Path: put(filepath.Join(n.toolchainDir(), "bare"), false), Version: "v22.1.0"})
	if rt, err := n.mcpRuntime(mcppkg.NPM); err != nil || rt.tool != "" {
		t.Errorf("without npm: %+v %v", rt, err)
	}
	n.execEnabled, n.sandbox, n.mcp.on = true, sandbox.Basic, true
	if st := n.mcpInstall(MCPInstall{Program: &mcppkg.Program{Registry: mcppkg.NPM, Package: "x"}}); st.Tool != "node" || !strings.Contains(st.Error, "no npm") {
		t.Errorf("an install without npm: %+v", st)
	}
	// A folder that may hold anything else is never shown to a program.
	toolsAre(n, ToolInfo{Name: "node", Path: put(filepath.Join(t.TempDir(), "home", "sam"), true), Version: "v22.1.0"})
	if rt, err := n.mcpRuntime(mcppkg.NPM); !errors.As(err, &need) || !strings.Contains(err.Error(), "may hold other things") {
		t.Errorf("a home folder: %+v %v", rt, err)
	}
}

func TestMCPNodeRuntimeForPython(t *testing.T) {
	py, err := filepath.EvalSymlinks("/usr/bin/python3")
	if runtime.GOOS != "linux" || err != nil {
		t.Skip("needs the system's Python 3 on Linux")
	}
	n := &Node{dataDir: t.TempDir(), execEnabled: true, sandbox: sandbox.Basic}
	n.mcp.on = true
	uv, other := filepath.Join(n.dataDir, "uv"), filepath.Join(n.dataDir, "python3")
	if err := errors.Join(os.WriteFile(uv, nil, 0o755), os.WriteFile(other, nil, 0o755)); err != nil {
		t.Fatal(err)
	}
	toolsAre(n, ToolInfo{Name: "python", Path: other, Version: "3.1.4"}, ToolInfo{Name: "uv", Path: uv})
	rt, err := n.mcpRuntime(mcppkg.PyPI)
	if err != nil {
		t.Fatal(err)
	}
	uvReal, _ := filepath.EvalSymlinks(uv)
	if rt.program != py || strings.Contains(rt.name, "3.1 ") || rt.uv != uvReal || rt.tool != sandbox.SealedRuntime+"/uv" || rt.mount != "" {
		t.Errorf("another Python first in PATH: %+v", rt)
	}
	toolsAre(n, ToolInfo{Name: "python", Path: py, Version: "3.77.1"})
	if rt, err := n.mcpRuntime(mcppkg.PyPI); err != nil || rt.name != "python 3.77 linux/"+runtime.GOARCH || rt.uv != "" || rt.tool != "" {
		t.Errorf("the system's: %+v %v", rt, err)
	}

	in := func(q MCPInstall) MCPInstallStatus { return n.mcpInstall(q) }
	prog := &mcppkg.Program{Registry: mcppkg.PyPI, Package: "stub-mcp"}
	if st := in(MCPInstall{Program: prog}); st.Tool != "uv" {
		t.Errorf("without uv: %+v", st)
	}
	asks := *prog
	asks.Python = "3.7"
	if st := in(MCPInstall{Program: &asks}); !strings.Contains(st.Error, "asks for Python 3.7 and this node has python 3.77") || st.Tool != "" {
		t.Errorf("another Python: %+v", st)
	}
	if st := in(MCPInstall{}); st.Error != "unreadable request" {
		t.Errorf("no program: %+v", st)
	}
	if st := in(MCPInstall{Program: &mcppkg.Program{Registry: mcppkg.PyPI, Package: "--index-url=x"}}); st.Error == "" || st.Tool != "" {
		t.Errorf("an odd name: %+v", st)
	}
	netguard.SetOn(true)
	st := in(MCPInstall{Program: prog})
	netguard.SetOn(false)
	if !strings.Contains(st.Error, "local-only") {
		t.Errorf("local only: %+v", st)
	}

	// With a stand-in for uv: every way in which what it left can be wrong, and nothing of it stays.
	version := "stub-mcp==1.0.0"
	var leave func(site string) error
	n.mcp.fetch = func(q MCPInstall, out string) error {
		if q.Lock == nil {
			return os.WriteFile(filepath.Join(out, "list.txt"), []byte(version), 0o600)
		}
		return errors.Join(os.MkdirAll(filepath.Join(out, ".cache"), 0o700), os.WriteFile(filepath.Join(out, ".cache", "big"), make([]byte, 4096), 0o600), leave(filepath.Join(out, "site")))
	}
	if st := in(MCPInstall{Program: prog}); st.Error != "" || string(st.File) != version || st.Runtime != "python 3.77 linux/"+runtime.GOARCH {
		t.Errorf("look-up: %+v", st)
	}
	lock := &mcppkg.Lock{Registry: mcppkg.PyPI, Runtime: "python 3.77 linux/" + runtime.GOARCH, Files: []byte(version)}
	for _, wrong := range []mcppkg.Lock{{Registry: mcppkg.NPM, Runtime: lock.Runtime}, {Registry: mcppkg.PyPI, Runtime: "python 3.76 linux/" + runtime.GOARCH}} {
		if st := in(MCPInstall{Program: prog, Lock: &wrong}); !strings.Contains(st.Error, "look up the versions again") {
			t.Errorf("a list for %s: %+v", wrong.Runtime, st)
		}
	}
	left := func() (names []string) {
		es, _ := os.ReadDir(n.mcpDir())
		for _, e := range es {
			names = append(names, e.Name())
		}
		return names
	}
	leave = func(string) error { return errors.New("no route to the registry") }
	if st := in(MCPInstall{Program: prog, Lock: lock}); !strings.Contains(st.Error, "no route") || len(left()) != 0 {
		t.Errorf("a failed fetch: %+v, left %v", st, left())
	}
	leave = func(site string) error { return os.MkdirAll(site, 0o700) }
	if st := in(MCPInstall{Program: prog, Lock: lock}); !strings.Contains(st.Error, "no program named stub-mcp") || len(left()) != 0 {
		t.Errorf("no program in it: %+v, left %v", st, left())
	}
	runs := 0
	leave = func(site string) error {
		runs++
		return errors.Join(os.MkdirAll(filepath.Join(site, "bin"), 0o700), os.WriteFile(filepath.Join(site, "bin", "stub-mcp"), []byte("#!x"), 0o755))
	}
	st = in(MCPInstall{Program: prog, Lock: lock})
	if st.Error != "" || st.Bytes == 0 || st.Bytes >= 4096 || !slices.Equal(left(), []string{lock.ID(), lock.ID() + ".json"}) {
		t.Fatalf("a good one: %+v, left %v", st, left())
	}
	if again := in(MCPInstall{Program: prog, Lock: lock}); again.Error != "" || again.Bytes != st.Bytes || runs != 1 {
		t.Errorf("installed already: %+v, fetched %d times", again, runs)
	}
	// It is not started with another Python than the one its packages were chosen for.
	if _, _, err := n.mcpSpec(MCPStart{Lock: lock.ID()}); err != nil {
		t.Errorf("start: %v", err)
	}
	sites := []MCPSite{{Host: "192.0.2.7", Port: 443}, {Host: "API.example.com", Port: 8443}}
	if _, exits, err := n.mcpSpec(MCPStart{Lock: lock.ID(), Sites: sites}); err != nil || len(exits) != 2 || exits[0].Addr.String() != "192.0.2.7" || exits[0].Name != "" || exits[1].Name != "api.example.com" || exits[1].Port != 8443 {
		t.Errorf("sites: %+v %v", exits, err)
	}
	toolsAre(n, ToolInfo{Name: "python", Path: py, Version: "3.78.0"})
	if _, _, err := n.mcpSpec(MCPStart{Lock: lock.ID()}); err == nil || !strings.Contains(err.Error(), "install it again") {
		t.Errorf("after the system's Python changed: %v", err)
	}
}

func TestMCPSpecOfEachKind(t *testing.T) {
	if _, err := os.Stat("/usr/bin/python3"); runtime.GOOS != "linux" || err != nil {
		t.Skip("needs the system's Python 3 on Linux")
	}
	n := &Node{dataDir: t.TempDir()}
	rt, err := n.mcpRuntime(mcppkg.PyPI)
	if err != nil {
		t.Skip(err)
	}
	put := func(content string) string {
		id := strings.Repeat("ab", 20)
		dir := filepath.Join(n.mcpDir(), id)
		if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "prog"), []byte(content), 0o700),
			os.WriteFile(dir+".json", []byte(`{"registry":"pypi","runtime":"`+rt.name+`","start":"prog"}`), 0o600)); err != nil {
			t.Fatal(err)
		}
		return id
	}
	s, _, err := n.mcpSpec(MCPStart{Lock: put("#!/usr/bin/python3\n"), Args: []string{"-x"}, Env: map[string]string{"TOKEN": "t"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{rt.program, sandbox.SealedApp + "/prog", "-x"}; !slices.Equal(s.Argv, want) {
		t.Errorf("a script: %v", s.Argv)
	}
	for _, e := range []string{"TOKEN=t", "PYTHONPATH=" + sandbox.SealedApp + "/site", "HOME=" + sandbox.SealedScratch, "PATH=" + rt.path} {
		if !slices.Contains(s.Env, e) {
			t.Errorf("no %s in %v", e, s.Env)
		}
	}
	for _, c := range []string{"\x7fELF", "#", ""} { // a compiled program in a wheel starts by itself
		if s, _, err := n.mcpSpec(MCPStart{Lock: put(c), Args: []string{"-x"}}); err != nil || !slices.Equal(s.Argv, []string{sandbox.SealedApp + "/prog", "-x"}) {
			t.Errorf("%q: %+v %v", c, s, err)
		}
	}
	if isScript(filepath.Join(n.dataDir, "nope")) {
		t.Error("a missing file is a script")
	}
	for _, bad := range []string{`{`, `{"registry":"pypi","start":"../../../etc/x"}`} {
		id := put("")
		if err := os.WriteFile(filepath.Join(n.mcpDir(), id+".json"), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := n.mcpSpec(MCPStart{Lock: id}); err == nil || !strings.Contains(err.Error(), "not installed on this node") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestMCPInstallSpecFiles(t *testing.T) {
	read := func(dir, f string) string { b, _ := os.ReadFile(filepath.Join(dir, f)); return string(b) }
	for _, tc := range []struct{ reg, version, file, want string }{
		{mcppkg.NPM, "", "package.json", `"@a/b":"*"`},
		{mcppkg.NPM, "1.2.3", "package.json", `"@a/b":"1.2.3"`},
		{mcppkg.PyPI, "", "in.txt", "@a/b\n"},
		{mcppkg.PyPI, "1.2.3", "in.txt", "@a/b==1.2.3\n"},
	} {
		out := t.TempDir()
		q := MCPInstall{Program: &mcppkg.Program{Registry: tc.reg, Package: "@a/b", Version: tc.version}, Before: time.Now()}
		_, result, err := mcpInstallSpec(&mcpRT{program: "/p", tool: "/t"}, q, out)
		if got := read(out, tc.file); err != nil || !strings.Contains(got, tc.want) || result == "" {
			t.Errorf("%s %q: %q %v", tc.reg, tc.version, got, err)
		}
		q.Lock = &mcppkg.Lock{Registry: tc.reg, Files: []byte("the list")}
		s, _, err := mcpInstallSpec(&mcpRT{program: "/p", tool: "/t"}, q, out)
		name := map[string]string{mcppkg.NPM: "package-lock.json", mcppkg.PyPI: "list.txt"}[tc.reg]
		if got := read(out, name); err != nil || got != "the list" {
			t.Errorf("%s: installs %q, %v", tc.reg, got, err)
		}
		if tc.reg == mcppkg.NPM && !slices.Equal(s.Argv[:4], []string{"/p", "/t", "ci", "--omit=dev"}) {
			t.Errorf("%v", s.Argv)
		}
		if _, _, err := mcpInstallSpec(&mcpRT{}, q, filepath.Join(out, "gone")); err == nil {
			t.Errorf("%s: a list that could not be written was not noticed", tc.reg)
		}
		q.Lock = nil
		if _, _, err := mcpInstallSpec(&mcpRT{}, q, filepath.Join(out, "gone")); err == nil {
			t.Errorf("%s: a request that could not be written was not noticed", tc.reg)
		}
	}
}

func TestMCPNodeSmallParts(t *testing.T) {
	got := hideValues("the key is abcdefgh, abcd and xyz", map[string]string{"A": "abcd", "B": "abcdefgh", "C": "xyz", "D": ""})
	if got != "the key is (hidden), (hidden) and xyz" { // the longer value first, or half of it would stay
		t.Error(got)
	}

	var tail tailText
	tail.add([]byte("start "))
	tail.add(bytes.Repeat([]byte("x"), 4<<10-3))
	tail.add([]byte("end"))
	if s := tail.String(); len(s) != 4<<10 || !strings.HasSuffix(s, "xend") || strings.Contains(s, "s") {
		t.Errorf("%d characters, ...%q", len(s), s[max(0, len(s)-5):])
	}
	tail = tailText{}
	tail.add([]byte("\x1b[1;31mred\x1b[0m\r\nnext\x00\x7f"))
	if s := tail.String(); s != "red\nnext" {
		t.Errorf("%q", s)
	}

	d := t.TempDir()
	if err := errors.Join(os.WriteFile(filepath.Join(d, "f"), make([]byte, 1000), 0o600), os.Mkdir(filepath.Join(d, "e"), 0o700)); err != nil {
		t.Fatal(err)
	}
	if n := treeSize(d); n != 3*512+1000 {
		t.Errorf("size %d", n)
	}
	if _, err := mcpTidy(filepath.Join(d, "nope")); err == nil {
		t.Error("a missing folder is tidy")
	}
	if b, err := readPlain(filepath.Join(d, "f"), 1000); err != nil || len(b) != 1000 {
		t.Errorf("%d %v", len(b), err)
	}
	if _, err := readPlain(filepath.Join(d, "f"), 999); err == nil {
		t.Error("a file over the limit was read")
	}
	if _, err := readPlain(filepath.Join(d, "e"), 1<<20); err == nil {
		t.Error("a folder was read")
	}

	n := &Node{}
	for addr, here := range map[string]bool{"https://127.0.0.1:1": true, "https://[::1]:1": true, "https://192.0.2.77:8443": false, "https://not-there.invalid": true, "https://%zz": true} {
		n.cfg.Controller = addr
		if n.controllerIsHere() != here {
			t.Errorf("%s: here = %v", addr, !here)
		}
	}
	own := ownAddrs()
	if len(own) == 0 {
		t.Skip("no network interface")
	}
	n.cfg.Controller = "https://" + hostForURL(own[len(own)-1].String())
	if !n.controllerIsHere() {
		t.Errorf("%s is one of this machine's addresses", own[len(own)-1])
	}
}

func hostForURL(a string) string {
	if strings.Contains(a, ":") {
		return "[" + a + "]"
	}
	return a
}

func TestMCPNodeSaysWhy(t *testing.T) {
	n := &mcpTestNode{Node: &Node{dataDir: t.TempDir(), execEnabled: true, sandbox: sandbox.Basic}, got: make(chan Envelope, 10)}
	n.mcp.send = func(typ string, body any) {
		b, _ := json.Marshal(body)
		n.got <- Envelope{Type: typ, Body: b}
	}
	if n.mcpState() != "" {
		t.Error("says something although switched off")
	}
	n.mcp.on, n.mcp.state = true, "its kernel is too old"
	if s := n.mcpState(); s != "its kernel is too old" {
		t.Errorf("%q", s)
	}
	n.pause.on = true
	if s := n.mcpState(); s != "the node is paused" {
		t.Errorf("%q", s)
	}
	n.tell("mcp.start", MCPStart{RunID: "dddddddddddd"})
	if s := waitMCP[MCPStarted](t, n, "mcp.started"); s.RunID != "dddddddddddd" || s.Error != "the node is paused" || !s.Busy {
		t.Errorf("paused: %+v", s)
	}
	n.pause.on = false
	n.mcp.state = ""
	n.tell("mcp.start", MCPStart{RunID: "aaaaaaaaaaaa"})
	if s := waitMCP[MCPStarted](t, n, "mcp.started"); s.RunID != "aaaaaaaaaaaa" || !strings.Contains(s.Error, "not finished checking") || !s.Busy {
		t.Errorf("before the check is done: %+v", s)
	}
	n.mcp.groups, n.mcp.state = &sandbox.SealedGroups{}, "its kernel is too old" // an earlier check worked, the one after the switch was used did not
	n.tell("mcp.start", MCPStart{RunID: "eeeeeeeeeeee"})
	if s := waitMCP[MCPStarted](t, n, "mcp.started"); s.RunID != "eeeeeeeeeeee" || !strings.Contains(s.Error, "for now: its kernel is too old") || !s.Busy {
		t.Errorf("after a check that failed: %+v", s)
	}
	n.mcp.state = "ok"
	n.mcp.start = func(*sandbox.SealedSpec) (*sandbox.SealedProc, error) { return nil, errors.New("no") }
	n.tell("mcp.start", MCPStart{RunID: "../x"}) // no answer to an id that is none
	n.tell("mcp.start", MCPStart{RunID: "bbbbbbbbbbbb", Lock: strings.Repeat("ab", 20)})
	if s := waitMCP[MCPStarted](t, n, "mcp.started"); s.RunID != "bbbbbbbbbbbb" || !strings.Contains(s.Error, "not installed") || s.Busy {
		t.Errorf("not installed: %+v", s)
	}
	n.mcp.mu.Lock()
	n.mcp.runs = map[string]*nodeRun{}
	for i := range mcpMaxRuns {
		n.mcp.runs[strconv.Itoa(i)] = &nodeRun{}
	}
	n.mcp.mu.Unlock()
	n.tell("mcp.start", MCPStart{RunID: "cccccccccccc"})
	if s := waitMCP[MCPStarted](t, n, "mcp.started"); s.RunID != "cccccccccccc" || !strings.Contains(s.Error, "already run") || !s.Busy {
		t.Errorf("no room: %+v", s)
	}
	n.mcp.mu.Lock()
	n.mcp.runs = nil
	n.mcp.mu.Unlock()
	n.mcp.mu.Lock()
	if len(n.mcp.runs) != 0 {
		t.Error("a run that never began stays")
	}
	n.mcp.mu.Unlock()
	if n.mcpMessage(Envelope{Type: "job.start"}) || !n.mcpMessage(Envelope{Type: "mcp.alive"}) {
		t.Error("whose message it is")
	}
	n.tell("mcp.call", MCPCall{RunID: "bbbbbbbbbbbb", CallID: "c", Cancel: true}) // nothing to cancel, nothing to say
	select {
	case e := <-n.got:
		t.Errorf("said %+v", e)
	case <-time.After(50 * time.Millisecond):
	}
}

// Too many calls at once, or the same one twice, are dropped.
func TestMCPNodeCallsAtOnce(t *testing.T) {
	n := newMCPTestNode(t)
	const run = "cccccccccccc"
	n.begin(t, MCPStart{RunID: run})
	n.tell("mcp.call", MCPCall{RunID: run, CallID: "0", Msg: toolMsg("hang", nil)})
	calls := func() int { n.mcp.mu.Lock(); defer n.mcp.mu.Unlock(); return len(n.mcp.runs[run].calls) }
	n.tell("mcp.call", MCPCall{RunID: run, CallID: "0", Msg: toolMsg("hang", nil)})
	if calls() != 1 {
		t.Errorf("%d calls after the same one twice", calls())
	}
	n.mcp.mu.Lock()
	for i := range 31 {
		n.mcp.runs[run].calls[strings.Repeat("x", i+1)] = func() {}
	}
	n.mcp.mu.Unlock()
	n.tell("mcp.call", MCPCall{RunID: run, CallID: "one more", Msg: toolMsg("env", nil)})
	if calls() != 32 {
		t.Errorf("%d calls at once", calls())
	}
	n.tell("mcp.stop", MCPStop{}) // all of them, as after a new connection
	if x := waitMCP[MCPExit](t, n, "mcp.exit"); x.RunID != run || x.Own || x.Reason != "" {
		t.Errorf("exit: %+v", x)
	}
}

// The switch on the controller, seen from the node: it tries once, says what it found, and stops what runs.
func TestMCPNodeFollowsTheSwitch(t *testing.T) {
	m := newMCPCluster(t)
	id := m.install(t).ID
	if _, err := m.call(t, adminID, id, "env", map[string]any{"name": "REGION"}); err != nil {
		t.Fatal(err)
	}
	m.n.mcpSettings(true) // nothing changed
	m.n.mcpSettings(false)
	m.until(t, "the program is stopped", func() bool { m.n.mcp.mu.Lock(); defer m.n.mcp.mu.Unlock(); return len(m.n.mcp.runs) == 0 })
	works := m.n.Node.mcp.start
	m.n.Node.mcp.start = func(*sandbox.SealedSpec) (*sandbox.SealedProc, error) {
		return nil, errors.New("its kernel is too old")
	}
	m.n.mcpSettings(true)
	m.until(t, "the controller hears why not", func() bool { v := m.mcpNodes()[0]; return !v.OK && v.Why == "Its kernel is too old" })
	m.n.mcpSettings(false)
	m.n.resendHello()
	m.until(t, "the controller hears that it is off", func() bool { return strings.HasPrefix(m.mcpNodes()[0].Why, "Checking") })
	m.n.mcpSettings(true)
	m.until(t, "the same reason is told again after the switch", func() bool { return m.mcpNodes()[0].Why == "Its kernel is too old" })
	m.n.mcpSettings(false)
	m.n.Node.mcp.start = works
	m.n.mcpSettings(true)
	m.until(t, "and that it can again", func() bool { return m.mcpNodes()[0].OK })
}

// A node that fails the check at a busy start checks again by itself, and starts nothing until a check has worked.
func TestMCPNodeTriesAgain(t *testing.T) {
	m := newMCPCluster(t)
	id := m.install(t).ID
	m.n.mcpSettings(false)
	mcp := &m.n.Node.mcp
	works := mcp.start
	var tries atomic.Int32
	var open atomic.Bool
	mcp.waits = []time.Duration{time.Millisecond, 5 * time.Millisecond}
	mcp.start = func(s *sandbox.SealedSpec) (*sandbox.SealedProc, error) {
		if !open.Load() {
			if len(s.Argv) != 1 || s.Argv[0] != "/bin/true" {
				t.Errorf("a program was started before a check had worked: %q", s.Argv)
			}
			tries.Add(1)
			return nil, errors.New("the trial ended with code 1")
		}
		return works(s)
	}
	m.n.mcpSettings(true)
	m.until(t, "it goes on trying", func() bool { return tries.Load() > 4 })
	m.until(t, "the controller hears why not", func() bool { v := m.mcpNodes()[0]; return !v.OK && v.Why == "The trial ended with code 1" })
	if _, err := m.call(t, adminID, id, "env", map[string]any{"name": "REGION"}); err == nil {
		t.Error("a program ran on a node that failed the check")
	}
	open.Store(true)
	m.until(t, "the controller hears that it can", func() bool { return m.mcpNodes()[0].OK })
	if _, err := m.call(t, adminID, id, "env", map[string]any{"name": "REGION"}); err != nil {
		t.Error(err)
	}
}

// Tries end with the switch, at the first one that works, and a try that was under way when the switch was used says nothing.
func TestMCPNodeTriesOnlyWhileOn(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
	}
	n := testNode(t)
	began, answer := make(chan int, 10), make(chan error)
	var count atomic.Int32
	n.mcp.waits = []time.Duration{time.Millisecond}
	n.mcp.start = func(*sandbox.SealedSpec) (*sandbox.SealedProc, error) {
		began <- int(count.Add(1))
		return nil, <-answer
	}
	state := func() string { n.mcp.mu.Lock(); defer n.mcp.mu.Unlock(); return n.mcp.state }
	n.mcpSettings(true)
	<-began
	n.mcpSettings(false)
	n.mcpSettings(true)
	select {
	case <-began:
		t.Fatal("two tries at once")
	case <-time.After(50 * time.Millisecond):
	}
	answer <- errors.New("old")
	<-began // the second switching on
	if s := state(); s != "" {
		t.Errorf("a try from before the switch said %q", s)
	}
	answer <- errors.New("new")
	<-began
	if s := state(); s != "new" {
		t.Errorf("state %q", s)
	}
	n.mcpSettings(false)
	answer <- errors.New("late")
	select {
	case <-began:
		t.Error("tried although switched off")
	case <-time.After(50 * time.Millisecond):
	}
	if s := state(); s != "new" {
		t.Errorf("state %q after it was switched off", s)
	}
}

// G-5: with a data folder reached through a link, Outpost's own Node.js looked like one from a foreign folder.
func TestMCPNodeRuntimeInALinkedDataFolder(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
	}
	real, link := t.TempDir(), filepath.Join(t.TempDir(), "node")
	n := &Node{dataDir: link}
	bin := filepath.Join(n.toolchainDir(), "node", "bin", "node")
	if err := errors.Join(os.Symlink(real, link), os.MkdirAll(filepath.Dir(bin), 0o755), os.WriteFile(bin, nil, 0o755)); err != nil {
		t.Fatal(err)
	}
	toolsAre(n, ToolInfo{Name: "node", Path: bin, Version: "v22.1.0", Managed: true})
	rt, err := n.mcpRuntime(mcppkg.NPM)
	real, _ = filepath.EvalSymlinks(real)
	if err != nil || rt.mount != filepath.Join(real, "toolchains", "node") {
		t.Errorf("%+v %v", rt, err)
	}
}
