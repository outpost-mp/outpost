package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"outpost/internal/gate"
	"outpost/internal/mcppkg"
	"outpost/internal/sandbox"
)

// stubProgram is a small MCP server: what a tool returns shows what the program can see and reach.
const stubProgram = `import sys, json, os, time, urllib.request
sys.stderr.write("started with " + " ".join(sys.argv[1:]) + "\n")
for line in sys.stdin:
    m = json.loads(line)
    if "id" not in m: continue
    r = {}
    p = m.get("params") or {}
    if m["method"] == "initialize":
        r = {"protocolVersion": "2025-06-18", "capabilities": {"tools": {}}, "serverInfo": {"name": "stub", "version": "1"}}
    elif m["method"] == "tools/list":
        r = {"tools": [{"name": n, "description": "Stub " + n, "inputSchema": {"type": "object"}} for n in ("env", "get", "look", "die", "hang", "remember")]}
    elif m["method"] == "tools/call":
        a = p.get("arguments") or {}
        n = p["name"]
        try:
            if n == "env": t = os.environ.get(a["name"], "none")
            elif n == "get": t = urllib.request.urlopen(a["url"], timeout=5).read().decode()
            elif n == "look": t = " ".join(sorted(os.listdir(a["dir"])))
            elif n == "die": sys.stderr.write("boom " + os.environ.get("TOKEN", "") + "\n"); sys.stderr.flush(); os._exit(3)
            elif n == "hang": time.sleep(600)
            elif n == "remember":
                if "text" in a: open("/tmp/note", "w").write(a["text"])
                t = open("/tmp/note").read()
        except Exception as e: t = "error: " + str(e)
        r = {"content": [{"type": "text", "text": t}]}
    sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": m["id"], "result": r}) + "\n"); sys.stdout.flush()
`

type mcpTestNode struct {
	*Node
	got  chan Envelope
	lock string
}

// mcpTestNode is a node that can run programs, with stubProgram installed. It skips where nothing can be sealed.
func newMCPTestNode(t *testing.T) *mcpTestNode {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
	}
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("needs the system's Python 3")
	}
	n := &mcpTestNode{Node: &Node{dataDir: t.TempDir(), execEnabled: true, sandbox: sandbox.Basic}, got: make(chan Envelope, 100), lock: strings.Repeat("ab", 20)}
	n.mcp.on, n.mcp.state, n.mcp.start = true, "ok", sandbox.StartUnlimited
	n.mcp.send = func(typ string, body any) {
		b, _ := json.Marshal(body)
		n.got <- Envelope{Type: typ, Body: b}
	}
	rt, err := n.mcpRuntime(mcppkg.PyPI)
	if err != nil {
		t.Skip(err)
	}
	dir := filepath.Join(n.mcpDir(), n.lock)
	bin := filepath.Join(dir, "site", "bin")
	in, _ := json.Marshal(mcpInstalled{Registry: mcppkg.PyPI, Runtime: rt.name, Start: "site/bin/stub"})
	if err := errors.Join(os.MkdirAll(bin, 0o755), os.WriteFile(filepath.Join(bin, "stub"), []byte("#!/usr/bin/python3\n"+stubProgram), 0o755), os.WriteFile(dir+".json", in, 0o600)); err != nil {
		t.Fatal(err)
	}
	p, err := sandbox.StartUnlimited(&sandbox.SealedSpec{App: dir, Scratch: 1 << 20, Files: 1 << 20, Dir: "/tmp", Argv: []string{"/bin/true"}})
	if err != nil {
		if os.Getenv("OUTPOST_TEST_SEALED") == "1" {
			t.Fatal(err)
		}
		t.Skip("this machine cannot seal off a program: ", err)
	}
	p.Wait()
	t.Cleanup(func() { n.mcpEnd() })
	return n
}

func (n *mcpTestNode) tell(typ string, body any) {
	b, _ := json.Marshal(body)
	n.mcpMessage(Envelope{Type: typ, Body: b})
}

func waitMCP[T any](t *testing.T, n *mcpTestNode, typ string) (v T) {
	t.Helper()
	select {
	case e := <-n.got:
		if e.Type != typ {
			t.Fatalf("got %s %s, want %s", e.Type, e.Body, typ)
		}
		if err := json.Unmarshal(e.Body, &v); err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("no %s", typ)
	}
	return v
}

