//go:build linux

package sandbox

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Linux sandbox: the node re-runs its own binary as "sandbox-child", with the policy in an open file (policy_linux.go).
// That process locks itself in and then execs the command, because Go cannot run
// code between fork and exec. A watcher in between ends what the command leaves running
// (watch_linux.go). Layers (see sandboxCaps):
//
//	landlock  filesystem confinement (kernel 5.13+), no root needed; from ABI 6 also no signals to
//	          processes outside the sandbox
//	root      a private file tree with only the policy's folders, through a user and mount namespace,
//	          so the node account's unix sockets are out of reach (root_linux.go)
//	netns     an empty network namespace through a user namespace (strict, network off)
//	llnet     Landlock TCP rules (kernel 6.7+) and the socket filter of netlock_linux.go, used when user
//	          namespaces are not allowed
//	seccomp   deny list for ptrace, mount, bpf, kernel modules, keyrings and the like (strict)
//	readonly  in the private tree, the folders a command may only read are read-only mounts
//	modebits  no setuid or setgid bit on files or folders (modebits_linux.go), in every mode
//	caps      all capabilities dropped, no_new_privs set
//	rlimit    file size and core dump limits
const (
	sysLandlockCreate = 444
	sysLandlockAdd    = 445
	sysLandlockRest   = 446

	llCreateVersion = 1 << 0

	llFSExecute    = 1 << 0
	llFSWriteFile  = 1 << 1
	llFSReadFile   = 1 << 2
	llFSReadDir    = 1 << 3
	llFSRefer      = 1 << 13
	llFSTruncate   = 1 << 14
	llFSIoctlDev   = 1 << 15
	llFSUnix       = 1 << 16 // connect to a unix socket made outside the sandbox
	llNetBindTCP   = 1 << 0
	llNetConnectTP = 1 << 1
	llScopeUnix    = 1 << 0 // no abstract unix sockets made outside the sandbox
	llScopeSignal  = 1 << 1 // no signals to processes outside the sandbox

	prSetNoNewPrivs = 38
	prCapBsetDrop   = 24
	prCapAmbient    = 47
	prSetSeccomp    = 22
	rlimitNproc     = 6
)

type sandboxCaps struct {
	ABI       int  // Landlock ABI version, 0 = none
	UserNetNS bool // an unprivileged user + network namespace can be created
	Root      bool // a private file tree can be built in a user + mount namespace
	Seccomp   bool
}

var (
	capsMu   sync.Mutex
	capsVal  sandboxCaps
	capsDone [2]bool   // the answer of each probe (network namespace, private file tree) is the machine's and is kept
	capsNext time.Time // a probe got no answer: capsVal is what is known so far, asked again from then on
)

// probeLimit bounds the helper processes that the probes start. They finish in milliseconds; the
// limit is there so that a probe that never returns cannot hold a node's first job, or its start.
const probeLimit = 10 * time.Second

// probeAgain is how long "no answer" stands before the machine is asked again.
const probeAgain = time.Minute

// noAnswer says whether a probe helper failed for a reason that says the machine was too busy, and nothing about
// what it can do: ended at its time limit, not started for lack of memory, processes, open files or namespaces (ENOSPC is
// the limit on those, which other programs may have used up), or killed (the kernel's answer to a machine that is out of
// memory). A helper that ran into one of these itself says so with the exit code probeBusy.
func noAnswer(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ENOSPC) && namespacesOff() {
		return false
	}
	if ctx.Err() != nil || shortOf(err) {
		return true
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ee.ExitCode() == probeBusy {
			return true
		}
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() && ws.Signal() == syscall.SIGKILL {
			return true
		}
	}
	return false
}

// namespacesOff says whether the machine's owner allows no user namespaces, which a program gets the same error for as
// when all of them are in use. A variable for the tests.
var namespacesOff = func() bool {
	b, err := os.ReadFile("/proc/sys/user/max_user_namespaces")
	return err == nil && strings.TrimSpace(string(b)) == "0"
}

