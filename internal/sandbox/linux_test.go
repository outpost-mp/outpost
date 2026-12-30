//go:build linux

package sandbox

import (
	"bytes"
	"context"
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

// The test binary doubles as the sandbox child, the same way the real binary does.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "sandbox-child" {
		RunChild(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "sealed-probe" {
		sealedProbe(os.Args[2:])
		return
	}
	os.Exit(m.Run())
}

type sbRun struct {
	exit           int
	stdout, stderr string
	err            error
}

// ExecSpec is the part of the node's job spec the sandbox looks at.
type ExecSpec struct {
	Argv    []string
	Env     map[string]string
	Network string
}

// setProcGroup and killProcGroup mirror the node's own helpers.
func setProcGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killProcGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

func runSandboxed(t *testing.T, mode string, spec ExecSpec) (r sbRun, dir string) {
	t.Helper()
	return runSandboxedIn(t, t.TempDir(), mode, spec, nil)
}

// runSandboxedIn is runSandboxed with the folder that holds the job's folders chosen by the caller, who may
// also change what the policy is built from.
func runSandboxedIn(t *testing.T, root, mode string, spec ExecSpec, change func(*Input)) (r sbRun, dir string) {
	t.Helper()
	dir = filepath.Join(root, "work", "ws1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(root, "sandbox-cache")
	os.MkdirAll(cache, 0o700)
	goBin := ""
	if g, err := exec.LookPath("go"); err == nil {
		goBin = filepath.Dir(g)
	}
	in := Input{Mode: mode, GoBin: goBin, Dir: dir, ToolDir: filepath.Join(root, "toolchains"), CacheDir: cache,
		HostEnv: append(os.Environ(), "OUTPOST_SECRET=hunter2"), Argv: spec.Argv, Env: spec.Env, Network: spec.Network}
	if change != nil {
		change(&in)
	}
	pol := Build(in)
	cmd := exec.CommandContext(context.Background(), spec.Argv[0], spec.Argv[1:]...)
	cmd.Dir = dir
	setProcGroup(cmd)
	if e := Wrap(cmd, pol); e != nil {
		r.err = e
		return
	}
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	cmd.WaitDelay = 5 * time.Second // a stray process holding the pipes must not hold the test either
	if err := cmd.Start(); err != nil {
		t.Logf("start failed: %v", err)
	} else {
		// A sandboxed command that never exits used to hold the whole test run until go test's own
		// timeout (25 minutes in CI) with nothing to say which process was stuck, or where.
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(sandboxedRunLimit):
			dump := procGroupDump(cmd.Process.Pid)
			killProcGroup(cmd)
			<-done
			t.Fatalf("sandboxed command %q (mode %s, network %q) still running after %s; killed it.\nstdout %q\nstderr %q\n%s",
				spec.Argv, mode, spec.Network, sandboxedRunLimit, so.String(), se.String(), dump)
		}
	}
	killProcGroup(cmd)
	r.stdout, r.stderr = so.String(), se.String()
	if cmd.ProcessState != nil {
		r.exit = cmd.ProcessState.ExitCode()
	} else {
		r.exit = -1
	}
	return
}

// sandboxedRunLimit is how long one sandboxed test command may take. They all finish in well under a
// second; with the race detector the child takes a second or two to start.
const sandboxedRunLimit = 60 * time.Second

// procGroupDump describes every process in the process group pgid, and each of its threads, from
// /proc: what it is, its state, and the kernel function and system call it is waiting in when the
// kernel lets this user see them.
func procGroupDump(pgid int) string {
	var b strings.Builder
	read := func(path string) string {
		d, err := os.ReadFile(path)
		if err != nil {
			return "?"
		}
		return strings.TrimSpace(strings.ReplaceAll(string(d), "\x00", " "))
	}
	fmt.Fprintf(&b, "processes in group %d (kernel %s, sandbox %+v):\n", pgid, read("/proc/sys/kernel/osrelease"), sandboxProbe())
	procs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range procs {
		// /proc/<pid>/stat is "pid (comm) state ppid pgrp ..."; comm may hold spaces and brackets.
		stat := read(dir + "/stat")
		i := strings.LastIndex(stat, ")")
		if i < 0 {
			continue
		}
		f := strings.Fields(stat[i+1:])
		if len(f) < 3 || f[2] != fmt.Sprint(pgid) {
			continue
		}
		fmt.Fprintf(&b, "  pid %s parent %s state %s exe %s\n    cmdline: %.300s\n", filepath.Base(dir), f[1], f[0], linkOr(dir+"/exe"), read(dir+"/cmdline"))
		tasks, _ := filepath.Glob(dir + "/task/[0-9]*")
		for _, td := range tasks {
			ts := read(td + "/stat")
			state := "?"
			if j := strings.LastIndex(ts, ")"); j >= 0 && len(ts) > j+2 {
				state = ts[j+2 : j+3]
			}
			fmt.Fprintf(&b, "    thread %s (%s) state %s wchan %s syscall %s\n", filepath.Base(td), read(td+"/comm"), state, read(td+"/wchan"), read(td+"/syscall"))
		}
	}
	return b.String()
}

func linkOr(path string) string {
	if l, err := os.Readlink(path); err == nil {
		return l
	}
	return "?"
}

func needLandlock(t *testing.T) {
	t.Helper()
	if sandboxProbe().ABI == 0 {
		t.Skip("this kernel has no Landlock")
	}
}

func sh(script string) ExecSpec { return ExecSpec{Argv: []string{"sh", "-c", script}} }

func TestSandboxBasicConfinesFiles(t *testing.T) {
	needLandlock(t)
	outside := t.TempDir() // stands in for the node's data dir
	os.WriteFile(filepath.Join(outside, "secret"), []byte("tls-key"), 0o600)

	r, dir := runSandboxed(t, Basic, sh("echo hi > out.txt && echo fine"))
	if r.err != nil || r.exit != 0 || !strings.Contains(r.stdout, "fine") {
		t.Fatalf("writing in the workspace should work: %+v", r)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "out.txt")); strings.TrimSpace(string(b)) != "hi" {
		t.Fatalf("file not written: %q", b)
	}

	for name, script := range map[string]string{
		"read /etc/shadow":  "cat /etc/shadow",
		"read outside file": "cat " + filepath.Join(outside, "secret"),
		"write outside":     "echo x > " + filepath.Join(outside, "new"),
		"write /usr":        "touch /usr/outpost-test",
		"write /tmp":        "touch /tmp/outpost-sandbox-test-file",
		"read root's home":  "ls /root",
		"delete outside":    "rm " + filepath.Join(outside, "secret"),
	} {
		r, _ := runSandboxed(t, Basic, sh(script))
		if r.err != nil {
			t.Fatalf("%s: %v", name, r.err)
		}
		if r.exit == 0 {
			t.Errorf("%s: should have been refused (stdout %q)", name, r.stdout)
		}
	}
	for _, f := range []string{"/tmp/outpost-sandbox-test-file", "/usr/outpost-test"} {
		if _, err := os.Stat(f); err == nil {
			os.Remove(f) // or the next run finds it there
			t.Error("a sandboxed job wrote " + f)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "secret")); string(b) != "tls-key" {
		t.Error("outside file was changed")
	}
}