func (n *mcpTestNode) begin(t *testing.T, q MCPStart) {
	t.Helper()
	q.Lock = n.lock
	n.tell("mcp.start", q)
	if s := waitMCP[MCPStarted](t, n, "mcp.started"); s.Error != "" || s.RunID != q.RunID {
		t.Fatalf("started: %+v", s)
	}
}

func toolMsg(tool string, args map[string]any) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	return b
}

func (n *mcpTestNode) tool(t *testing.T, run, tool string, args map[string]any) string {
	t.Helper()
	n.tell("mcp.call", MCPCall{RunID: run, CallID: "c1", Msg: toolMsg(tool, args)})
	r := waitMCP[MCPReply](t, n, "mcp.reply")
	var m struct {
		ID     int
		Result struct{ Content []struct{ Text string } }
	}
	if err := json.Unmarshal(r.Msg, &m); err != nil || m.ID != 7 || len(m.Result.Content) != 1 {
		t.Fatalf("reply: %+v", r)
	}
	return m.Result.Content[0].Text
}

func TestNodeMCPRun(t *testing.T) {
	n := newMCPTestNode(t)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("from outside")) }))
	defer site.Close()
	n.mcp.gateOpt = func(o *gate.Options) {
		o.Lookup = func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
		}
		o.Dial = func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", site.Listener.Addr().String())
		}
	}
	const a, b = "aaaaaaaaaaaa1", "aaaaaaaaaaaa2"
	n.begin(t, MCPStart{RunID: a, Args: []string{"--mode", "x"}, Env: map[string]string{"TOKEN": "s3cret-value"}, Sites: []MCPSite{{Host: "api.example.com", Port: 80}}})
	n.begin(t, MCPStart{RunID: b, Env: map[string]string{"TOKEN": "other"}})
	if got := n.tool(t, a, "env", map[string]any{"name": "TOKEN"}); got != "s3cret-value" {
		t.Errorf("TOKEN = %q", got)
	}
	if got := n.tool(t, b, "env", map[string]any{"name": "TOKEN"}); got != "other" {
		t.Errorf("TOKEN of the other = %q", got)
	}
	n.tool(t, a, "remember", map[string]any{"text": "private"})
	if got := n.tool(t, b, "remember", nil); !strings.HasPrefix(got, "error:") {
		t.Errorf("one run read another's file: %q", got)
	}
	if got := n.tool(t, a, "get", map[string]any{"url": "http://api.example.com/x"}); got != "from outside" {
		t.Errorf("listed site: %q", got)
	}
	if got := n.tool(t, b, "get", map[string]any{"url": "http://api.example.com/x"}); !strings.HasPrefix(got, "error:") {
		t.Errorf("a site that is not on the list answered: %q", got)
	}
	if got := n.tool(t, a, "look", map[string]any{"dir": "/"}); strings.Contains(got, "root") || strings.Contains(got, "home") {
		t.Errorf("the program sees %q", got)
	}

	// A message for a run that is not there must be told apart: it reached no program.
	n.tell("mcp.call", MCPCall{RunID: "aaaaaaaaaaaa9", CallID: "c", Msg: toolMsg("env", nil)})
	if r := waitMCP[MCPReply](t, n, "mcp.reply"); !r.Gone || r.Error != "" {
		t.Errorf("unknown run: %+v", r)
	}

	// The program ends by itself during a call: its end says why, with what it printed, and is the only answer.
	n.tell("mcp.call", MCPCall{RunID: a, CallID: "c", Msg: toolMsg("die", nil)})
	if x := waitMCP[MCPExit](t, n, "mcp.exit"); x.RunID != a || x.Reason == "" || !strings.Contains(x.Stderr, "boom (hidden)") || !strings.Contains(x.Stderr, "--mode x") {
		t.Errorf("exit: %+v", x)
	}
	n.tell("mcp.start", MCPStart{RunID: a, Lock: n.lock}) // the same id never runs twice
	n.tell("mcp.stop", MCPStop{RunID: b})
	if x := waitMCP[MCPExit](t, n, "mcp.exit"); x.RunID != b || x.Reason != "" || x.Stderr != "" {
		t.Errorf("exit: %+v", x)
	}
}