// shortOf says whether err is about something that the machine has too little of right now.
func shortOf(err error) bool {
	return slices.ContainsFunc([]syscall.Errno{syscall.ENOMEM, syscall.EAGAIN, syscall.EMFILE, syscall.ENFILE, syscall.ENOSPC},
		func(e syscall.Errno) bool { return errors.Is(err, e) })
}

// probeBusy is the exit code of a probe helper that failed for want of memory and the like.
const probeBusy = 75

// endProbe ends a probe helper with what it found.
func endProbe(err error) {
	switch {
	case err == nil:
		os.Exit(0)
	case shortOf(err):
		os.Exit(probeBusy)
	}
	os.Exit(1)
}

// runProbe starts one probe helper. unanswered: see noAnswer. A variable for the tests.
var runProbe = func(arg string, ns uintptr) (ok, unanswered bool) {
	args := []string{"sandbox-child", arg}
	if arg == "--probe-root" {
		args = append(args, mountNSMark())
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, selfExe, args...) // this very program, as in Wrap: the helper must know the mark
	cmd.WaitDelay = time.Second
	setNS(cmd, ns)
	err := cmd.Run()
	return err == nil, noAnswer(ctx, err)
}

// sandboxProbe asks once what this machine can do and keeps the answer. A probe that got no answer is not
// kept: a node that started on a machine too busy to answer in ten seconds (out of memory, a model loading)
// used to run every command without the layers it had not seen, and model programs without the network
// lock, until it was restarted. That probe counts as "no" for a minute, then it alone is asked again.
// Commands run meanwhile, as they do on a machine that has no such layer: refusing them would fail the work of a busy
// node, Landlock holds the files, strict mode refuses when it can close the network in no way, and the fixer's note says
// nothing of what is missing.
func sandboxProbe() sandboxCaps {
	capsMu.Lock()
	defer capsMu.Unlock()
	if (capsDone[0] && capsDone[1]) || time.Now().Before(capsNext) {
		return capsVal
	}
	capsVal.ABI = landlockABI()
	capsVal.Seccomp = seccompArch != 0
	if !capsDone[0] {
		ok, unanswered := runProbe("--probe", syscall.CLONE_NEWNET)
		capsVal.UserNetNS, capsDone[0] = ok, !unanswered
	}
	if !capsDone[1] {
		ok, unanswered := runProbe("--probe-root", syscall.CLONE_NEWNS)
		capsVal.Root, capsDone[1] = ok, !unanswered
	}
	if !capsDone[0] || !capsDone[1] {
		capsNext = time.Now().Add(probeAgain)
	}
	return capsVal
}

// landlockABI asks the kernel for its Landlock version, 0 when it has none. It is one system call
// and starts nothing, so the sandbox child may use it: the child must not run sandboxProbe, whose
// helper process would be started (and waited for) inside every sandboxed command.
func landlockABI() int {
	abi, _, e := syscall.Syscall(sysLandlockCreate, 0, 0, llCreateVersion)
	if e != 0 {
		return 0
	}
	return int(abi)
}

// Capabilities the child needs in its own user namespace to set the sandbox up (dropCaps ends them).
const (
	capSetPCap  = 8  // empty the bounding set
	capNetAdmin = 12 // bring loopback up
	capSysAdmin = 21 // mount
)

// setNS starts cmd in the given new namespaces, inside a new user namespace. The command keeps the
// node's own user id there: shown as root, tar would try to change file owners and programs such as
// PostgreSQL would refuse to start.
func setNS(cmd *exec.Cmd, ns uintptr) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	a := cmd.SysProcAttr
	a.Cloneflags |= syscall.CLONE_NEWUSER | ns
	a.UidMappings = []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}}
	a.GidMappings = []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}}
	a.GidMappingsEnableSetgroups = false
	a.AmbientCaps = []uintptr{capSetPCap, capNetAdmin, capSysAdmin} // an id other than 0 loses the rest at exec
}

