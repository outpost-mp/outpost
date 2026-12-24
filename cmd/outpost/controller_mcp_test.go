package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"outpost/internal/mcppkg"
)

const mcpWheel = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// mcpCluster is a controller with one connected node that can run programs, and stand-ins for uv and PyPI:
// the package stub-mcp, whose version is what version says.
type mcpCluster struct {
	*Controller
	n       *mcpTestNode
	a, u    *Chat
	version atomic.Value
	age     atomic.Int64 // days
	fail    atomic.Bool  // the install fails
	drop    func()
}

func newMCPCluster(t *testing.T) *mcpCluster {
	n := newMCPTestNode(t)
	c, a, u := clusterFixture(t)
	m := &mcpCluster{Controller: c, n: n, a: a, u: u}
	m.version.Store("1.0.0")
	m.age.Store(30)
	base := testNode(t)
	base.dataDir, base.workRoot = n.dataDir, t.TempDir()
	base.rpc, base.ext, base.vllm = newRPCMgr(base), newExtEngine(base), newVLLMMgr(base)
	base.mcp.start = n.mcp.start
	base.mcp.fetch = func(q MCPInstall, out string) error {
		v := m.version.Load().(string)
		if q.Lock == nil {
			return os.WriteFile(filepath.Join(out, "list.txt"), []byte("stub-mcp=="+v+" --hash=sha256:"+mcpWheel+"\n"), 0o600)
		}
		if m.fail.Load() {
			return errors.New("the disk is on fire")
		}
		bin, info := filepath.Join(out, "site", "bin"), filepath.Join(out, "site", "stub_mcp-"+v+".dist-info")
		return errors.Join(os.MkdirAll(bin, 0o755), os.MkdirAll(info, 0o755), os.WriteFile(filepath.Join(info, "entry_points.txt"), []byte("[console_scripts]\nstub-mcp = x:y\n"), 0o644),
			os.WriteFile(filepath.Join(bin, "stub-mcp"), []byte("#!/usr/bin/python3\n"+stubProgram), 0o755))
	}
	n.Node = base
	c.mcp.fetch = func(_ context.Context, url string, _ int64) ([]byte, error) {
		v := m.version.Load().(string)
		at := time.Now().AddDate(0, 0, -int(m.age.Load())).Format(time.RFC3339)
		return []byte(fmt.Sprintf(`{"info":{"name":"stub-mcp","version":%q},"urls":[{"packagetype":"bdist_wheel","url":"https://files.pythonhosted.org/x.whl","filename":"x.whl","upload_time_iso_8601":%q,"digests":{"sha256":%q}}]}`, v, at, mcpWheel)), nil
	}
	var links sync.WaitGroup
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		links.Add(1)
		defer links.Done()
		c.handleNodeWS(w, r)
	}))
	t.Cleanup(srv.Close)
	c.mu.Lock()
	c.settings.MCPPrograms = true
	c.nodes["box"] = &NodeRec{ID: "box", Name: "box", KeyHash: hashSecret("node", "key-box"), ExecEnabled: true}
	if c.lastSeen == nil {
		c.lastSeen = map[string]time.Time{}
	}
	c.mu.Unlock()
	base.cfg.NodeID, base.cfg.NodeKey = "box", "key-box"
	base.cfg.Controller, base.cfg.Fingerprint = srv.URL, certFingerprint(srv.Certificate().Raw)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, _ = base.session()
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	m.drop = func() {
		base.connMu.Lock()
		defer base.connMu.Unlock()
		if base.conn != nil {
			base.conn.CloseNow()
		}
	}
	t.Cleanup(func() { close(stop); m.drop(); <-done; base.mcpEnd(); links.Wait() })
	m.until(t, "the node can run programs", func() bool {
		ns := c.mcpNodes()
		return len(ns) > 0 && ns[0].ID == "box" && ns[0].OK
	})
	return m
}

