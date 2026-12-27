//go:build linux && (amd64 || arm64)

package sandbox

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// How a sealed space starts. Outpost runs its own binary three times over, as with the command sandbox:
//
//  1. sealed-setup: started in new user, network, mount, PID, IPC and host name spaces, inside the run's
//     cgroup. It opens the listeners and hands them to the node, builds the file tree, drops every
//     capability and becomes:
//  2. sealed-init: process 1 of the space. It starts 3, then holds nothing and does nothing but wait. When
//     it ends, the kernel ends everything in the space; it ends when 3 does, or when the node goes away.
//  3. sealed-run: reads what to run, locks itself in with Landlock and the filter, and execs the program.
//
// The program's environment can hold a secret. It travels in its own pipe that only 3 reads.

const (
	sealedSetup = "--sealed-setup"
	sealedInit  = "--sealed-init"
	sealedRun   = "--sealed-run"

	// descriptors of 1 and 2, after stdin, stdout and stderr
	fdStatus  = 3 // text of what went wrong; closed without any once the program runs
	fdLife    = 4 // its other end closes when the node goes away
	fdProgram = 5 // sealedProgram for 3
	fdLayout  = 6 // sealedLayout for 1
	fdSockets = 7 // listeners go out here

	// descriptors of 3
	fdRunProgram = 4

	sealedStart = 20 * time.Second
	minLandlock = 3
)

// sealedLayout is the part of the spec that process 1 needs. It holds no secret.
type sealedLayout struct {
	App, Runtime, Out string
	Exits             []SealedExit
	Scratch           int64
	Hosts             string
}

// sealedCommand is the part for the program itself. No Argv: check the walls instead (TrySealed).
type sealedCommand struct {
	Argv, Env []string
	Dir       string
	Files     int64
	Writable  []string
}

// sealedAddrs gives each listed name its own address inside, 11.11.0.x. The space has no way out, so these reach
// only its own listeners. They look like public addresses because many programs refuse to fetch from a name
// that has a loopback or private one; that check is made on the real address, by internal/gate.
func sealedAddrs(exits []SealedExit) (map[string]netip.Addr, error) {
	if len(exits) > 64 {
		return nil, errors.New("too many sites")
	}
	m := map[string]netip.Addr{}
	next := netip.AddrFrom4([4]byte{11, 11, 0, 0})
	for _, e := range exits {
		switch {
		case e.Port == 0:
			return nil, errors.New("a site without a port")
		case e.Name == "":
			if a := e.Addr; !a.IsValid() || a.Zone() != "" || a.Is4In6() || a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() {
				return nil, fmt.Errorf("%s cannot be a site", a)
			}
		case e.Name != strings.ToLower(e.Name) || strings.Trim(e.Name, "abcdefghijklmnopqrstuvwxyz0123456789-_.") != "" || len(e.Name) > 253 || e.Name == "localhost":
			return nil, fmt.Errorf("%q cannot be a site", e.Name)
		default:
			if _, ok := m[e.Name]; !ok {
				for next = next.Next(); slices.ContainsFunc(exits, func(o SealedExit) bool { return o.Addr == next }); {
					next = next.Next()
				}
				m[e.Name] = next
			}
		}
	}
	return m, nil
}

// StartSealed starts a program in a sealed space. An error means that nothing is running.
func StartSealed(s *SealedSpec) (*SealedProc, error) {
	if os.Getuid() == 0 {
		return nil, errors.New("Outpost runs as root on this machine; programs are only sealed off when it runs as a normal user")
	}
	if s.Group == nil || s.Scratch <= 0 || s.Files <= 0 {
		return nil, errors.New("a sealed program needs limits")
	}
	return startSealed(s)
}

// StartUnlimited is StartSealed without a control group and also as root, for tests and the e2e build only:
// a build box has no delegated groups. TestSealedAlwaysLimited in cmd/outpost checks that nothing else uses it.
func StartUnlimited(s *SealedSpec) (*SealedProc, error) {
	s.Group = nil
	return startSealed(s)
}

