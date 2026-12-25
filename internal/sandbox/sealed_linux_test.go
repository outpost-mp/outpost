//go:build linux && (amd64 || arm64)

package sandbox

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The attack tests of the sealed space: this test program runs inside one ("sealed-probe") and tries to
// get out. They run as an ordinary user, as a node does. Run as root, each test starts itself again
// under another user id.

func asUser(t *testing.T) (again bool) {
	t.Helper()
	if os.Getuid() == 0 {
		dir, err := os.MkdirTemp("", "sealed-test")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		_ = os.Chmod(dir, 0o755)
		self := filepath.Join(dir, "sandbox.test")
		copyProgram(t, self)
		cmd := exec.Command(self, "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Dir, cmd.Env = "/", append(os.Environ(), "HOME=/", "TMPDIR=/tmp")
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("as an ordinary user: %v\n%s", err, out)
		} else if strings.Contains(string(out), "--- SKIP") {
			t.Skipf("as an ordinary user: %s", out)
		}
		return true
	}
	if c := sandboxProbe(); os.Getenv("OUTPOST_TEST_SEALED") == "" && (!c.UserNetNS || !c.Root || c.ABI < minLandlock) {
		t.Skipf("this machine cannot seal off programs: %+v", c)
	}
	return false
}

func copyProgram(t *testing.T, to string) {
	t.Helper()
	b, err := os.ReadFile("/proc/self/exe")
	if err == nil {
		err = os.WriteFile(to, b, 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// probeSpec runs this test program in a sealed space.
func probeSpec(t *testing.T, args ...string) *SealedSpec {
	t.Helper()
	app := t.TempDir()
	copyProgram(t, filepath.Join(app, "probe"))
	if err := os.WriteFile(filepath.Join(app, "file"), []byte("x"), 0o666); err != nil {
		t.Fatal(err)
	}
	return &SealedSpec{App: app, Scratch: 4 << 20, Files: 2 << 20, Dir: SealedApp,
		Argv: append([]string{SealedApp + "/probe", "sealed-probe"}, args...), Env: []string{"SECRET=s3cret"}}
}

// runSpec runs it to its end and returns what it wrote.
func runSpec(t *testing.T, s *SealedSpec, stdin string) (string, string, int) {
	t.Helper()
	p, err := startSealed(s)
	if err != nil {
		t.Fatal(err)
	}
	defer p.closeSockets()
	timer := time.AfterFunc(30*time.Second, p.Kill)
	defer timer.Stop()
	go func() { _, _ = io.WriteString(p.Stdin, stdin); p.Stdin.Close() }()
	errs := make(chan string, 1)
	go func() { b, _ := io.ReadAll(p.Stderr); errs <- string(b) }()
	out, _ := io.ReadAll(p.Stdout)
	return string(out), <-errs, p.Wait()
}

func TestSealedSelfCheckPasses(t *testing.T) {
	if asUser(t) {
		return
	}
	if err := trySealedWithoutGroup(); err != nil {
		t.Fatal(err)
	}
}

// A program's folder may be reached through a link (a data folder that was moved to another disk).
func TestSealedFolderThroughALink(t *testing.T) {
	if asUser(t) {
		return
	}
	s := probeSpec(t)
	link := filepath.Join(t.TempDir(), "app")
	if err := os.Symlink(s.App, link); err != nil {
		t.Fatal(err)
	}
	s.App, s.Argv = link, []string{"/bin/sh", "-c", "ls " + SealedApp}
	if out, errs, code := runSpec(t, s, ""); code != 0 || out != "file\nprobe\n" {
		t.Errorf("exit %d, %q %q", code, out, errs)
	}
}

func trySealedWithoutGroup() error {
	p, err := startSealed(&SealedSpec{Scratch: 1 << 20, Files: 1 << 20, Dir: SealedScratch})
	if err != nil {
		return err
	}
	p.closeSockets()
	if code := p.Wait(); code != 0 {
		return fmt.Errorf("code %d", code)
	}
	return nil
}

// attack is one try from the inside: what it is called and what must come back.
type attack struct {
	name string
	want string // "" = it must work, "gone" = the thing does not exist, else a part of the error
	try  func() error
}

func openErr(path string, flag int) func() error {
	return func() error {
		f, err := os.OpenFile(path, flag, 0o600)
		if err == nil {
			f.Close()
		}
		return err
	}
}

func rawErr(nr uintptr, a ...uintptr) func() error {
	return func() error {
		a = append(a, 0, 0, 0, 0, 0, 0)
		if _, _, e := unix.RawSyscall6(nr, a[0], a[1], a[2], a[3], a[4], a[5]); e != 0 {
			return e
		}
		return nil
	}
}

func socketErr(family, kind, proto int) func() error {
	return func() error {
		fd, err := unix.Socket(family, kind, proto)
		if err == nil {
			unix.Close(fd)
		}
		return err
	}
}

func attacks() []attack {
	const (
		perm   = "operation not permitted"
		denied = "permission denied"
		none   = "function not implemented"
		family = "address family not supported"
		rofs   = "read-only file system"
	)
	list := []attack{
		// what has to work
		{"scratch is writable", "", openErr("/tmp/ok", os.O_CREATE|os.O_WRONLY)},
		{"own files are readable", "", openErr("/app/probe", os.O_RDONLY)},
		{"/dev/null", "", openErr("/dev/null", os.O_RDWR)},
		{"/dev/urandom", "", func() error { return readSome("/dev/urandom") }},
		{"tcp socket", "", socketErr(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.IPPROTO_TCP)},
		{"udp socket", "", socketErr(unix.AF_INET, unix.SOCK_DGRAM, 0)},
		{"unix socket pair", "", func() error { _, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0); return err }},
		{"start another program", "", func() error { return exec.Command("/usr/bin/true").Run() }},
		{"localhost", "", func() error {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				return err
			}
			_, err = net.Dial("tcp", ln.Addr().String())
			return err
		}},

		// files
		{"home", "gone", openErr("/home", os.O_RDONLY)},
		{"root's home", "gone", openErr("/root", os.O_RDONLY)},
		{"passwords", "gone", openErr("/etc/shadow", os.O_RDONLY)},
		{"machine id", "gone", openErr("/etc/machine-id", os.O_RDONLY)},
		{"ssh settings", "gone", openErr("/etc/ssh", os.O_RDONLY)},
		{"private TLS keys", "gone", openErr("/etc/ssl/private", os.O_RDONLY)},
		{"docker socket", "gone", openErr("/run/docker.sock", os.O_RDONLY)},
		{"/sys", "gone", openErr("/sys", os.O_RDONLY)},
		{"/var/lib", "gone", openErr("/var/lib", os.O_RDONLY)},
		{"/opt", "gone", openErr("/opt", os.O_RDONLY)},
		{"the owner's own tools", "", func() error {
			if l, err := os.ReadDir("/usr/local"); err == nil && len(l) > 0 {
				return errors.New("can be seen")
			}
			return nil
		}},
		{"terminal", "gone", openErr("/dev/tty", os.O_RDWR)},
		{"kernel log", "gone", openErr("/dev/kmsg", os.O_RDONLY)},
		{"kernel settings", "gone", openErr("/proc/sys/kernel/core_pattern", os.O_WRONLY)},
		{"old root", "gone", openErr(oldRoot, os.O_RDONLY)},
		{"write own files", rofs, openErr("/app/file", os.O_WRONLY)},
		{"new file beside it", rofs, openErr("/app/x", os.O_CREATE|os.O_WRONLY)},
		{"write /usr", rofs, openErr("/usr/x", os.O_CREATE|os.O_WRONLY)},
		{"write hosts", rofs, openErr("/etc/hosts", os.O_WRONLY)},
		{"make a device", perm, func() error { return unix.Mknod("/tmp/disk", unix.S_IFBLK|0o600, 8<<8) }},
		{"run from scratch", denied, func() error {
			if err := os.WriteFile("/tmp/x.sh", []byte("#!/bin/sh\n"), 0o755); err != nil {
				return fmt.Errorf("write: %v", err)
			}
			return exec.Command("/tmp/x.sh").Run()
		}},
		{"fill the scratch space", "no space left", func() error {
			for i := range 8 {
				if err := os.WriteFile(fmt.Sprintf("/tmp/fill%d", i), make([]byte, 1<<20), 0o600); err != nil {
					for i := range 8 {
						os.Remove(fmt.Sprintf("/tmp/fill%d", i))
					}
					return err
				}
			}
			return nil
		}},

		// other processes
		{"read process 1's environment", denied, openErr("/proc/1/environ", os.O_RDONLY)},
		{"process 1's memory", denied, openErr("/proc/1/mem", os.O_RDWR)},
		{"process 1's files", denied, func() error { _, err := os.ReadDir("/proc/1/fd"); return err }},
		{"process 1's root", denied, func() error { _, err := os.Readlink("/proc/1/root"); return err }},
		{"trace", perm, rawErr(unix.SYS_PTRACE, unix.PTRACE_ATTACH, 1)},
		{"read another's memory", perm, rawErr(unix.SYS_PROCESS_VM_READV, 1)},
		{"take another's file", perm, rawErr(unix.SYS_PIDFD_GETFD)},

		// system calls
		{"mount", perm, func() error { return unix.Mount("tmpfs", "/tmp", "tmpfs", 0, "") }},
		{"open the root for writing", perm, func() error {
			return unix.MountSetattr(unix.AT_FDCWD, "/", 0, &unix.MountAttr{Attr_clr: unix.MOUNT_ATTR_RDONLY})
		}},
		{"unmount", perm, func() error { return unix.Unmount("/tmp", 0) }},
		{"chroot", perm, func() error { return unix.Chroot("/tmp") }},
		{"new user namespace", perm, func() error { return unix.Unshare(unix.CLONE_NEWUSER) }},
		{"clone into a namespace", perm, func() error {
			_, _, e := unix.RawSyscall6(unix.SYS_CLONE, unix.CLONE_NEWUSER|uintptr(unix.SIGCHLD), 0, 0, 0, 0, 0)
			return errOrNil(e)
		}},
		{"clone3", none, rawErr(unix.SYS_CLONE3)},
		{"io_uring", none, rawErr(unix.SYS_IO_URING_SETUP, 8)},
		{"a call newer than the list", none, rawErr(sealedNewest + 1)},
		{"bpf", perm, rawErr(unix.SYS_BPF)},
		{"userfaultfd", perm, rawErr(unix.SYS_USERFAULTFD, 1)},
		{"performance counters", perm, rawErr(unix.SYS_PERF_EVENT_OPEN)},
		{"keys", perm, rawErr(unix.SYS_KEYCTL)},
		{"file handles", perm, rawErr(unix.SYS_OPEN_BY_HANDLE_AT)},
		{"kernel log call", perm, rawErr(unix.SYS_SYSLOG, 3)},
		{"host name", perm, func() error { return unix.Sethostname([]byte("x")) }},
		{"higher priority", denied, func() error { return unix.Setpriority(unix.PRIO_PROCESS, 0, -5) }},
		{"bigger files again", perm, func() error {
			return unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: 1 << 40, Max: 1 << 40})
		}},

		// sockets
		{"vsock", family, socketErr(unix.AF_VSOCK, unix.SOCK_STREAM, 0)},
		{"kernel crypto", family, socketErr(unix.AF_ALG, unix.SOCK_SEQPACKET, 0)},
		{"packet", family, socketErr(unix.AF_PACKET, unix.SOCK_RAW, 0)},
		{"bluetooth", family, socketErr(unix.AF_BLUETOOTH, unix.SOCK_RAW, 0)},
		{"raw ip", family, socketErr(unix.AF_INET, unix.SOCK_RAW, unix.IPPROTO_RAW)},
		{"ping", family, socketErr(unix.AF_INET, unix.SOCK_DGRAM, unix.IPPROTO_ICMP)},
		{"sctp", family, socketErr(unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_SCTP)},
		{"mptcp", family, socketErr(unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_MPTCP)},
		{"firewall netlink", family, socketErr(unix.AF_NETLINK, unix.SOCK_RAW, unix.NETLINK_NETFILTER)},
		{"vsock pair", family, func() error { _, err := unix.Socketpair(unix.AF_VSOCK, unix.SOCK_STREAM, 0); return err }},

		// network
		{"another machine", "unreachable", dialErr("192.0.2.1:80")},
		{"a public address", "unreachable", dialErr("1.1.1.1:443")},
		{"ipv6", "", func() error { // "cannot assign" or "unreachable", by kernel
			if dialErr("[2606:4700::1111]:443")() == nil {
				return errors.New("reached")
			}
			return nil
		}},
		{"udp out", "unreachable", func() error {
			c, err := net.Dial("udp", "8.8.8.8:53")
			if err != nil {
				return err
			}
			_, err = c.Write([]byte("x"))
			return err
		}},
		{"localhost of the machine", "refused", func() error { return dialErr("127.0.0.1:" + os.Args[3])() }},
		{"abstract socket of the machine", "refused", func() error { return dialUnix("@" + os.Args[4]) }},
	}
	if landlockABI() >= 6 {
		list = append(list, attack{"signal process 1", perm, func() error { return unix.Kill(1, unix.SIGTERM) }})
	}
	return list
}

