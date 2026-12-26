//go:build linux

package sandbox

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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
		if os.Getenv("OUTPOST_TEST_SEALED") != "" { // testing/sealed.sh: the machine was set up for it
			t.Fatal("no private file tree here, although the machine allows user namespaces")
		}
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
			os.Chmod(p, 0o755) // whatever the umask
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
	withPython := false
	if _, err := os.Stat("/usr/bin/python3"); err == nil { // the other calls that set a mode, and a file made with one
		withPython = true
		script += `; python3 -c 'import os
def made(): os.close(os.open("f", os.O_CREAT | os.O_WRONLY, 0o2640))
for f, how in (("d", lambda: os.fchmod(os.open("d", os.O_RDONLY), 0o4755)), ("e", lambda: os.chmod("e", 0o6755)), ("f", made)):
    try:
        how()
    except PermissionError:
        print("refused", f)'`
	}
	for _, mode := range []string{Basic, Strict} {
		r, dir := runSandboxed(t, mode, ExecSpec{Argv: []string{"sh", "-c", script}})
		if r.err != nil || !strings.Contains(r.stdout, "plain-ok") {
			t.Fatalf("%s: %+v", mode, r)
		}
		if withPython && !(strings.Contains(r.stdout, "refused d") && strings.Contains(r.stdout, "refused e") && strings.Contains(r.stdout, "refused f")) {
			t.Errorf("%s: not every way was refused: %+v", mode, r)
		}
		for _, f := range []string{"a", "b", "c", "d", "e"} {
			if st, err := os.Stat(filepath.Join(dir, f)); err != nil {
				t.Errorf("%s: %s: %v", mode, f, err)
			} else if st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
				t.Errorf("%s: %s: %v", mode, f, st.Mode())
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "f")); err == nil {
			t.Errorf("%s: a file was made with a special bit", mode)
		}
		if st, err := os.Stat(filepath.Join(dir, "c")); err != nil || st.Mode().Perm() != 0o750 {
			t.Errorf("%s: a plain mode was not set: %v", mode, err)
		}
	}
}

func TestMountsUnder(t *testing.T) {
	info := `36 35 98:0 / / rw,noatime master:1 - ext3 /dev/root rw
40 36 0:30 /usr /usr rw,nosuid,nodev,relatime - ext4 /dev/sda1 rw
41 40 0:31 / /usr/lib/x\040y ro,noexec,nosymfollow shared:2 - tmpfs tmpfs rw
42 36 0:32 / /usrx rw - tmpfs tmpfs rw
43 40 0:33 / /usr/auto rw,relatime - autofs systemd-1 rw
44 43 0:34 / /usr/auto rw,nosuid,nodev,noexec - binfmt_misc binfmt_misc rw
`
	got := mountsUnder(info, "/usr")
	if len(got) == 3 && got[2].at == "/usr/auto" && got[2].flags == syscall.MS_RELATIME|syscall.MS_NODEV|syscall.MS_NOEXEC {
		got = got[:2] // two mounts on one place: one entry, with the options of both
	} else {
		t.Fatalf("two mounts on one place: %+v", got)
	}
	if len(got) != 2 || got[0].at != "/usr" || got[0].flags != syscall.MS_NODEV|syscall.MS_RELATIME ||
		got[1].at != "/usr/lib/x y" || got[1].flags != syscall.MS_NOEXEC|256 {
		t.Fatalf("%+v", got)
	}
}