func startSealed(s *SealedSpec) (_ *SealedProc, err error) {
	addrs, err := sealedAddrs(s.Exits)
	if err != nil {
		return nil, err
	}
	hosts := "127.0.0.1 localhost sealed\n::1 localhost\n"
	for n, a := range addrs {
		hosts += a.String() + " " + n + "\n"
	}
	app, run, out := realPath(s.App), realPath(s.Runtime), realPath(s.Out)
	layout, err := json.Marshal(sealedLayout{App: app, Runtime: run, Out: out, Exits: s.Exits, Scratch: s.Scratch, Hosts: hosts})
	if err != nil {
		return nil, err
	}
	command := sealedCommand{Argv: s.Argv, Env: s.Env, Dir: s.Dir, Files: s.Files, Writable: []string{SealedScratch}}
	if s.Out != "" {
		command.Writable = append(command.Writable, SealedOut)
	}
	program, err := json.Marshal(command)
	if err != nil {
		return nil, err
	}

	var opened []*os.File
	closeAll := func(fs []*os.File) {
		for _, f := range fs {
			f.Close()
		}
	}
	defer func() {
		if err != nil {
			closeAll(opened)
		}
	}()
	pipe := func() (r, w *os.File) {
		if err == nil {
			r, w, err = os.Pipe()
			if err == nil {
				opened = append(opened, r, w)
			}
		}
		return r, w
	}
	inR, inW := pipe()
	outR, outW := pipe()
	errR, errW := pipe()
	statusR, statusW := pipe()
	lifeR, lifeW := pipe()
	progR, progW := pipe()
	layR, layW := pipe()
	if err != nil {
		return nil, err
	}
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	sockN, sockC := os.NewFile(uintptr(pair[0]), "sockets"), os.NewFile(uintptr(pair[1]), "sockets")
	opened = append(opened, sockN, sockC)

	cmd := exec.Command("/proc/self/exe", "sandbox-child", sealedSetup) // also right after an update replaced the file
	cmd.Args[0] = "outpost"
	cmd.Dir = "/"
	cmd.Env = []string{"GOMAXPROCS=1", "GOTRACEBACK=none"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	cmd.ExtraFiles = []*os.File{statusW, lifeR, progR, layR, sockC}
	setNS(cmd, syscall.CLONE_NEWNET|syscall.CLONE_NEWNS|syscall.CLONE_NEWPID|syscall.CLONE_NEWIPC|syscall.CLONE_NEWUTS)
	cmd.SysProcAttr.AmbientCaps = append(cmd.SysProcAttr.AmbientCaps, unix.CAP_NET_BIND_SERVICE)
	cmd.SysProcAttr.Setsid = true
	if s.Group != nil {
		cmd.SysProcAttr.UseCgroupFD, cmd.SysProcAttr.CgroupFD = true, int(s.Group.Fd())
	}
	if err = cmd.Start(); err != nil {
		return nil, fmt.Errorf("start a sealed space: %w", err)
	}
	closeAll([]*os.File{inR, outW, errW, statusW, lifeR, progR, layR, sockC})
	p := &SealedProc{Stdin: inW, Stdout: outR, Stderr: errR, Addrs: addrs, proc: cmd.Process, life: lifeW}
	fail := func(e error) (*SealedProc, error) {
		p.Kill()
		p.Wait()
		p.closeSockets()
		err = e
		return nil, e
	}
	// The other side reads these as soon as it runs; a deadline keeps a stuck one from holding the node.
	until := time.Now().Add(sealedStart)
	for f, b := range map[*os.File][]byte{layW: layout, progW: program} {
		go func() { // more than a pipe holds must not wait for the setup, nor the setup for it
			_ = f.SetWriteDeadline(until)
			_, _ = f.Write(b)
			f.Close()
		}()
	}
	_ = statusR.SetReadDeadline(until)
	files, sockErr := receiveSockets(sockN, len(s.Exits)+1, until)
	sockN.Close()
	why, readErr := io.ReadAll(io.LimitReader(statusR, 4096))
	statusR.Close()
	defer closeAll(files)
	if len(why) > 0 {
		return fail(errors.New(strings.TrimSpace(string(why))))
	}
	if e := errors.Join(sockErr, readErr); e != nil {
		return fail(fmt.Errorf("start a sealed space: %w", e))
	}
	for i, f := range files {
		if i == 0 {
			if p.Names, err = net.FilePacketConn(f); err != nil {
				return fail(err)
			}
			continue
		}
		ln, e := net.FileListener(f)
		if e != nil {
			return fail(e)
		}
		p.Listeners = append(p.Listeners, ln)
	}
	return p, nil
}

// realPath is a folder's path without links: once the machine's tree has moved out of the way (sealedRoot), a link in
// it leads nowhere.
func realPath(p string) string {
	if real, err := filepath.EvalSymlinks(p); p != "" && err == nil {
		return real
	}
	return p
}

func (p *SealedProc) closeSockets() {
	if p.Names != nil {
		p.Names.Close()
	}
	for _, l := range p.Listeners {
		l.Close()
	}
}

// Kill ends the program and everything it started. The kernel does the rest once process 1 is gone.
func (p *SealedProc) Kill() { _ = p.proc.Kill() }

// Wait waits for the program to end and returns its exit code, 128 and the signal when one ended it. Call
// it once. Stdout and Stderr stay open so that what is left in them can be read.
func (p *SealedProc) Wait() int {
	st, err := p.proc.Wait()
	p.life.Close()
	p.Stdin.Close()
	if err != nil {
		return -1
	}
	if ws, ok := st.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return st.ExitCode()
}

// ---- 1: setup ----

func runSealed(stage string) {
	runtime.LockOSThread()
	var err error
	switch stage {
	case sealedSetup:
		err = sealedSetupStage()
	case sealedInit:
		err = sealedInitStage()
	case sealedRun:
		err = sealedRunStage()
	}
	_, _ = os.NewFile(fdStatus, "status").WriteString(err.Error()) // each stage returns only with an error
	os.Exit(125)
}

func readJSON(fd uintptr, v any) error {
	f := os.NewFile(fd, "settings")
	defer f.Close()
	return json.NewDecoder(io.LimitReader(f, 4<<20)).Decode(v)
}

func sealedSetupStage() error {
	var l sealedLayout
	if err := readJSON(fdLayout, &l); err != nil {
		return fmt.Errorf("layout: %w", err)
	}
	if err := openSockets(&l); err != nil {
		return fmt.Errorf("network: %w", err)
	}
	if err := unix.Sethostname([]byte("sealed")); err != nil {
		return fmt.Errorf("host name: %w", err)
	}
	// Not at the start: that would make the node's own group the top of what the space sees, not the run's.
	if err := unix.Unshare(unix.CLONE_NEWCGROUP); err != nil {
		return fmt.Errorf("cgroup view: %w", err)
	}
	if err := sealedRoot(&l); err != nil {
		return fmt.Errorf("file tree: %w", err)
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	dropCaps()
	for fd := fdStatus; fd <= fdProgram; fd++ {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0); err != nil {
			return err
		}
	}
	// A fresh process image: no other thread of this one keeps a capability, and none of its memory stays.
	return syscall.Exec("/proc/self/exe", []string{"outpost", "sandbox-child", sealedInit}, os.Environ())
}

func openSockets(l *sealedLayout) error {
	if err := loopbackUp(); err != nil {
		return err
	}
	addrs, err := sealedAddrs(l.Exits)
	if err != nil {
		return err
	}
	names, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 53), Port: 53})
	if err != nil {
		return err
	}
	f, err := names.File()
	if err != nil {
		return err
	}
	files := []*os.File{f}
	added := map[netip.Addr]bool{}
	for _, e := range l.Exits {
		a := e.Addr
		if e.Name != "" {
			a = addrs[e.Name]
		}
		if !added[a] {
			if err := addLoopback(a, len(added)+1); err != nil {
				return fmt.Errorf("%s: %w", a, err)
			}
			added[a] = true
		}
		ln, err := listenWhenThere(netip.AddrPortFrom(a, e.Port))
		if err != nil {
			return err
		}
		f, err := ln.File()
		if err != nil {
			return err
		}
		files = append(files, f)
	}
	out := os.NewFile(fdSockets, "sockets")
	defer out.Close()
	for _, f := range files {
		if err := unix.Sendmsg(int(out.Fd()), []byte{1}, unix.UnixRights(int(f.Fd())), nil, 0); err != nil {
			return err
		}
	}
	return nil // this process's own copies go at the exec
}

