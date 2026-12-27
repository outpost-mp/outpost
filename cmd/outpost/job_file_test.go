package main

import (
	"bytes"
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
// The controller copies it when the command ends, the node keeps nothing, and it can be downloaded as often as asked.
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
	job := &JobRec{ID: "job1", NodeID: "lin", Status: "running", bring: true}
	c.addJobLocked(job)
	c.mu.Unlock()
	res, _ := json.Marshal(JobResult{JobID: "job1", Status: "succeeded", Files: files})
	c.handleNodeMessage("lin", &Envelope{Type: "job.result", Body: res})
	state := func() string {
		c.mu.Lock()
		defer c.mu.Unlock()
		return job.Files
	}
	waitUntil(t, "the copy", func() bool { return state() != jobFilesComing })
	if state() != jobFilesHere {
		t.Fatalf("not copied: %s %s", job.Files, job.FilesNote)
	}
	waitUntil(t, "the node to delete the folder", func() bool { _, err := os.Stat(dir); return os.IsNotExist(err) })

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

	// After a day they go, and the small ones, which are in the result, stay.
	c.mu.Lock()
	c.sweepJobFilesLocked()
	early := job.Files
	job.filesUntil = monoNow()
	c.sweepJobFilesLocked()
	c.mu.Unlock()
	if early != jobFilesHere {
		t.Error("deleted before its day was over")
	}
	if w := getJobFile(c, "job1", "out/other.bin"); w.Code != 410 || !strings.Contains(w.Body.String(), "Run the command again") {
		t.Errorf("a file that was deleted: %d %s", w.Code, w.Body)
	}
	if w := getJobFile(c, "job1", "out/small.txt"); w.Code != 200 {
		t.Errorf("a small file after that: %d", w.Code)
	}
	waitUntil(t, "the folder to go", func() bool { _, err := os.Stat(c.jobFilesDir("job1")); return os.IsNotExist(err) })
}

// The oldest files make room for new ones, and a job's files go with its record.
func TestJobFilesMakeRoom(t *testing.T) {
	c, _ := runCtl(t)
	add := func(id string) *JobRec {
		j := &JobRec{ID: id, Status: "succeeded", Files: jobFilesHere, filesBytes: maxJobFiles}
		if err := os.MkdirAll(c.jobFilesDir(id), 0o700); err != nil {
			t.Fatal(err)
		}
		c.addJobLocked(j)
		return j
	}
	c.mu.Lock()
	var js []*JobRec
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		j := add(id)
		j.filesUntil = int64(len(js) + 1)
		js = append(js, j)
	}
	c.trimJobFilesLocked()
	c.dropJobLocked("b")
	c.mu.Unlock()
	if js[0].Files != jobFilesGone || js[0].FilesNote == "" || js[2].Files != jobFilesHere || js[4].Files != jobFilesHere {
		t.Errorf("states: %s %s %s", js[0].Files, js[2].Files, js[4].Files)
	}
	waitUntil(t, "two folders to go", func() bool {
		left, _ := filepath.Glob(filepath.Join(c.dataDir, ".inputs-job-*"))
		return len(left) == 3
	})
}

// When the copy cannot be made the reason is said at once, also for a command that did not run to its end.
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
	c.mu.Unlock()
	big := []FileEntry{{Path: "big.bin", Bytes: 2 << 20, SHA256: strings.Repeat("0", 64), Blob: true}}
	for _, tc := range []struct {
		id, status, want string
		bring            bool
	}{{"closed", "succeeded", "8444", true}, {"stopped", "timed_out", "runs to its end", true}, {"task", "succeeded", "only Run command", false}} {
		c.mu.Lock()
		j := &JobRec{ID: tc.id, NodeID: "lin", Status: "running", bring: tc.bring}
		c.addJobLocked(j)
		c.mu.Unlock()
		res, _ := json.Marshal(JobResult{JobID: tc.id, Status: tc.status, Files: big})
		c.handleNodeMessage("lin", &Envelope{Type: "job.result", Body: res})
		waitUntil(t, "the answer", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return j.Files != jobFilesComing })
		if w := getJobFile(c, tc.id, "big.bin"); w.Code != 410 || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s: %d %s", tc.id, w.Code, w.Body)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(c.dataDir, ".inputs-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}
