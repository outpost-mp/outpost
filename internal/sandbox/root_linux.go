//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Private file tree. Landlock decides which files a command may open, but before ABI 9 (Linux 7.1) it
// has no say over connect() on a unix socket. The node runs as an ordinary login account, so that
// account's D-Bus session, docker.sock or tmux server would each start a program outside the sandbox
// for the asking. So the child gets a mount namespace whose root holds only the policy's own files and
// folders, at their usual paths: a socket anywhere else (/run, /tmp, a home folder) does not exist.
// Landlock is still applied on top and stays the layer that decides read or write.

// resolverSockets are the local name services a command with the network open may still talk to. On
// some systems (NixOS, "resolve" or "mdns" in nsswitch.conf without a fallback) looking up a name needs
// one of them. They answer lookups and start nothing. A command without the network does not get them:
// they would carry its questions, and any data in them, outside.
var resolverSockets = []string{
	"/run/systemd/resolve/io.systemd.Resolve",
	"/run/nscd/socket", "/var/run/nscd/socket",
	"/run/avahi-daemon/socket", "/var/run/avahi-daemon/socket",
}

// oldRoot is where the machine's own tree sits while the private one is filled. A folder of this name
// never exists in the finished tree.
const oldRoot = "/.outpost-old-root"

// showsWholeSystem reports a policy that lists "/" itself (OUTPOST_SANDBOX_EXTRA_RO=/): there is
// nothing to hide then, and no private tree to build.
func showsWholeSystem(p *Policy) bool {
	for _, d := range slices.Concat(p.RO, p.RW) {
		if r, err := filepath.EvalSymlinks(d); err == nil && r == "/" {
			return true
		}
	}
	return false
}

// mountNSMark names the mount namespace this process is in ("" when the kernel does not say).
func mountNSMark() string {
	var st syscall.Stat_t
	if err := syscall.Stat("/proc/self/ns/mnt", &st); err != nil {
		return ""
	}
	return strconv.FormatUint(st.Ino, 10)
}

// freshMountNS says whether this process has mounts of its own, apart from those of the process that
// asked for the private tree. outer is that process's mountNSMark. Building the tree replaces the root of
// every process that shares the mounts, so started by hand as root, outside a namespace, this code
// would take the machine's own file tree away.
func freshMountNS(outer string) error {
	if own := mountNSMark(); outer == "" || own == "" || own == outer {
		return errors.New("not in a mount namespace of its own (this helper is started by the node, never by hand)")
	}
	return nil
}

