//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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

// enterPrivateRoot replaces this process's root. It needs a fresh user and mount namespace and
// CAP_SYS_ADMIN in it, and must run before dropCaps and before Landlock (which forbids mounting).
// A listed path that cannot be shown is left out and returned in skipped; one odd extra folder should not
// stop every command on the node.
func enterPrivateRoot(p *Policy) (skipped []error, err error) {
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
	paths := slices.Concat(p.RO, p.RW)
	if p.Net {
		paths = append(paths, resolverSockets...)
	}
	for _, d := range paths {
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
	shown []string // real paths bound so far, with everything below them
}

func (t *rootTree) covered(path string) bool {
	return slices.ContainsFunc(t.shown, func(s string) bool { return path == s || strings.HasPrefix(path, s+"/") })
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
			if !t.covered(next) {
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
		if !t.covered(next) {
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
	if !dir {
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
func probeRoot() error {
	if err := os.Chdir("/usr"); err != nil { // started from wherever the node was
		return err
	}
	skipped, err := enterPrivateRoot(&Policy{Dir: "/usr", RO: sandboxSystemRO, RW: sandboxDevRW, Net: true})
	return errors.Join(append(skipped, err)...)
}
