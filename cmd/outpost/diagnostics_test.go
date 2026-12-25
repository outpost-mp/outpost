package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestRedactRemovesSecrets(t *testing.T) {
	s := Settings{}
	b, _ := json.Marshal(s)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	m["claude_key_enc"] = "abc"
	m["nested"] = map[string]any{"webhook_url": "https://hooks.example.local/x", "count": 3.0, "list": []any{map[string]any{"api_token": "t"}}}
	m["model"] = "keep me"
	out := string(redactedJSON(m))
	for _, bad := range []string{"abc", "hooks.example.local", `"t"`} {
		if strings.Contains(out, bad) {
			t.Fatalf("secret %q left in:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, "keep me") || !strings.Contains(out, `"count": 3`) {
		t.Fatalf("ordinary fields removed:\n%s", out)
	}
}

func TestRedactKeysInArguments(t *testing.T) {
	out := string(redactedJSON(map[string]any{"error": "sent Authorization: Bearer hidden1, refused", "args": []string{"--api-key", "-hidden2", "--ctx", "4096",
		"--hf-token", "--threads", "8", "--header", "Authorization: Bearer hidden3", "--header", "Authorization:", "Bearer", "hidden4", "--api-key", "-x-token", "hidden5", "--port", "1"}}))
	if strings.Contains(out, "hidden") {
		t.Errorf("a key is left in:\n%s", out)
	}
	for _, keep := range []string{`"4096"`, `"--threads"`, `"8"`, `"--port"`, ", refused"} {
		if !strings.Contains(out, keep) {
			t.Errorf("%s was taken out:\n%s", keep, out)
		}
	}
}

// fakeNodeServer plays a node: it answers node.ask over a real WebSocket.
func fakeNodeServer(t *testing.T, c *Controller, n *Node, answer bool) *nodeConn {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		for {
			_, b, err := ws.Read(context.Background())
			if err != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(b, &env) != nil || env.Type != "node.ask" || !answer {
				continue
			}
			var req AskRequest
			_ = json.Unmarshal(env.Body, &req)
			// What answerAsk would send, delivered straight to the controller.
			lt, err := n.logTail(func() LogTailArgs { var a LogTailArgs; _ = json.Unmarshal(req.Args, &a); return a }())
			ans := AskAnswer{Req: req.Req}
			if err != nil {
				ans.Error = err.Error()
			} else {
				ans.Data, _ = json.Marshal(lt)
			}
			body, _ := json.Marshal(ans)
			c.deliverAnswer("n1", body)
		}
	}))
	t.Cleanup(srv.Close)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return &nodeConn{conn: conn, addr: "192.0.2.10:5000"}
}

func TestAskLogTailRoundTrip(t *testing.T) {
	c := &Controller{}
	n := &Node{dataDir: t.TempDir(), llama: &llamaMgr{}}
	nodeLog.Write([]byte("line one\nline two\nline three\n"))
	c.liveLocked("n1").conn = fakeNodeServer(t, c, n, true)

	var lt LogTail
	if err := c.ask("n1", "log.tail", LogTailArgs{Source: "node", Lines: 2}, 5*time.Second, &lt); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(lt.Text, "line two\nline three") || strings.Count(lt.Text, "\n") != 1 {
		t.Fatalf("tail = %q", lt.Text)
	}
	if err := c.ask("n1", "log.tail", LogTailArgs{Source: "tray"}, 5*time.Second, &lt); err != nil || lt.Note == "" {
		t.Fatalf("missing tray log should be a note, got %+v err=%v", lt, err)
	}
	if err := c.ask("n1", "log.tail", LogTailArgs{Source: "llama"}, 5*time.Second, &lt); err != nil || lt.Note == "" {
		t.Fatalf("llama never ran should be a note, got %+v err=%v", lt, err)
	}
	if err := c.ask("n1", "log.tail", LogTailArgs{Source: "bogus"}, 5*time.Second, &lt); err == nil {
		t.Fatal("unknown source should fail")
	}
	if err := c.ask("gone", "log.tail", LogTailArgs{}, time.Second, &lt); err == nil {
		t.Fatal("offline node should fail")
	}
}

func TestAskTimesOut(t *testing.T) {
	c := &Controller{}
	c.liveLocked("old").conn = fakeNodeServer(t, c, nil, false)
	if err := c.ask("old", "log.tail", LogTailArgs{}, 200*time.Millisecond, nil); err != errAskTimeout {
		t.Fatalf("err = %v, want errAskTimeout", err)
	}
}