// enterPrivateRoot replaces this process's root. It needs a fresh user and mount namespace and
// CAP_SYS_ADMIN in it, and must run before dropCaps and before Landlock (which forbids mounting).
// A listed path that cannot be shown is left out and returned in skipped; one odd extra folder should not
// stop every command on the node.
func enterPrivateRoot(p *Policy) (skipped []error, err error) {
	if err := freshMountNS(p.OuterMounts); err != nil {
		return nil, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	// Nothing done here may show up on the machine; unmounts there still arrive here.
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_SLAVE, ""); err != nil {
		return nil, fmt.Errorf("mount propagation: %w", err)
	}
	// The new root needs a folder to be mounted on for a moment. pivot_root moves it to the top, which
	// uncovers that folder again in the old tree.
	if err := syscall.Mount("tmpfs", p.Dir, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=0755"); err != nil {
		return nil, fmt.Errorf("new root: %w", err)
	}
	if err := os.Chdir(p.Dir); err != nil {
		return nil, err
	}
	if err := os.Mkdir("."+oldRoot, 0o700); err != nil {
		return nil, err
	}
	if err := syscall.PivotRoot(".", "."+oldRoot); err != nil {
		return nil, fmt.Errorf("pivot_root: %w", err)
	}
	if err := os.Chdir("/"); err != nil {
		return nil, err
	}
	var t rootTree
	if err := devices(); err != nil {
		return nil, err
	}
	// What the command may only read first, and the mounts that show it made read-only: Landlock refuses
	// opening those files for writing, but has no say over a file's mode, owner or times, which the
	// account that owns the file may change (and on a node that runs as root, that is every system file).
	ro := slices.Clone(p.RO)
	if p.Net {
		ro = append(ro, resolverSockets...)
	}
	for _, d := range ro {
		if privateDev[d] {
			continue
		}
		if err := t.show(d); err != nil {
			skipped = append(skipped, fmt.Errorf("%s: %w", d, err))
		}
	}
	for _, d := range t.shown {
		if err := readOnlyMounts(d); err != nil {
			// Not shown at all rather than shown with its modes open to change.
			if e := syscall.Unmount(d, syscall.MNT_DETACH); e != nil {
				return nil, fmt.Errorf("read-only %s: %w", d, err)
			}
			skipped = append(skipped, fmt.Errorf("%s: read-only: %w", d, err))
		}
	}
	t.readOnly, t.shown = t.shown, nil
	for _, d := range p.RW {
		if privateDev[d] {
			continue
		}
		if err := t.show(d); err != nil {
			skipped = append(skipped, fmt.Errorf("%s: %w", d, err))
		}
	}
	// Programs look for these; without them "no such file" would hide the real reason, which is that
	// a command may only write in its own folders. Errors are for the ones that are already there.
	for _, d := range []string{"/run", "/tmp", "/var", "/var/tmp"} {
		_ = os.Mkdir(d, 0o755)
	}
	_ = os.Symlink("/run", "/var/run")
	if err := syscall.Unmount(oldRoot, syscall.MNT_DETACH); err != nil {
		return nil, fmt.Errorf("leave the old root: %w", err)
	}
	if err := os.Remove(oldRoot); err != nil {
		return nil, err
	}
	if err := syscall.Mount("", "/", "", syscall.MS_REMOUNT|syscall.MS_BIND|syscall.MS_RDONLY|syscall.MS_NOSUID|syscall.MS_NODEV, ""); err != nil {
		return nil, fmt.Errorf("read-only root: %w", err)
	}
	if err := os.Chdir(cwd); err != nil {
		return nil, fmt.Errorf("job folder: %w", err)
	}
	return skipped, nil
}

// privateDev are the parts of /dev each command gets its own copy of (see devices).
var privateDev = map[string]bool{"/dev/shm": true, "/dev/pts": true, "/dev/ptmx": true}

// rootTree fills the new root from the old one at oldRoot.
type rootTree struct {
	shown    []string // real paths bound so far, with everything below them
	readOnly []string // paths bound earlier and since made read-only; a writable path below one is bound again on top
}

func (t *rootTree) covered(path string) bool {
	return under(t.shown, path)
}

// exists says whether path is already there in the new tree, shown or not yet.
func (t *rootTree) exists(path string) bool {
	return under(t.shown, path) || under(t.readOnly, path)
}

func under(list []string, path string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return path == s || strings.HasPrefix(path, s+"/") })
}

// show makes one path of the machine appear at the same place in the new root. Links on the way are
// made again as links and their targets are shown at their real places, so /bin -> usr/bin and
// /etc/resolv.conf -> ../run/systemd/resolve/stub-resolv.conf keep working, the second one without the
// rest of that folder. A path that is missing or closed to this account is skipped, as Landlock does.
func (t *rootTree) show(path string) error {
	if !filepath.IsAbs(path) {
		return nil
	}
	cur := "/" // always a real folder, never a link
	rest := strings.Split(path, "/")
	for links := 0; len(rest) > 0; {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, part)
		st, err := os.Lstat(oldRoot + next)
		if err != nil {
			return nil
		}
		if st.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(oldRoot + next)
			if links++; err != nil || links > 40 {
				return nil
			}
			if !t.exists(next) {
				if err := os.Symlink(target, next); err != nil && !errors.Is(err, os.ErrExist) {
					return err
				}
			}
			if filepath.IsAbs(target) {
				cur = "/"
			}
			rest = append(strings.Split(target, "/"), rest...)
			continue
		}
		if !st.IsDir() {
			if strings.Trim(strings.Join(rest, ""), ".") != "" {
				return nil // a file where a folder should be
			}
			return t.bind(next, false)
		}
		if !t.exists(next) {
			if err := os.Mkdir(next, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
		}
		cur = next
	}
	return t.bind(cur, true)
}