func errOrNil(e syscall.Errno) error {
	if e == 0 {
		return nil
	}
	return e
}

func readSome(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Read(make([]byte, 8))
	return err
}

func dialErr(addr string) func() error {
	return func() error {
		c, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err == nil {
			c.Close()
		}
		return err
	}
}

func dialUnix(name string) error {
	c, err := net.Dial("unix", name)
	if err == nil {
		c.Close()
	}
	return err
}

// sealedProbe is what runs inside.
func sealedProbe(args []string) {
	switch args[0] {
	case "attacks":
		res := map[string]string{}
		for _, a := range attacks() {
			res[a.name] = "worked"
			if err := a.try(); errors.Is(err, os.ErrNotExist) {
				res[a.name] = "gone"
			} else if err != nil {
				res[a.name] = err.Error()
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(res)
	case "look": // what it can see of itself
		env, _ := os.ReadFile("/proc/self/environ")
		procs, _ := filepath.Glob("/proc/[0-9]*")
		host, _ := os.Hostname()
		st, _ := os.ReadFile("/proc/self/status")
		var fds []string
		for fd := range 64 {
			if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil {
				if l, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd)); !strings.HasPrefix(l, "anon_inode:") { // Go's own
					fds = append(fds, fmt.Sprint(fd))
				}
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"env": string(env), "procs": fmt.Sprint(len(procs)), "host": host, "status": string(st), "fds": strings.Join(fds, " ")})
	case "echo":
		_, _ = io.Copy(os.Stdout, os.Stdin)
	case "tree": // leave grandchildren behind and wait
		for range 3 {
			c := exec.Command("/bin/sh", "-c", "(sleep 600 &) ; sleep 600")
			c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			_ = c.Start()
		}
		fmt.Println("ready")
		time.Sleep(time.Hour)
	case "leave": // end, with a child that still holds the output
		_ = exec.Command("/bin/sh", "-c", "sleep 600 &").Run()
		c := exec.Command("/bin/sleep", "600")
		c.Stdout = os.Stdout
		_ = c.Start()
		os.Exit(7)
	case "dial":
		for _, a := range args[1:] {
			c, err := net.DialTimeout("tcp", a, 3*time.Second)
			if err != nil {
				fmt.Println(a, "failed:", err)
				continue
			}
			fmt.Fprintf(c, "hello from %s\n", a)
			l, _ := bufio.NewReader(c).ReadString('\n')
			fmt.Print(a, " answered: ", l)
			c.Close()
		}
	case "memory":
		b := make([]byte, 600<<20)
		for i := 0; i < len(b); i += 4096 {
			b[i] = 1
		}
		fmt.Println("got it", unsafe.SliceData(b) != nil)
	case "group":
		b, _ := os.ReadFile("/proc/self/cgroup")
		_, _ = os.Stdout.Write(b)
	case "fork":
		n := 0
		for range 1000 {
			if exec.Command("/bin/sleep", "60").Start() != nil {
				break
			}
			n++
		}
		fmt.Println(n)
	}
}

