package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"outpost/internal/sandbox"
)

// A job's files on the node: what is brought back fits one message, and nothing is left when the job is over.

func workNode(t *testing.T) *Node {
	t.Helper()
	unixOnly(t)
	t.Setenv("OUTPOST_PEER_PORT", "0")
	n := newTestPeerNode(t)
	n.jobs, n.wsLastUsed = map[string]context.CancelFunc{}, map[string]time.Time{}
	n.execEnabled, n.sandbox = true, sandboxOff
	return n
}

// waiting is what the node has reported and nobody has confirmed.
func waiting(n *Node) []mailItem {
	n.mail.mu.Lock()
	defer n.mail.mu.Unlock()
	return slices.Clone(n.mail.items)
}

func sentResult(t *testing.T, n *Node) JobResult {
	t.Helper()
	for _, it := range waiting(n) {
		if it.typ == "job.result" {
			var env Envelope
			var r JobResult
			if err := errors.Join(json.Unmarshal(it.b, &env), json.Unmarshal(env.Body, &r)); err != nil {
				t.Fatal(err)
			}
			if env.Seq != it.seq || env.Type != "job.result" {
				t.Errorf("sent as %s number %d, kept as number %d", env.Type, env.Seq, it.seq)
			}
			return r
		}
	}
	t.Fatal("no result was sent")
	return JobResult{}
}

