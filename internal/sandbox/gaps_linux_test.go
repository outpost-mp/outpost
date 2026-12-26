//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Tests added after breaking this package on purpose (docs/roadmap/mutation-testing.md).

// withCaps pretends that this machine's kernel can do no more than c.
func withCaps(t *testing.T, c sandboxCaps) {
	t.Helper()
	old := sandboxProbe()
	capsMu.Lock()
	oldDone := capsDone
	capsVal, capsDone = c, [2]bool{true, true} // kept: a probe that got no answer on this machine must not replace it a minute later
	capsMu.Unlock()
	t.Cleanup(func() {
		capsMu.Lock()
		capsVal, capsDone = old, oldDone
		capsMu.Unlock()
	})
}

func TestLayersSayWhatIsThere(t *testing.T) {
	for _, tc := range []struct {
		caps          sandboxCaps
		basic, strict string
	}{
		{sandboxCaps{}, "env caps rlimit", "env caps rlimit"},
		{sandboxCaps{ABI: 1, Seccomp: true}, "env caps rlimit landlock-v1", "env caps rlimit landlock-v1 seccomp"},
		{sandboxCaps{ABI: 3}, "env caps rlimit landlock-v3", "env caps rlimit landlock-v3"},
		{sandboxCaps{ABI: 4}, "env caps rlimit landlock-v4", "env caps rlimit landlock-v4"}, // TCP rules alone do not close the network
		{sandboxCaps{ABI: 4, Seccomp: true}, "env caps rlimit landlock-v4", "env caps rlimit landlock-v4 tcp-rules seccomp"},
		{sandboxCaps{ABI: 6, Seccomp: true}, "env caps rlimit landlock-v6 signals", "env caps rlimit landlock-v6 signals tcp-rules seccomp"},
		{sandboxCaps{ABI: 5, UserNetNS: true, Seccomp: true}, "env caps rlimit landlock-v5", "env caps rlimit landlock-v5 netns seccomp"},
		{sandboxCaps{ABI: 5, Root: true, Seccomp: true}, "env caps rlimit landlock-v5 sockets readonly", "env caps rlimit landlock-v5 sockets readonly tcp-rules seccomp"},
		{sandboxCaps{ABI: 9, Seccomp: true}, "env caps rlimit landlock-v9 sockets signals", "env caps rlimit landlock-v9 sockets signals tcp-rules seccomp"},
	} {
		withCaps(t, tc.caps)
		if b, s := strings.Join(Layers(Basic), " "), strings.Join(Layers(Strict), " "); b != tc.basic || s != tc.strict || Layers(Off) != nil {
			t.Errorf("%+v: basic %q, strict %q, off %q", tc.caps, b, s, Layers(Off))
		}
	}
}

// Asked for something this kernel cannot enforce, the sandbox refuses; it never runs the command with less.
func TestWrapRefusesWhatItCannotEnforce(t *testing.T) {
	for _, tc := range []struct {
		name string
		caps sandboxCaps
		p    Policy
		want string // "" = runs
	}{
		{"strict without Landlock", sandboxCaps{UserNetNS: true, Seccomp: true}, Policy{Mode: Strict, Net: true}, "needs Landlock"},
		{"basic without Landlock", sandboxCaps{}, Policy{Mode: Basic, Net: true}, ""},
		{"strict, nothing closes the network", sandboxCaps{ABI: 3}, Policy{Mode: Strict}, "cannot turn the network off"},
		{"basic told to deny, nothing closes the network", sandboxCaps{ABI: 3}, Policy{Mode: Basic}, "cannot turn the network off"},
		{"strict with the network allowed", sandboxCaps{ABI: 1}, Policy{Mode: Strict, Net: true}, ""},
		{"TCP rules", sandboxCaps{ABI: 4, Seccomp: true}, Policy{Mode: Strict}, ""},
		{"namespace", sandboxCaps{ABI: 4, UserNetNS: true}, Policy{Mode: Basic}, ""},
	} {
		withCaps(t, tc.caps)
		p := tc.p
		cmd := &exec.Cmd{}
		err := Wrap(cmd, &p)
		if tc.want != "" {
			if err == nil || !strings.Contains(err.Error(), tc.want) || cmd.Path != "" {
				t.Errorf("%s: %v, command %q", tc.name, err, cmd.Path)
			}
			continue
		}
		closed := !p.Net
		if err != nil || p.Landlock != (tc.caps.ABI > 0) || p.NetNS != (closed && tc.caps.UserNetNS) || p.LLNet != (closed && !tc.caps.UserNetNS) ||
			p.Seccomp != (p.Mode == Strict && tc.caps.Seccomp) || cmd.SysProcAttr != nil || len(cmd.Args) != 3 || cmd.Args[2] != watchFlag || cmd.Env == nil || len(cmd.Env) != 0 {
			t.Errorf("%s: %v %+v env %v", tc.name, err, p, cmd.Env)
		}
	}
}