// Layers lists what a job in the given mode gets on this machine.
func Layers(mode string) []string {
	if mode == Off {
		return nil
	}
	c := sandboxProbe()
	l := []string{"env", "caps", "rlimit"}
	if c.ABI > 0 {
		l = append(l, fmt.Sprintf("landlock-v%d", c.ABI))
	}
	if c.Root || c.ABI >= 9 {
		l = append(l, "sockets")
	}
	if c.Root {
		l = append(l, "readonly") // read-only folders are read-only mounts (not with OUTPOST_SANDBOX_EXTRA_RO=/)
	}
	if c.ABI >= 6 {
		l = append(l, "signals")
	}
	if mode == Strict {
		if c.UserNetNS {
			l = append(l, "netns")
		} else if c.ABI >= 4 && c.Seccomp && sysSocket != 0 {
			l = append(l, "tcp-rules")
		}
		if c.Seccomp {
			l = append(l, "seccomp")
		}
	}
	return l
}

// Wrap rewrites cmd so it starts the sandbox child with the policy. The
// returned note says what was enforced.
func Wrap(cmd *exec.Cmd, p *Policy) error {
	if len(cmd.ExtraFiles) > 0 {
		return unavailable("a sandboxed command cannot be given open files")
	}
	c := sandboxProbe()
	p.Landlock = c.ABI > 0
	if p.Mode == Strict && !p.Landlock {
		return unavailable("strict sandbox needs Landlock (Linux 5.13 or newer); this node's kernel has none. Set the node's sandbox to basic or off")
	}
	if p.Mode == Strict || !p.Net {
		// Strict mode always has a layer that closes the network; a basic-mode command that was told "deny" needs one too.
		if !p.Net {
			switch {
			case c.UserNetNS:
				p.NetNS = true
			case c.ABI >= 4 && c.Seccomp && sysSocket != 0:
				// Landlock's rules close plain TCP; the socket filter closes the rest (UDP, other stream kinds).
				p.LLNet = true
			case p.Mode == Strict:
				return unavailable("strict sandbox cannot turn the network off here (user namespaces are blocked and the kernel is older than 6.7). Set the node's sandbox to basic or off")
			default:
				return unavailable("this node cannot turn the network off for this command (user namespaces are blocked and the kernel is older than 6.7)")
			}
		}
		if p.Mode == Strict {
			p.Seccomp = c.Seccomp
		}
	}
	p.RO = append(p.RO, systemROFound()...)
	p.Root = c.Root && !showsWholeSystem(p)
	if p.Root {
		p.OuterMounts = mountNSMark()
		p.RW = append(p.RW, "/dev/pts") // its own (see devices); the machine's holds this account's open terminals
	} else {
		linkTmp(p, "/tmp")
	}
	p.NoSockets = hidesSockets(c.ABI, p)
	if os.Getuid() == 0 && !slices.ContainsFunc(p.Env, func(kv string) bool { return strings.HasPrefix(kv, "TAR_OPTIONS=") }) {
		// As root, tar gives each file its owner back, which the sandbox refuses: every "tar xzf" ended with an error.
		p.Env = append(slices.Clip(p.Env), "TAR_OPTIONS=--no-same-owner --no-same-permissions")
	}
	f, err := policyFile(p)
	if err != nil {
		p.unlinkTmp()
		return unavailable("cannot hand the command to the sandbox: %v", err)
	}
	cmd.ExtraFiles = []*os.File{f}                                                // policyFD
	cmd.Path, cmd.Args = selfExe, []string{"outpost", "sandbox-child", watchFlag} // the watcher makes the namespaces
	cmd.Env = []string{}
	return nil
}

// hidesSockets says whether the command can reach no unix socket made outside the sandbox. Those with a path take the
// private file tree or Landlock 9, abstract ones a network namespace or Landlock 6.
func hidesSockets(abi int, p *Policy) bool {
	return (p.Root || abi >= 9) && (p.NetNS || abi >= 6)
}