// A-1: a result of thousands of tiny files, each within the limit for contents, was larger than the controller takes. It
// closed the connection, and the node sent the same result again after every reconnect.
func TestCollectedFilesFitOneMessage(t *testing.T) {
	collect := func(n *Node, files, size, nameLen int) ([]FileEntry, *ErrInfo, int) {
		t.Helper()
		dir := t.TempDir()
		data := []byte(strings.Repeat("x", size))
		for i := range files {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%0*d", nameLen, i)), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		out, e := n.collectFiles(dir, "j", []string{"*"})
		b, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return out, e, len(b)
	}
	n := newTestPeerNode(t) // does not share files: all go in the message
	if _, e, size := collect(n, 21000, 1024, 100); e == nil || e.Code != "collect_too_large" || size > collectEntries {
		t.Errorf("21000 files of 1 KB: %v, %d bytes to send", e, size)
	}
	if out, e, size := collect(n, 10000, 1024, 100); e != nil || len(out) != 10000 || size > collectEntries {
		t.Errorf("10000 files of 1 KB: %v, %d files, %d bytes to send", e, len(out), size)
	}
	if runtime.GOOS == "windows" {
		return
	}
	// A node that shares files names the rest for the controller to fetch; the names must fit as well.
	t.Setenv("OUTPOST_PEER_PORT", "0")
	n.startPeerServer()
	if n.peerInfo() == nil {
		t.Fatal("peer server did not start")
	}
	if out, e, size := collect(n, 21000, 1024, 100); e != nil || len(out) != 21000 || size > collectEntries {
		t.Errorf("21000 files with sharing: %v, %d files, %d bytes to send", e, len(out), size)
	}
	if _, e, size := collect(n, 40000, 1024, 200); e == nil || !strings.Contains(e.Message, "too many files") || size > collectEntries {
		t.Errorf("40000 files with sharing: %v, %d bytes to send", e, size)
	}
}

// Whatever makes a report too large, it must not be kept and sent for ever.
func TestReportsTooLargeForTheController(t *testing.T) {
	n := newTestPeerNode(t)
	n.mail.welcomed(true)
	huge, _ := json.Marshal(strings.Repeat("x", maxNodeMessage))
	if err := n.send("job.result", JobResult{JobID: "j1", Status: "succeeded", Output: huge}); err != nil {
		t.Fatal(err)
	}
	if r := sentResult(t, n); r.JobID != "j1" || r.Status != "failed" || r.Error == nil || r.Error.Code != "result_too_large" || r.Files == nil {
		t.Errorf("result: %+v", r)
	}
	long := strings.Repeat("y", maxNodeMessage)
	_ = n.send("node.op_status", OpStatus{Op: "model.push", Target: "m", State: "failed", Error: long})
	_ = n.send("node.update_status", UpdateStatus{Version: "1.2.3", State: "failed", Error: long})
	if err := n.send("job.output", JobOutput{JobID: "j1", Data: long}); err == nil {
		t.Error("output that cannot be sent was taken")
	}
	got := waiting(n)
	if len(got) != 3 {
		t.Fatalf("%d reports are kept, want 3", len(got))
	}
	for _, it := range got {
		if len(it.b) > 10000 || it.typ != "job.result" && !strings.Contains(string(it.b), `"state":"failed"`) {
			t.Errorf("%s: %d bytes: %.300s", it.typ, len(it.b), it.b)
		}
	}
}

// asOther runs the calling test once more as an ordinary user, since root may delete anything.
func asOther(t *testing.T) (again bool) {
	t.Helper()
	unixOnly(t)
	if os.Getuid() != 0 {
		return false
	}
	setpriv, err := exec.LookPath("setpriv")
	if err != nil {
		t.Skip("run this test as an ordinary user")
	}
	dir, err := os.MkdirTemp("", "outpost-other")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	self := filepath.Join(dir, "main.test")
	b, err := os.ReadFile("/proc/self/exe")
	if err := errors.Join(err, os.Chmod(dir, 0o777), os.WriteFile(self, b, 0o755), os.Chmod(self, 0o755)); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(setpriv, "--reuid", "65534", "--regid", "65534", "--clear-groups", self, "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "HOME="+dir, "TMPDIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("as an ordinary user: %v\n%s", err, out)
	}
	return true
}

// A-2 and F-4: a folder without write permission in a job's folder kept its files on the node for good.
func TestReadOnlyFoldersAreDeletedAfterAJob(t *testing.T) {
	if asOther(t) {
		return
	}
	outside := t.TempDir() // a link in the job's folder leads here
	if err := errors.Join(os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o444), os.Chmod(outside, 0o555)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outside, 0o755) })
	untouched := func() {
		t.Helper()
		d, err1 := os.Stat(outside)
		f, err2 := os.Stat(filepath.Join(outside, "keep"))
		if err1 != nil || err2 != nil || d.Mode().Perm() != 0o555 || f.Mode().Perm() != 0o444 {
			t.Fatalf("something outside the job's folder was changed: %v %v %v %v", d, f, err1, err2)
		}
	}
	lock := "mkdir -p a/b c/d; echo x > a/b/f; echo x > c/d/f; ln -s " + outside + " a/b/out; ln -s " + outside + "/keep c/d/out; chmod 555 a/b a; chmod 0 c/d"
	if runtime.GOOS == "linux" { // a name that is not UTF-8, as from an old archive; macOS refuses such names
		lock += `; d=$(printf 'caf\351'); mkdir -p "$d/sub"; echo x > "$d/sub/f"; chmod 555 "$d/sub"`
	}

	n := workNode(t)
	spec, _ := json.Marshal(ExecSpec{Argv: []string{"sh", "-c", lock}})
	n.runJob(JobDispatch{JobID: "j", Kind: "exec", TimeoutS: 60, Spec: spec})
	if _, err := os.Lstat(n.wsDir("ws_j")); !os.IsNotExist(err) {
		t.Errorf("the job's folder is still there: %v", err)
	}
	untouched()

	for _, id := range []string{"ws_left", "ws_left.tmp", "odd name"} { // from before a restart
		dir := filepath.Join(n.workRoot, id)
		cmd := exec.Command("sh", "-c", lock)
		cmd.Dir = dir
		if err := errors.Join(os.Mkdir(dir, 0o700), cmd.Run()); err != nil {
			t.Fatal(err)
		}
	}
	n.sweepWorkRoot()
	if left, _ := os.ReadDir(n.workRoot); len(left) != 0 {
		t.Errorf("left after the sweep: %v", left)
	}
	untouched()
}