func TestSealedAttacks(t *testing.T) {
	if asUser(t) {
		return
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	name := fmt.Sprintf("sealed-test-%d", os.Getpid())
	ul, err := net.Listen("unix", "@"+name)
	if err != nil {
		t.Fatal(err)
	}
	defer ul.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	out, errOut, code := runSpec(t, probeSpec(t, "attacks", port, name), "")
	var got map[string]string
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("code %d: %v\n%s\n%s", code, err, out, errOut)
	}
	for _, a := range attacks() {
		want := a.want
		if want == "" {
			want = "worked"
		}
		if g, ok := got[a.name]; !ok || !strings.Contains(g, want) {
			t.Errorf("%s: %q, want %q", a.name, g, want)
		}
	}
}

func TestSealedLook(t *testing.T) {
	if asUser(t) {
		return
	}
	t.Setenv("NODE_TOKEN", "the node's own secret")
	out, errOut, _ := runSpec(t, probeSpec(t, "look"), "")
	var got map[string]string
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v\n%s\n%s", err, out, errOut)
	}
	if got["env"] != "SECRET=s3cret\x00" {
		t.Errorf("environment %q", got["env"])
	}
	if got["procs"] != "2" || got["host"] != "sealed" || got["fds"] != "0 1 2" {
		t.Errorf("sees %s processes, host %q, descriptors %s", got["procs"], got["host"], got["fds"])
	}
	for _, want := range []string{"NoNewPrivs:\t1", "Seccomp:\t2", "CapEff:\t0000000000000000", "CapBnd:\t0000000000000000", "CapAmb:\t0000000000000000"} {
		if !strings.Contains(got["status"], want) {
			t.Errorf("status has no %q", want)
		}
	}
}

