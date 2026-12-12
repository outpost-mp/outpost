//go:build linux

package sandbox

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// The network lock is the sandbox for model programs (llama-server and its kin). They need the
// GPU, big files and nothing from the network, so the lock touches only the network and leaves
// files, devices and the environment alone:
//
//	Landlock TCP rules (kernel 6.7+): the program may connect only to the listed ports
//	                                  (the pooling helpers); listening is not limited
//	seccomp socket filter:            no UDP, raw or packet sockets (so no DNS either), no io_uring
//
// Unlike Wrap it keeps cmd.Env and inherited files as they are: llama-server's key is in its
// environment, never on a command line.
const (
	netLockFlag  = "--netlock"
	netLockProbe = "--netlock-probe"

	llRuleNetPort = 2
	sysIoUringSet = 425 // io_uring_setup, the same number on amd64 and arm64
	afUnix        = 1
	afInet        = 2
	afInet6       = 10
	afNetlink     = 16
)

var (
	netLockOnce sync.Once
	netLockOK   bool
	netLockWhy  string
)

// NetLockAvailable reports whether this machine can lock a model program's network, and if not, why.
func NetLockAvailable() (bool, string) {
	netLockOnce.Do(func() {
		c := sandboxProbe()
		switch {
		case c.ABI < 4:
			netLockWhy = "Linux kernel older than 6.7 (no Landlock network rules)"
			return
		case !c.Seccomp || sysSocket == 0:
			netLockWhy = "no seccomp filter for this processor"
			return
		}
		exe, err := os.Executable()
		if err != nil {
			netLockWhy = "cannot find the node binary"
			return
		}
		out, err := exec.Command(strings.TrimSuffix(exe, " (deleted)"), "sandbox-child", netLockProbe).CombinedOutput()
		if err != nil {
			netLockWhy = "the kernel refused the rules: " + strings.TrimSpace(string(out))
			return
		}
		netLockOK = true
	})
	return netLockOK, netLockWhy
}

