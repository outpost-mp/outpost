//go:build linux

package sandbox

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// echoSocket is a unix socket of the node's account outside the job's folders, like its D-Bus session
// or docker.sock. addr starting with "@" is an abstract one.
func echoSocket(t *testing.T, addr string) {
	t.Helper()
	ln, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
}

// python is an ExecSpec for a small script; unlike sh it can open a unix socket.
func python(t *testing.T, script string) ExecSpec {
	t.Helper()
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		if _, err := os.Stat("/usr/local/bin/python3"); err != nil {
			t.Skip("needs a system python3")
		}
	}
	return ExecSpec{Argv: []string{"python3", "-c", script}}
}

func connectScript(addr string) string {
	if strings.HasPrefix(addr, "@") {
		addr = `\0` + addr[1:]
	}
	return fmt.Sprintf("import socket\ns=socket.socket(socket.AF_UNIX)\ns.connect('%s')\nprint('connected')", addr)
}

func inode(fi os.FileInfo) uint64 { return fi.Sys().(*syscall.Stat_t).Ino }

func needPrivateRoot(t *testing.T) {
	t.Helper()
	if !sandboxProbe().Root {
		t.Skip("this machine does not allow a private file tree (user namespaces are blocked)")
	}
}

// SB-1: a sandboxed command could connect to any unix socket the node's account may use, and have the
// program behind it (systemd --user, dockerd, tmux) run something outside the sandbox.
func TestSandboxHidesLocalSockets(t *testing.T) {
	c := sandboxProbe()
	if !c.Root && c.ABI < 9 {
		t.Skip("neither a private file tree nor Landlock ABI 9 here")
	}
	path := filepath.Join(t.TempDir(), "bus")
	echoSocket(t, path)
	if out, err := exec.Command("python3", "-c", connectScript(path)).CombinedOutput(); err != nil {
		t.Skipf("the socket cannot be reached outside the sandbox either: %v %s", err, out)
	}
	for _, mode := range []string{Basic, Strict} {
		for _, network := range []string{"", "allow", "deny"} {
			spec := python(t, connectScript(path))
			spec.Network = network
			if r, _ := runSandboxed(t, mode, spec); r.err != nil {
				t.Logf("%s/%q refused here: %v", mode, network, r.err)
			} else if r.exit != 1 || strings.Contains(r.stdout, "connected") || !strings.Contains(r.stderr, "s.connect(") {
				t.Errorf("%s/%q reached a socket outside its folders: %+v", mode, network, r)
			}
		}
	}
}

func TestSandboxHidesAbstractSockets(t *testing.T) {
	if sandboxProbe().ABI < 6 {
		t.Skip("needs Landlock ABI 6")
	}
	addr := fmt.Sprintf("@outpost-sandbox-test-%d", os.Getpid())
	echoSocket(t, addr)
	r, _ := runSandboxed(t, Basic, python(t, connectScript(addr)))
	if r.err != nil || r.exit != 1 || strings.Contains(r.stdout, "connected") {
		t.Errorf("reached an abstract socket outside the sandbox: %+v", r)
	}
}

// Programs talk to their own helpers over sockets (Python multiprocessing, Chromium, tsx).
func TestSandboxOwnSocketsWork(t *testing.T) {
	needLandlock(t)
	r, _ := runSandboxed(t, Basic, python(t, `
import os, socket
for a in ("s", "\0outpost-own-%d" % os.getpid(), "/dev/shm/s%d" % os.getpid()):
    l = socket.socket(socket.AF_UNIX); l.bind(a); l.listen(1)
    c = socket.socket(socket.AF_UNIX); c.connect(a); c.close()
    if a[0] == "/": os.remove(a)
print("fine")`))
	if r.err != nil || !strings.Contains(r.stdout, "fine") {
		t.Fatalf("%+v", r)
	}
}