// selfExe is this very program, also right after an update replaced its file: the watcher and the child must be of the
// version that wrote the policy.
const selfExe = "/proc/self/exe"

// Attach runs after the command started. The watcher has the policy now, and ends what the command leaves behind.
func Attach(cmd *exec.Cmd, mode string, ramBytes uint64) func(stopped bool) {
	for _, f := range cmd.ExtraFiles {
		if f.Name() == policyName {
			f.Close()
		}
	}
	return func(bool) {}
}

func PlatformMode(mode string) string { return mode }

// RunChild is the hidden "sandbox-child" mode: lock this process in, then exec.
func RunChild(args []string) {
	if len(args) > 0 && args[0] == "--probe" {
		// Some distros (Ubuntu 24.04) let the namespace be created but strip its capabilities.
		// Bringing loopback up proves they are there.
		endProbe(loopbackUp())
	}
	if len(args) > 0 && args[0] == "--probe-root" {
		runtime.LockOSThread()
		outer := ""
		if len(args) > 1 {
			outer = args[1]
		}
		err := probeRoot(outer)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		endProbe(err)
	}
	if len(args) > 0 && args[0] == netLockProbe {
		runtime.LockOSThread()
		err := applyNetLock(nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		endProbe(err)
	}
	if len(args) == 1 && strings.HasPrefix(args[0], "--sealed-") {
		runSealed(args[0])
	}
	if len(args) > 0 && args[0] == netLockFlag {
		runNetLockChild(args[1:])
		return
	}
	if len(args) > 0 && args[0] == watchFlag {
		runWatcher(args[1:])
		return
	}
	runtime.LockOSThread() // Landlock and seccomp apply per thread; exec from this one
	die := func(code int, format string, a ...any) {
		fmt.Fprintf(os.Stderr, "outpost sandbox: "+format+"\n", a...)
		os.Exit(code)
	}
	if len(args) != 0 {
		die(125, "missing policy")
	}
	p, f, err := takePolicy()
	if err != nil {
		die(125, "%v", err)
	}
	f.Close() // nothing of it is left for the command
	if p.NetNS {
		if err := loopbackUp(); err != nil {
			die(125, "network namespace: %v", err)
		}
	}
	// A link in the place of the temporary folder would open whatever it points to. No command can put one there, as the
	// folder above is closed to them; checked all the same.
	if st, err := os.Lstat(p.Tmp); err == nil && !st.IsDir() {
		die(125, "%s is not a folder", p.Tmp)
	}
	// Not the paths that the node's owner added: a disk that is not mounted would become a folder on the system disk, and a
	// missing device or socket a folder too.
	for _, d := range p.Own {
		if d != "" {
			_ = os.MkdirAll(d, 0o700)
		}
	}
	if p.Root {
		skipped, err := enterPrivateRoot(p)
		if err != nil {
			die(125, "private file tree: %v", err)
		}
		for _, e := range skipped {
			fmt.Fprintf(os.Stderr, "outpost sandbox: not available to this command: %v\n", e)
		}
	}
	dropCaps()
	path, err := lookPathIn(p.Argv[0], envValue(p.Env, "PATH"), p.Dir)
	if err != nil {
		die(127, "%s: command not found", p.Argv[0])
	}
	setLimit(syscall.RLIMIT_CORE, 0)
	if p.FSize > 0 {
		setLimit(syscall.RLIMIT_FSIZE, uint64(p.FSize))
	}
	if os.Getuid() != 0 {
		setLimit(rlimitNproc, 8192)
	}
	if _, _, e := syscall.Syscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e != 0 {
		die(125, "no_new_privs: %v", e)
	}
	if p.Landlock {
		if err := applyLandlock(p); err != nil {
			die(125, "landlock: %v", err)
		}
	}
	// Basic mode never needed seccomp filters: on a kernel built without them it goes on as before.
	if err := applyModeBits(); err != nil && (p.Mode == Strict || !(errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOSYS))) {
		die(125, "seccomp: %v", err)
	}
	if p.LLNet {
		if sysSocket == 0 {
			die(125, "network off: no socket filter for this processor")
		}
		if err := installFilter(netLockProgram()); err != nil {
			die(125, "network off: %v", err)
		}
	}
	if p.Seccomp {
		if err := applySeccomp(); err != nil {
			die(125, "seccomp: %v", err)
		}
	}
	if err := syscall.Exec(path, p.Argv, p.Env); err != nil {
		die(126, "%s: %v", p.Argv[0], err)
	}
}