// WrapNetLock rewrites cmd so the program starts behind the network lock. connect lists the TCP
// ports it may still connect to. Call it after cmd.Path, Args, Env and ExtraFiles are set.
func WrapNetLock(cmd *exec.Cmd, connect []int) error {
	if ok, why := NetLockAvailable(); !ok {
		return unavailable("%s", why)
	}
	exe, err := os.Executable()
	if err != nil {
		return unavailable("cannot find the node binary: %v", err)
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	ports := make([]string, len(connect))
	for i, p := range connect {
		ports[i] = strconv.Itoa(p)
	}
	args := append([]string{exe, "sandbox-child", netLockFlag, strings.Join(ports, ","), cmd.Path}, cmd.Args[1:]...)
	cmd.Path, cmd.Args = exe, args
	return nil
}

// runNetLockChild is "sandbox-child --netlock <ports> <program> <args...>".
func runNetLockChild(args []string) {
	runtime.LockOSThread()
	die := func(code int, format string, a ...any) {
		fmt.Fprintf(os.Stderr, "outpost network lock: "+format+"\n", a...)
		os.Exit(code)
	}
	if len(args) < 2 {
		die(125, "missing program")
	}
	var ports []int
	for _, s := range strings.Split(args[0], ",") {
		if s == "" {
			continue
		}
		p, err := strconv.Atoi(s)
		if err != nil || p < 1 || p > 65535 {
			die(125, "bad port %q", s)
		}
		ports = append(ports, p)
	}
	if err := applyNetLock(ports); err != nil {
		die(125, "%v", err)
	}
	if err := syscall.Exec(args[1], args[1:], os.Environ()); err != nil {
		die(126, "%s: %v", args[1], err)
	}
}

// applyNetLock locks the calling thread (and what it execs). Root with CAP_SYS_ADMIN needs no
// no_new_privs; it is set only when the kernel asks for it, because it would also stop a setuid
// helper such as nvidia-modprobe that a GPU driver may run on first use.
func applyNetLock(connect []int) error {
	withNNP := func(f func() syscall.Errno) syscall.Errno {
		e := f()
		if e == syscall.EPERM || e == syscall.EACCES {
			if _, _, e2 := syscall.Syscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e2 != 0 {
				return e2
			}
			e = f()
		}
		return e
	}
	// Landlock: handle TCP connect only.
	var attr [16]byte
	binary.NativeEndian.PutUint64(attr[8:], llNetConnectTP)
	fd, _, e := syscall.Syscall(sysLandlockCreate, uintptr(unsafe.Pointer(&attr[0])), 16, 0)
	if e != 0 {
		return fmt.Errorf("landlock: %v", e)
	}
	rs := int(fd)
	defer syscall.Close(rs)
	for _, p := range connect {
		var r [16]byte
		binary.NativeEndian.PutUint64(r[0:], llNetConnectTP)
		binary.NativeEndian.PutUint64(r[8:], uint64(p))
		if _, _, e := syscall.Syscall6(sysLandlockAdd, uintptr(rs), llRuleNetPort, uintptr(unsafe.Pointer(&r[0])), 0, 0, 0); e != 0 {
			return fmt.Errorf("landlock: allow port %d: %v", p, e)
		}
	}
	if e := withNNP(func() syscall.Errno {
		_, _, e := syscall.Syscall(sysLandlockRest, uintptr(rs), 0, 0)
		return e
	}); e != 0 {
		return fmt.Errorf("landlock: %v", e)
	}
	prog := netLockProgram(seccompArch, sysSocket)
	fprog := struct {
		n   uint16
		_   [6]byte
		ptr *sockFilter
	}{uint16(len(prog)), [6]byte{}, &prog[0]}
	if e := withNNP(func() syscall.Errno {
		_, _, e := syscall.Syscall(syscall.SYS_PRCTL, prSetSeccomp, 2, uintptr(unsafe.Pointer(&fprog)))
		return e
	}); e != 0 {
		return fmt.Errorf("seccomp: %v", e)
	}
	runtime.KeepAlive(prog)
	return nil
}

// netLockProgram is the seccomp filter: socket() only for unix, netlink and TCP sockets, and no
// io_uring (which can make sockets without the socket call). Everything else is allowed.
func netLockProgram(arch, sockNr uint32) []sockFilter {
	const (
		ldAbs   = 0x20 // BPF_LD|BPF_W|BPF_ABS
		jeq     = 0x15 // BPF_JMP|BPF_JEQ|BPF_K
		and     = 0x54 // BPF_ALU|BPF_AND|BPF_K
		ret     = 0x06
		allow   = 0x7fff0000
		killPrc = 0x80000000
		eperm   = 0x00050000 | 1
		eacces  = 0x00050000 | 13
	)
	return []sockFilter{
		{ldAbs, 0, 0, 4}, // 0: architecture
		{jeq, 1, 0, arch},
		{ret, 0, 0, killPrc},
		{ldAbs, 0, 0, 0}, // 3: syscall number
		{jeq, 0, 1, sysIoUringSet},
		{ret, 0, 0, eperm},
		{jeq, 1, 0, sockNr}, // 6
		{ret, 0, 0, allow},
		{ldAbs, 0, 0, 16},      // 8: socket(domain, ...)
		{jeq, 6, 0, afUnix},    // 9  -> 16 allow
		{jeq, 5, 0, afNetlink}, // 10 -> 16 allow
		{jeq, 1, 0, afInet},    // 11 -> 13
		{jeq, 0, 4, afInet6},   // 12: else -> 17 deny
		{ldAbs, 0, 0, 24},      // 13: socket(.., type, ..)
		{and, 0, 0, 0xf},       // 14: drop SOCK_NONBLOCK and SOCK_CLOEXEC
		{jeq, 0, 1, 1},         // 15: SOCK_STREAM, else -> 17 deny
		{ret, 0, 0, allow},     // 16
		{ret, 0, 0, eacces},    // 17
	}
}