func TestNodeMCPLimitsAndStops(t *testing.T) {
	n := newMCPTestNode(t)
	for i := range mcpMaxRuns {
		n.begin(t, MCPStart{RunID: strings.Repeat(string(rune('a'+i)), 12)})
	}
	n.tell("mcp.start", MCPStart{RunID: "zzzzzzzzzzzz", Lock: n.lock})
	if s := waitMCP[MCPStarted](t, n, "mcp.started"); s.Error == "" {
		t.Fatal("one more than the limit started")
	}
	// A cancelled call ends without an answer from the program.
	n.tell("mcp.call", MCPCall{RunID: "aaaaaaaaaaaa", CallID: "h", Msg: toolMsg("hang", nil)})
	time.Sleep(100 * time.Millisecond)
	n.tell("mcp.call", MCPCall{RunID: "aaaaaaaaaaaa", CallID: "h", Cancel: true})
	if r := waitMCP[MCPReply](t, n, "mcp.reply"); r.Error == "" {
		t.Errorf("cancelled call: %+v", r)
	}
	n.mcpStopAll("the connection was lost")
	for range mcpMaxRuns {
		if x := waitMCP[MCPExit](t, n, "mcp.exit"); x.Reason != "the connection was lost" {
			t.Errorf("exit: %+v", x)
		}
	}
	// Silence of the controller ends a run although nothing else happened.
	n.begin(t, MCPStart{RunID: "silent000000"})
	n.mcp.mu.Lock()
	n.mcp.heard = time.Now().Add(-time.Hour)
	n.mcp.mu.Unlock()
	if x := waitMCP[MCPExit](t, n, "mcp.exit"); !strings.Contains(x.Reason, "controller") {
		t.Errorf("exit: %+v", x)
	}
	// Turning commands off ends a run too.
	n.begin(t, MCPStart{RunID: "execoff00000"})
	n.mu.Lock()
	n.execEnabled = false
	n.mu.Unlock()
	if x := waitMCP[MCPExit](t, n, "mcp.exit"); !strings.Contains(x.Reason, "commands") {
		t.Errorf("exit: %+v", x)
	}
	n.tell("mcp.start", MCPStart{RunID: "execoff00001", Lock: n.lock})
	if s := waitMCP[MCPStarted](t, n, "mcp.started"); s.Error == "" {
		t.Error("started with commands off")
	}
}

func TestNodeMCPRefuses(t *testing.T) {
	ok := func() *Node {
		n := &Node{dataDir: t.TempDir(), execEnabled: true, sandbox: sandbox.Basic}
		n.mcp.on = true
		return n
	}
	if err := ok().mcpAllowed(); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(*Node){
		"off":        func(n *Node) { n.mcp.on = false },
		"local":      func(n *Node) { n.local = true },
		"exec":       func(n *Node) { n.execEnabled = false },
		"no sandbox": func(n *Node) { n.sandbox = sandbox.Off },
		"paused":     func(n *Node) { n.pause.on = true },
		"updating":   func(n *Node) { n.updating = true },
	} {
		n := ok()
		f(n)
		if n.mcpAllowed() == nil {
			t.Errorf("%s: allowed", name)
		}
		if st := n.mcpInstall(MCPInstall{Program: &mcppkg.Program{Registry: mcppkg.NPM, Package: "x"}}); st.Error == "" {
			t.Errorf("%s: installed", name)
		}
	}
	n := ok()
	if st := n.mcpInstall(MCPInstall{Program: &mcppkg.Program{Registry: mcppkg.PyPI, Package: "x", Env: []mcppkg.EnvVar{{Name: "K", Value: "v"}}}}); st.Error == "" {
		t.Error("an install was given a secret")
	}
	n.cfg.Controller = "https://127.0.0.1:8443"
	if !n.controllerIsHere() {
		t.Error("a controller on this machine was not noticed")
	}
	for _, l := range []string{"", "../../etc", strings.Repeat("ab", 20)} {
		if _, _, err := n.mcpSpec(MCPStart{Lock: l}); err == nil {
			t.Errorf("lock %q accepted", l)
		}
	}
}