// Where no network namespace can be made (many distributions), Landlock's TCP rules close the network.
func TestStrictWithoutNamespaces(t *testing.T) {
	c := sandboxProbe()
	if c.ABI < 4 {
		t.Skip("needs Landlock 4 (Linux 6.7)")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("needs bash for /dev/tcp")
	}
	c.UserNetNS = false
	withCaps(t, c)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	script := fmt.Sprintf("echo started; exec 3<>/dev/tcp/127.0.0.1/%d && echo connected", ln.Addr().(*net.TCPAddr).Port)
	spec := ExecSpec{Argv: []string{"bash", "-c", script}}
	if r, _ := runSandboxed(t, Strict, spec); r.err != nil || !strings.Contains(r.stdout, "started") || strings.Contains(r.stdout, "connected") {
		t.Errorf("network off: %+v", r)
	}
	spec.Network = "allow"
	if r, _ := runSandboxed(t, Strict, spec); r.err != nil || !strings.Contains(r.stdout, "connected") {
		t.Errorf("network allowed: %+v", r)
	}
}

// The child that locks itself in stops on anything it does not understand; it never runs the command unlocked.
func TestSandboxChildRefusals(t *testing.T) {
	echo, err := exec.LookPath("echo")
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "broken"), []byte("not a program"), 0o755)
	child := func(policy *os.File, args ...string) (int, string) {
		cmd := exec.Command(os.Args[0], append([]string{"sandbox-child"}, args...)...)
		if policy != nil {
			cmd.ExtraFiles = []*os.File{policy}
			defer policy.Close()
		}
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), string(out)
		}
		return 0, string(out)
	}
	pol := func(argv ...string) *Policy {
		return &Policy{Mode: Basic, Dir: dir, Tmp: filepath.Join(dir, "tmp"), Argv: argv, Env: []string{"PATH=/usr/bin:/bin"}}
	}
	sealed := func(p *Policy) *os.File {
		f, err := policyFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	// open is a file with the text, in memory or on disk, with some of the seals or none.
	open := func(text string, inMemory bool, seals int) *os.File {
		if !inMemory {
			p := filepath.Join(t.TempDir(), "policy")
			os.WriteFile(p, []byte(text), 0o600)
			f, err := os.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
		fd, err := unix.MemfdCreate("test", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
		if err != nil {
			t.Fatal(err)
		}
		f := os.NewFile(uintptr(fd), "test")
		f.WriteString(text)
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, seals); err != nil {
			t.Fatal(err)
		}
		return f
	}
	good, err := pol("echo", "ran").Encode()
	if err != nil {
		t.Fatal(err)
	}
	text := string(good)
	type run struct {
		code   int
		says   string
		policy *os.File
		args   []string
	}
	runs := []run{
		{125, "missing policy", nil, nil},
		{125, "missing policy", nil, []string{watchFlag}},
		{125, "missing policy", nil, []string{text}},
		{125, "missing policy", sealed(pol(echo, "ran")), []string{"more"}},
		{125, "missing policy", sealed(pol(echo, "ran")), []string{watchFlag, "more"}},
		{125, "missing policy", open(text, false, 0), nil},
		{125, "missing policy", open(text, false, 0), []string{watchFlag}},
		{125, "missing policy", open(text, true, 0), nil}, // could still be changed
		{125, "missing policy", open(text, true, policySeals&^unix.F_SEAL_WRITE), []string{watchFlag}},
		{125, "bad policy", open("", true, policySeals), nil},
		{125, "bad policy", open(text[:len(text)/2], true, policySeals), nil},
		{125, "bad policy", open(text[:len(text)-1], true, policySeals), []string{watchFlag}},
		{125, "bad policy", open(text+text, true, policySeals), nil},
		{125, "bad policy", sealed(pol()), nil},
		{127, "command not found", sealed(pol("no-such-command-here")), nil},
		{127, "command not found", sealed(pol("./no-such-command-here")), nil},
		{126, "broken", sealed(pol("./broken")), nil},
		{0, "ran", sealed(pol("echo", "ran")), nil},
		{0, "ran", sealed(pol("echo", "ran")), []string{watchFlag}},
		{125, "missing program", nil, []string{netLockFlag}},
		{125, "missing program", nil, []string{netLockFlag, "80"}},
	}
	for _, port := range []string{"0", "-1", "65536", "x", "80,,99999"} {
		runs = append(runs, run{125, "bad port", nil, []string{netLockFlag, port, echo, "ran"}})
	}
	if ok, _ := NetLockAvailable(); ok {
		runs = append(runs, run{0, "ran", nil, []string{netLockFlag, "", echo, "ran"}}, run{0, "ran", nil, []string{netLockFlag, "1,65535", echo, "ran"}},
			run{126, "broken", nil, []string{netLockFlag, "", filepath.Join(dir, "broken")}})
	}
	for _, r := range runs {
		code, out := child(r.policy, r.args...)
		if code != r.code || !strings.Contains(out, r.says) || r.says != "ran" && strings.Contains(out, "ran\n") {
			t.Errorf("%.60q: exit %d, %q; want %d, %q", r.args, code, out, r.code, r.says)
		}
	}
}

func TestCommandLookup(t *testing.T) {
	dir := t.TempDir()
	mk := func(rel string, mode os.FileMode) string {
		p := filepath.Join(dir, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, nil, mode)
		return p
	}
	tool, second, local := mk("b/tool", 0o755), mk("c/only-c", 0o755), mk("work/bin/local", 0o755)
	mk("a/tool", 0o644) // not a program
	os.MkdirAll(filepath.Join(dir, "a/only-c"), 0o755)
	path := strings.Join([]string{filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "c")}, ":")
	for file, want := range map[string]string{"tool": tool, "only-c": second, "bin/local": local, "./bin/local": local, tool: tool,
		"nope": "", "bin": "", "bin/nope": "", "./bin": "", filepath.Join(dir, "a"): ""} {
		got, err := lookPathIn(file, path, filepath.Join(dir, "work"))
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%s: %q %v, want %q", file, got, err, want)
		}
	}
	if v := envValue([]string{"PATH=/first", "XPATH=/x", "PATH=/last"}, "PATH"); v != "/last" {
		t.Errorf("PATH = %q", v)
	}
}