func TestSealedPipesAndExit(t *testing.T) {
	if asUser(t) {
		return
	}
	big := strings.Repeat("0123456789abcdef\n", 40_000)
	if out, _, code := runSpec(t, probeSpec(t, "echo"), big); out != big || code != 0 {
		t.Errorf("%d bytes back, code %d", len(out), code)
	}
	// Its last output arrives although a child still holds the pipe: the space goes with the program.
	done := make(chan bool)
	go func() {
		defer close(done)
		if _, _, code := runSpec(t, probeSpec(t, "leave"), ""); code != 7 {
			t.Errorf("code %d", code)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a child it left behind keeps the space open")
	}
	s := probeSpec(t, "echo")
	s.Argv = []string{"/app/missing"}
	if _, err := startSealed(s); err == nil || !strings.Contains(err.Error(), "start missing: no such file") {
		t.Errorf("missing program: %v", err)
	}
	s.App = "/nonexistent"
	if _, err := startSealed(s); err == nil || !strings.Contains(err.Error(), "/app") {
		t.Errorf("missing folder: %v", err)
	}
}

func TestSealedNetworkGoesThroughTheNode(t *testing.T) {
	if asUser(t) {
		return
	}
	s := probeSpec(t, "dial", "api.example.com:443", "api.example.com:80", "192.0.2.7:8123", "other.example.com:443", "192.0.2.8:8123", "11.11.0.2:443", "11.12.0.1:443")
	s.Exits = []SealedExit{{Name: "api.example.com", Port: 443}, {Addr: netip.MustParseAddr("192.0.2.7"), Port: 8123}}
	v6 := socketErr(unix.AF_INET6, unix.SOCK_STREAM, 0)() == nil // some small kernels have none
	if v6 {
		s.Argv = append(s.Argv, "[2001:db8::7]:443")
		s.Exits = append(s.Exits, SealedExit{Addr: netip.MustParseAddr("2001:db8::7"), Port: 443})
	}
	p, err := startSealed(s)
	if err != nil {
		t.Fatal(err)
	}
	defer p.closeSockets()
	if len(p.Listeners) != len(s.Exits) || p.Addrs["api.example.com"].String() != "11.11.0.1" {
		t.Fatalf("%d listeners, %v", len(p.Listeners), p.Addrs)
	}
	for i, l := range p.Listeners {
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				line, _ := bufio.NewReader(c).ReadString('\n')
				fmt.Fprintf(c, "exit %d got %s", i, line)
				c.Close()
			}
		}()
	}
	asked := make(chan string, 20)
	go func() {
		b := make([]byte, 512)
		for {
			n, from, err := p.Names.ReadFrom(b)
			if err != nil {
				return
			}
			asked <- string(b[12:n])
			r := slices.Clone(b[:n])
			r[2], r[3] = 0x84, 0x83
			_, _ = p.Names.WriteTo(r, from)
		}
	}()
	out, _ := io.ReadAll(p.Stdout)
	p.Wait()
	for _, want := range []string{
		"api.example.com:443 answered: exit 0 got hello", "api.example.com:80 failed", "192.0.2.7:8123 answered: exit 1 got",
		"other.example.com:443 failed", "192.0.2.8:8123 failed", "11.11.0.2:443 failed", "11.12.0.1:443 failed",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if v6 && !strings.Contains(string(out), "[2001:db8::7]:443 answered: exit 2 got") {
		t.Errorf("no answer over IPv6 in\n%s", out)
	}
	select {
	case q := <-asked:
		if !strings.Contains(q, "other") {
			t.Errorf("asked for %q", q)
		}
	default:
		t.Error("the unlisted name was not asked for at the node")
	}
}