// Tests and tools that go through all files of a project must not find a command's temporary files among them. Those
// files are there for the next command in the workspace, and go with it.
func TestTemporaryFilesAreBesideTheProject(t *testing.T) {
	n := workNode(t)
	n.sandbox = sandboxBasic
	if !n.filesConfined() {
		t.Skip("needs the command sandbox")
	}
	run := func(id, ws, script string) string {
		t.Helper()
		n.mail.welcomed(true)
		n.mail.drop(func(mailItem) bool { return true })
		spec, _ := json.Marshal(ExecSpec{Argv: []string{"sh", "-c", script}})
		n.runJob(JobDispatch{JobID: id, WorkspaceID: ws, Kind: "exec", TimeoutS: 60, Spec: spec})
		return string(sentResult(t, n).Output)
	}
	if r := run("j1", "ws_1", `echo x > "$TMPDIR/t" && echo x > "$HOME/h" && echo "found:$(ls -A | tr '\n' ' ')."`); !strings.Contains(r, "found:.") {
		t.Errorf("the project's folder is not empty: %s", r)
	}
	if r := run("j2", "ws_1", `cat "$TMPDIR/h" "$HOME/t" && echo kept`); !strings.Contains(r, "kept") {
		t.Errorf("the next command does not find them: %s", r)
	}
	if r := run("j3", "ws_2", `ls "`+n.wsDir("ws_1")+`.tmp" >/dev/null && echo reached`); strings.Contains(r, "reached") {
		t.Errorf("another workspace's temporary files can be read: %s", r)
	}
	n.closeWorkspace("ws_1", "closed")
	n.wsLastUsed["ws_2"] = time.Now().Add(-2 * workspaceTTL)
	n.closeIdleWorkspace("ws_2", time.Now)
	run("j4", "", `echo x > "$TMPDIR/t"`)
	if left, _ := os.ReadDir(n.workRoot); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A folder that cannot be deleted now stays on the list, so that the janitor tries again.
func TestUndeletableWorkspaceIsTriedAgain(t *testing.T) {
	if asOther(t) {
		return
	}
	n := workNode(t)
	stuck := func(on bool) { // nothing can be deleted from a work root without write permission
		t.Helper()
		if err := os.Chmod(n.workRoot, map[bool]os.FileMode{true: 0o555, false: 0o755}[on]); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Chmod(n.workRoot, 0o755) })
	if err := os.Mkdir(sandbox.TmpDir(n.wsDir("ws_1")), 0o700); err != nil { // the job's folder went, this one did not
		t.Fatal(err)
	}
	for name, clean := range map[string]func(){"close": func() { n.closeWorkspace("ws_1", "ttl") }, "sweep": func() { n.sweepWorkRoot() }} {
		stuck(true)
		n.wsLastUsed = map[string]time.Time{}
		clean()
		if got := n.idleWorkspaces(time.Now().Add(workspaceTTL + time.Minute)); !slices.Equal(got, []string{"ws_1"}) {
			t.Errorf("%s: the janitor's list is %v", name, got)
		}
		stuck(false)
	}
	n.closeWorkspace("ws_1", "ttl")
	if _, err := os.Stat(sandbox.TmpDir(n.wsDir("ws_1"))); !os.IsNotExist(err) || n.workspaceCount() != 0 {
		t.Errorf("second try: %v, %d on the list", err, n.workspaceCount())
	}
	// One that a command is in again when it is closed stays on the list for what that command still writes.
	release := n.holdWorkspace("ws_2")
	n.closeWorkspace("ws_2", "closed")
	release()
	if n.workspaceCount() != 1 {
		t.Error("a folder closed under a running command is forgotten")
	}
}

// F-7: a job whose files could not be collected is failed, so nobody fetches the big ones.
func TestFailedCollectLeavesNothing(t *testing.T) {
	n := workNode(t)
	n.startPeerServer()
	n.mail.welcomed(true)
	spec, _ := json.Marshal(ExecSpec{Argv: []string{"sh", "-c", "head -c 1200000 /dev/zero > big.bin; ln -s /etc out"}})
	n.runJob(JobDispatch{JobID: "j", Kind: "exec", TimeoutS: 60, Collect: []string{"big.bin", "out/passwd"}, Spec: spec})
	if r := sentResult(t, n); r.Status != "failed" || r.Error == nil || r.Error.Code != "path_denied" {
		t.Fatalf("result: %+v", r)
	}
	if _, err := os.Stat(n.wsDir("ws_j")); !os.IsNotExist(err) || n.workspaceCount() != 0 {
		t.Errorf("the job's folder is still there (%v), %d on the list", err, n.workspaceCount())
	}
}