func (t *rootTree) bind(path string, dir bool) error {
	if path == "/" || t.covered(path) {
		return nil
	}
	if !dir && !t.exists(path) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o600)
		if err != nil {
			return err
		}
		f.Close()
	}
	if err := syscall.Mount(oldRoot+path, path, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
		return fmt.Errorf("show %s: %w", path, err)
	}
	t.shown = append(t.shown, path)
	return nil
}

// readOnlyMounts makes the mount at path, and every mount below it, read-only and without setuid programs.
func readOnlyMounts(path string) error {
	err := unix.MountSetattr(unix.AT_FDCWD, path, unix.AT_RECURSIVE, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY | unix.MOUNT_ATTR_NOSUID})
	if err == nil {
		return nil
	}
	// Before Linux 5.12, or refused by a container's list of system calls: one mount at a time. A mount
	// that came from the machine keeps the options it had, which the kernel does not let this process drop.
	b, rerr := os.ReadFile(oldRoot + "/proc/self/mountinfo")
	if rerr != nil {
		return err
	}
	done := false
	for _, m := range mountsUnder(string(b), path) {
		if e := syscall.Mount("", m.at, "", syscall.MS_REMOUNT|syscall.MS_BIND|syscall.MS_RDONLY|syscall.MS_NOSUID|m.flags, ""); e != nil {
			return fmt.Errorf("%s: %w", m.at, e)
		}
		done = done || m.at == path
	}
	if !done {
		return err
	}
	return nil
}

type mountAt struct {
	at    string
	flags uintptr // the options a remount must keep
}

// mountsUnder reads the mounts at and below path from the text of /proc/self/mountinfo.
func mountsUnder(info, path string) []mountAt {
	keep := map[string]uintptr{"nodev": syscall.MS_NODEV, "noexec": syscall.MS_NOEXEC, "noatime": syscall.MS_NOATIME,
		"nodiratime": syscall.MS_NODIRATIME, "relatime": syscall.MS_RELATIME, "nosymfollow": unix.MS_NOSYMFOLLOW}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var out []mountAt
	for _, line := range strings.Split(info, "\n") {
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		m := mountAt{at: unescape.Replace(f[4])}
		if m.at != path && !strings.HasPrefix(m.at, path+"/") {
			continue
		}
		for _, o := range strings.Split(f[5], ",") {
			m.flags |= keep[o]
		}
		out = append(out, m)
	}
	return out
}

// devices adds the parts of /dev that are not plain device files: the usual links, and a /dev/shm and
// terminals of the command's own, because the machine's hold other programs' files and sockets and
// this account's open terminals.
// It runs before anything is shown, so an extra path below them (/dev/shm/x) can still be added.
func devices() error {
	if err := os.Mkdir("/dev", 0o755); err != nil {
		return err
	}
	for name, target := range map[string]string{"fd": "/proc/self/fd", "stdin": "fd/0", "stdout": "fd/1", "stderr": "fd/2"} {
		if err := os.Symlink(target, "/dev/"+name); err != nil {
			return err
		}
	}
	for _, d := range []string{"/dev/shm", "/dev/pts"} {
		if err := os.Mkdir(d, 0o755); err != nil {
			return err
		}
	}
	if err := syscall.Mount("tmpfs", "/dev/shm", "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=1777"); err != nil {
		return fmt.Errorf("/dev/shm: %w", err)
	}
	if err := syscall.Mount("devpts", "/dev/pts", "devpts", syscall.MS_NOSUID|syscall.MS_NOEXEC, "newinstance,ptmxmode=0666,mode=620"); err != nil {
		return fmt.Errorf("/dev/pts: %w", err)
	}
	return os.Symlink("pts/ptmx", "/dev/ptmx")
}

// probeRoot tries the private tree with the parts every policy has.
// outer is the mountNSMark of the process that asks.
func probeRoot(outer string) error {
	if err := freshMountNS(outer); err != nil { // before anything is touched
		return err
	}
	if err := os.Chdir("/usr"); err != nil { // started from wherever the node was
		return err
	}
	skipped, err := enterPrivateRoot(&Policy{Dir: "/usr", RO: sandboxSystemRO, RW: sandboxDevRW, Net: true, OuterMounts: outer})
	return errors.Join(append(skipped, err)...)
}