func TestSandboxEnvIsScrubbed(t *testing.T) {
	needLandlock(t)
	t.Setenv("OUTPOST_SECRET_TOKEN", "hunter2")
	r, dir := runSandboxed(t, Basic, sh("env"))
	if r.exit != 0 {
		t.Fatalf("env failed: %+v", r)
	}
	if strings.Contains(r.stdout, "hunter2") || strings.Contains(r.stdout, "OUTPOST_SECRET") {
		t.Errorf("node environment leaked:\n%s", r.stdout)
	}
	if !strings.Contains(r.stdout, "HOME="+TmpDir(dir)) {
		t.Errorf("HOME not private:\n%s", r.stdout)
	}
	r, _ = runSandboxed(t, Basic, ExecSpec{Argv: []string{"sh", "-c", "echo $MYVAR"}, Env: map[string]string{"MYVAR": "ok"}})
	if strings.TrimSpace(r.stdout) != "ok" {
		t.Errorf("spec env lost: %q", r.stdout)
	}
}

func TestSandboxCommandNotFound(t *testing.T) {
	needLandlock(t)
	r, _ := runSandboxed(t, Basic, ExecSpec{Argv: []string{"definitely-not-a-command-xyz"}})
	if r.err == nil && r.exit == 0 {
		t.Fatalf("should not succeed: %+v", r)
	}
}