// listenWhenThere listens on an address that was just added. The kernel makes a new IPv6 address usable a moment later,
// from work of its own (duplicate address detection, although it does nothing on loopback); until then a bind says
// that there is no such address, and on a busy machine the program failed to start.
func listenWhenThere(a netip.AddrPort) (*net.TCPListener, error) {
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		ln, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(a))
		if err == nil || !errors.Is(err, unix.EADDRNOTAVAIL) || !a.Addr().Is6() || time.Now().After(end) {
			return ln, err
		}
	}
}

func receiveSockets(f *os.File, n int, until time.Time) (files []*os.File, err error) {
	c, err := net.FileConn(f)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	u := c.(*net.UnixConn)
	_ = u.SetReadDeadline(until)
	for len(files) < n {
		var b [1]byte
		oob := make([]byte, unix.CmsgSpace(4))
		_, on, _, _, err := u.ReadMsgUnix(b[:], oob)
		if err != nil {
			return files, err
		}
		ms, err := unix.ParseSocketControlMessage(oob[:on])
		if err != nil || len(ms) != 1 {
			return files, errors.New("the space did not hand over its network")
		}
		fds, err := unix.ParseUnixRights(&ms[0])
		if err != nil || len(fds) != 1 {
			return files, errors.New("the space did not hand over its network")
		}
		unix.CloseOnExec(fds[0])
		files = append(files, os.NewFile(uintptr(fds[0]), "listener"))
	}
	return files, nil
}

