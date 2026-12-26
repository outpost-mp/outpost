//go:build linux

package sandbox

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// The network lock is the sandbox for model programs (llama-server and its kin). They need the
// GPU, big files and nothing from the network, so the lock touches only the network and leaves
// files, devices and the environment alone:
//
//	Landlock TCP rules (kernel 6.7+): the program may connect only to the listed ports
//	                                  (the pooling helpers); listening is not limited
//	seccomp socket filter:            only unix, netlink and plain TCP sockets: no UDP, raw or packet
//	                                  sockets (so no DNS either), no MPTCP, SCTP or SMC, no io_uring
//
// It is a guard against programs that report or fetch on their own, not a jail: the program keeps
// its user's file access and may listen, and Landlock's rules go by port, not by address.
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
	netLockMu   sync.Mutex
	netLockDone bool      // the answer below is the machine's and is kept
	netLockNext time.Time // the probe ran into its time limit: asked again from then on
	netLockOK   bool
	netLockWhy  string
)

var errNoBinary = errors.New("cannot find the node binary")

// runNetLockProbe starts the helper that tries the rules on itself. unanswered: see noAnswer. A variable for the tests.
var runNetLockProbe = func() (out string, err error, timedOut bool) {
	exe, err := os.Executable()
	if err != nil {
		return "", errNoBinary, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, strings.TrimSuffix(exe, " (deleted)"), "sandbox-child", netLockProbe)
	cmd.WaitDelay = time.Second
	b, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(b)), err, noAnswer(ctx, err)
}

// NetLockAvailable reports whether this machine can lock a model program's network, and if not, why.
// Like sandboxProbe it keeps the machine's answer, but not "no answer": that one stands for a minute and the
// next call after it asks again, so a busy start does not leave the lock off for good.
func NetLockAvailable() (bool, string) {
	netLockMu.Lock()
	defer netLockMu.Unlock()
	if netLockDone || time.Now().Before(netLockNext) {
		return netLockOK, netLockWhy
	}
	c := sandboxProbe()
	switch {
	case c.ABI < 4:
		netLockDone, netLockWhy = true, "needs Linux kernel 6.7 or newer"
		return false, netLockWhy
	case !c.Seccomp || sysSocket == 0:
		netLockDone, netLockWhy = true, "no seccomp filter for this processor"
		return false, netLockWhy
	}
	out, err, late := runNetLockProbe()
	switch {
	case late:
		netLockOK, netLockWhy = false, "this machine was too busy to try the rules when the node asked; the node asks again when it next needs the lock"
		netLockNext = time.Now().Add(probeAgain)
	case err == errNoBinary:
		netLockDone, netLockOK, netLockWhy = true, false, err.Error()
	case err != nil:
		netLockDone, netLockOK, netLockWhy = true, false, "the kernel refused the rules: "+out
	default:
		netLockDone, netLockOK, netLockWhy = true, true, ""
	}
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
	prog := netLockProgram()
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

// netLockProgram is the seccomp filter: socket() only for unix, netlink and TCP sockets, no io_uring
// (which can make sockets without the socket call), and no send that connects on its own (TCP fast
// open: Landlock's connect rule did not see it on every kernel). Everything else is allowed. A 32-bit
// program gets no sockets at all, of any kind; a program for yet another processor type is ended.
func netLockProgram() []sockFilter {
	return netLockProgramFor(seccompArch, sysSocket, sysSendto, sysSendmsg, sysSendmmsg, compatArch, compatSocketCalls)
}

func netLockProgramFor(arch, sockNr, sendto, sendmsg, sendmmsg, compat uint32, compatCalls []uint32) []sockFilter {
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
	const (
		jset        = 0x45       // BPF_JMP|BPF_JSET|BPF_K
		x32Bit      = 0x40000000 // amd64's x32 calls report the same architecture with this bit in the number
		msgFastOpen = 0x20000000
	)
	var other []sockFilter // 32-bit programs
	if compat != 0 {
		other = []sockFilter{{ldAbs, 0, 0, 0}}
		for _, nr := range compatCalls {
			other = append(other, sockFilter{jeq, 0, 1, nr}, sockFilter{ret, 0, 0, eperm})
		}
		other = append(other, sockFilter{ret, 0, 0, allow})
	}
	prog := []sockFilter{{ldAbs, 0, 0, 4}} // architecture
	if compat != 0 {
		prog = append(prog, sockFilter{jeq, uint8(2 + len(other)), 0, arch}, sockFilter{jeq, 1, 0, compat}, sockFilter{ret, 0, 0, killPrc})
		prog = append(prog, other...)
	} else {
		prog = append(prog, sockFilter{jeq, 1, 0, arch}, sockFilter{ret, 0, 0, killPrc})
	}
	prog = append(prog,
		sockFilter{ldAbs, 0, 0, 0},           // syscall number
		sockFilter{jset, 0, 1, x32Bit},       // an x32 call would slip past the numbers below
		sockFilter{ret, 0, 0, eperm},         //
		sockFilter{jeq, 0, 1, sysIoUringSet}, //
		sockFilter{ret, 0, 0, eperm},         //
	)
	for _, send := range []struct {
		nr   uint32
		flag uint32 // where the flags are
	}{{sendto, 16 + 8*3}, {sendmsg, 16 + 8*2}, {sendmmsg, 16 + 8*3}} {
		prog = append(prog,
			sockFilter{jeq, 0, 4, send.nr},
			sockFilter{ldAbs, 0, 0, send.flag},
			sockFilter{jset, 0, 1, msgFastOpen},
			sockFilter{ret, 0, 0, eperm},
			sockFilter{ret, 0, 0, allow})
	}
	return append(prog,
		sockFilter{jeq, 1, 0, sockNr},    // 0
		sockFilter{ret, 0, 0, allow},     // 1
		sockFilter{ldAbs, 0, 0, 16},      // 2: socket(domain, ...)
		sockFilter{jeq, 9, 0, afUnix},    // 3 -> 13 allow
		sockFilter{jeq, 8, 0, afNetlink}, // 4 -> 13 allow
		sockFilter{jeq, 1, 0, afInet},    // 5 -> 7
		sockFilter{jeq, 0, 7, afInet6},   // 6: else -> 14 deny
		sockFilter{ldAbs, 0, 0, 24},      // 7: socket(.., type, ..)
		sockFilter{and, 0, 0, 0xf},       // 8: drop SOCK_NONBLOCK and SOCK_CLOEXEC
		sockFilter{jeq, 0, 4, 1},         // 9: SOCK_STREAM, else -> 14 deny
		sockFilter{ldAbs, 0, 0, 32},      // 10: socket(.., .., protocol): plain TCP only. Landlock's rules do not
		sockFilter{jeq, 1, 0, 0},         // 11: cover MPTCP (262), SCTP (132) or SMC (256) stream sockets. 0 -> 13 allow
		sockFilter{jeq, 0, 1, 6},         // 12: IPPROTO_TCP -> 13 allow, else -> 14 deny
		sockFilter{ret, 0, 0, allow},     // 13
		sockFilter{ret, 0, 0, eacces},    // 14
	)
}