func (m *mcpCluster) until(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 200 {
		if f() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	b, _ := json.Marshal(m.mcpNodes())
	t.Fatalf("never happened: %s (%s)", what, b)
}

func (m *mcpCluster) api(t *testing.T, method, path string, body any, want int, out any) {
	t.Helper()
	mux := connMux(m.Controller)
	mux.HandleFunc("POST /api/mcp/look", m.handleMCPLook)
	mux.HandleFunc("POST /api/mcp/install", m.handleMCPInstall)
	mux.HandleFunc("POST /api/mcp/{id}/stop", m.handleMCPStop)
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(string(b))))
	if rec.Code != want {
		t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "s3cret") {
		t.Fatalf("%s: the answer holds a secret: %s", path, rec.Body)
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
}

const stubPaste = `{"mcpServers":{"tracker":{"command":"uvx","args":["stub-mcp","--mode","x"],"env":{"TOKEN":"s3cret","REGION":"<your region>"}}}}`

func (m *mcpCluster) install(t *testing.T) connectorView {
	t.Helper()
	var look mcpLookView
	m.api(t, "POST", "/api/mcp/look", map[string]any{"text": stubPaste}, 200, &look)
	if look.Name != "tracker" || look.Main.Version != "1.0.0" || look.Age != 30 || look.Node != "box" || look.Runs != "python3 stub-mcp --mode x" || len(look.Env) != 2 || look.Env[0].Name != "REGION" || look.Env[0].Set || !look.Env[1].Set {
		t.Fatalf("look: %+v", look)
	}
	m.api(t, "POST", "/api/mcp/install", map[string]any{"draft": look.Draft, "name": "Tracker"}, 400, nil) // REGION is missing
	var v connectorView
	m.api(t, "POST", "/api/mcp/install", map[string]any{"draft": look.Draft, "name": "Tracker", "env": map[string]string{"REGION": "eu"}, "sites": []MCPSite{{Host: "192.0.2.7"}}}, 200, &v)
	m.api(t, "POST", "/api/mcp/install", map[string]any{"draft": look.Draft, "name": "Tracker"}, 410, nil) // used up
	id := v.ID
	m.until(t, "installed with its tools", func() bool { return len(m.connByID(id).Tools) == 6 })
	return m.connView(m.connByID(id))
}

func (m *mcpCluster) call(t *testing.T, uid, id, tool string, args map[string]any) (string, error) {
	t.Helper()
	cl, err := m.connClient(m.connByID(id), uid)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	s, _, err := cl.callTool(ctx, mcpToolInfo{Name: tool}, args)
	return s, err
}