func TestMCPTidyAndStart(t *testing.T) {
	d := t.TempDir()
	w := func(p, s string, m os.FileMode) {
		t.Helper()
		p = filepath.Join(d, p)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(s), 0o600), os.Chmod(p, m)); err != nil {
			t.Fatal(err)
		}
	}
	w("site/bin/tool-a", "x", 0o755)
	w("site/bin/tool-b", "x", 0o6777)
	w("site/My_Pkg-1.0.dist-info/entry_points.txt", "[console_scripts]\ntool-a = a:main\ntool-b = b:main\n[other]\nnope = x\n", 0o644)
	w("site/other-1.0.dist-info/entry_points.txt", "[console_scripts]\nelse = a:main\n", 0o644)
	if err := os.Symlink("/etc/passwd", filepath.Join(d, "site/link")); err != nil {
		t.Skip(err)
	}
	if _, err := mcpTidy(d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(d, "site/link")); err == nil {
		t.Error("a link was kept")
	}
	if st, _ := os.Stat(filepath.Join(d, "site/bin/tool-b")); runtime.GOOS != "windows" && st.Mode() != 0o700 {
		t.Errorf("mode %v", st.Mode())
	}
	for _, c := range []struct{ pkg, cmd, want string }{
		{"my-pkg", "tool-b", "site/bin/tool-b"},
		{"my.pkg", "", ""}, // two commands, none named like it
		{"my-pkg", "nope", ""},
		{"my-pkg", "../bin/tool-a", ""},
	} {
		got, err := pyStart(d, &mcppkg.Program{Package: c.pkg, Command: c.cmd})
		if filepath.ToSlash(got) != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%v: %q, %v", c, got, err)
		}
	}
	w("site/My_Pkg-1.0.dist-info/entry_points.txt", "[console_scripts]\ntool-a = a:main\n", 0o644)
	if got, err := pyStart(d, &mcppkg.Program{Package: "my-pkg"}); err != nil || filepath.ToSlash(got) != "site/bin/tool-a" {
		t.Errorf("only command: %q, %v", got, err)
	}
	if runtime.GOOS == "linux" {
		if err := exec.Command("mkfifo", filepath.Join(d, "pipe")).Run(); err == nil {
			if _, err := mcpTidy(d); err == nil {
				t.Error("a pipe was accepted")
			}
			if _, err := readPlain(filepath.Join(d, "pipe"), 100); err == nil {
				t.Error("a pipe was read")
			}
		}
	}
}

func TestMCPInstallSpec(t *testing.T) {
	before := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, reg := range []string{mcppkg.NPM, mcppkg.PyPI} {
		for _, lock := range []*mcppkg.Lock{nil, {Registry: reg, Main: mcppkg.Dep{Name: "pkg", Version: "1.2.3"}, Files: []byte("list")}} {
			s, _, err := mcpInstallSpec(&mcpRT{program: "/usr/bin/x", tool: "/usr/bin/tool"}, MCPInstall{Program: &mcppkg.Program{Registry: reg, Package: "pkg", Version: "1.2.3"}, Before: before, Lock: lock}, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			line := strings.Join(s.Argv, " ")
			want := []string{"--ignore-scripts"} // no code of a package may run during an install
			if reg == mcppkg.PyPI {
				want = []string{"--only-binary :all:"}
				if lock != nil {
					want = append(want, "--require-hashes", "--no-deps")
				}
			}
			if lock == nil {
				want = append(want, "2026-12-01T00:00:00Z")
			}
			for _, w := range want {
				if !strings.Contains(line, w) {
					t.Errorf("%s: no %q in %s", reg, w, line)
				}
			}
			if len(s.Exits) > 0 || s.App != "" {
				t.Errorf("spec: %+v", s)
			}
		}
	}
}

// Only tests and the e2e build may start a program without limits.
func TestSealedAlwaysLimited(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if b, _ := os.ReadFile(f); strings.Contains(string(b), "StartUnlimited") && !strings.HasSuffix(f, "_test.go") && !strings.HasPrefix(string(b), "//go:build e2e\n") {
			t.Errorf("%s starts a program without limits", f)
		}
	}
}