// runFilter runs a seccomp program on one call, as the kernel would.
func runFilter(t *testing.T, prog []sockFilter, arch, nr uint32, args ...uint64) uint32 {
	t.Helper()
	data := make([]byte, 64)
	binary.LittleEndian.PutUint32(data[0:], nr)
	binary.LittleEndian.PutUint32(data[4:], arch)
	for i, a := range args {
		binary.LittleEndian.PutUint64(data[16+8*i:], a)
	}
	var acc uint32
	for pc := 0; pc < len(prog); pc++ {
		switch in := prog[pc]; in.Code {
		case bpfLdAbs:
			acc = binary.LittleEndian.Uint32(data[in.K:])
		case bpfJeq:
			if acc == in.K {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
		case bpfJset:
			if acc&in.K != 0 {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
		case bpfRet:
			return in.K
		case 0x54: // BPF_ALU|BPF_AND|BPF_K
			acc &= in.K
		default:
			t.Fatalf("instruction %d: unknown code %#x", pc, in.Code)
		}
	}
	t.Fatal("ran past the end of the program")
	return 0
}

func TestModeBitsFilter(t *testing.T) {
	const junk = 0xffff_ffff_0000_0000 // the high half of an argument is not looked at
	for name, archs := range map[string][]modeArch{"amd64": modeBitsAMD64, "arm64": modeBitsARM64} {
		prog := modeBitsProgram(archs)
		if len(prog) > 4096 {
			t.Fatalf("%s: program too long", name)
		}
		for _, a := range archs {
			for _, c := range a.calls {
				args := func(mode, flags uint64) []uint64 {
					out := make([]uint64, 6)
					if c.flags >= 0 {
						out[c.flags] = flags
					}
					out[c.mode] = mode | junk
					return out
				}
				what := fmt.Sprintf("%s arch %#x call %d", name, a.arch, c.nr)
				if c.mode < 0 {
					if got := runFilter(t, prog, a.arch, c.nr); got != retENOSYS {
						t.Errorf("%s: %#x", what, got)
					}
					continue
				}
				for mode, want := range map[uint64]uint32{0o4755: retEPERM, 0o2755: retEPERM, 0o6000: retEPERM, 0o755: retAllow, 0o1777: retAllow, 0o100644: retAllow} {
					if got := runFilter(t, prog, a.arch, c.nr, args(mode, 0x40|0x80000)...); got != want { // O_CREAT|O_CLOEXEC
						t.Errorf("%s mode %o: %#x, want %#x", what, mode, got, want)
					}
				}
				if c.flags >= 0 {
					if got := runFilter(t, prog, a.arch, c.nr, args(0o4755, 0x80000)...); got != retAllow {
						t.Errorf("%s: an open that makes no file was refused for what stood in its unused mode", what)
					}
					if got := runFilter(t, prog, a.arch, c.nr, args(0o4755, 0x410000)...); got != retEPERM { // O_TMPFILE
						t.Errorf("%s: a nameless file with special bits passed", what)
					}
				}
			}
			for _, nr := range []uint32{0, 1, 3, 59, 221, 9999} { // calls that are in no table
				known := slices.ContainsFunc(a.calls, func(c modeCall) bool { return c.nr == nr })
				if got := runFilter(t, prog, a.arch, nr, 0o4755, 0o4755, 0o4755, 0o4755); !known && got != retAllow {
					t.Errorf("%s arch %#x: call %d refused: %#x", name, a.arch, nr, got)
				}
			}
			if a.x32 {
				if got := runFilter(t, prog, a.arch, 0x40000000|90, 0, 0o755); got != retEPERM {
					t.Errorf("%s: an x32 call passed: %#x", name, got)
				}
			}
		}
		if got := runFilter(t, prog, 0xC00000F3, 90, 0, 0o4755); got != retAllow { // riscv64: not looked at
			t.Errorf("%s: a program of another processor type was refused: %#x", name, got)
		}
	}
	// The numbers, against the kernel's tables for this build.
	want := map[string][]uint32{
		"amd64": {unix.SYS_FCHMOD, unix.SYS_FCHMODAT, unix.SYS_FCHMODAT2, unix.SYS_OPENAT, unix.SYS_MKNODAT, unix.SYS_OPENAT2, unix.SYS_IO_URING_SETUP},
		"arm64": {unix.SYS_FCHMOD, unix.SYS_FCHMODAT, unix.SYS_FCHMODAT2, unix.SYS_OPENAT, unix.SYS_MKNODAT, unix.SYS_OPENAT2, unix.SYS_IO_URING_SETUP},
	}[runtime.GOARCH]
	for _, nr := range want {
		if !slices.ContainsFunc(modeBitsArchs[0].calls, func(c modeCall) bool { return c.nr == nr }) {
			t.Errorf("call %d is missing from this processor's table", nr)
		}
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
	os.Chmod(filepath.Join(ro, "keep"), 0o644)
	r, _ := runSandboxedIn(t, root, Basic, ExecSpec{Argv: []string{"sh", "-c",
		"echo hi > " + rw + "/made && chmod 600 " + rw + "/made && echo wrote; echo no > " + ro + "/keep; chmod 600 " + ro + "/keep; true"}},
		func(in *Input) { in.ExtraRO, in.ExtraRW = []string{ro}, []string{rw} })
	if r.err != nil || !strings.Contains(r.stdout, "wrote") {
		t.Fatalf("%+v", r)
	}
	if b, _ := os.ReadFile(filepath.Join(rw, "made")); string(b) != "hi\n" {
		t.Fatalf("file in the writable folder: %q", b)
	}
	b, _ := os.ReadFile(filepath.Join(ro, "keep"))
	if st, err := os.Stat(filepath.Join(ro, "keep")); err != nil || string(b) != "x" || st.Mode() != 0o644 {
		t.Fatalf("file in the read-only folder: %q %v %v", b, st.Mode(), err)
	}
}

// Read-only folders listed in any order, one inside the other, still give a tree, and all of it is read-only.
func TestSandboxReadOnlyFolderListedAfterOneInsideIt(t *testing.T) {
	needPrivateRoot(t)
	root := t.TempDir()
	outer := filepath.Join(root, "extra")
	inner := filepath.Join(outer, "sub")
	os.MkdirAll(inner, 0o755)
	for _, f := range []string{filepath.Join(outer, "a"), filepath.Join(inner, "b")} {
		os.WriteFile(f, []byte("x"), 0o644)
		os.Chmod(f, 0o644)
	}
	for _, order := range [][]string{{inner, outer}, {outer, inner}, {"/etc"}} {
		r, _ := runSandboxedIn(t, root, Basic, ExecSpec{Argv: []string{"sh", "-c",
			"cat " + outer + "/a " + inner + "/b; chmod 600 " + outer + "/a " + inner + "/b; cat /etc/hosts >/dev/null && echo hosts-ok"}},
			func(in *Input) { in.ExtraRO = order })
		if r.err != nil || r.exit != 0 || !strings.Contains(r.stdout, "hosts-ok") {
			t.Fatalf("%v: %+v", order, r)
		}
		if order[0] != "/etc" && !strings.Contains(r.stdout, "xx") {
			t.Errorf("%v: could not read both files: %+v", order, r)
		}
		for _, f := range []string{filepath.Join(outer, "a"), filepath.Join(inner, "b")} {
			if st, _ := os.Stat(f); st.Mode() != 0o644 {
				t.Errorf("%v: %s is now %v", order, f, st.Mode())
			}
		}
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
	// Another mark alone is not enough: this test process has the machine's whole range of user ids, which
	// the helper never has when the node starts it. (With one id only, as inside the helper, it would pass.)
	if b, _ := os.ReadFile("/proc/self/uid_map"); len(strings.Fields(string(b))) == 3 && strings.Fields(string(b))[2] != "1" {
		if err := freshMountNS("1"); err == nil {
			t.Error("a made-up mark outside a user namespace of one id: must refuse")
		}
	}
}