func TestRingLogKeepsWholeLines(t *testing.T) {
	r := &ringLog{max: 64}
	for i := 0; i < 50; i++ {
		r.Write([]byte("0123456789\n"))
	}
	s := r.String()
	if len(s) > 64 || !strings.HasPrefix(s, "0123456789") {
		t.Fatalf("ring = %q", s)
	}
}

func TestClusterCheckOfflineAndVersion(t *testing.T) {
	c := &Controller{
		nodes: map[string]*NodeRec{"a": {ID: "a", Name: "alpha"}, "b": {ID: "b", Name: "beta", Hello: &Hello{AgentVersion: "0.0.1", ModelsFreeBytes: 1 << 30, OS: "linux"}}},

		lives: withConns(map[string]*nodeLive{"a": {lastSeen: time.Date(2026, 1, 2, 3, 4, 0, 0, time.Local)}, "b": {clockSkew: 2 * time.Minute, hasSkew: true}}, map[string]*nodeConn{"b": {}}),
	}
	rows := c.checkRowsInit()
	if len(rows) != 2 || rows[0].Name != "beta" || !rows[0].Online || rows[1].Online || !strings.Contains(rows[1].Offline, "Jan 2 03:04") {
		t.Fatalf("rows: %+v %+v", rows[0], rows[1])
	}
	c.check.Rows = rows
	c.checkNode(rows[0])
	st := rows[0].Steps
	if st["version"].State != "warn" || st["disk"].State != "warn" || st["clock"].State != "warn" {
		t.Fatalf("steps: %+v", st)
	}
	if st["model"].State != "skip" || st["command"].State != "skip" || st["port"].State != "skip" {
		t.Fatalf("no model, exec off and no peer port should skip: %+v", st)
	}
	var fixes []string
	for _, n := range rows[0].Notes {
		fixes = append(fixes, n.Fix)
	}
	if len(rows[0].Notes) != 3 || !strings.Contains(strings.Join(fixes, " "), "timedatectl") {
		t.Fatalf("notes: %+v", rows[0].Notes)
	}
}

func TestDiagnosticsZip(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{"a": {ID: "a", Name: "alpha"}},
		models: map[string]*ModelRec{}, tasks: map[string]*Task{},
	}
	c.settings.AnthropicKeyEnc = "sekrit-value"
	c.tasks["t1"] = &Task{ID: "t1", Title: "demo", Prompt: "private prompt text", Status: "done", Created: time.Now(),
		Events: []TaskEvent{{Time: time.Now(), Level: "info", Text: "planned"}}}
	ctlLog.Write([]byte("controller started\n"))
	var buf bytes.Buffer
	if err := c.writeDiagnostics(&buf, diagOptions{NodeLogs: true}); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		var b bytes.Buffer
		b.ReadFrom(rc)
		rc.Close()
		all[f.Name] = b.String()
	}
	for _, want := range []string{"summary.txt", "controller.log", "settings.json", "nodes.json", "models.json", "tasks/t1.txt"} {
		if _, ok := all[want]; !ok {
			t.Fatalf("zip lacks %s; has %v", want, all)
		}
	}
	for name, body := range all {
		if strings.Contains(body, "sekrit-value") {
			t.Fatalf("%s contains the Claude key", name)
		}
		if strings.Contains(body, "private prompt text") {
			t.Fatalf("%s contains the prompt although prompts were not asked for", name)
		}
	}
	if !strings.Contains(all["tasks/t1.txt"], "planned") || !strings.Contains(all["summary.txt"], "alpha") {
		t.Fatalf("task or summary incomplete:\n%s\n%s", all["tasks/t1.txt"], all["summary.txt"])
	}
}

func TestToolVersionLine(t *testing.T) {
	if got := toolVersionLine("definitely-not-a-program-xyz", "--version"); got != "not installed" {
		t.Errorf("missing program: %q", got)
	}
	if _, err := exec.LookPath("git"); err == nil {
		if got := toolVersionLine("git", "--version"); !strings.HasPrefix(got, "git version") {
			t.Errorf("git: %q", got)
		}
	}
}