func envValue(env []string, k string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], k+"="); ok {
			return v
		}
	}
	return ""
}

func lookPathIn(file, pathVar, dir string) (string, error) {
	if strings.Contains(file, "/") {
		if !filepath.IsAbs(file) {
			file = filepath.Join(dir, file)
		}
		if st, err := os.Stat(file); err == nil && !st.IsDir() {
			return file, nil
		}
		return "", os.ErrNotExist
	}
	for _, d := range filepath.SplitList(pathVar) {
		f := filepath.Join(d, file)
		if st, err := os.Stat(f); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return f, nil
		}
	}
	return "", os.ErrNotExist
}

func setLimit(res int, v uint64) {
	_ = syscall.Setrlimit(res, &syscall.Rlimit{Cur: v, Max: v})
}

// loopbackUp brings "lo" up inside a fresh network namespace so localhost works.
func loopbackUp() error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var ifr struct {
		name  [16]byte
		flags uint16
		_     [22]byte
	}
	copy(ifr.name[:], "lo")
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCGIFFLAGS, uintptr(unsafe.Pointer(&ifr))); e != 0 {
		return e
	}
	ifr.flags |= syscall.IFF_UP
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCSIFFLAGS, uintptr(unsafe.Pointer(&ifr))); e != 0 {
		return e
	}
	return nil
}

// dropCaps removes every capability, including from the bounding set, so even
// uid 0 has no special rights after the exec.
func dropCaps() {
	for c := 0; c < 64; c++ {
		if _, _, e := syscall.Syscall(syscall.SYS_PRCTL, prCapBsetDrop, uintptr(c), 0); e == syscall.EINVAL {
			break
		}
	}
	syscall.Syscall6(syscall.SYS_PRCTL, prCapAmbient, 4, 0, 0, 0, 0) // clear all ambient
	hdr := struct {
		version uint32
		pid     int32
	}{0x20080522, 0}
	var data [2]struct{ eff, perm, inh uint32 }
	syscall.Syscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0)
}

// ---- Landlock ----

func llFSMask(abi int) uint64 {
	m := uint64(1<<13 - 1) // ABI 1: bits 0 to 12
	if abi >= 2 {
		m |= llFSRefer
	}
	if abi >= 3 {
		m |= llFSTruncate
	}
	if abi >= 5 {
		m |= llFSIoctlDev
	}
	if abi >= 9 {
		m |= llFSUnix
	}
	return m
}

