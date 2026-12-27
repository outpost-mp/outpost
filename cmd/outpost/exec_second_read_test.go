package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Faults found in the second read of the code that runs commands (2026-12-27).

// A picture or workbook over 1 MiB does not fit the job's message and waits on the node. Run code never went to get it,
// although it promises files up to 8 MB.
func TestRunCodeBringsBackBigFiles(t *testing.T) {
	n := workNode(t)
	n.mail.welcomed(true)
	n.startPeerServer()
	c, ch := runCtl(t)
	delete(c.nodes, "win")
	c.nodes["lin"].Hello.Peer = n.peerInfo()

	conns := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if conn, err := websocket.Accept(w, r, nil); err == nil {
			conns <- conn
			holdConn(conn)
		}
	}))
	t.Cleanup(srv.Close)
	ws, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(64 << 20)
	c.mu.Lock()
	c.liveLocked("lin").conn = &nodeConn{conn: <-conns}
	c.liveLocked("lin").conn.addr = "127.0.0.1:1"
	c.mu.Unlock()
	go func() {
		for {
			_, b, err := ws.Read(t.Context())
			if err != nil {
				return
			}
			var env Envelope
			_ = json.Unmarshal(b, &env)
			switch env.Type {
			case "peer.grant":
				var pg PeerGrant
				_ = json.Unmarshal(env.Body, &pg)
				n.peerGrant(pg)
			case "job.dispatch":
				var jd JobDispatch
				_ = json.Unmarshal(env.Body, &jd)
				n.runJob(jd)
				for _, it := range waiting(n) {
					if it.typ == "job.result" {
						c.handleNodeMessage("lin", &Envelope{Type: "job.result", Body: rawJSON(sentResult(t, n))})
					}
				}
			}
		}
	}()
	r := c.newCodeRunner(ch, nil)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	out := r.run(ctx, runCall("sh", "head -c 3000000 /dev/zero > out/photo.png; head -c 9000000 /dev/zero > out/huge.bin; echo made"))
	if !strings.Contains(out, "out/photo.png (") || !strings.Contains(out, "Not returned: huge.bin (too big to return)") {
		t.Fatalf("%q", out)
	}
	f := r.done()[0].Files[0]
	if b, _ := os.ReadFile(filepath.Join(ch.runsDir(), f.File)); !bytes.Equal(b, make([]byte, 3000000)) {
		t.Errorf("%d bytes were kept", len(b))
	}
	if left, _ := filepath.Glob(filepath.Join(c.dataDir, ".inputs-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// The files of a run when the node's file server cannot be reached: the answer goes on at once and says so. A list of the
// node's that names one file many times is taken once, and a file that is here already is not fetched.
func TestRunFilesThatCannotBeFetched(t *testing.T) {
	c, ch := runCtl(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close() // nothing listens there now
	c.mu.Lock()
	c.nodes["lin"].Hello.Peer = &PeerInfo{Port: port, Fingerprint: "ab"}
	c.liveLocked("lin").conn = &nodeConn{addr: "127.0.0.1:1"}
	c.mu.Unlock()
	r := c.newCodeRunner(ch, nil)
	same := bytes.Repeat([]byte("s"), 2<<20)
	r.keep("same.png", same)
	res := &JobResult{JobID: "j", Files: []FileEntry{{Path: "out/same.png", Blob: true, Bytes: 2 << 20, SHA256: sha256Hex(same)}}}
	for range 50 {
		res.Files = append(res.Files, FileEntry{Path: "out/same.png", Blob: true, Bytes: 2 << 20, SHA256: sha256Hex(same)})
	}
	res.Files = append(res.Files, FileEntry{Path: "out/new.png", Blob: true, Bytes: 2 << 20, SHA256: strings.Repeat("0", 64)})
	began := time.Now()
	r.fetchRunFiles(t.Context(), "lin", res)
	if d := time.Since(began); d > 10*time.Second {
		t.Errorf("the answer waited %s", d)
	}
	got := 0
	for _, f := range res.Files {
		if !f.Blob {
			got++
		}
	}
	if got != 1 || res.Files[0].Blob || !res.Files[51].Blob {
		t.Errorf("%d files filled in, want the first alone", got)
	}
}

// Java's own line about the sandbox's settings is not something the app printed: a quiet Maven that compiles for long
// was called a broken program.
func TestJavaNoteIsNotTheAppsOutput(t *testing.T) {
	note := "Picked up JAVA_TOOL_OPTIONS: -Duser.home=/x -Djava.io.tmpdir=/x\n"
	if got := javaNote.ReplaceAllString(note+note+"nothing answers at http://127.0.0.1:8080", ""); got != "nothing answers at http://127.0.0.1:8080" {
		t.Errorf("%q", got)
	}
}

func TestToolsThatNeverAnswerAreAskedLessOften(t *testing.T) {
	n := &Node{}
	for late, want := range map[int]time.Duration{0: time.Hour, 1: time.Minute, 3: 4 * time.Minute, 7: time.Hour, 900: time.Hour} {
		n.tools.late = late
		if got := n.toolsAgainIn(); got != want {
			t.Errorf("%d looks without an answer: %s, want %s", late, got, want)
		}
	}
}

func rawJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

// What a command printed before its time ran out was thrown away: a model that has to mend a hanging test could not see
// which one hangs.
func TestTimedOutCommandKeepsItsOutput(t *testing.T) {
	c, ch := runCtl(t)
	delete(c.nodes, "win")
	out := rawJSON(ExecOutput{ExitCode: -1, StdoutTail: "test_a ok\ntest_b ..."})
	execNodeRig(t, c, "lin", func(JobDispatch, ExecSpec) JobResult { return JobResult{Status: "timed_out", Output: out} })
	r := c.newCodeRunner(ch, nil)
	if got := r.run(t.Context(), runCall("sh", "x")); !strings.Contains(got, "60-second limit") || !strings.Contains(got, "test_b ...") {
		t.Errorf("run_code: %q", got)
	}
	if run := r.done()[0]; !strings.Contains(run.Stdout, "test_b") || run.Error == "" {
		t.Errorf("kept with the answer: %+v", run)
	}
	o, res, err := c.runExecJobFiles(t.Context(), "lin", []string{"x"}, nil, nil, nil, "t", 1e9)
	if err == nil || res.Status != "timed_out" || !strings.Contains(printedBefore(o, 100), "test_b") {
		t.Errorf("a task's command: %+v %v", o, err)
	}
}

// Without a sandbox (a Mac) a command that crashed came back as "exit code -1" and no word more.
func TestCrashIsNamedWithoutASandbox(t *testing.T) {
	n := workNode(t)
	n.mail.welcomed(true)
	spec := rawJSON(ExecSpec{Argv: []string{"sh", "-c", "echo hi >&2; kill -SEGV $$"}})
	n.runJob(JobDispatch{JobID: "j", Kind: "exec", TimeoutS: 60, Spec: spec})
	var out ExecOutput
	_ = json.Unmarshal(sentResult(t, n).Output, &out)
	if out.ExitCode != -1 || !strings.HasPrefix(out.StderrTail, "hi\n") || !strings.Contains(strings.ToLower(out.StderrTail), "segmentation fault") {
		t.Errorf("%+v", out)
	}
}

// Office files whose parts are not plain UTF-8 text were called damaged, and the model was told to write them again.
func TestOfficeFilesInOtherEncodings(t *testing.T) {
	for name, head := range map[string]string{
		"Python's ElementTree": `<?xml version='1.0' encoding='us-ascii'?>` + "\n",
		".NET":                 "\ufeff" + `<?xml version="1.0" encoding="utf-8"?>`,
		"Latin-1":              `<?xml version="1.0" encoding="iso-8859-1"?>`,
	} {
		data := officeZip("", map[string]string{"word/document.xml": head + `<w:document ` + wNS + `><w:body><w:p/></w:body></w:document>`})
		if p := officeFileProblem("a.docx", data); p != "" {
			t.Errorf("%s: %s", name, p)
		}
	}
}

// The browse tool said only that the app did not answer: what it printed went with the job's folder.
func TestAppLogEnd(t *testing.T) {
	f := filepath.Join(t.TempDir(), "preview.log")
	if got := appLogEnd(f); got != "" {
		t.Errorf("no log: %q", got)
	}
	_ = os.WriteFile(f, nil, 0o600)
	if got := appLogEnd(f); !strings.Contains(got, "printed nothing") {
		t.Errorf("empty: %q", got)
	}
	_ = os.WriteFile(f, []byte(strings.Repeat("é", 5000)+"\nModuleNotFoundError: No module named 'flask'\n"), 0o600)
	if got := appLogEnd(f); !strings.HasSuffix(got, "é\nModuleNotFoundError: No module named 'flask'") || len(got) > 1100 {
		t.Errorf("%q", got)
	}
}

func TestPythonPrintsUTF8OnWindows(t *testing.T) {
	t.Setenv("PYTHONIOENCODING", "")
	t.Setenv("PYTHONUTF8", "")
	if got := pythonOutputEnv("windows"); len(got) != 1 || got[0] != "PYTHONUTF8=1" {
		t.Errorf("Windows: %v", got)
	}
	if got := pythonOutputEnv("linux"); got != nil {
		t.Errorf("Linux: %v", got)
	}
	t.Setenv("PYTHONIOENCODING", "latin-1")
	if got := pythonOutputEnv("windows"); got != nil {
		t.Errorf("the owner's own setting: %v", got)
	}
}