// A socket the node's owner lists in OUTPOST_SANDBOX_EXTRA_RW stays usable.
func TestSandboxExtraSocket(t *testing.T) {
	needLandlock(t)
	path := filepath.Join(t.TempDir(), "allowed")
	echoSocket(t, path)
	dir := t.TempDir()
	spec := python(t, connectScript(path))
	pol := Build(Input{Mode: Basic, Dir: dir, CacheDir: t.TempDir(), ExtraRW: []string{path}, Argv: spec.Argv})
	cmd := exec.Command(spec.Argv[0])
	cmd.Dir = dir
	if err := Wrap(cmd, pol); err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "connected") {
		t.Fatalf("%v: %s", err, out)
	}
}

// What a private file tree must not break: links such as /bin and /etc/resolv.conf, the process's own
// user id, /dev/fd, terminals, the job folder as working directory.
func TestSandboxPrivateRootKeepsSystemUsable(t *testing.T) {
	needPrivateRoot(t)
	for _, f := range []string{"/etc/resolv.conf", "/etc/passwd", "/etc/localtime", "/etc/ssl/certs/ca-certificates.crt", "/bin/sh", "/lib64"} {
		want, err := os.Stat(f)
		if err != nil {
			continue
		}
		r, _ := runSandboxed(t, Basic, sh("stat -L -c %i "+f))
		if got := strings.TrimSpace(r.stdout); r.err != nil || got != fmt.Sprint(inode(want)) {
			t.Errorf("%s is not the machine's own: %+v", f, r)
		}
	}
	script := "set -e; id -u; pwd; echo x > made; cat made; echo via-fd | cat /dev/fd/0; echo y > /dev/stdout; test ! -e " + oldRoot
	r, dir := runSandboxed(t, Basic, sh(script))
	if want := fmt.Sprintf("%d\n%s\nx\nvia-fd\ny\n", os.Getuid(), dir); r.err != nil || r.exit != 0 || r.stdout != want {
		t.Errorf("got %+v, want stdout %q", r, want)
	}
	r, _ = runSandboxed(t, Basic, python(t, "import os,pty\nm,s=pty.openpty()\nos.write(s,b'hi')\nprint(os.read(m,2), os.ttyname(s))"))
	if r.err != nil || r.exit != 0 || !strings.Contains(r.stdout, "b'hi' /dev/pts/") {
		t.Errorf("terminals: %+v", r)
	}
}

func TestSandboxPrivateRootHides(t *testing.T) {
	needPrivateRoot(t)
	shm := fmt.Sprintf("/dev/shm/outpost-test-%d", os.Getpid())
	if err := os.WriteFile(shm, []byte("x"), 0o600); err == nil {
		defer os.Remove(shm)
	}
	r, _ := runSandboxed(t, Basic, sh("ls -A /run /tmp /home /root /var/lib /dev/shm 2>/dev/null; ls -A /"))
	for _, bad := range []string{"outpost-test-", "outpost-old-root", "systemd\n"} {
		if strings.Contains(r.stdout, bad) {
			t.Errorf("%q is visible:\n%s", bad, r.stdout)
		}
	}
	// Nothing the child mounts may appear on the machine.
	if b, _ := os.ReadFile("/proc/self/mountinfo"); strings.Contains(string(b), "outpost-old-root") {
		t.Error("the sandbox's mounts leaked out")
	}
}

// The workspace path may go through a link (a data folder moved to another disk).
func TestSandboxPrivateRootLinkedWorkspace(t *testing.T) {
	needPrivateRoot(t)
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "disk", "ws"), 0o700)
	os.Symlink("disk", filepath.Join(root, "data"))
	dir := filepath.Join(root, "data", "ws")
	pol := Build(Input{Mode: Basic, Dir: dir, CacheDir: filepath.Join(root, "data", "cache"), Argv: []string{"sh", "-c", "echo hi > " + dir + "/a && cat a"}})
	cmd := exec.Command("sh")
	cmd.Dir = dir
	if err := Wrap(cmd, pol); err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "hi\n" {
		t.Fatalf("%v: %s", err, out)
	}
}

// OUTPOST_SANDBOX_EXTRA_RO=/ keeps meaning "read everything".
func TestShowsWholeSystem(t *testing.T) {
	if !showsWholeSystem(&Policy{RO: []string{"/usr", "/"}}) || showsWholeSystem(&Policy{RO: sandboxSystemRO, RW: sandboxDevRW}) {
		t.Error("only a policy that lists / shows the whole system")
	}
}