func applyLandlock(p *Policy) error {
	abi := landlockABI()
	if abi < 1 {
		return fmt.Errorf("not supported")
	}
	handled := llFSMask(abi)
	var attr [24]byte
	size := uintptr(8)
	binary.NativeEndian.PutUint64(attr[0:], handled)
	if p.LLNet && abi >= 4 {
		binary.NativeEndian.PutUint64(attr[8:], llNetBindTCP|llNetConnectTP)
		size = 16
	}
	if abi >= 6 {
		binary.NativeEndian.PutUint64(attr[16:], llScopeUnix|llScopeSignal)
		size = 24
	}
	fd, _, e := syscall.Syscall(sysLandlockCreate, uintptr(unsafe.Pointer(&attr[0])), size, 0)
	if e != 0 {
		return e
	}
	rs := int(fd)
	defer syscall.Close(rs)

	ro := uint64(llFSExecute|llFSReadFile|llFSReadDir) & handled
	rw := handled
	fileBits := uint64(llFSExecute|llFSWriteFile|llFSReadFile|llFSTruncate|llFSIoctlDev|llFSUnix) & handled
	add := func(path string, access uint64) error {
		st, err := os.Stat(path)
		if err != nil {
			return nil // folder not on this machine
		}
		if !st.IsDir() {
			access &= fileBits
		}
		pfd, err := syscall.Open(path, 0x200000|syscall.O_CLOEXEC, 0) // O_PATH
		if err != nil {
			return nil
		}
		defer syscall.Close(pfd)
		var r [12]byte
		binary.NativeEndian.PutUint64(r[0:], access)
		binary.NativeEndian.PutUint32(r[8:], uint32(pfd))
		if _, _, e := syscall.Syscall6(sysLandlockAdd, uintptr(rs), 1, uintptr(unsafe.Pointer(&r[0])), 0, 0, 0); e != 0 {
			return fmt.Errorf("allow %s: %v", path, e)
		}
		return nil
	}
	for _, d := range p.RO {
		if d == "" {
			continue
		}
		if err := add(d, ro); err != nil {
			return err
		}
	}
	for _, d := range p.RW {
		if d == "" {
			continue
		}
		if err := add(d, rw); err != nil {
			return err
		}
	}
	if p.Net && handled&llFSUnix != 0 {
		for _, s := range resolverSockets {
			if err := add(s, llFSUnix); err != nil {
				return err
			}
		}
	}
	if _, _, e := syscall.Syscall(sysLandlockRest, uintptr(rs), 0, 0); e != 0 {
		return e
	}
	return nil
}

// ---- seccomp ----

type sockFilter struct {
	Code uint16
	Jt   uint8
	Jf   uint8
	K    uint32
}

// seccompProgram: wrong architecture is killed, a listed syscall fails with
// EPERM, everything else is allowed.
func seccompProgram(arch uint32, deny []uint32) []sockFilter {
	const (
		ldAbs   = 0x20 // BPF_LD|BPF_W|BPF_ABS
		jeq     = 0x15 // BPF_JMP|BPF_JEQ|BPF_K
		ret     = 0x06
		allow   = 0x7fff0000
		killPrc = 0x80000000
		eperm   = 0x00050000 | 1
		jset    = 0x45       // BPF_JMP|BPF_JSET|BPF_K
		x32Bit  = 0x40000000 // as in the network lock's program: an x32 call would slip past the numbers below
	)
	prog := []sockFilter{
		{ldAbs, 0, 0, 4}, // arch
		{jeq, 1, 0, arch},
		{ret, 0, 0, killPrc},
		{ldAbs, 0, 0, 0}, // syscall number
		{jset, 0, 1, x32Bit},
		{ret, 0, 0, eperm},
	}
	n := len(deny)
	for i, nr := range deny {
		prog = append(prog, sockFilter{jeq, uint8(n - i), 0, nr})
	}
	return append(prog, sockFilter{ret, 0, 0, allow}, sockFilter{ret, 0, 0, eperm})
}

func applySeccomp() error {
	if seccompArch == 0 {
		return nil
	}
	return installFilter(seccompProgram(seccompArch, seccompDeny))
}

// installFilter puts a seccomp program on this thread. no_new_privs must be set.
func installFilter(prog []sockFilter) error {
	fprog := struct {
		n   uint16
		_   [6]byte
		ptr *sockFilter
	}{uint16(len(prog)), [6]byte{}, &prog[0]}
	if _, _, e := syscall.Syscall(syscall.SYS_PRCTL, prSetSeccomp, 2, uintptr(unsafe.Pointer(&fprog))); e != 0 {
		return e
	}
	runtime.KeepAlive(prog)
	return nil
}