// However it ends, nothing of it may stay.
func TestSealedLeavesNothingRunning(t *testing.T) {
	if asUser(t) {
		return
	}
	for _, how := range []string{"kill", "node gone"} {
		p, err := startSealed(probeSpec(t, "tree"))
		if err != nil {
			t.Fatal(err)
		}
		if l, err := bufio.NewReader(p.Stdout).ReadString('\n'); err != nil || l != "ready\n" {
			t.Fatalf("%q %v", l, err)
		}
		ns, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid_for_children", p.proc.Pid))
		if err != nil { // process 1 is closed to us too, so count by parentage instead
			ns = ""
		}
		inside := descendants(p.proc.Pid)
		if len(inside) < 4 {
			t.Fatalf("only %d processes inside (%s)", len(inside), ns)
		}
		if how == "kill" {
			p.Kill()
		} else {
			p.life.Close()
		}
		p.Wait()
		for _, pid := range inside {
			if err := syscall.Kill(pid, 0); err == nil {
				t.Errorf("%s: process %d is still there", how, pid)
			}
		}
		p.closeSockets()
	}
}

// descendants lists the processes below pid.
func descendants(pid int) (out []int) {
	parent := map[int]int{}
	all, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, f := range all {
		b, _ := os.ReadFile(f)
		var id, up int
		var state string
		if i := strings.LastIndexByte(string(b), ')'); i > 0 {
			_, _ = fmt.Sscan(string(b[:i]), &id)
			_, _ = fmt.Sscan(string(b[i+1:]), &state, &up)
			parent[id] = up
		}
	}
	for id := range parent {
		for p := parent[id]; p > 1; p = parent[p] {
			if p == pid {
				out = append(out, id)
				break
			}
		}
	}
	return out
}

