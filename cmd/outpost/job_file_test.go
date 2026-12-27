package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

func getJobFile(c *Controller, job, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/jobs/"+job+"/file?path="+url.QueryEscape(path), nil)
	r.SetPathValue("id", job)
	c.handleJobFile(w, r)
	return w
}

// A file over 1 MB that Run command brought back is not in the job's result, and the dialog's link gave an empty file.
// It is fetched from the node on a click, as often as asked, and stays there for the job's other files.
func TestJobFileFromNode(t *testing.T) {
	n := workNode(t)
	n.mail.welcomed(true)
	n.startPeerServer()
	c, _ := runCtl(t)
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
	c.mu.Lock()
	c.liveLocked("lin").conn = &nodeConn{conn: <-conns, addr: "127.0.0.1:1"}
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
			case "ws.close":
				var wc WSClose
				_ = json.Unmarshal(env.Body, &wc)
				n.closeWorkspace(wc.WorkspaceID, "closed")
			}
		}
	}()

	dir := n.wsDir("ws_job1")
	if err := os.MkdirAll(filepath.Join(dir, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{"out/big #1 é.bin": bigData(inlineMax + 12345), "out/other.bin": bigData(2 * inlineMax), "out/small.txt": []byte("small"), "out/empty.txt": {}}
	for p, b := range want {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(p)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, e := n.collectFiles(dir, "job1", []string{"out/*"})
	if e != nil {
		t.Fatal(e)
	}
	c.mu.Lock()
	job := &JobRec{ID: "job1", NodeID: "lin", Status: "succeeded", Result: &JobResult{JobID: "job1", Status: "succeeded", Files: files}}
	c.jobs["job1"] = job
	c.mu.Unlock()

	for range 2 {
		for p, b := range want {
			w := getJobFile(c, "job1", p)
			if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), b) {
				t.Fatalf("%s: code %d, %d bytes, want %d", p, w.Code, w.Body.Len(), len(b))
			}
			if cd := w.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
				t.Errorf("%s: %q", p, cd)
			}
		}
	}
	if w := getJobFile(c, "job1", "out/../secret"); w.Code != 404 {
		t.Errorf("a file that was not brought back: %d", w.Code)
	}
	if w := getJobFile(c, "nope", "out/small.txt"); w.Code != 404 {
		t.Errorf("a job that is not there: %d", w.Code)
	}
	r := httptest.NewRequest("GET", "/api/jobs/job1/file?check=1&path=out/other.bin", nil)
	r.SetPathValue("id", "job1")
	w := httptest.NewRecorder()
	if c.handleJobFile(w, r); w.Code != 200 || w.Body.Len() > 100 {
		t.Errorf("asking first: %d, %d bytes", w.Code, w.Body.Len())
	}
	if left, _ := filepath.Glob(filepath.Join(c.dataDir, ".inputs-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}

	c.mu.Lock()
	job.Cleaned = &WSClosed{WorkspaceID: "ws_job1", Reason: "ttl"}
	c.mu.Unlock()
	if w := getJobFile(c, "job1", "out/other.bin"); w.Code != 410 || !strings.Contains(w.Body.String(), "Run the command again") {
		t.Errorf("a file the node has deleted: %d %s", w.Code, w.Body)
	}
	if w := getJobFile(c, "job1", "out/small.txt"); w.Code != 200 {
		t.Errorf("a small file after the clean-up: %d", w.Code)
	}
}

// A path from the node that leads out of the folder is not written, and a node whose file port is closed is said at once.
func TestJobFileRefused(t *testing.T) {
	c, _ := runCtl(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close() // nothing listens there now
	c.mu.Lock()
	c.nodes["lin"].Hello.Peer = &PeerInfo{Port: port, Fingerprint: "ab"}
	c.liveLocked("lin").conn = &nodeConn{addr: "127.0.0.1:1"}
	c.jobs["job1"] = &JobRec{ID: "job1", NodeID: "lin", Result: &JobResult{JobID: "job1", Files: []FileEntry{
		{Path: "../../out.txt", Bytes: 1, InlineB64: base64.StdEncoding.EncodeToString([]byte("x"))},
		{Path: "big.bin", Bytes: 2 << 20, SHA256: strings.Repeat("0", 64), Blob: true}}}}
	c.mu.Unlock()
	if w := getJobFile(c, "job1", "../../out.txt"); w.Code == 200 {
		t.Error("a path outside the folder was served")
	}
	if w := getJobFile(c, "job1", "big.bin"); w.Code != 502 || !strings.Contains(w.Body.String(), "8444") {
		t.Errorf("a closed port: %d %s", w.Code, w.Body)
	}
}