// addLoopback gives the space's loopback interface the address of a site, so that a program that connects to
// it reaches its listener.
func addLoopback(a netip.Addr, n int) error {
	if a.Is4() {
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		ifr, err := unix.NewIfreq("lo:" + strconv.Itoa(n))
		if err != nil {
			return err
		}
		for _, step := range []struct {
			req uint
			ip  [4]byte
		}{{unix.SIOCSIFADDR, a.As4()}, {unix.SIOCSIFNETMASK, [4]byte{255, 255, 255, 255}}} {
			if err := ifr.SetInet4Addr(step.ip[:]); err != nil {
				return err
			}
			if err := unix.IoctlIfreq(fd, step.req, ifr); err != nil {
				return err
			}
		}
		return nil
	}
	lo, err := net.InterfaceByName("lo")
	if err != nil {
		return err
	}
	fd, err := unix.Socket(unix.AF_INET6, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var req [24]byte // struct in6_ifreq: address, prefix length, interface
	a16 := a.As16()
	copy(req[:], a16[:])
	binary.NativeEndian.PutUint32(req[16:], 128)
	binary.NativeEndian.PutUint32(req[20:], uint32(lo.Index))
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCSIFADDR, uintptr(unsafe.Pointer(&req[0]))); e != 0 {
		return e
	}
	return nil
}

// sealedSystem is what a sealed program sees of the machine: programs and libraries, and the few settings
// they need. Nothing an owner may have put a key or a name in, which is why /usr/local is covered again. The
// list of mounts still shows where on the machine App, Runtime and Out are.
var sealedSystem = []string{
	"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/etc/alternatives", "/etc/ld.so.cache",
	"/etc/ld.so.conf", "/etc/ld.so.conf.d", "/etc/ssl/certs", "/etc/ssl/openssl.cnf", "/etc/ssl/cert.pem",
	"/etc/ca-certificates/extracted", "/etc/pki/tls/certs", "/etc/pki/tls/cert.pem", "/etc/pki/tls/openssl.cnf",
	"/etc/pki/ca-trust/extracted", "/etc/crypto-policies", "/etc/localtime", "/etc/mime.types",
}

var sealedDevices = []string{"/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom"}