func TestSandboxStrictNetworkOff(t *testing.T) {
	needLandlock(t)
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("needs bash for /dev/tcp")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	script := fmt.Sprintf("exec 3<>/dev/tcp/127.0.0.1/%d && echo connected", port)
	spec := ExecSpec{Argv: []string{"bash", "-c", script}}

	r, _ := runSandboxed(t, Basic, spec)
	if r.exit != 0 || !strings.Contains(r.stdout, "connected") {
		t.Fatalf("basic keeps the network (%+v)", r)
	}
	// "deny" (chat run_code) closes the network even in basic mode
	deny := spec
	deny.Network = "deny"
	if r, _ = runSandboxed(t, Basic, deny); r.err != nil {
		t.Logf("basic with deny refused here (no layer can close the network): %s", r.err)
	} else if r.exit == 0 || strings.Contains(r.stdout, "connected") {
		t.Errorf("basic with deny should block the connection: %+v", r)
	}
	r, _ = runSandboxed(t, Strict, spec)
	if r.err != nil {
		t.Skipf("strict unavailable here: %s", r.err)
	}
	if r.exit == 0 || strings.Contains(r.stdout, "connected") {
		t.Errorf("strict should block the connection: %+v", r)
	}
	spec.Network = "allow"
	r, _ = runSandboxed(t, Strict, spec)
	if r.exit != 0 || !strings.Contains(r.stdout, "connected") {
		t.Errorf("network allow should open it: %+v", r)
	}
}