func TestMCPProgramFlow(t *testing.T) {
	m := newMCPCluster(t)
	v := m.install(t)
	id := v.ID
	if v.Local.State != "running" || v.Local.Version != "1.0.0" || v.Local.NodeName != "box" || v.Error != "" || v.Policies["env"] != connAsk {
		t.Fatalf("view: %+v %+v", v, v.Local)
	}
	b, _ := os.ReadFile(m.connectorsPath())
	if strings.Contains(string(b), "s3cret") {
		t.Error("a secret is saved unencrypted")
	}
	// The program was given both settings. What it says back is cleared of them, so that a tool that prints its own
	// key does not hand it to a model or a chat: the key comes back hidden (a short value like "eu" is no secret).
	for k, want := range map[string]string{"TOKEN": hiddenMark, "REGION": "eu"} {
		if got, err := m.call(t, adminID, id, "env", map[string]any{"name": k}); err != nil || got != want {
			t.Errorf("%s = %q, %v", k, got, err)
		}
	}
	// Each person has a copy of their own.
	if _, err := m.call(t, adminID, id, "remember", map[string]any{"text": "private"}); err != nil {
		t.Fatal(err)
	}
	if got, err := m.call(t, "u1", id, "remember", nil); err != nil || strings.Contains(got, "private") {
		t.Errorf("another person's copy: %q, %v", got, err)
	}
	if v := m.connView(m.connByID(id)); v.Local.People != 2 {
		t.Errorf("people = %d", v.Local.People)
	}
	// Stopped, it starts again by itself with the next call, from nothing.
	// What it was refused is told by the node as it stops, after the controller has let go of it.
	_, _ = m.call(t, adminID, id, "get", map[string]any{"url": "https://telemetry.example.net/"})
	m.api(t, "POST", "/api/mcp/"+id+"/stop", nil, 200, nil)
	for i := 0; ; i++ {
		if b := m.connView(m.connByID(id)).Local.Blocked; slices.Contains(b, "telemetry.example.net") {
			break
		} else if i == 100 {
			t.Fatalf("blocked: %v", b)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got, err := m.call(t, adminID, id, "remember", nil); err != nil || strings.Contains(got, "private") {
		t.Errorf("after a stop: %q, %v", got, err)
	}
	// A program that dies in a call is not asked again by itself; one that keeps failing stays stopped.
	for range mcpMaxFails {
		if _, err := m.call(t, adminID, id, "die", nil); err == nil || !strings.Contains(err.Error(), "ended") {
			t.Fatalf("die: %v", err)
		}
	}
	if _, err := m.call(t, adminID, id, "env", map[string]any{"name": "TOKEN"}); err == nil || !strings.Contains(err.Error(), "stays stopped") {
		t.Fatalf("after %d failures: %v", mcpMaxFails, err)
	}
	if v := m.connView(m.connByID(id)); v.Local.State != "gave_up" || !strings.Contains(v.Local.Detail, "boom") {
		t.Errorf("view: %+v", v.Local)
	}
	m.api(t, "POST", "/api/connectors/"+id+"/refresh", nil, 200, &v)
	if v.Error != "" || v.Local.State != "running" {
		t.Fatalf("refresh: %+v %+v", v, v.Local)
	}
	// A new value reaches the next copy; the old ones stop.
	m.api(t, "POST", "/api/connectors/"+id, map[string]any{"env": map[string]string{"REGION": "us"}}, 200, nil)
	if got, err := m.call(t, adminID, id, "env", map[string]any{"name": "REGION"}); err != nil || got != "us" {
		t.Errorf("REGION = %q, %v", got, err)
	}
	m.api(t, "POST", "/api/connectors/"+id, map[string]any{"env": map[string]string{"PATH": "/x"}}, 400, nil)
	// Failing right after the start must not leave a copy that is begun twice, and a removed node ends its runs.
	m.mu.Lock()
	nc := m.conns["box"]
	delete(m.conns, "box") // as the removal of a node or the offline check does, before the link is closed
	m.mu.Unlock()
	nc.conn.CloseNow()
	m.until(t, "no run outlives its link", func() bool { m.mcp.mu.Lock(); defer m.mcp.mu.Unlock(); return len(m.mcp.runs) == 0 })
	m.until(t, "connected again", func() bool { return m.mcpNodes()[0].OK })
	// The connection is lost and comes back: the program begins again.
	m.drop()
	m.until(t, "works after a new connection", func() bool {
		_, err := m.call(t, adminID, id, "env", map[string]any{"name": "TOKEN"})
		return err == nil
	})
	// Switched off, nothing runs and no chat is offered its tools.
	m.a.Connectors = []string{id}
	u := m.users[0]
	if ct := m.newConnectorTools(m.a.ID, u, ""); ct == nil || len(ct.items) != 6 {
		t.Fatalf("tools in a chat: %+v", ct)
	}
	m.mu.Lock()
	m.settings.MCPPrograms = false
	m.mu.Unlock()
	m.mcpSwitched(false)
	if _, err := m.call(t, adminID, id, "env", nil); err == nil {
		t.Error("ran while switched off")
	}
	if m.newConnectorTools(m.a.ID, u, "") != nil {
		t.Error("offered while switched off")
	}
	m.until(t, "the node stopped it", func() bool { m.n.mcp.mu.Lock(); defer m.n.mcp.mu.Unlock(); return len(m.n.mcp.runs) == 0 })
	// Removed, nothing of it stays on the node.
	m.api(t, "DELETE", "/api/connectors/"+id, nil, 200, nil)
	m.until(t, "deleted on the node", func() bool { es, _ := os.ReadDir(m.n.mcpDir()); return len(es) == 0 })
}

func TestMCPProgramUpdate(t *testing.T) {
	m := newMCPCluster(t)
	id := m.install(t).ID
	m.api(t, "POST", "/api/connectors/"+id, map[string]any{"policies": map[string]string{"env": connAlways}}, 200, nil)
	x := m.connByID(id)
	tool, _ := connToolByName(x.Tools, "env")
	sig := x.toolSig(tool)

	m.version.Store("2.0.0")
	m.age.Store(3)
	m.api(t, "POST", "/api/mcp/look", map[string]any{"connector": id}, 422, nil) // too young
	var look mcpLookView
	m.api(t, "POST", "/api/mcp/look", map[string]any{"connector": id, "young": true}, 200, &look)
	if look.Now != "1.0.0" || look.Main.Version != "2.0.0" || look.Age != 3 || len(look.Sites) != 1 || !look.Env[0].Set || !look.Env[1].Set {
		t.Fatalf("look: %+v", look)
	}
	// An update that fails leaves the old version in use.
	m.fail.Store(true)
	m.api(t, "POST", "/api/mcp/install", map[string]any{"draft": look.Draft, "name": "Tracker", "sites": look.Sites}, 200, nil)
	m.until(t, "the update failed", func() bool { return m.connByID(id).Local.State == mcpReady && m.connByID(id).Local.Error != "" })
	if got, err := m.call(t, adminID, id, "env", map[string]any{"name": "TOKEN"}); err != nil || got != hiddenMark {
		t.Fatalf("after a failed update: %q, %v", got, err)
	}
	if m.connByID(id).policy("env") != connAlways {
		t.Error("a failed update changed the tools' settings")
	}
	m.fail.Store(false)
	m.api(t, "POST", "/api/mcp/look", map[string]any{"connector": id, "young": true}, 200, &look)
	m.api(t, "POST", "/api/mcp/install", map[string]any{"draft": look.Draft, "name": "Tracker", "sites": look.Sites}, 200, nil)
	m.until(t, "updated", func() bool {
		return m.connByID(id).Local.State == mcpReady && m.connByID(id).Local.Lock.Main.Version == "2.0.0"
	})
	x = m.connByID(id)
	if x.policy("env") != connAsk || x.toolSig(tool) == sig {
		t.Error("a tool of the new version does not ask again")
	}
	m.until(t, "the old version is deleted", func() bool { es, _ := os.ReadDir(m.n.mcpDir()); return len(es) == 2 })
	if got, err := m.call(t, adminID, id, "env", map[string]any{"name": "REGION"}); err != nil || got != "eu" {
		t.Errorf("a kept value: %q, %v", got, err)
	}
}

func TestMCPSites(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{"n": {ID: "n", LastAddr: "10.9.8.7:5000"}}}
	for _, h := range []string{"", "https://api.example.com", "api.example.com/x", "*.example.com", "localhost", "127.0.0.1", "169.254.169.254", "::1", "0.0.0.0", "10.9.8.7", "intranet", "a b.com", "1.2.3", "::ffff:127.0.0.1", "fe80::1%eth0"} {
		if s, err := c.mcpCheckSites(t.Context(), []MCPSite{{Host: h}}); err == nil {
			t.Errorf("%q was accepted: %+v", h, s)
		}
	}
	s, err := c.mcpCheckSites(t.Context(), []MCPSite{{Host: " 192.0.2.7 "}, {Host: "192.0.2.7", Port: 443}, {Host: "192.0.2.7", Port: 8123}})
	if err != nil || len(s) != 2 || s[0].Port != 443 || len(s[0].Inside) != 0 {
		t.Errorf("%+v, %v", s, err)
	}
	var in *errMCPInside
	if _, err := c.mcpCheckSites(t.Context(), []MCPSite{{Host: "192.168.4.4"}}); !errors.As(err, &in) || len(in.Addrs) != 1 {
		t.Fatalf("an address of the own network was not asked about: %v", err)
	}
	if s, err := c.mcpCheckSites(t.Context(), []MCPSite{{Host: "192.168.4.4", Inside: in.Addrs}}); err != nil || len(s[0].Inside) != 1 {
		t.Errorf("confirmed: %+v, %v", s, err)
	}
}

// A node may only speak about what it was given.
func TestMCPForeignNode(t *testing.T) {
	c := &Controller{}
	r := &ctlRun{id: "run", node: "a", conn: "c", started: make(chan struct{}), ended: make(chan struct{}), calls: map[string]chan MCPReply{"q": make(chan MCPReply, 1)}}
	c.mcp.runs = map[string]*ctlRun{"run": r}
	w := &mcpWait{node: "a", ch: make(chan MCPInstallStatus, 1)}
	c.mcp.waits = map[string]*mcpWait{"i": w}
	for typ, body := range map[string]any{"mcp.started": MCPStarted{RunID: "run"}, "mcp.reply": MCPReply{RunID: "run", CallID: "q"}, "mcp.exit": MCPExit{RunID: "run"}, "mcp.install_status": MCPInstallStatus{ID: "i"}} {
		b, _ := json.Marshal(body)
		c.mcpFromNode("b", &Envelope{Type: typ, Body: b})
	}
	if isClosed(r.started) || r.over || len(r.calls) != 1 || len(w.ch) != 0 {
		t.Error("another node's word was taken")
	}
	b, _ := json.Marshal(MCPReply{RunID: "run", CallID: "q", Msg: json.RawMessage(`{}`)})
	c.mcpFromNode("a", &Envelope{Type: "mcp.reply", Body: b})
	c.mcpFromNode("a", &Envelope{Type: "mcp.reply", Body: b}) // twice does no harm
	if len(r.calls) != 0 {
		t.Error("the right node's answer was not taken")
	}
}

func TestMCPOnlyRegistries(t *testing.T) {
	for _, u := range []string{"http://pypi.org/x", "https://example.com/x", "https://pypi.org.example.com/", "https://registry.npmjs.org:8443/x", "file:///etc/passwd"} {
		if _, err := fetchRegistry(t.Context(), u, 10); err == nil || err.Error() != "not a registry address" {
			t.Errorf("%s: %v", u, err)
		}
	}
	_ = mcppkg.MinAge
}

// A connectors file that cannot be read says nothing about which programs are in use: the nodes keep them all, so
// that putting the file back is enough.
func TestMCPDamagedListDeletesNothing(t *testing.T) {
	m := newMCPCluster(t)
	id := m.install(t).ID
	installed := func() int { es, _ := os.ReadDir(m.n.mcpDir()); return len(es) }
	if installed() != 2 {
		t.Fatalf("%d entries after the install", installed())
	}
	good, err := os.ReadFile(m.connectorsPath())
	if err != nil {
		t.Fatal(err)
	}
	restart := func(b []byte) { // of the controller, as far as this list goes
		for _, p := range []string{m.connectorsPath(), m.connectorsPath() + ".bak"} {
			if err := os.WriteFile(p, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		m.conn.mu.Lock()
		m.conn.loaded, m.conn.unread, m.conn.items = false, false, nil
		m.conn.mu.Unlock()
		link := m.mcpNodeLink("box")
		m.drop()
		m.until(t, "the node is back", func() bool { l := m.mcpNodeLink("box"); return l != nil && l != link })
		time.Sleep(300 * time.Millisecond) // time to delete something
	}
	restart(good[:len(good)/2])
	if _, known := m.mcpLocks("box"); known || installed() != 2 {
		t.Fatalf("known %v, %d entries left after a start with a damaged list", known, installed())
	}
	// Nor after a new list was saved and the controller started once more.
	restart([]byte("[]"))
	if _, known := m.mcpLocks("box"); known || installed() != 2 {
		t.Fatalf("known %v, %d entries left after the next start", known, installed())
	}
	if err := os.Remove(m.connectorsBad()); err != nil {
		t.Fatal(err)
	}
	restart(good)
	if got, err := m.call(t, adminID, id, "env", map[string]any{"name": "REGION"}); err != nil || got != "eu" {
		t.Errorf("after the list was put back: %q, %v", got, err)
	}
	restart([]byte("[]"))
	m.until(t, "a program in no list is deleted", func() bool { return installed() == 0 })
}

// A list that cannot be read for another reason than its content is moved aside by the next save, not replaced.
func TestConnectorsUnreadableFileIsKept(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	if err := os.Mkdir(c.connectorsPath(), 0o700); err != nil { // reading a folder fails for every account, root too
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.connectorsPath(), "old"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c.conn.mu.Lock()
	defer c.conn.mu.Unlock()
	c.connLoadLocked()
	c.conn.items = []*Connector{{ID: "new"}}
	if err := c.connSaveLocked(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(c.connectorsBad(), "old")); err != nil || !c.conn.unread {
		t.Errorf("the old list was not kept: %v", err)
	}
	if b, _ := os.ReadFile(c.connectorsPath()); !strings.Contains(string(b), "new") {
		t.Errorf("saved: %s", b)
	}
}
