package main

// `outpost share mount|unmount|list`: mounts an NFS or SMB share on the controller's machine for the
// "Model folders on the network" setting (model_share.go), from just a server and a path. It is run by a
// person with sudo, never by the service: the confined controller service may not mount anything, and the
// share's password must not pass through Outpost. The command writes the operating system's own mount
// configuration (an /etc/fstab entry on Linux, an autofs map on macOS) so the share comes back after a
// reboot, keeps an SMB password in a file only root can read, installs the mount helper (nfs-common or
// cifs-utils) when it is missing, and mounts the share under /mnt/outpost/<name> (Linux: /mnt is writable
// for the confined service, so "Download here" works). Windows needs none of this: the controller reads
// \\server\share paths directly.

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	shareMountBaseLinux  = "/mnt/outpost"
	shareMountBaseDarwin = "/System/Volumes/Data/outpost-shares"
	shareCredDir         = "/etc/outpost/shares"
	shareFstabMark       = "# outpost-share "
)

var (
	shareHostRe = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?|\[[0-9A-Fa-f:.]{2,45}\])$`)
	shareUserRe = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)
	// Share paths: letters, digits, spaces and . _ - + @ $ (hidden SMB shares) and /; no quotes, commas,
	// backslashes or # (they would break the fstab line or its options).
	sharePathRe = regexp.MustCompile(`^[A-Za-z0-9 ._+@$/-]{1,512}$`)
)

// shareSpec is one share to mount.
type shareSpec struct {
	Kind   string // nfs | smb
	Server string
	Path   string // NFS: the export, "/volume1/models"; SMB: "models" or "models/gguf"
	User   string // SMB only
	Domain string // SMB only, optional
	Name   string // folder under the mount base, and the key of the entry
}

// parseShareTarget reads "server:/export" (NFS) or "//server/share/sub" (SMB).
func parseShareTarget(kind, target string) (server, p string, err error) {
	switch kind {
	case "nfs":
		i := strings.LastIndex(target, ":/")
		if i <= 0 {
			return "", "", errors.New("give the NFS share as server:/path, e.g. 192.0.2.20:/volume1/models")
		}
		server, p = target[:i], target[i+1:]
	case "smb":
		t := strings.TrimPrefix(strings.ReplaceAll(target, `\`, "/"), "//")
		server, p, _ = strings.Cut(t, "/")
		if p == "" {
			return "", "", errors.New("give the SMB share as //server/share, e.g. //192.0.2.20/models")
		}
	default:
		return "", "", errors.New("the share type is nfs or smb")
	}
	return server, p, nil
}

// check validates a spec; every value ends up in a root-owned configuration file.
func (s *shareSpec) check() error {
	if !shareHostRe.MatchString(s.Server) {
		return fmt.Errorf("%q is not a server name or IP address", s.Server)
	}
	if s.Kind == "nfs" && !strings.HasPrefix(s.Path, "/") {
		return errors.New("an NFS path starts with /")
	}
	if s.Kind == "smb" {
		s.Path = strings.Trim(s.Path, "/")
	}
	if !sharePathRe.MatchString(s.Path) || strings.Contains(s.Path, "//") {
		return fmt.Errorf("%q: use letters, digits, spaces and . _ - + @ $ / in the share path", s.Path)
	}
	for _, seg := range strings.Split(s.Path, "/") {
		if seg == ".." || seg == "." {
			return errors.New("the share path may not contain . or .. folders")
		}
	}
	if s.Kind == "smb" {
		if !shareUserRe.MatchString(s.User) {
			return errors.New("give the SMB user name with --user (letters, digits and . _ @ -)")
		}
		if s.Domain != "" && !shareUserRe.MatchString(s.Domain) {
			return errors.New("the domain may use letters, digits and . _ @ -")
		}
	}
	if s.Name == "" {
		s.Name = defaultShareName(s.Path)
	}
	if !validName(s.Name) || len(s.Name) > 40 || strings.HasPrefix(s.Name, ".") {
		return fmt.Errorf("%q: the name may use letters, digits and . _ - (at most 40)", s.Name)
	}
	return nil
}

func defaultShareName(p string) string {
	n := modelNameFromFile(path.Base(strings.Trim(p, "/")) + ".gguf")
	if n == "" {
		n = "share"
	}
	if len(n) > 40 {
		n = n[:40]
	}
	return n
}

// runningExe is the full path of the running binary, for commands the UI asks a person to paste.
// `outpost` on sudo's PATH is /usr/local/bin/outpost, the copy from the first install: web-UI
// updates go to <data>/agent, so that copy can be many versions old (it may not know the command).
func runningExe() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(self); err == nil {
		self = r
	}
	return self
}

func shareMountBase() string {
	if runtime.GOOS == "darwin" {
		return shareMountBaseDarwin
	}
	return shareMountBaseLinux
}

// fstabEscape writes a field for /etc/fstab (spaces as \040).
func fstabEscape(s string) string { return strings.ReplaceAll(s, " ", `\040`) }

// fstabEntry is the two lines (mark and entry) for a Linux share.
func (s shareSpec) fstabEntry(mountPoint, credFile string) string {
	var src, typ, opts string
	if s.Kind == "nfs" {
		src, typ = s.Server+":"+s.Path, "nfs"
		// soft: a read fails instead of hanging forever when the server is gone (Outpost then marks the
		// folder offline); nofail and automount keep a missing server from holding up boot.
		opts = "soft,timeo=150,retrans=3,nofail,_netdev,x-systemd.automount,x-systemd.mount-timeout=30"
	} else {
		src, typ = "//"+s.Server+"/"+s.Path, "cifs"
		opts = "credentials=" + credFile + ",uid=0,gid=0,file_mode=0644,dir_mode=0755,soft,nofail,_netdev,x-systemd.automount,x-systemd.mount-timeout=30"
	}
	return shareFstabMark + s.Name + " (added by outpost share mount; remove with: sudo outpost share unmount " + s.Name + ")\n" +
		fstabEscape(src) + "\t" + fstabEscape(mountPoint) + "\t" + typ + "\t" + opts + "\t0\t0\n"
}

// fstabWith returns fstab with the entry for name replaced (or added when entry is not empty) or removed.
// The line under a mark is removed only when it names the share's mount point, so a hand edit that took the
// entry away never costs an unrelated line.
func fstabWith(fstab, name, entry string) (string, bool) {
	lines := strings.SplitAfter(fstab, "\n")
	mp := fstabEscape(filepath.Join(shareMountBase(), name))
	var b strings.Builder
	found := false
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if strings.HasPrefix(l, shareFstabMark+name+" ") || strings.TrimRight(l, "\n") == strings.TrimSpace(shareFstabMark+name) {
			found = true
			if i+1 < len(lines) {
				if f := strings.Fields(lines[i+1]); len(f) >= 2 && (f[1] == mp || f[0] == mp) {
					i++ // the entry under the mark (fstab: second field; autofs map: first)
				}
			}
			continue
		}
		b.WriteString(l)
	}
	out := b.String()
	if entry != "" {
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		out += entry
	}
	return out, found
}

// autofsEntry is the macOS direct-map line for a share (the SMB password is in it, so the map is root-only).
func (s shareSpec) autofsEntry(mountPoint, password string) string {
	var line string
	if s.Kind == "nfs" {
		line = fstabEscape(mountPoint) + "\t-fstype=nfs,resvport,soft,intr,nosuid\t" + s.Server + ":" + fstabEscape(s.Path)
	} else {
		u := url.UserPassword(s.User, password)
		if s.Domain != "" {
			u = url.UserPassword(s.Domain+";"+s.User, password)
		}
		line = fstabEscape(mountPoint) + "\t-fstype=smbfs,soft,nosuid\t://" + u.String() + "@" + s.Server + "/" + (&url.URL{Path: s.Path}).EscapedPath()
	}
	return shareFstabMark + s.Name + "\n" + line + "\n"
}

// shareCredText is the cifs credentials file.
func (s shareSpec) shareCredText(password string) (string, error) {
	if strings.ContainsAny(password, "\r\n") {
		return "", errors.New("the password may not contain a line break")
	}
	t := "username=" + s.User + "\npassword=" + password + "\n"
	if s.Domain != "" {
		t += "domain=" + s.Domain + "\n"
	}
	return t, nil
}

// readSecret reads a password from the terminal without showing it (stty), or one line from stdin.
func readSecret(prompt string, in *os.File, out io.Writer) (string, error) {
	fmt.Fprint(out, prompt)
	echoOff := exec.Command("stty", "-echo")
	echoOff.Stdin = in
	silent := echoOff.Run() == nil
	if silent {
		defer func() {
			on := exec.Command("stty", "echo")
			on.Stdin = in
			_ = on.Run()
			fmt.Fprintln(out)
		}()
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no password given")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// mountHelperPackage is what to install for the mount helper, by package manager; "" when it is there.
func mountHelperPackage(kind string) (helper string, pkgs map[string]string) {
	if kind == "nfs" {
		return "mount.nfs", map[string]string{"apt-get": "nfs-common", "dnf": "nfs-utils", "yum": "nfs-utils", "zypper": "nfs-client", "pacman": "nfs-utils", "apk": "nfs-utils"}
	}
	return "mount.cifs", map[string]string{"apt-get": "cifs-utils", "dnf": "cifs-utils", "yum": "cifs-utils", "zypper": "cifs-utils", "pacman": "cifs-utils", "apk": "cifs-utils"}
}

func haveSbin(name string) bool {
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	for _, d := range []string{"/sbin", "/usr/sbin", "/usr/local/sbin"} {
		if _, err := os.Stat(filepath.Join(d, name)); err == nil {
			return true
		}
	}
	return false
}

// ensureMountHelper installs nfs-common or cifs-utils when the kernel's mount helper is missing.
func ensureMountHelper(kind string, install bool, out io.Writer) error {
	helper, pkgs := mountHelperPackage(kind)
	if haveSbin(helper) {
		return nil
	}
	for _, pm := range []string{"apt-get", "dnf", "yum", "zypper", "pacman", "apk"} {
		if _, err := exec.LookPath(pm); err != nil {
			continue
		}
		pkg := pkgs[pm]
		if !install {
			return fmt.Errorf("%s is missing; install the %s package, or run again without --no-install", helper, pkg)
		}
		args := map[string][]string{"apt-get": {"install", "-y", pkg}, "dnf": {"install", "-y", pkg}, "yum": {"install", "-y", pkg},
			"zypper": {"--non-interactive", "install", pkg}, "pacman": {"-S", "--noconfirm", pkg}, "apk": {"add", pkg}}[pm]
		fmt.Fprintf(out, "Installing %s (it provides %s)...\n", pkg, helper)
		cmd := exec.Command(pm, args...)
		cmd.Stdout, cmd.Stderr = out, out
		if pm == "apt-get" {
			cmd.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
		}
		if err := cmd.Run(); err != nil {
			if pm == "apt-get" {
				return fmt.Errorf("installing %s failed (%v); run sudo apt-get update, then try again", pkg, err)
			}
			return fmt.Errorf("installing %s failed: %v", pkg, err)
		}
		if !haveSbin(helper) {
			return fmt.Errorf("%s was installed but %s is still missing", pkg, helper)
		}
		return nil
	}
	return fmt.Errorf("%s is missing and no known package manager was found; install it (package %s on most systems)", helper, pkgs["dnf"])
}

// writeSystemFile replaces a system file atomically, keeping a copy of the old one as <file>.outpost-bak.
func writeSystemFile(p, content string, mode os.FileMode) error {
	if old, err := os.ReadFile(p); err == nil {
		if err := os.WriteFile(p+".outpost-bak", old, mode); err != nil {
			return err
		}
	}
	tmp := p + ".outpost-new"
	if err := os.WriteFile(tmp, []byte(content), mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, p)
}

// isMounted says whether something is mounted at p (Linux: /proc/mounts; elsewhere: mount's output).
func isMounted(p string) bool {
	if b, err := os.ReadFile("/proc/self/mounts"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Fields(l)
			if len(f) > 2 && strings.ReplaceAll(f[1], `\040`, " ") == p && f[2] != "autofs" {
				return true
			}
		}
		return false
	}
	b, _ := exec.Command("mount").Output()
	return strings.Contains(string(b), " on "+p+" (")
}

var shareFstabFile = "/etc/fstab" // a variable for the tests

// shareAwaitsMount says whether p is a folder made by outpost share mount whose share is not mounted: it has
// an entry in /etc/fstab, but only the empty mount point on the controller's own disk is there. Linux only
// (the macOS automounter shows no such folder before the mount).
func shareAwaitsMount(p string) bool {
	if runtime.GOOS != "linux" || filepath.Dir(p) != shareMountBaseLinux {
		return false
	}
	fstab, err := os.ReadFile(shareFstabFile)
	return err == nil && fstabHasShare(string(fstab), filepath.Base(p)) && !isMounted(p)
}

// backupDirAwaitsMount refuses a backup folder on a share that is not mounted: the backup would land under the
// empty mount point, on the very disk it is meant to outlive.
func backupDirAwaitsMount(dir string) error {
	rel, err := filepath.Rel(shareMountBaseLinux, dir)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return nil
	}
	first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	mp := filepath.Join(shareMountBaseLinux, first)
	_, _ = os.ReadDir(mp) // sets off its automount
	if shareAwaitsMount(mp) {
		return fmt.Errorf("the backup folder is on the network share at %s, which is not mounted; check that its server is on", mp)
	}
	return nil
}

// fstabHasShare says whether fstab holds the entry outpost share mount wrote for name.
func fstabHasShare(fstab, name string) bool {
	_, found := fstabWith(fstab, name, "")
	return found
}

func runShareCmd(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: outpost share mount nfs SERVER:/PATH | smb //SERVER/SHARE --user USER [--name NAME]; outpost share unmount NAME; outpost share list")
	}
	if runtime.GOOS == "windows" {
		return errors.New("on Windows nothing needs mounting: enter the share as \\\\server\\share in Settings → Models → Model folders on the network")
	}
	switch args[0] {
	case "list":
		return shareList(out)
	case "unmount", "remove":
		if len(args) != 2 {
			return errors.New("usage: outpost share unmount NAME")
		}
		return shareUnmount(args[1], out)
	case "mount", "add":
	default:
		return fmt.Errorf("unknown share command %q (mount, unmount, list)", args[0])
	}
	if len(args) < 3 {
		return errors.New("usage: outpost share mount nfs SERVER:/PATH | smb //SERVER/SHARE --user USER [--name NAME]")
	}
	fs := flag.NewFlagSet("share mount", flag.ContinueOnError)
	user := fs.String("user", "", "SMB user name")
	domain := fs.String("domain", "", "SMB domain (optional)")
	name := fs.String("name", "", "name of the folder under "+shareMountBase()+" (default: the last part of the path)")
	noInstall := fs.Bool("no-install", false, "do not install nfs-common or cifs-utils when they are missing")
	if err := fs.Parse(args[3:]); err != nil {
		return err
	}
	s := shareSpec{Kind: strings.ToLower(args[1]), User: *user, Domain: *domain, Name: *name}
	var err error
	if s.Server, s.Path, err = parseShareTarget(s.Kind, args[2]); err != nil {
		return err
	}
	if err := s.check(); err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return errors.New("run it with sudo: mounting a share needs root")
	}
	return shareMount(s, !*noInstall, out)
}

func shareMount(s shareSpec, install bool, out io.Writer) error {
	mp := filepath.Join(shareMountBase(), s.Name)
	if isMounted(mp) {
		return fmt.Errorf("something is already mounted at %s; run sudo outpost share unmount %s first", mp, s.Name)
	}
	var password string
	if s.Kind == "smb" {
		var err error
		if password, err = readSecret("Password for "+s.User+" on "+s.Server+": ", os.Stdin, out); err != nil {
			return err
		}
	}
	if runtime.GOOS == "darwin" {
		return shareMountDarwin(s, mp, password, out)
	}
	if err := ensureMountHelper(s.Kind, install, out); err != nil {
		return err
	}
	cred := ""
	if s.Kind == "smb" {
		text, err := s.shareCredText(password)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(shareCredDir, 0o700); err != nil {
			return err
		}
		cred = filepath.Join(shareCredDir, s.Name+".cred")
		if err := writeSystemFile(cred, text, 0o600); err != nil {
			return err
		}
		os.Remove(cred + ".outpost-bak") // no second copy of a password
	}
	fstab, err := os.ReadFile("/etc/fstab")
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	next, _ := fstabWith(string(fstab), s.Name, s.fstabEntry(mp, cred))
	if err := writeSystemFile("/etc/fstab", next, 0o644); err != nil {
		return err
	}
	// After the entry, never before it: the controller may look at the folder at any moment, and the entry is
	// what tells it that an empty folder here is a share that is not mounted yet (shareAwaitsMount).
	if err := os.MkdirAll(mp, 0o755); err != nil {
		return err
	}
	if _, err := exec.LookPath("systemctl"); err == nil {
		_ = exec.Command("systemctl", "daemon-reload").Run()
	}
	cmd := exec.Command("mount", mp)
	b, err := cmd.CombinedOutput()
	if err != nil && !isMounted(mp) {
		return fmt.Errorf("the entry is in /etc/fstab, but mounting failed: %v: %s (check the server, path and login; sudo outpost share unmount %s removes it again)", err, strings.TrimSpace(string(b)), s.Name)
	}
	return shareMounted(mp, out)
}

func shareMountDarwin(s shareSpec, mp, password string, out io.Writer) error {
	const master, mapFile = "/etc/auto_master", "/etc/auto_outpost"
	m, err := os.ReadFile(master)
	if err != nil {
		return err
	}
	if !strings.Contains(string(m), "auto_outpost") {
		text := string(m)
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		if err := writeSystemFile(master, text+"/-\t\t\tauto_outpost\t-nosuid\n", 0o644); err != nil {
			return err
		}
	}
	cur, err := os.ReadFile(mapFile)
	if err != nil && !os.IsNotExist(err) {
		return err // as on Linux: a list that cannot be read is not written again with this one share in it
	}
	next, _ := fstabWith(string(cur), s.Name, s.autofsEntry(mp, password))
	if err := writeSystemFile(mapFile, next, 0o600); err != nil {
		return err
	}
	os.Remove(mapFile + ".outpost-bak") // it may hold a password
	if b, err := exec.Command("automount", "-vc").CombinedOutput(); err != nil {
		return fmt.Errorf("automount -vc: %v: %s", err, strings.TrimSpace(string(b)))
	}
	_, _ = os.ReadDir(mp) // trigger the mount
	return shareMounted(mp, out)
}

func shareMounted(mp string, out io.Writer) error {
	deadline := time.Now().Add(20 * time.Second)
	for !isMounted(mp) {
		if time.Now().After(deadline) {
			return fmt.Errorf("the share is configured but did not mount at %s within 20 s; check the server, path and login", mp)
		}
		_, _ = os.ReadDir(mp)
		time.Sleep(time.Second)
	}
	fmt.Fprintf(out, "Mounted at %s. It is mounted again at every start.\nIn Outpost: Settings → Models → Model folders on the network, folder %s (added for you when you used the form there).\n", mp, mp)
	return nil
}

func shareUnmount(name string, out io.Writer) error {
	if !validName(name) {
		return errors.New("give the name shown by outpost share list")
	}
	if os.Geteuid() != 0 {
		return errors.New("run it with sudo")
	}
	mp := filepath.Join(shareMountBase(), name)
	if isMounted(mp) {
		if b, err := exec.Command("umount", mp).CombinedOutput(); err != nil {
			if runtime.GOOS == "linux" {
				_ = exec.Command("umount", "-l", mp).Run() // busy (a node is copying): detach now, finish when idle
			} else {
				return fmt.Errorf("umount: %v: %s", err, strings.TrimSpace(string(b)))
			}
		}
	}
	file := "/etc/fstab"
	if runtime.GOOS == "darwin" {
		file = "/etc/auto_outpost"
	}
	cur, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	next, found := fstabWith(string(cur), name, "")
	if !found {
		return fmt.Errorf("no share called %s was added by outpost share mount", name)
	}
	mode := os.FileMode(0o644)
	if runtime.GOOS == "darwin" {
		mode = 0o600
	}
	if err := writeSystemFile(file, next, mode); err != nil {
		return err
	}
	if runtime.GOOS == "darwin" {
		os.Remove(file + ".outpost-bak")
		_ = exec.Command("automount", "-vc").Run()
	} else if _, err := exec.LookPath("systemctl"); err == nil {
		_ = exec.Command("systemctl", "daemon-reload").Run()
	}
	os.Remove(filepath.Join(shareCredDir, name+".cred"))
	os.Remove(mp) // only if empty, i.e. unmounted
	fmt.Fprintf(out, "Removed %s. Remove the folder in Settings → Models too; nothing on the share was deleted.\n", name)
	return nil
}

func shareList(out io.Writer) error {
	file := "/etc/fstab"
	if runtime.GOOS == "darwin" {
		file = "/etc/auto_outpost"
	}
	b, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	n := 0
	for _, l := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(l, shareFstabMark); ok {
			name, _, _ := strings.Cut(rest, " ")
			mp := filepath.Join(shareMountBase(), name)
			state := "not mounted"
			if isMounted(mp) {
				state = "mounted"
			}
			fmt.Fprintf(out, "%s\t%s\t%s\n", name, mp, state)
			n++
		}
	}
	if n == 0 {
		fmt.Fprintln(out, "No shares were added with outpost share mount.")
	}
	return nil
}