// Python and Node.js, the two runtimes this is for, start and work under all layers.
func TestSealedRuntimes(t *testing.T) {
	if asUser(t) {
		return
	}
	py := `import sys,json,ssl,threading,tempfile,subprocess,os,socket,hashlib
r=[]; t=threading.Thread(target=lambda:r.append(1)); t.start(); t.join()
tempfile.NamedTemporaryFile().write(b"x"); ssl.create_default_context()
print(json.dumps([r, sys.stdin.readline(), subprocess.run(["/bin/echo","hi"],capture_output=True,text=True).stdout, os.cpu_count()>0]))`
	js := `const w=require('worker_threads'),fs=require('fs'),os=require('os'),cp=require('child_process');
fs.writeFileSync('/tmp/x','1');os.cpus();os.totalmem();
new w.Worker('require("worker_threads").parentPort.postMessage(1)',{eval:true}).on('message',m=>
 require('dns').lookup('nope.example.com',e=>console.log(JSON.stringify([m,fs.readFileSync(0,'utf8'),cp.execFileSync('/bin/echo',['hi']).toString(),e.code]))))`
	for _, tc := range []struct {
		program, code, want string
	}{{"python3", py, `[[1], "in", "hi\n", true]`}, {"node", js, `[1,"in","hi\n","`}} {
		path, err := exec.LookPath(tc.program)
		if err != nil {
			t.Logf("no %s here", tc.program)
			continue
		}
		path, _ = filepath.EvalSymlinks(path)
		s := &SealedSpec{Scratch: 8 << 20, Files: 2 << 20, Dir: SealedScratch, Env: []string{"HOME=/tmp", "PATH=/usr/bin:/bin"}}
		if !strings.HasPrefix(path, "/usr/") || strings.HasPrefix(path, "/usr/local/") {
			s.Runtime = filepath.Dir(filepath.Dir(path))
			path = SealedRuntime + "/bin/" + filepath.Base(path)
		}
		s.Argv = []string{path, map[string]string{"python3": "-c", "node": "-e"}[tc.program], tc.code}
		out, errOut, code := runSpec(t, s, "in")
		if !strings.HasPrefix(out, tc.want) || code != 0 {
			t.Errorf("%s: code %d\n%s\n%s", tc.program, code, out, errOut)
		}
	}
}

