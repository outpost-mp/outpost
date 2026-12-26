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
	"time"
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
	script := "set -e; id -u; pwd; echo x > made; cat made; echo via-fd | cat /dev/fd/0; echo y > /dev/stdout; awk 'BEGIN{print \"awk\"}'; test ! -e " + oldRoot
	r, dir := runSandboxed(t, Basic, sh(script))
	if want := fmt.Sprintf("%d\n%s\nx\nvia-fd\ny\nawk\n", os.Getuid(), dir); r.err != nil || r.exit != 0 || r.stdout != want {
		t.Errorf("got %+v, want stdout %q", r, want)
	}
	r, _ = runSandboxed(t, Basic, python(t, "import os,pty\nm,s=pty.openpty()\nos.write(s,b'hi')\nprint(os.read(m,2), os.ttyname(s))"))
	if r.err != nil || r.exit != 0 || !strings.Contains(r.stdout, "b'hi' /dev/pts/") {
		t.Errorf("terminals: %+v", r)
	}
}

// Landlock refuses to open these but not to look at them (stat), so "test -e" shows whether they exist
// for the command at all.
func TestSandboxPrivateRootHides(t *testing.T) {
	needPrivateRoot(t)
	outside := filepath.Join(t.TempDir(), "file")
	os.WriteFile(outside, []byte("x"), 0o600)
	hidden := []string{outside, "/sys/kernel", "/etc/shadow", "/dev/mem", "/dev/kmsg"}
	shm := fmt.Sprintf("/dev/shm/outpost-test-%d", os.Getpid())
	if err := os.WriteFile(shm, []byte("x"), 0o600); err == nil {
		defer os.Remove(shm)
		hidden = append(hidden, shm)
	}
	for _, f := range hidden {
		if _, err := os.Stat(f); err != nil {
			continue
		}
		if r, _ := runSandboxed(t, Basic, sh("test -e "+f)); r.err != nil || r.exit != 1 {
			t.Errorf("%s exists for a sandboxed command: %+v", f, r)
		}
	}
	// Nothing the child mounts may appear on the machine.
	if b, _ := os.ReadFile("/proc/self/mountinfo"); strings.Contains(string(b), oldRoot) {
		t.Error("the sandbox's mounts leaked out")
	}
}

// The child sets itself up with capabilities in its own user namespace; the command gets none of them.
func TestSandboxDropsAllCaps(t *testing.T) {
	needLandlock(t)
	for _, mode := range []string{Basic, Strict} {
		for _, network := range []string{"allow", "deny"} {
			spec := sh("grep ^Cap /proc/self/status")
			spec.Network = network
			r, _ := runSandboxed(t, mode, spec)
			if r.err != nil {
				t.Logf("%s/%s refused here: %v", mode, network, r.err)
				continue
			}
			for _, set := range []string{"CapInh", "CapPrm", "CapEff", "CapAmb"} {
				if !strings.Contains(r.stdout, set+":\t0000000000000000") {
					t.Errorf("%s/%s: %s is not empty:\n%s", mode, network, set, r.stdout)
				}
			}
		}
	}
}

// A command can put a link where its temporary folder was. A later command in the same folder must not
// be given what the link points to.
func TestSandboxPlantedTmpLink(t *testing.T) {
	needLandlock(t)
	outside, dir, cache := t.TempDir(), t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("tls-key"), 0o600)
	for _, target := range []string{outside, "/"} {
		os.Remove(filepath.Join(dir, ".outpost-tmp"))
		if err := os.Symlink(target, filepath.Join(dir, ".outpost-tmp")); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh")
		cmd.Dir = dir
		if err := Wrap(cmd, Build(Input{Mode: Basic, Dir: dir, CacheDir: cache, Argv: []string{"cat", outside + "/secret"}})); err != nil {
			t.Fatal(err)
		}
		if out, err := cmd.CombinedOutput(); err == nil || strings.Contains(string(out), "tls-key") {
			t.Errorf("link to %s was followed: %v %s", target, err, out)
		}
	}
}