// F-10: brackets in the path of the node's own folder were read as a pattern, and nothing was found.
func TestCollectWithBracketsInTheDataFolder(t *testing.T) {
	n := newTestPeerNode(t)
	dir := filepath.Join(t.TempDir(), "data [1]")
	for _, f := range []string{"model.stl", "out/a.txt", "out/b.txt", "deep/er/c.txt"} {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(f), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	for pat, want := range map[string]string{"model.stl": "model.stl", "./model.stl": "model.stl", "out/*.txt": "out/a.txt out/b.txt", "out//[b]*": "out/b.txt",
		"deep/../out/a.txt": "out/a.txt", "*/*/c.txt": "deep/er/c.txt", "none": "", "out": "", ".": ""} {
		out, e := n.collectFiles(dir, "j", []string{pat})
		var got []string
		for _, f := range out {
			got = append(got, f.Path)
		}
		if e != nil || strings.Join(got, " ") != want {
			t.Errorf("%s: %v %v, want %s", pat, got, e, want)
		}
	}
}

// F-6: without the sandbox a cancelled or timed-out command could leave programs running that do not stop when asked.
func TestStoppedCommandLeavesNothingRunning(t *testing.T) {
	n := workNode(t)
	alive := func(pid int) bool { // a dead one that nobody collected yet is not running
		b, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		return err == nil && !strings.HasPrefix(strings.TrimSpace(string(b)), "Z")
	}
	note := filepath.Join(t.TempDir(), "note")
	run := func(id, script string, limit int, stop bool) int {
		t.Helper()
		_ = os.Remove(note)
		pidFile := filepath.Join(t.TempDir(), "pid")
		spec, _ := json.Marshal(ExecSpec{Argv: []string{"sh", "-c", script, "sh", pidFile, note}})
		done := make(chan struct{})
		go func() { n.runJob(JobDispatch{JobID: id, Kind: "exec", TimeoutS: limit, Spec: spec}); close(done) }()
		var pid int
		waitFor(t, func() bool {
			b, _ := os.ReadFile(pidFile)
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			return pid > 0 && strings.HasSuffix(string(b), "\n")
		})
		t.Cleanup(func() {
			if p, err := os.FindProcess(pid); err == nil && alive(pid) {
				_ = p.Kill()
			}
		})
		if stop {
			n.cancelJob(id)
		}
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("the job did not end")
		}
		return pid
	}
	const deaf = `(trap "" TERM; exec sleep 60 >/dev/null 2>&1) & echo $! > "$1"; wait`
	if pid := run("cancelled", deaf, 60, true); alive(pid) {
		t.Error("cancelled: a program that ignores the request to stop still runs")
	}
	if pid := run("late", deaf, 2, false); alive(pid) {
		t.Error("timed out: a program that ignores the request to stop still runs")
	}
	// One that needs a moment to stop cleanly gets it.
	run("tidy", `sh -c 'trap "sleep 1; echo tidy > \"$2\"; exit" TERM; echo $$ > "$1"; while :; do sleep 0.1; done' sh "$1" "$2" >/dev/null 2>&1 & wait`, 60, true)
	if b, _ := os.ReadFile(note); string(b) != "tidy\n" {
		t.Errorf("a program that was stopping cleanly was killed (%q)", b)
	}
	// A command that ends by itself may leave a program running (a recorded choice).
	if pid := run("server", `sleep 60 >/dev/null 2>&1 & echo $! > "$1"`, 60, false); !alive(pid) {
		t.Error("a program left by a command that ended by itself was killed")
	}
}