// Landlock refuses a mask with bits that its version does not know, and leaves alone what is not in the mask.
func TestLandlockMaskFitsTheKernel(t *testing.T) {
	var got []uint64
	for abi := 1; abi <= 6; abi++ {
		got = append(got, llFSMask(abi)>>13)
	}
	if want := []uint64{0, 1, 3, 3, 7, 7}; !slices.Equal(got, want) || llFSMask(1) != 0x1fff {
		t.Errorf("bits above 12 per version: %v, want %v", got, want)
	}
}

// "Network off" where the machine allows no network namespace rested on rules for plain TCP alone.
func TestNetworkOffWithoutNamespacesClosesEveryKind(t *testing.T) {
	c := sandboxProbe()
	if c.ABI < 4 || !c.Seccomp {
		t.Skip("needs Landlock 4 (Linux 6.7) and a seccomp filter for this processor")
	}
	c.UserNetNS = false
	withCaps(t, c)
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer udp.Close()
	got := make(chan string, 16)
	go func() {
		b := make([]byte, 64)
		for {
			n, _, err := udp.ReadFrom(b)
			if err != nil {
				return
			}
			got <- "udp " + string(b[:n])
		}
	}()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			got <- "tcp"
			conn.Close()
		}
	}()
	script := fmt.Sprintf(`
import socket
def attempt(name, f):
    try:
        f()
        print(name, "went out")
    except OSError as e:
        print(name, "closed")
def udp():
    socket.socket(socket.AF_INET, socket.SOCK_DGRAM).sendto(b"x", ("127.0.0.1", %d))
def other_stream():
    socket.socket(socket.AF_INET, socket.SOCK_STREAM, 262).connect(("127.0.0.1", %d))
def send_first():
    socket.socket(socket.AF_INET, socket.SOCK_STREAM).sendto(b"x", 0x20000000, ("127.0.0.1", %d))
def own():
    a, b = socket.socketpair(); a.send(b"x"); b.recv(1)
attempt("udp", udp); attempt("stream", other_stream); attempt("first", send_first)
own(); print("own sockets fine")`, udp.LocalAddr().(*net.UDPAddr).Port, ln.Addr().(*net.TCPAddr).Port, ln.Addr().(*net.TCPAddr).Port)
	for _, tc := range []struct{ mode, network string }{{Strict, ""}, {Basic, "deny"}} {
		spec := python(t, script)
		spec.Network = tc.network
		r, _ := runSandboxed(t, tc.mode, spec)
		if r.err != nil || !strings.Contains(r.stdout, "own sockets fine") || strings.Contains(r.stdout, "went out") {
			t.Errorf("%s %q: %+v", tc.mode, tc.network, r)
		}
		select {
		case what := <-got:
			t.Errorf("%s %q: something arrived outside: %s", tc.mode, tc.network, what)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func TestNetworkOffNeedsAFilterWithoutNamespaces(t *testing.T) {
	withCaps(t, sandboxCaps{ABI: 6, Seccomp: false})
	for _, tc := range []struct{ mode, network string }{{Strict, ""}, {Basic, "deny"}} {
		p := Build(Input{Mode: tc.mode, Dir: t.TempDir(), Argv: []string{"true"}, Network: tc.network})
		if err := Wrap(exec.Command("true"), p); err == nil {
			t.Errorf("%s %q: started without a way to close the network", tc.mode, tc.network)
		}
	}
	p := Build(Input{Mode: Basic, Dir: t.TempDir(), Argv: []string{"true"}})
	if err := Wrap(exec.Command("true"), p); err != nil {
		t.Errorf("basic with the network open: %v", err)
	}
}

func TestNetLockFilter(t *testing.T) {
	type lock struct {
		arch, compat                      uint32
		socket, sendto, sendmsg, sendmmsg uint32
		compatCalls                       []uint32
	}
	for name, l := range map[string]lock{
		"amd64": {0xC000003E, 0x40000003, 41, 44, 46, 307, []uint32{102, 345, 359, 369, 370, 425}},
		"arm64": {0xC00000B7, 0x40000028, 198, 206, 211, 269, []uint32{281, 290, 296, 374, 425}},
	} {
		prog := netLockProgramFor(l.arch, l.socket, l.sendto, l.sendmsg, l.sendmmsg, l.compat, l.compatCalls)
		const eacces, kill = 0x00050000 | 13, 0x80000000
		for _, tc := range []struct {
			what string
			arch uint32
			nr   uint32
			args []uint64
			want uint32
		}{
			{"unix socket", l.arch, l.socket, []uint64{1, 1, 0}, retAllow},
			{"netlink", l.arch, l.socket, []uint64{16, 3, 0}, retAllow},
			{"tcp", l.arch, l.socket, []uint64{2, 1 | 0x80000, 0}, retAllow},
			{"tcp6 named", l.arch, l.socket, []uint64{10, 1, 6}, retAllow},
			{"udp", l.arch, l.socket, []uint64{2, 2, 0}, eacces},
			{"raw", l.arch, l.socket, []uint64{2, 3, 1}, eacces},
			{"mptcp", l.arch, l.socket, []uint64{2, 1, 262}, eacces},
			{"packet", l.arch, l.socket, []uint64{17, 3, 0}, eacces},
			{"io_uring", l.arch, 425, nil, retEPERM},
			{"sendto", l.arch, l.sendto, []uint64{3, 0, 1, 0x4000}, retAllow},
			{"sendto that connects", l.arch, l.sendto, []uint64{3, 0, 1, 0x20000000}, retEPERM},
			{"sendmsg", l.arch, l.sendmsg, []uint64{3, 0, 0}, retAllow},
			{"sendmsg that connects", l.arch, l.sendmsg, []uint64{3, 0, 0x20004000}, retEPERM},
			{"sendmmsg that connects", l.arch, l.sendmmsg, []uint64{3, 0, 1, 0x20000000}, retEPERM},
			{"read", l.arch, 0, nil, retAllow},
			{"x32", l.arch, 0x40000000 | 41, []uint64{2, 2, 0}, retEPERM},
			{"32-bit read", l.compat, 3, nil, retAllow},
			{"32-bit socket", l.compat, l.compatCalls[0], []uint64{2, 2, 0}, retEPERM},
			{"32-bit io_uring", l.compat, 425, nil, retEPERM},
			{"32-bit send", l.compat, l.compatCalls[1], []uint64{3, 0, 1, 0x20000000}, retEPERM},
			{"another processor", 0xC00000F3, 0, nil, kill},
		} {
			if got := runFilter(t, prog, tc.arch, tc.nr, tc.args...); got != tc.want {
				t.Errorf("%s: %s: %#x, want %#x", name, tc.what, got, tc.want)
			}
		}
	}
}