// An extra path that needs a folder the sandbox makes itself, or that cannot be shown, stops nothing.
func TestSandboxExtraDevPaths(t *testing.T) {
	needPrivateRoot(t)
	shm := fmt.Sprintf("/dev/shm/outpost-extra-%d", os.Getpid())
	if err := os.WriteFile(shm, []byte("shared"), 0o600); err != nil {
		t.Skip(err)
	}
	defer os.Remove(shm)
	dir := t.TempDir()
	cmd := exec.Command("sh")
	cmd.Dir = dir
	if err := Wrap(cmd, Build(Input{Mode: Basic, Dir: dir, CacheDir: t.TempDir(), ExtraRW: []string{shm, "/dev/pts/ptmx"}, Argv: []string{"cat", shm}})); err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.Output(); err != nil || string(out) != "shared" {
		t.Fatalf("%v: %s", err, out)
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

// A folder a command may only read holds programs of the node's account. Opening them for writing was
// refused, but their mode bits and times could still be changed.
func TestSandboxReadOnlyFilesKeepModeAndTimes(t *testing.T) {
	needLandlock(t)
	for _, mode := range []string{Basic, Strict} {
		root := t.TempDir()
		tools := filepath.Join(root, "toolchains")
		os.MkdirAll(filepath.Join(tools, "sub"), 0o755)
		old := time.Unix(1_000_000_000, 0)
		var progs []string
		for _, n := range []string{"a", "b", "c"} {
			p := filepath.Join(tools, "sub", n)
			if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			os.Chtimes(p, old, old)
			progs = append(progs, p)
		}
		r, _ := runSandboxedIn(t, root, mode, ExecSpec{Argv: []string{"sh", "-c",
			"chmod 4755 " + progs[0] + "; chmod g+s " + progs[1] + "; chmod 0777 " + progs[2] + "; touch " + progs[2] + "; cat " + progs[0]}}, nil)
		if r.err != nil || !strings.Contains(r.stdout, "#!/bin/sh") {
			t.Fatalf("%s: the command could not read its tools: %+v", mode, r)
		}
		for i, p := range progs {
			st, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 && seccompArch != 0 {
				t.Errorf("%s: mode of read-only program %d is now %v", mode, i, st.Mode())
			}
			if sandboxProbe().Root && (st.Mode() != 0o755 || !st.ModTime().Equal(old)) {
				t.Errorf("%s: read-only program %d changed: mode %v, time %v", mode, i, st.Mode(), st.ModTime())
			}
		}
	}
}

// Nothing in the job's own folders can be made a program that runs as someone else.
func TestSandboxNoSetuidFilesInJobFolder(t *testing.T) {
	needLandlock(t)
	if seccompArch == 0 {
		t.Skip("no seccomp filter for this processor")
	}
	script := "for f in a b c d e; do cp /bin/sh $f; done; chmod 4755 a; chmod 2755 b; chmod 0750 c && echo plain-ok"
	if _, err := os.Stat("/usr/bin/python3"); err == nil { // the other calls that set a mode
		script += `; python3 -c 'import os
for f, how in (("d", lambda: os.fchmod(os.open("d", os.O_RDONLY), 0o4755)), ("e", lambda: os.chmod("e", 0o6755, follow_symlinks=False))):
    try:
        how()
    except OSError as e:
        print("refused", f)'`
	}
	for _, mode := range []string{Basic, Strict} {
		r, dir := runSandboxed(t, mode, ExecSpec{Argv: []string{"sh", "-c", script}})
		if r.err != nil || !strings.Contains(r.stdout, "plain-ok") {
			t.Fatalf("%s: %+v", mode, r)
		}
		for _, f := range []string{"a", "b", "c", "d", "e"} {
			st, err := os.Stat(filepath.Join(dir, f))
			if err != nil || st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
				t.Errorf("%s: %s: %v %v", mode, f, st.Mode(), err)
			}
		}
		if st, _ := os.Stat(filepath.Join(dir, "c")); st.Mode().Perm() != 0o750 {
			t.Errorf("%s: a plain mode was not set: %v", mode, st.Mode())
		}
	}
}

func TestMountsUnder(t *testing.T) {
	info := `36 35 98:0 / / rw,noatime master:1 - ext3 /dev/root rw
40 36 0:30 /usr /usr rw,nosuid,nodev,relatime - ext4 /dev/sda1 rw
41 40 0:31 / /usr/lib/x\040y ro,noexec,nosymfollow shared:2 - tmpfs tmpfs rw
42 36 0:32 / /usrx rw - tmpfs tmpfs rw
`
	got := mountsUnder(info, "/usr")
	if len(got) != 2 || got[0].at != "/usr" || got[0].flags != syscall.MS_NODEV|syscall.MS_RELATIME ||
		got[1].at != "/usr/lib/x y" || got[1].flags != syscall.MS_NOEXEC|256 {
		t.Fatalf("%+v", got)
	}
}

func TestModeBitsProgramJumpsStayInside(t *testing.T) {
	if len(modeBitsArchs) == 0 {
		t.Skip("no table for this processor")
	}
	prog := modeBitsProgram(modeBitsArchs)
	for i, in := range prog {
		if in.Code&0x07 == 0x05 && (i+1+int(in.Jt) >= len(prog) || i+1+int(in.Jf) >= len(prog)) { // BPF_JMP
			t.Fatalf("instruction %d jumps past the end", i)
		}
	}
	if last := prog[len(prog)-1]; last.Code != 0x06 {
		t.Fatal("does not end with a return")
	}
}

// A folder the command may write that lies inside one it may only read stays writable.
func TestSandboxWritableFolderInsideReadOnlyOne(t *testing.T) {
	needPrivateRoot(t)
	root := t.TempDir()
	ro := filepath.Join(root, "extra")
	rw := filepath.Join(ro, "out")
	os.MkdirAll(rw, 0o755)
	os.WriteFile(filepath.Join(ro, "keep"), []byte("x"), 0o644)
	r, _ := runSandboxedIn(t, root, Basic, ExecSpec{Argv: []string{"sh", "-c",
		"echo hi > " + rw + "/made && chmod 600 " + rw + "/made && echo wrote; echo no > " + ro + "/keep || echo kept; chmod 600 " + ro + "/keep || echo mode-kept"}},
		func(in *Input) { in.ExtraRO, in.ExtraRW = []string{ro}, []string{rw} })
	if r.err != nil || !strings.Contains(r.stdout, "wrote") || !strings.Contains(r.stdout, "kept") || !strings.Contains(r.stdout, "mode-kept") {
		t.Fatalf("%+v", r)
	}
	if b, _ := os.ReadFile(filepath.Join(rw, "made")); string(b) != "hi\n" {
		t.Fatalf("file in the writable folder: %q", b)
	}
}

// The helper that tries the private tree changes the mounts of the process it runs in. Started by hand it
// must refuse, or it would replace the file tree of the machine it was started on.
func TestRootHelpersRefuseOutsideAFreshMountNamespace(t *testing.T) {
	if err := freshMountNS(""); err == nil {
		t.Error("no mark of the caller's mounts: must refuse")
	}
	if err := freshMountNS(mountNSMark()); err == nil {
		t.Error("the caller's own mounts: must refuse")
	}
	if err := freshMountNS("1"); err != nil {
		t.Errorf("other mounts: %v", err)
	}
}