func TestSandboxStrictSeccompAndCaps(t *testing.T) {
	needLandlock(t)
	r, _ := runSandboxed(t, Strict, sh("grep -E 'Seccomp:|NoNewPrivs:|CapEff:' /proc/self/status"))
	if r.err != nil {
		t.Skipf("strict unavailable: %s", r.err)
	}
	if !strings.Contains(r.stdout, "NoNewPrivs:\t1") || !strings.Contains(r.stdout, "CapEff:\t0000000000000000") {
		t.Errorf("no_new_privs/caps: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}
	if seccompArch != 0 && !strings.Contains(r.stdout, "Seccomp:\t2") {
		t.Errorf("seccomp filter not active: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}
}

func TestSandboxStrictCanStillCompile(t *testing.T) {
	needLandlock(t)
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go on PATH")
	}
	goroot, _ := exec.Command("go", "env", "GOROOT").Output()
	if len(goroot) == 0 || !strings.HasPrefix(strings.TrimSpace(string(goroot)), "/usr") {
		t.Skip("Go is not under /usr here; a node would need OUTPOST_SANDBOX_EXTRA_RO")
	}
	script := "printf 'module t\\n\\ngo 1.21\\n' > go.mod && printf 'package main\\nfunc main(){println(1)}\\n' > m.go && go run ."
	r, _ := runSandboxed(t, Strict, sh(script))
	if r.err != nil {
		t.Skipf("strict unavailable: %s", r.err)
	}
	if r.exit != 0 {
		t.Errorf("go run failed in strict: %+v", r)
	}
}

func TestSeccompProgramShape(t *testing.T) {
	p := seccompProgram(0xC000003E, []uint32{101, 165})
	// arch load, arch check, kill, nr load, x32 check, errno, 2 compares, allow, errno
	if len(p) != 10 {
		t.Fatalf("len %d", len(p))
	}
	// first compare jumps over the second compare and the allow to the errno return
	if p[6].Jt != 2 || p[7].Jt != 1 {
		t.Errorf("jump offsets: %d %d", p[6].Jt, p[7].Jt)
	}
	for nr, refused := range map[uint32]bool{101: true, 165: true, 1: false, 0x40000000 | 101: true, 0x40000000 | 1: true} {
		if got := runSeccomp(t, p, 0xC000003E, nr); (got == 0x00050001) != refused {
			t.Errorf("syscall %#x: %#x, refused should be %v", nr, got, refused)
		}
	}
}

// runSeccomp runs the few instructions seccompProgram uses.
func runSeccomp(t *testing.T, p []sockFilter, arch, nr uint32) uint32 {
	t.Helper()
	var acc uint32
	for i := 0; i < len(p); i++ {
		in := p[i]
		hit := false
		switch in.Code {
		case 0x20:
			acc = map[uint32]uint32{0: nr, 4: arch}[in.K]
			continue
		case 0x06:
			return in.K
		case 0x15:
			hit = acc == in.K
		case 0x45:
			hit = acc&in.K != 0
		default:
			t.Fatalf("unknown instruction %#x", in.Code)
		}
		if hit {
			i += int(in.Jt)
		} else {
			i += int(in.Jf)
		}
	}
	t.Fatal("ran off the end")
	return 0
}

// Commands keep the common device files but not the rest of /dev (T1-3).
func TestSandboxDevNarrowed(t *testing.T) {
	needLandlock(t)
	ok := "echo x > /dev/null && head -c 4 /dev/urandom | wc -c && head -c 4 /dev/zero | wc -c"
	if _, err := os.Stat("/dev/shm"); err == nil {
		ok += " && f=/dev/shm/outpost-sb-$$ && echo y > $f && rm $f"
	}
	r, _ := runSandboxed(t, Basic, sh(ok+" && echo fine"))
	if r.err != nil || r.exit != 0 || !strings.Contains(r.stdout, "fine") {
		t.Fatalf("named devices should work: %+v", r)
	}
	// Only count a refusal for something the same command can do outside the sandbox; a non-root
	// test user could not open these devices anyway, and that would prove nothing.
	refused := map[string]string{}
	if f, err := os.CreateTemp("/dev", "outpost-probe-"); err == nil {
		f.Close()
		os.Remove(f.Name())
		refused["create in /dev"] = "touch /dev/outpost-sandbox-test"
	}
	for _, dev := range []string{"/dev/fuse", "/dev/net/tun", "/dev/kmsg", "/dev/loop0", "/dev/sda", "/dev/vda", "/dev/dri/card0"} {
		if f, err := os.OpenFile(dev, os.O_RDWR, 0); err == nil {
			f.Close()
			refused["open "+dev] = "exec 3<>" + dev
		}
	}
	if len(refused) == 0 {
		t.Log("no device outside the named list can be opened by this user; only the allowed side was checked")
	}
	for name, script := range refused {
		r, _ := runSandboxed(t, Basic, sh(script))
		if r.err != nil {
			t.Fatalf("%s: %v", name, r.err)
		}
		if r.exit == 0 {
			t.Errorf("%s: should have been refused", name)
		}
	}
	if _, err := os.Stat("/dev/outpost-sandbox-test"); err == nil {
		os.Remove("/dev/outpost-sandbox-test")
		t.Error("a sandboxed job created a file in /dev")
	}
}

// A model program behind the network lock: it can listen and be reached on loopback, connect to
// an allowed port, and nothing else: no other TCP port, no UDP (so no DNS), and its environment
// and inherited files are untouched.
func TestNetLock(t *testing.T) {
	if ok, why := NetLockAvailable(); !ok {
		t.Skip("no network lock here: " + why)
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}
	okLn, _ := net.Listen("tcp", "127.0.0.1:0")
	badLn, _ := net.Listen("tcp", "127.0.0.1:0")
	defer okLn.Close()
	defer badLn.Close()
	okPort, badPort := okLn.Addr().(*net.TCPAddr).Port, badLn.Addr().(*net.TCPAddr).Port
	script := fmt.Sprintf(`
import socket, os
def tcp(p):
    try:
        socket.create_connection(("127.0.0.1", p), 2).close(); return "ok"
    except OSError as e: return "no"
def udp():
    try:
        socket.socket(socket.AF_INET, socket.SOCK_DGRAM).close(); return "ok"
    except OSError as e: return "no"
def mptcp(p):
    try:
        s = socket.socket(socket.AF_INET, socket.SOCK_STREAM, 262); s.settimeout(2); s.connect(("127.0.0.1", p)); s.close(); return "ok"
    except OSError as e: return "no"
def listen():
    try:
        s = socket.socket(); s.bind(("127.0.0.1", 0)); s.listen(1); s.close(); return "ok"
    except OSError as e: return "no"
def unix():
    try:
        socket.socketpair()[0].close(); return "ok"
    except OSError as e: return "no"
print("allowed=" + tcp(%d), "other=" + tcp(%d), "mptcp=" + mptcp(%d), "udp=" + udp(), "listen=" + listen(), "unix=" + unix(), "env=" + os.environ.get("OUTPOST_KEY", ""))
`, okPort, badPort, badPort)
	cmd := exec.Command(py, "-c", script)
	cmd.Env = append(os.Environ(), "OUTPOST_KEY=kept")
	if err := WrapNetLock(cmd, []int{okPort}); err != nil {
		t.Fatal(err)
	}
	for _, a := range cmd.Args {
		if strings.Contains(a, "kept") {
			t.Fatal("the environment leaked onto the command line")
		}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got, want := strings.TrimSpace(string(out)), "allowed=ok other=no mptcp=no udp=no listen=ok unix=ok env=kept"; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// tar gives files back to their owners when it runs as root, and in the sandbox root may not do that either.
func TestTarUnpacksAsRoot(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	inEachSetup(t, func(t *testing.T) {
		r, dir := runSandboxed(t, Basic, sh("mkdir a b && echo hi > a/f && tar --owner=1234 --group=1234 --mode=g+s -czf a.tgz a && tar xzf a.tgz -C b && tar tzf a.tgz"))
		if b, _ := os.ReadFile(filepath.Join(dir, "b", "a", "f")); r.err != nil || r.exit != 0 || string(b) != "hi\n" {
			t.Errorf("%+v, unpacked %q", r, b)
		}
	})
}

// Java takes its home folder from the account and its temporary folder from nowhere, so Maven, Gradle and every program
// that makes a temporary file failed.
func TestJavaFindsItsFolders(t *testing.T) {
	java, err := exec.LookPath("java")
	if err != nil {
		t.Skip("no java")
	}
	if _, err := os.ReadDir("/etc"); err != nil {
		t.Skip("inside a sandbox already, where the folder of Java's settings cannot be looked up")
	}
	needLandlock(t)
	src := `cat > T.java <<'X'
public class T { public static void main(String[] a) throws Exception {
  java.io.File.createTempFile("abc", "d");
  if (!new java.io.File(System.getProperty("user.home"), ".x").createNewFile()) throw new Exception("home");
  System.out.println("fine"); } }
X
`
	root := filepath.Join(t.TempDir(), "a b")
	if r, _ := runSandboxedIn(t, root, Basic, sh(src+java+" T.java"), nil); r.err != nil || r.exit != 0 || r.stdout != "fine\n" {
		t.Errorf("%+v", r)
	}
	if mvn, err := exec.LookPath("mvn"); err == nil {
		pom := `echo '<project><modelVersion>4.0.0</modelVersion><groupId>a</groupId><artifactId>b</artifactId><version>1</version><packaging>pom</packaging></project>' > pom.xml; `
		if r, _ := runSandboxed(t, Basic, sh(pom+mvn+" -o -q validate")); r.err != nil || r.exit != 0 {
			t.Errorf("mvn: %+v", r)
		}
	}
	if gradle, err := exec.LookPath("gradle"); err == nil {
		if r, _ := runSandboxed(t, Basic, sh("echo > settings.gradle; "+gradle+" -q help --offline")); r.err != nil || r.exit != 0 {
			t.Errorf("gradle: %+v", r)
		}
	}
}

// A folder the owner opened to commands that is not there, such as a disk that is not mounted, is not made: commands
// would write to the system disk, and the disk would hide that once it is mounted.
func TestMissingExtraFolderIsNotMade(t *testing.T) {
	needLandlock(t)
	root := t.TempDir()
	disk, there := filepath.Join(root, "disk"), filepath.Join(root, "there")
	if err := os.Mkdir(there, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, private := range []bool{true, false} {
		if !private {
			withoutPrivateRoot(t)
		}
		r, _ := runSandboxedIn(t, root, Basic, sh("echo x > "+there+"/f && echo ran"), func(in *Input) { in.ExtraRW = []string{disk, there} })
		if r.err != nil || !strings.Contains(r.stdout, "ran") {
			t.Errorf("private tree %v: the command did not run: %+v", private, r)
		}
		if _, err := os.Stat(disk); err == nil {
			t.Errorf("private tree %v: the missing folder was made", private)
		}
	}
}