// sealedRoot replaces the file tree.
func sealedRoot(l *sealedLayout) error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_SLAVE, ""); err != nil {
		return fmt.Errorf("mount propagation: %w", err)
	}
	const at = "/usr" // any folder; see enterPrivateRoot
	if err := unix.Mount("tmpfs", at, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=0755,size=1m,nr_inodes=1024"); err != nil {
		return err
	}
	if err := os.Chdir(at); err != nil {
		return err
	}
	if err := os.Mkdir("."+oldRoot, 0o700); err != nil {
		return err
	}
	if err := unix.PivotRoot(".", "."+oldRoot); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := os.Chdir("/"); err != nil {
		return err
	}
	for _, d := range []string{"/etc", "/dev", "/proc", "/run", "/var", SealedScratch} {
		if err := os.Mkdir(d, 0o755); err != nil {
			return err
		}
	}
	for name, text := range map[string]string{
		"hosts":         l.Hosts,
		"resolv.conf":   "nameserver 127.0.0.53\noptions timeout:2 attempts:1\n",
		"nsswitch.conf": "passwd: files\ngroup: files\nhosts: files dns\n",
		"passwd":        fmt.Sprintf("program:x:%d:%d::%s:/bin/sh\n", os.Getuid(), os.Getgid(), SealedScratch),
		"group":         fmt.Sprintf("program:x:%d:\n", os.Getgid()),
	} {
		if err := os.WriteFile("/etc/"+name, []byte(text), 0o644); err != nil {
			return err
		}
	}
	for name, target := range map[string]string{"/dev/fd": "/proc/self/fd", "/dev/stdin": "fd/0", "/dev/stdout": "fd/1", "/dev/stderr": "fd/2",
		"/dev/shm": SealedScratch, "/var/tmp": SealedScratch, "/var/run": "/run"} {
		if err := os.Symlink(target, name); err != nil {
			return err
		}
	}
	for _, d := range sealedDevices {
		if err := os.WriteFile(d, nil, 0o600); err != nil {
			return err
		}
	}
	var t rootTree
	for _, d := range sealedSystem {
		if err := t.show(d); err != nil {
			return err
		}
	}
	// Owners put their own tools and settings here.
	if st, err := os.Lstat("/usr/local"); err == nil && st.IsDir() {
		if err := unix.Mount("tmpfs", "/usr/local", "tmpfs", 0, "mode=0755,size=4k,nr_inodes=1"); err != nil {
			return fmt.Errorf("/usr/local: %w", err)
		}
	}
	for _, m := range [][2]string{{l.App, SealedApp}, {l.Runtime, SealedRuntime}, {l.Out, SealedOut}} {
		if m[0] == "" {
			continue
		}
		if err := os.Mkdir(m[1], 0o755); err != nil {
			return err
		}
		if err := unix.Mount(oldRoot+m[0], m[1], "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("%s: %w", m[1], err)
		}
	}
	// The kernel allows a new /proc only while the machine's own is still in sight.
	if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "subset=pid"); err != nil {
		return fmt.Errorf("/proc: %w", err)
	}
	set := func(path string, flags uint, attr uint64) error {
		if err := unix.MountSetattr(unix.AT_FDCWD, path, flags, &unix.MountAttr{Attr_set: attr}); err != nil {
			return fmt.Errorf("lock %s: %w", path, err)
		}
		return nil
	}
	// Devices come last: the folder they are in is closed to devices by then, they themselves are not.
	devs := make([]int, len(sealedDevices))
	for i, d := range sealedDevices {
		fd, err := unix.OpenTree(unix.AT_FDCWD, oldRoot+d, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
		if err != nil {
			return fmt.Errorf("%s: %w", d, err)
		}
		devs[i] = fd
	}
	if err := unix.Unmount(oldRoot, unix.MNT_DETACH); err != nil {
		return fmt.Errorf("leave the old root: %w", err)
	}
	if err := os.Remove(oldRoot); err != nil {
		return err
	}
	if err := set("/", unix.AT_RECURSIVE, unix.MOUNT_ATTR_RDONLY|unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NODEV); err != nil {
		return err
	}
	for i, d := range sealedDevices {
		if err := unix.MoveMount(devs[i], "", unix.AT_FDCWD, d, unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
			return fmt.Errorf("%s: %w", d, err)
		}
		unix.Close(devs[i])
		if err := set(d, 0, unix.MOUNT_ATTR_RDONLY|unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NOEXEC); err != nil {
			return err
		}
	}
	if l.Out != "" {
		if err := unix.MountSetattr(unix.AT_FDCWD, SealedOut, 0, &unix.MountAttr{
			Attr_clr: unix.MOUNT_ATTR_RDONLY, Attr_set: unix.MOUNT_ATTR_NOEXEC | unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV}); err != nil {
			return fmt.Errorf("open %s: %w", SealedOut, err)
		}
	}
	opt := fmt.Sprintf("mode=0700,uid=%d,gid=%d,size=%d,nr_inodes=%d", os.Getuid(), os.Getgid(), l.Scratch, 8192)
	if err := unix.Mount("tmpfs", SealedScratch, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, opt); err != nil {
		return fmt.Errorf("%s: %w", SealedScratch, err)
	}
	return nil
}