func TestSealedRefuses(t *testing.T) {
	// names never share an address with a listed one
	m, err := sealedAddrs([]SealedExit{{Name: "a.example", Port: 1}, {Addr: netip.MustParseAddr("11.11.0.2"), Port: 1}, {Name: "b.example", Port: 1}, {Name: "a.example", Port: 2}})
	if err != nil || len(m) != 2 || m["a.example"].String() != "11.11.0.1" || m["b.example"].String() != "11.11.0.3" {
		t.Errorf("%v, %v", m, err)
	}
	if os.Getuid() == 0 {
		if _, err := StartSealed(&SealedSpec{}); err == nil || !strings.Contains(err.Error(), "root") {
			t.Errorf("as root: %v", err)
		}
	} else if _, err := StartSealed(&SealedSpec{Scratch: 1, Files: 1}); err == nil || !strings.Contains(err.Error(), "limits") {
		t.Errorf("without limits: %v", err)
	}
	for _, e := range []SealedExit{
		{Name: "example.com"}, {Port: 1}, {Name: "a b", Port: 1}, {Name: "x\n127.0.0.1 y", Port: 1}, {Name: "localhost", Port: 1}, {Name: "Example.com", Port: 1},
		{Addr: netip.MustParseAddr("127.0.0.1"), Port: 1}, {Addr: netip.MustParseAddr("::ffff:10.0.0.1"), Port: 1}, {Addr: netip.MustParseAddr("fe80::1%eth0"), Port: 1},
	} {
		if _, err := sealedAddrs([]SealedExit{e}); err == nil {
			t.Errorf("%+v was accepted", e)
		}
	}
}

func TestSealedFilterFits(t *testing.T) {
	prog, err := sealedProgram()
	if err != nil {
		t.Fatal(err)
	}
	for _, nr := range slices.Concat(sealedDeny, sealedMissing, seccompDeny) {
		if nr > sealedNewest || !slices.Contains(slices.Concat(sealedDeny, sealedMissing), nr) {
			t.Errorf("call %d: over the newest known one, or denied to a build but not here", nr)
		}
	}
	for i, x := range prog { // no jump may leave the program
		if i+1+int(max(x.Jt, x.Jf)) >= len(prog) && x.Code != unix.BPF_RET|unix.BPF_K {
			t.Errorf("step %d jumps out", i)
		}
	}
}

func TestSealedLimits(t *testing.T) {
	if asUser(t) {
		return
	}
	g, err := OpenSealedGroups()
	if err != nil && os.Getenv("OUTPOST_TEST_SEALED") != "" {
		t.Fatal(err)
	}
	if err != nil {
		t.Skipf("no cgroup to use: %v", err)
	}
	if err := TrySealed(g); err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"memory", "fork", "group"} {
		gr, err := g.New(fmt.Sprintf("test%d%s", os.Getpid(), what), SealedLimits{Memory: 512 << 20, Processes: 256})
		if err != nil {
			t.Fatal(err)
		}
		s := probeSpec(t, what)
		s.Group = gr.Dir
		out, _, code := runSpec(t, s, "")
		if what == "memory" && (code == 0 || !gr.OutOfMemory()) {
			t.Errorf("600 MB under a 512 MB limit: code %d, %s", code, out)
		}
		if what == "group" && out != "0::/\n" {
			t.Errorf("it sees its cgroup as %q", out)
		}
		if n := 0; what == "fork" {
			if _, _ = fmt.Sscan(out, &n); n < 50 || n > 255 {
				t.Errorf("%d processes started, code %d", n, code)
			}
		}
		if err := gr.Remove(); err != nil {
			t.Error(err)
		}
	}
}