// TestLiveMCPInstall installs three real packages without starting them. By hand, with network:
// OUTPOST_TEST_REGISTRIES=1 go test ./cmd/outpost -run TestLiveMCPInstall -v
func TestLiveMCPInstall(t *testing.T) {
	if os.Getenv("OUTPOST_TEST_REGISTRIES") == "" {
		t.Skip("set OUTPOST_TEST_REGISTRIES=1; it uses the real npm and PyPI")
	}
	n := newMCPTestNode(t)
	n.mcp.gateOpt = func(o *gate.Options) {
		px, err := http.ProxyFromEnvironment(httptest.NewRequest("GET", "https://pypi.org/", nil))
		if err != nil || px == nil {
			return
		}
		// Behind a proxy: every name is some public address here, and the proxy gets the name.
		names := map[netip.Addr]string{}
		for i, h := range []string{"registry.npmjs.org", "pypi.org", "files.pythonhosted.org"} {
			names[netip.AddrFrom4([4]byte{93, 184, 215, byte(i + 1)})] = h
		}
		o.Lookup = func(_ context.Context, name string) ([]netip.Addr, error) {
			for a, h := range names {
				if h == name {
					return []netip.Addr{a}, nil
				}
			}
			return nil, errors.New("unknown name")
		}
		o.Dial = func(ctx context.Context, a netip.AddrPort) (net.Conn, error) {
			return dialThrough(ctx, px, names[a.Addr()]+":443")
		}
	}
	if ca := os.Getenv("OUTPOST_TEST_CA"); ca != "" { // a file below /usr or /etc/ssl, which the space shows
		n.mcp.extra = []string{"SSL_CERT_FILE=" + ca, "NODE_EXTRA_CA_CERTS=" + ca}
	}
	for _, p := range []*mcppkg.Program{{Registry: mcppkg.PyPI, Package: "mcp-server-time"}, {Registry: mcppkg.NPM, Package: "@modelcontextprotocol/server-everything"}, {Registry: mcppkg.NPM, Package: "@modelcontextprotocol/server-filesystem"}} {
		q := MCPInstall{ID: "x", Program: p, Before: time.Now().Add(-mcppkg.MinAge)}
		begin := time.Now()
		st := n.mcpInstall(q)
		if st.Error != "" {
			t.Errorf("%s: %s\n%s", p.Package, st.Error, st.Detail)
			continue
		}
		ck := &mcppkg.Checker{Now: time.Now, Fetch: fetchRegistry}
		var err error
		if p.Registry == mcppkg.NPM {
			q.Lock, err = ck.NPM(t.Context(), p, st.Runtime, st.File)
		} else {
			q.Lock, err = ck.PyPI(t.Context(), p, st.Runtime, st.File)
		}
		if err != nil {
			t.Errorf("%s: %v", p.Package, err)
			continue
		}
		st = n.mcpInstall(q)
		if st.Error != "" {
			t.Errorf("%s: %s\n%s", p.Package, st.Error, st.Detail)
			continue
		}
		b, _ := os.ReadFile(filepath.Join(n.mcpDir(), q.Lock.ID()+".json"))
		t.Logf("%s: %d packages, %.1f MB, %.1f s, %s", p.Package, len(q.Lock.Deps)+1, float64(st.Bytes)/1e6, time.Since(begin).Seconds(), b)
	}
	n.mcpKeep(nil)
	if left, _ := os.ReadDir(n.mcpDir()); len(left) > 0 {
		t.Errorf("left after removal: %v", left)
	}
}

func dialThrough(ctx context.Context, px *url.URL, to string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", px.Host)
	if err != nil {
		return nil, err
	}
	req := "CONNECT " + to + " HTTP/1.1\r\nHost: " + to + "\r\n"
	if px.User != nil {
		r := httptest.NewRequest("GET", "/", nil)
		pw, _ := px.User.Password()
		r.SetBasicAuth(px.User.Username(), pw)
		req += "Proxy-Authorization: " + r.Header.Get("Authorization") + "\r\n"
	}
	if _, err := c.Write([]byte(req + "\r\n")); err != nil {
		return nil, err
	}
	head := []byte{}
	one := make([]byte, 1)
	for !slices.Equal(head[max(0, len(head)-4):], []byte("\r\n\r\n")) {
		if _, err := c.Read(one); err != nil {
			return nil, err
		}
		head = append(head, one[0])
	}
	if !strings.Contains(string(head[:min(len(head), 20)]), " 200") {
		return nil, errors.New("the proxy refused")
	}
	return c, nil
}