// ---- 2: process 1 ----

func sealedInitStage() error {
	// Out of reach of the program, which runs as the same user.
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return err
	}
	if err := noCaps(); err != nil {
		return err
	}
	signal.Notify(make(chan os.Signal, 1)) // caught and forgotten; ignored ones would stay ignored in the program
	for fd := range 6 {
		unix.CloseOnExec(fd)
	}
	run, err := syscall.ForkExec("/proc/self/exe", []string{"outpost", "sandbox-child", sealedRun}, &syscall.ProcAttr{
		Dir: "/", Env: os.Environ(), Files: []uintptr{0, 1, 2, fdStatus, fdProgram}, Sys: &syscall.SysProcAttr{Setsid: true},
	})
	if err != nil {
		return fmt.Errorf("start the program: %w", err)
	}
	// With a copy of these left here, the node would never see the program close its end.
	null, err := unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	for fd := range 3 {
		if err := unix.Dup3(null, fd, unix.O_CLOEXEC); err != nil {
			return err
		}
	}
	for _, fd := range []int{null, fdStatus, fdProgram} {
		unix.Close(fd)
	}
	go func() {
		var b [1]byte
		_, _ = os.NewFile(fdLife, "life").Read(b[:])
		os.Exit(1) // the node is gone
	}()
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			os.Exit(125)
		}
		if pid != run || !ws.Exited() && !ws.Signaled() {
			continue // something the program left behind
		}
		if ws.Signaled() {
			os.Exit(128 + int(ws.Signal()))
		}
		os.Exit(ws.ExitStatus())
	}
}

// noCaps fails unless this process has no capability left and can get none.
func noCaps() error {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	n := 0
	for l := range strings.Lines(string(b)) {
		k, v, _ := strings.Cut(strings.TrimSpace(l), ":")
		v = strings.TrimSpace(v)
		if strings.HasPrefix(k, "Cap") {
			if n++; strings.Trim(v, "0") != "" {
				return fmt.Errorf("capabilities are left: %s %s", k, v)
			}
		}
		if k == "NoNewPrivs" && v != "1" {
			return errors.New("no_new_privs is not set")
		}
	}
	if n != 5 {
		return errors.New("cannot tell which capabilities are left")
	}
	return nil
}

// ---- 3: the program ----