// Review CC-4: the zip encoded the live settings, node and model records after c.mu was released,
// while handlers and node messages change them under c.mu (a data race; a write to the
// notification events map at the wrong moment stops the controller). Run with -race.
func TestDiagnosticsZipBesideChanges(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{"a": {ID: "a", Name: "alpha", Hello: &Hello{AgentVersion: "1.0.0"}}},

		models: map[string]*ModelRec{"m": {Name: "m"}}, tasks: map[string]*Task{}}
	c.settings.Notify.Events = map[string]bool{"question": true}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			c.mu.Lock()
			c.settings.Notify.Events[fmt.Sprintf("e%d", i%50)] = i%2 == 0
			c.nodes["a"].Name = fmt.Sprintf("alpha-%d", i)
			c.nodes["a"].Labels = append([]string(nil), "gpu", fmt.Sprint(i))
			c.nodes["a"].Hello = &Hello{AgentVersion: fmt.Sprintf("1.0.%d", i)}
			c.models["m"].HFFiles = []string{fmt.Sprint(i)}
			c.mu.Unlock()
		}
	}()
	for i := 0; i < 40; i++ {
		var buf bytes.Buffer
		if err := c.writeDiagnostics(&buf, diagOptions{}); err != nil {
			t.Fatal(err)
		}
		zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range zr.File {
			if f.Name != "settings.json" && f.Name != "nodes.json" && f.Name != "models.json" {
				continue
			}
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			if !json.Valid(b) || len(b) < 10 {
				t.Fatalf("%s is not a JSON record: %q", f.Name, b)
			}
		}
	}
	close(stop)
	<-done
}

// People attach the zip to public bug reports: no address in the settings, node and model records, whatever the field.
func TestDiagnosticsNameNoAddresses(t *testing.T) {
	c := testController(t)
	c.settings.GitHubRepo = "https://git.example.local/me/outpost"
	c.settings.ModelSource = "https://mirror.example.local"
	c.settings.APICORSOrigins = []string{"https://app.example.local"}
	c.settings.TrustedProxies = "192.0.2.7/32\n2001:db8::7/128"
	c.settings.BackupDir = `\\nas.example.local\backup`
	c.settings.ModelShares = []ModelShare{{ID: "s", Name: "Shared", Path: "//nas.example.local/models"}}
	c.settings.Instructions, c.settings.ChatInstructions = "Jane's rules", "I am Jane, a lawyer"
	c.settings.ChatPersonas = []ChatPersona{{ID: "p", Name: "Jane at work", Text: "x"}}
	load := &ModelLoad{Name: "qwen", ExtraArgs: []string{"--api-key", "sesame1", "--hf-token=sesame2", "--temp", "0.5"}, RPC: []string{"192.0.2.8:50052"},
		RPCPeers: []RPCPeer{{Addr: "[2001:db8::8]:8444", Token: "sesame3"}}}
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "desk", LastAddr: "192.0.2.9:51000", LoadPrefs: load,
		Hello: &Hello{AgentVersion: "1.7.3", MACs: []string{"02:00:5e:10:00:01"}, Attach: &AttachInfo{URL: "http://192.0.2.9:8000"},
			NvidiaDriver: "32.0.15.6094", LinkStory: "dial tcp: lookup ctl.example.local on 192.0.2.1:53: no such host"}}}
	c.liveLocked("n1").hb = &Heartbeat{RPCEndpoint: "192.0.2.9:50052", LlamaError: "bind 127.0.0.1:8080 std::bad_alloc at 12:30:05, ctl.example.local:8443 and fe80::1%eth0: gone"}
	c.models = map[string]*ModelRec{"m": {Name: "m", Repo: "acme/m-GGUF", Error: `Get "https://files.example.local/m.gguf": refused`, SourceURLs: []string{"https://files.example.local/m.gguf"}}}
	var buf bytes.Buffer
	if err := c.writeDiagnostics(&buf, diagOptions{}); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	all := ""
	for _, name := range []string{"settings.json", "nodes.json", "models.json"} {
		f, err := zr.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(f)
		f.Close()
		all += string(b)
	}
	for _, l := range strings.Split(all, "\n") {
		if slices.ContainsFunc([]string{"example.local", "Jane", "192.0.2.", "2001:db8", "fe80", "02:00:5e", "sesame"}, func(s string) bool { return strings.Contains(l, s) }) {
			t.Errorf("in the zip: %s", l)
		}
	}
	for _, s := range []string{"127.0.0.1:8080", "std::bad_alloc", "12:30:05", "32.0.15.6094", "acme/m-GGUF", `"1.7.3"`, "Shared", "0.5", "desk"} {
		if !strings.Contains(all, s) {
			t.Errorf("%s is gone from the zip", s)
		}
	}
}
