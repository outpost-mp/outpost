package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"outpost/internal/sandbox"
	"outpost/transfer"
)

// A command that runs without the sandbox (always on macOS and Windows) put its temporary files into the machine's
// folder for them, where they stayed after the job. A node keeps nothing of a job.
func TestTemporaryFilesWithoutTheSandboxGoWithTheJob(t *testing.T) {
	n := workNode(t)
	n.workRoot = filepath.Join(t.TempDir(), "a folder whose path is long", "work") // as "Application Support" on a Mac
	machine := t.TempDir()
	t.Setenv("TMPDIR", machine)
	// The links are made in /tmp. These are in a folder of the test's own: the tests may run in a job themselves,
	// where /tmp takes no new files.
	if in := jobTmpLinksIn.get(); in != "/tmp" {
		t.Fatalf("the links are made in %s", in)
	}
	links := t.TempDir()
	swap(t, jobTmpLinksIn, links)
	dead, others := filepath.Join(links, jobTmpLinks+randHex(8)), filepath.Join(links, jobTmpLinks+randHex(8))
	for link, to := range map[string]string{dead: n.wsDir("ws_gone.tmp"), others: filepath.Join(machine, "gone")} {
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(link) })
	}
	there := func(link string) bool { _, err := os.Lstat(link); return err == nil }
	run := func(id, ws, script string, env map[string]string) string {
		t.Helper()
		n.mail.welcomed(true)
		n.mail.drop(func(mailItem) bool { return true })
		spec, _ := json.Marshal(ExecSpec{Argv: []string{"sh", "-c", script}, Env: env})
		n.runJob(JobDispatch{JobID: id, WorkspaceID: ws, Kind: "exec", TimeoutS: 60, Spec: spec})
		var out ExecOutput
		_ = json.Unmarshal(sentResult(t, n).Output, &out)
		return strings.TrimSpace(out.StdoutTail)
	}
	at := run("j1", "ws_1", `echo x > "$TMPDIR/t"; mktemp -d >/dev/null; echo "$TMPDIR"`, nil)
	if left, _ := os.ReadDir(machine); len(left) != 0 {
		t.Errorf("in the machine's own temporary folder: %v", left)
	}
	if !fileExists(filepath.Join(sandbox.TmpDir(n.wsDir("ws_1")), "t")) {
		t.Errorf("the file is not beside the job's folder; TMPDIR was %q", at)
	}
	if filepath.Dir(at) != links || len("/tmp/"+filepath.Base(at)) > 40 || strings.Contains(at, " ") {
		t.Errorf("TMPDIR %q: a unix socket's path in it would be too long, or a script without quotes would fail", at)
	}
	if got := run("j2", "ws_1", `cat "$TMPDIR/t"; ls -A`, nil); got != "x" {
		t.Errorf("the next command in the folder sees %q", got)
	}
	if got := run("j3", "ws_1", `echo "$TMPDIR"`, map[string]string{"TMPDIR": "/of/the/job"}); got != "/of/the/job" {
		t.Errorf("the job's own setting is not used: %q", got)
	}
	if there(at) || there(dead) {
		t.Errorf("links are left in /tmp: of the command %v, of a job from before a crash %v", there(at), there(dead))
	}
	if !there(others) {
		t.Error("somebody else's link was removed")
	}
	n.closeWorkspace("ws_1", "closed")
	run("j4", "", `echo x > "$TMPDIR/t"`, nil)
	if left, _ := os.ReadDir(n.workRoot); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A node that has no time left to stop its programs still deletes the files of its jobs.
func TestJobFilesGoWhenTheNodeRunsOutOfTime(t *testing.T) {
	n := workNode(t)
	n.jobs["deaf"] = func() {} // a job that does not end
	if err := os.MkdirAll(filepath.Join(n.wsDir("ws_deaf"), "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	left := make(chan int, 1)
	go n.end(false, 200*time.Millisecond, func() {
		d, _ := os.ReadDir(n.workRoot)
		left <- len(d)
		n.mu.Lock()
		delete(n.jobs, "deaf") // so that the rest of the end ends too
		n.mu.Unlock()
	})
	select {
	case got := <-left:
		if got != 0 {
			t.Errorf("%d folders of jobs are left", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the node did not end")
	}
	waitFor(t, func() bool { return n.leaving.Load() && n.runningCount() == 0 })
}

// The files of a workspace that several jobs share go with that workspace, and a copy of one of them keeps it.
func TestFilesOfASharedWorkspaceGoWithIt(t *testing.T) {
	n := workNode(t)
	n.startPeerServer()
	dir := n.wsDir("ws_shared")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "big"), make([]byte, inlineMax+1), 0o600); err != nil {
		t.Fatal(err)
	}
	n.wsLastUsed["ws_shared"] = time.Now().Add(-workspaceTTL - time.Minute)
	if f, e := n.collectFiles(dir, "job1", []string{"big"}); e != nil || len(f) != 1 || !f[0].Blob {
		t.Fatalf("%+v %v", f, e)
	}
	if _, ok := n.resolveArtifact("art/job1/big"); !ok {
		t.Fatal("not served")
	}
	if idle := n.idleWorkspaces(time.Now()); len(idle) != 0 {
		t.Errorf("deleted as unused while it is read from: %v", idle)
	}
	n.closeWorkspace("ws_shared", "closed")
	if _, ok := n.resolveArtifact("art/job1/big"); ok {
		t.Error("still served")
	}
}

// What the node keeps in memory to serve a job's file, its path among it, goes with the file.
func TestServedJobFilesAreForgotten(t *testing.T) {
	n := workNode(t)
	n.startPeerServer()
	n.peerGrant(PeerGrant{Token: "tok", TTLSeconds: 60})
	info := n.peerInfo()
	if info == nil {
		t.Fatal("no peer server")
	}
	dir := n.wsDir("ws_j")
	for name, gone := range map[string]func(){"close": func() { n.dropArtifacts("ws_j") }, "sweep": func() { n.sweepWorkRoot() }} {
		// The sweep deletes the folder, and the two run in any order.
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "big"), make([]byte, inlineMax+1), 0o600); err != nil {
			t.Fatal(err)
		}
		f, e := n.collectFiles(dir, "j", []string{"big"})
		if e != nil {
			t.Fatal(e)
		}
		_, err := transfer.Fetch(t.Context(), transfer.Request{ID: "art/j/big", Dest: filepath.Join(t.TempDir(), "big"), Size: f[0].Bytes, SHA256: f[0].SHA256, Token: "tok",
			Peers: []transfer.Peer{{Name: "n", Addr: net.JoinHostPort("127.0.0.1", itoa(info.Port)), Fingerprint: info.Fingerprint}}})
		if err != nil {
			t.Fatal(err)
		}
		if k := n.peer.srv.Known(); k != 1 {
			t.Fatalf("%s: test set-up: %d files known", name, k)
		}
		gone()
		if k := n.peer.srv.Known(); k != 0 {
			t.Errorf("%s: the server still knows %d files", name, k)
		}
	}
}

// The key of a picture server that a crashed node left is deleted at the next start.
func TestOldPictureKeysAreDeleted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the same code")
	}
	dir := t.TempDir()
	for _, f := range []string{"sd-key-0a1b2c3d", "node.json"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sweepSDKeys(dir)
	if fileExists(filepath.Join(dir, "sd-key-0a1b2c3d")) || !fileExists(filepath.Join(dir, "node.json")) {
		t.Error("the old key is still there, or something else is gone")
	}
}