func sealedRunStage() error {
	var c sealedCommand
	if err := readJSON(fdRunProgram, &c); err != nil {
		return fmt.Errorf("what to run: %w", err)
	}
	// Keys of the node's login session stay behind.
	if _, err := unix.KeyctlInt(unix.KEYCTL_JOIN_SESSION_KEYRING, 0, 0, 0, 0); err != nil && !errors.Is(err, unix.ENOSYS) {
		return fmt.Errorf("session keyring: %w", err)
	}
	_ = unix.Setpriority(unix.PRIO_PROCESS, 0, 19)
	for res, v := range map[int]uint64{unix.RLIMIT_CORE: 0, unix.RLIMIT_FSIZE: uint64(c.Files), unix.RLIMIT_NOFILE: 1024, unix.RLIMIT_MEMLOCK: 0, unix.RLIMIT_MSGQUEUE: 0} {
		if err := unix.Setrlimit(res, &unix.Rlimit{Cur: v, Max: v}); err != nil {
			return fmt.Errorf("limit %d: %w", res, err)
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	if abi := landlockABI(); abi < minLandlock {
		return fmt.Errorf("the kernel is too old or has Landlock switched off (version %d, %d needed)", abi, minLandlock)
	}
	ro := slices.Concat(sealedSystem, []string{"/proc", "/etc", SealedApp, SealedRuntime})
	if err := applyLandlock(&Policy{RO: ro, RW: slices.Concat(sealedDevices, c.Writable)}); err != nil {
		return fmt.Errorf("landlock: %w", err)
	}
	if err := os.Chdir(c.Dir); err != nil {
		return err
	}
	if err := noCaps(); err != nil {
		return err
	}
	unix.CloseOnExec(fdStatus)
	if err := applySealedFilter(); err != nil {
		return fmt.Errorf("system call filter: %w", err)
	}
	if err := unix.CloseRange(3, ^uint(0)>>33, unix.CLOSE_RANGE_CLOEXEC); err != nil {
		return err
	}
	if len(c.Argv) == 0 {
		if err := sealedSelfCheck(); err != nil {
			return fmt.Errorf("a wall does not hold: %w", err)
		}
		os.Exit(0)
	}
	if err := syscall.Exec(c.Argv[0], c.Argv, c.Env); err != nil {
		return fmt.Errorf("start %s: %w", filepath.Base(c.Argv[0]), err)
	}
	return nil
}

// sealedSelfCheck tries the main ways out, from where the program would stand.
func sealedSelfCheck() error {
	for _, p := range []string{"/home", "/root", "/etc/shadow", "/sys", "/boot", "/var/lib", "/run/systemd", "/proc/sys", oldRoot} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s can be seen", p)
		}
	}
	for _, p := range []string{"/x", "/etc/x", "/usr/x", "/dev/x"} {
		if f, err := os.Create(p); err == nil {
			f.Close()
			return fmt.Errorf("%s can be written", p)
		}
	}
	if f, err := os.Create(SealedScratch + "/x"); err != nil {
		return fmt.Errorf("no scratch space: %w", err)
	} else {
		f.Close()
		_ = os.Remove(f.Name())
	}
	if _, err := os.ReadFile("/proc/1/environ"); err == nil {
		return errors.New("process 1 can be read")
	}
	if err := unix.Unshare(unix.CLONE_NEWUSER); !errors.Is(err, unix.EPERM) {
		return errors.New("new namespaces are possible")
	}
	for _, s := range [][3]int{{unix.AF_VSOCK, unix.SOCK_STREAM, 0}, {unix.AF_PACKET, unix.SOCK_RAW, 0}, {unix.AF_ALG, unix.SOCK_SEQPACKET, 0}, {unix.AF_INET, unix.SOCK_RAW, unix.IPPROTO_ICMP}} {
		if fd, err := unix.Socket(s[0], s[1], s[2]); !errors.Is(err, unix.EAFNOSUPPORT) {
			if err == nil {
				unix.Close(fd)
			}
			return fmt.Errorf("socket family %d is open", s[0])
		}
	}
	ifs, err := net.Interfaces()
	if err != nil || len(ifs) == 0 {
		return fmt.Errorf("cannot list network interfaces: %w", err)
	}
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback == 0 && i.Flags&net.FlagUp != 0 { // a few kernels add idle tunnel ends
			return fmt.Errorf("network interface %s is up", i.Name)
		}
	}
	return nil
}

// TrySealed starts a sealed space for real, checks its walls from the inside and says what is missing.
// Memory and process limits come from g.
func TrySealed(g *SealedGroups) error {
	name := "try" + strconv.FormatInt(time.Now().UnixNano(), 36)
	gr, err := g.New(name, SealedLimits{Memory: 256 << 20, Processes: 64})
	if err != nil {
		return err
	}
	defer gr.Remove()
	return trySealed(&SealedSpec{Group: gr.Dir, Scratch: 1 << 20, Files: 1 << 20, Dir: SealedScratch})
}

func trySealed(s *SealedSpec) error {
	p, err := StartSealed(s)
	if err != nil {
		return err
	}
	defer p.closeSockets()
	defer p.Stdout.Close()
	defer p.Stderr.Close()
	var late atomic.Bool
	stop := time.AfterFunc(sealedStart, func() { late.Store(true); p.Kill() })
	code := p.Wait()
	stop.Stop()
	if late.Load() && code != 0 {
		return fmt.Errorf("the trial did not end within %v", sealedStart)
	}
	if code != 0 {
		return fmt.Errorf("the trial ended with code %d", code)
	}
	return nil
}
