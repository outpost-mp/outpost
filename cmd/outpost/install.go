package main

// `outpost install controller|node` sets Outpost up as a systemd service that
// starts at boot. `outpost uninstall controller|node` removes the service and
// keeps the data directory.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const installedBinary = "/usr/local/bin/outpost"

func unitPath(role string) string { return "/etc/systemd/system/outpost-" + role + ".service" }

func checkInstallable() error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("install currently supports Linux with systemd; on %s run `outpost node` directly for now", runtime.GOOS)
	}
	if os.Geteuid() != 0 {
		return errors.New("install needs root: run it with sudo")
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return errors.New("systemctl not found: installing as a service needs systemd. On this machine run `outpost node` or `outpost controller` yourself")
	}
	return nil
}

func runInstall(args []string) error {
	if len(args) == 0 || (args[0] != "controller" && args[0] != "node") {
		return errors.New("usage: outpost install controller|node [flags]")
	}
	if runtime.GOOS == "windows" && args[0] == "node" {
		return installNodeWindows(args[1:])
	}
	if runtime.GOOS == "darwin" && args[0] == "node" {
		return installNodeDarwin(args[1:])
	}
	if args[0] == "controller" && restoreOnly(args[1:]) {
		// Only unpacks a backup into a folder: no service, no root, any system. A controller that is run by hand
		// (Windows, macOS, a machine without systemd) is moved this way.
		return installController(args[1:])
	}
	if err := checkInstallable(); err != nil {
		return err
	}
	if args[0] == "controller" {
		return installController(args[1:])
	}
	return installNode(args[1:])
}

// uninstalledText says what "outpost uninstall" left on a Linux machine: unit is the service file it removed.
func uninstalledText(role, unit string) string {
	dir := ""
	if a, ok := execStartArgs(unit); ok {
		dir = unitDataDir(a)
	}
	if dir == "" { // the service was removed before, or edited by hand
		return fmt.Sprintf("Removed the outpost-%s service. Its data folder was kept.", role)
	}
	return fmt.Sprintf("Removed the outpost-%s service. Its data folder %s and the program %s were kept; delete them by hand if you do not need them any more.", role, dir, installedBinary)
}

func runUninstall(args []string) error {
	if len(args) == 0 || (args[0] != "controller" && args[0] != "node") {
		return errors.New("usage: outpost uninstall controller|node")
	}
	if runtime.GOOS == "windows" && args[0] == "node" {
		return uninstallNodeWindows()
	}
	if runtime.GOOS == "darwin" && args[0] == "node" {
		return uninstallNodeDarwin()
	}
	if err := checkInstallable(); err != nil {
		return err
	}
	role := args[0]
	unit := readUnit(role) // before the unit goes
	account := unitUser(unit)
	_ = exec.Command("systemctl", "disable", "--now", "outpost-"+role).Run()
	if err := os.Remove(unitPath(role)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_ = exec.Command("systemctl", "daemon-reload").Run()
	fmt.Println(uninstalledText(role, unit))
	if role == "node" {
		if account == "" { // the service was removed before
			account = os.Getenv("SUDO_USER")
		}
		if u, err := user.Lookup(account); err == nil && removeTrayAutostart(u.HomeDir) {
			fmt.Println("Removed the tray icon from the desktop login and the app menu. If it still shows, choose \"Close this icon only\" in its menu.")
		}
	}
	return nil
}

// copySelfToBin installs this executable at /usr/local/bin/outpost.
func copySelfToBin() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if s, _ := filepath.EvalSymlinks(self); s == installedBinary {
		return nil
	}
	if err := placeProgram(self, installedBinary); err != nil {
		return fmt.Errorf("copy to %s: %w", installedBinary, err)
	}
	fmt.Printf("Installed %s (Outpost %s)\n", installedBinary, Version)
	return nil
}

// placeProgram puts a copy of the program self at dst. It is written to a new file under a name nobody can foresee: on a
// Mac with Homebrew the folder belongs to a person, who could have put a link under a fixed name for root to write through.
func placeProgram(self, dst string) error {
	in, err := os.Open(self)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dst), ".outpost-new-*")
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(0o755)
	}
	if err == nil {
		err = out.Sync() // on disk before the rename, as in copyFile
	}
	if e := out.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = renameSynced(out.Name(), dst)
	}
	if err != nil {
		os.Remove(out.Name())
	}
	return err
}

func systemdQuote(s string) string {
	if s == "" || strings.ContainsAny(s, " \t\"'\\") {
		return strconv.Quote(s)
	}
	return s
}

// unitFolderOK refuses a data folder whose name systemd would not take as it is written: in the ExecStart= line of a
// service "%" and "$" stand for other things, so the service could look for its data somewhere else. unit is the
// service that is installed now: a folder it already uses, or that holds a node's or controller's files, is left alone,
// because not every such name goes wrong and the data must not be left behind.
func unitFolderOK(dir, unit string) error {
	if !strings.ContainsAny(dir, "%$") {
		return nil
	}
	if a, ok := execStartArgs(unit); ok && unitDataDir(a) == filepath.Clean(dir) {
		return nil
	}
	for _, f := range []string{"node.json", "settings.json"} { // in use already, by a unit somebody wrote by hand
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			return nil
		}
	}
	return fmt.Errorf("the data folder %s has a %% or a $ in its name, which a systemd service reads as something else: choose a folder without them with --data DIR", dir)
}

// controllerHardening is added to the controller's systemd unit. The controller reads files and pages
// from people and the internet and runs git, so a parsing bug should not be a free hand on the machine.
// It still runs as root, so the rules have to hold against root:
//
//   - ProtectSystem=strict: the whole file system is read-only for it except its data folder, /mnt and
//     /media (a backup folder on a mounted share), a private /tmp, and what --allow-write names. With
//     "full" (the first version of this, 2026-12-05) /var stayed writable, and root can write a crontab there.
//   - CapabilityBoundingSet: an allow-list. Without CAP_SYS_ADMIN it cannot mount, so it cannot turn the
//     read-only folders writable again (systemd's own manual says the Protect options need this); without
//     CAP_SYS_MODULE it cannot load a kernel module; without CAP_SYS_PTRACE it cannot take over another
//     process; without CAP_SETUID and CAP_SETGID it cannot become another account. What stays is what
//     the controller and its built-in node use: file access as root, a low port, priorities, locked
//     memory, and CAP_SETFCAP, which the kernel asks of root before it may start a command in a user
//     namespace (the exec sandbox's no-network layer).
//   - InaccessiblePaths: the password hashes, sudo rules and root's ssh keys are hidden.
//
// Left out on purpose: PrivateDevices, DeviceAllow and ProtectClock (each switches on a device filter that
// hides the GPU from the built-in node), a system call filter (Chromium and llama.cpp builds vary too
// much to promise a list), and a dedicated account (dropped by the owner on 2026-12-13: Outpost adds
// no account to the machine; see docs/roadmap/service-lockdown-second-pass.md).
const controllerHardening = `NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=read-only
PrivateTmp=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectHostname=yes
RestrictSUIDSGID=yes
RestrictRealtime=yes
LockPersonality=yes
SystemCallArchitectures=native
CapabilityBoundingSet=CAP_CHOWN CAP_DAC_OVERRIDE CAP_DAC_READ_SEARCH CAP_FOWNER CAP_FSETID CAP_KILL CAP_NET_BIND_SERVICE CAP_SYS_NICE CAP_IPC_LOCK CAP_SYS_RESOURCE CAP_SETFCAP
InaccessiblePaths=-/etc/shadow -/etc/gshadow -/etc/sudoers -/etc/sudoers.d -/root/.ssh
ReadWritePaths=-/mnt -/media
`

// unitFormatMark is the first line of a confined controller unit. The number goes up when the rules
// change, so a start can tell an older unit from the current one (install_migrate.go).
const unitFormatMark = "# Outpost controller unit, format 2."

// nvidiaPreStart runs before the controller, outside its confinement (the "+"), and is skipped without
// complaint where there is no NVIDIA driver (the "-"). The driver's kernel modules and device files are
// otherwise made on first use by whoever uses the GPU first, which the confined controller may no longer do.
const nvidiaPreStart = "ExecStartPre=+-/usr/bin/nvidia-modprobe -u -c=0\n"

// nodeGroups gives the node its own part of the cgroup tree, so that it can limit the memory and the number of
// processes of a program in a sealed space (internal/sandbox, sealed_cgroup_linux.go). OOMPolicy keeps the node
// running when the kernel ends such a program; without it systemd would stop the whole service.
const nodeGroups = "Delegate=memory pids cpu\nDelegateSubgroup=node\n" + oomContinue

// oomContinue is in the controller's unit for the same reason: when the built-in node's model server or a file
// reader runs the machine out of memory and the kernel ends it, systemd would by default stop the controller too.
const oomContinue = "OOMPolicy=continue\n"

// unitOpts are the parts of a unit that are not the same for every install.
type unitOpts struct {
	Unconfined bool     // controller only: this machine cannot set the confinement up (confinementWorks)
	Writable   []string // controller only: more folders it may write (--allow-write, the backup folder)
}

// unitPathValue writes a folder for a ReadWritePaths= line: quoted when needed, "%" doubled (systemd
// reads % as a specifier), and with a leading "-" so a folder that is missing (an unmounted share)
// does not stop the service from starting.
func unitPathValue(p string, optional bool) string {
	v := systemdQuote(strings.ReplaceAll(p, "%", "%%"))
	if optional {
		return "-" + v
	}
	return v
}

// unitText is the systemd unit for a role.
func unitText(role, description, userName, home string, execArgs []string) string {
	return unitTextWith(role, description, userName, home, execArgs, unitOpts{})
}

func unitTextWith(role, description, userName, home string, execArgs []string, o unitOpts) string {
	parts := []string{installedBinary}
	for _, a := range execArgs {
		parts = append(parts, systemdQuote(a))
	}
	var b strings.Builder
	confined := role == "controller" && !o.Unconfined
	if confined {
		b.WriteString(unitFormatMark + " Written by `outpost install controller`, which writes it again:\n# keep your own changes in a drop-in (sudo systemctl edit outpost-controller).\n")
	}
	fmt.Fprintf(&b, "[Unit]\nDescription=%s\nAfter=network-online.target\nWants=network-online.target\n\n[Service]\nType=simple\n", description)
	if userName != "" && userName != "root" {
		fmt.Fprintf(&b, "User=%s\nEnvironment=HOME=%s\n", userName, home)
	}
	if confined {
		b.WriteString(controllerHardening)
		data := unitDataDir(execArgs)
		if data != "" { // must exist, so no "-": a controller without its data folder should not start
			fmt.Fprintf(&b, "ReadWritePaths=%s\n", unitPathValue(data, false))
		}
		seen := map[string]bool{data: true}
		for _, w := range o.Writable {
			w = filepath.Clean(w)
			if !writableAllowed(w) || seen[w] {
				continue
			}
			seen[w] = true
			fmt.Fprintf(&b, "ReadWritePaths=%s\n", unitPathValue(w, true))
		}
		b.WriteString(nvidiaPreStart)
	}
	switch role {
	case "node":
		b.WriteString(nodeGroups)
	case "controller":
		b.WriteString(oomContinue)
	}
	// Exit code 75 is a deliberate quit from the tray icon: stay stopped.
	fmt.Fprintf(&b, "ExecStart=%s\nRestart=always\nRestartSec=3\nRestartPreventExitStatus=%d\n\n[Install]\nWantedBy=multi-user.target\n", strings.Join(parts, " "), exitQuit)
	return b.String()
}

// unitDataDir is the --data folder among a unit's arguments.
func unitDataDir(execArgs []string) string {
	for i, a := range execArgs {
		if a == "--data" && i+1 < len(execArgs) {
			return filepath.Clean(execArgs[i+1])
		}
	}
	return ""
}

func writeUnit(role, description, userName, home string, execArgs []string) error {
	return writeUnitText(role, unitText(role, description, userName, home, execArgs))
}

func writeUnitText(role, text string) error {
	if err := writeFileAtomic(unitPath(role), []byte(text), 0o644); err != nil {
		return err
	}
	for _, c := range [][]string{{"daemon-reload"}, {"enable", "outpost-" + role}, {"restart", "outpost-" + role}} {
		if out, err := exec.Command("systemctl", c...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(c, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// restoreOnly reports whether the flags of `install controller` ask for --no-service.
func restoreOnly(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		name, val, has := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if strings.HasPrefix(a, "-") && name == "no-service" && (!has || val == "true" || val == "1") {
			return true
		}
	}
	return false
}

// checkControllerFlags refuses flags the service could not run with, before anything on this machine is changed. Written
// into the unit, a --listen without its colon let the install say that the service runs while it ended at every start.
func checkControllerFlags(listen, advertise string, allowWrite []string) error {
	_, port, err := net.SplitHostPort(listen)
	if err == nil {
		_, err = net.LookupPort("tcp", port)
	}
	if err != nil {
		return fmt.Errorf("--listen %s: give a port with a colon before it, e.g. :8443, or an address of this machine and a port, e.g. 192.0.2.10:8443", listen)
	}
	if advertise != "" && !webAddress(advertise) {
		return fmt.Errorf("--advertise %s: give the whole address, e.g. https://192.0.2.10:8443", advertise)
	}
	for _, w := range allowWrite {
		if !filepath.IsAbs(w) {
			return fmt.Errorf("--allow-write %s: give the full path of a folder", w)
		}
		if !writableAllowed(w) {
			return fmt.Errorf("--allow-write %s: that is a system folder or the whole of a shared one; name a folder of its own, e.g. /srv/backups", w)
		}
	}
	return nil
}

// controllerFlags is what `install controller` was asked for.
type controllerFlags struct {
	listen, data, advertise, restore, setupFrom string
	partial, force, noService                   bool
	allowWrite                                  pathList
}

// readControllerFlags reads the flags. What was not given comes from unit, the service that is installed now ("" for
// none), also with --restore: the controller goes on where its nodes look for it, and with its data where it was. Only
// --no-service leaves the installed service out of it, because it unpacks into a folder of its own.
func readControllerFlags(args []string, unit string) (f controllerFlags, dataDefault string) {
	fsf := flag.NewFlagSet("install controller", flag.ExitOnError)
	fsf.StringVar(&f.listen, "listen", ":8443", "address to listen on")
	dataDefault = "/var/lib/outpost/controller"
	if restoreOnly(args) {
		dataDefault = defaultDataDir("controller") // where `outpost controller` run by this account looks
	}
	fsf.StringVar(&f.data, "data", dataDefault, "data directory")
	fsf.StringVar(&f.advertise, "advertise", "", "URL nodes use to reach the controller, e.g. https://192.0.2.10:8443")
	fsf.StringVar(&f.restore, "restore", "", "restore this backup file (.opb) into the data directory first")
	fsf.BoolVar(&f.partial, "partial", false, "with --restore: bring back what can be read of a damaged backup")
	fsf.BoolVar(&f.force, "force", false, "with --restore: overwrite an existing controller's data")
	fsf.BoolVar(&f.noService, "no-service", false, "with --restore: only restore the data; do not install the program or the service (for tests and for restoring into a folder to inspect)")
	fsf.StringVar(&f.setupFrom, "setup-allow-from", "", "who may choose the first admin password: comma-separated CIDRs, or \"any\" (default: private/LAN addresses only)")
	fsf.Var(&f.allowWrite, "allow-write", "a folder outside the data directory that the confined service may write, e.g. a backup folder (repeat for more; /mnt and /media are always writable)")
	_ = fsf.Parse(args)
	if !restoreOnly(args) {
		keepInstalledFlags(fsf, unit)
	}
	return f, dataDefault
}

func installController(args []string) (err error) {
	unit := ""
	if runtime.GOOS == "linux" {
		unit = readUnit("controller")
	}
	f, dataDefault := readControllerFlags(args, unit)

	if _, err := parseSetupAllow(f.setupFrom); err != nil {
		return err
	}
	f.data = installDataDir(f.data, dataDefault)
	if restoreOnly(args) && !f.noService {
		return errors.New("--no-service was not read as a flag: put file names with spaces in quotes, and flags before anything else")
	}
	if f.noService {
		if f.restore == "" {
			return errors.New("--no-service goes with --restore")
		}
		return runRestore(f.restore, f.data, f.force, true, f.partial)
	}
	if err := unitFolderOK(f.data, readUnit("controller")); err != nil {
		return err
	}
	if err := checkControllerFlags(f.listen, f.advertise, f.allowWrite); err != nil {
		return err
	}
	if err := copySelfToBin(); err != nil {
		return err
	}
	endOldRollbackIn(f.data)
	if err := os.MkdirAll(f.data, 0o700); err != nil {
		return err
	}
	if f.restore != "" {
		running := f.force && controllerServiceRuns()
		if err := runRestore(f.restore, f.data, f.force, false, f.partial); err != nil {
			return err
		}
		if running {
			defer func() { // the service was stopped for the restore, and only the last step below starts it
				if err != nil && !controllerServiceRuns() {
					startAfterRestore()
				}
			}()
		}
	}
	for _, n := range healKeyFiles(f.data) { // the start would do the same: do not refuse the install for it
		fmt.Println(n)
	}
	if _, _, err := loadOrCreateCert(f.data); err != nil {
		return err
	}
	c := &Controller{dataDir: f.data}
	if err := c.loadAdmin(false); err != nil {
		return err
	}
	execArgs := []string{"controller", "--data", f.data, "--listen", f.listen}
	if f.setupFrom != "" {
		execArgs = append(execArgs, "--setup-allow-from", f.setupFrom)
	}
	if f.advertise != "" {
		execArgs = append(execArgs, "--advertise", f.advertise)
	}
	for _, w := range f.allowWrite {
		// The rule only applies to a folder that exists when the service starts, and the confined
		// service could not make it afterwards.
		if err := os.MkdirAll(w, 0o700); err != nil {
			return fmt.Errorf("--allow-write %s: %w", w, err)
		}
	}
	// Folders named by an earlier install stay writable. The list comes from the command line and the
	// unit file only, never from settings.json: the confined service can write that file, and a folder
	// taken from it would let a compromised controller widen its own confinement at the next install.
	opts := unitOpts{Writable: mergePaths(f.allowWrite, unitWritable(readUnit("controller")))}
	if b := savedBackupDir(f.data); b != "" && !pathAllowedBy(b, f.data, opts.Writable) {
		fmt.Printf("Scheduled backups go to %s, which the confined service may not write.\nIf that is the folder you chose, run this command again with --allow-write %s\n", b, systemdQuote(b))
	}
	_ = os.Remove(confinementFailedPath(f.data)) // installing by hand is the way to try again
	if err := confinementWorks(unitTextWith("controller", "Outpost controller", "root", "", execArgs, opts), installedBinary); err != nil {
		opts.Unconfined = true
		fmt.Printf("This machine cannot confine the service (%v), which happens in some containers.\n"+
			"The controller is installed WITHOUT confinement: a flaw in something it reads could change this machine.\n"+
			"In a Proxmox LXC container, turn on the container's \"nesting\" feature and run this install command again.\n", err)
	}
	if err := writeUnitText("controller", unitTextWith("controller", "Outpost controller", "root", "", execArgs, opts)); err != nil {
		return err
	}
	fmt.Println("The outpost-controller service is running and starts at boot.")
	if !opts.Unconfined {
		fmt.Println("It is confined: it can write only its data folder, /mnt, /media and folders given with --allow-write.")
	}
	url := f.advertise
	if url == "" {
		_, port, _ := net.SplitHostPort(f.listen)
		host := "<this-machine's-IP>"
		if ips := localIPs(); len(ips) > 0 {
			host = ips[0].String()
		}
		url = "https://" + net.JoinHostPort(host, port)
		fmt.Println("Address detected automatically; pass --advertise https://HOST:PORT only if nodes need a different one.")
	}
	fmt.Println("Web UI:", url)
	if c.needsSetup() {
		fmt.Println("No admin password yet: open the web UI and choose one. Whoever opens it first does that,")
		fmt.Println("so do it now; by default only private/LAN addresses are accepted (see --setup-allow-from).")
	} else {
		fmt.Println("Admin password: unchanged from before.")
	}
	fmt.Println("Logs: journalctl -u outpost-controller -f")
	return nil
}

func installNode(args []string) error {
	fsf := flag.NewFlagSet("install node", flag.ExitOnError)
	join := fsf.String("join", "", "join token from the controller UI (not needed if this machine already joined)")
	userName := fsf.String("user", "", "user the node runs as (default: the user who ran sudo)")
	data := fsf.String("data", "", "data directory (default: an existing node config, else ~USER/.outpost/node)")
	name := fsf.String("name", "", "display name to register with (default: hostname)")
	_ = fsf.Parse(args)
	if *data != "" {
		*data = installDataDir(*data, "")
	}
	unit := readUnit("node")
	saved, savedUser := unitNodeData(unit), unitUser(unit)
	sudoUser := os.Getenv("SUDO_USER")
	if sudoUser == "" {
		sudoUser = "root"
	}
	savedAccount, _ := user.Lookup(savedUser)
	if *userName == "" && savedAccount != nil {
		*userName = savedUser
		if savedUser != sudoUser {
			fmt.Printf("Keeping --user %s from the installed service.\n", savedUser)
		}
	}
	if *userName == "" {
		*userName = sudoUser
	}
	u, err := user.Lookup(*userName)
	if err != nil {
		return fmt.Errorf("the node cannot run as %q (%w): make that account first, or name another one with --user", *userName, err)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)

	kept := *data == ""
	if kept {
		usual := []string{filepath.Join(u.HomeDir, ".outpost", "node")}
		if savedAccount != nil { // another account's own folder is not one to take over with --user
			usual = append(usual, filepath.Join(savedAccount.HomeDir, ".outpost", "node"))
		}
		if *data, err = keptNodeData(saved, usual...); err != nil {
			return err
		}
	}
	dir := *data
	if dir == "" {
		candidates := []string{filepath.Join(u.HomeDir, ".outpost", "node"), "/var/lib/outpost/node"}
		dir = candidates[0]
		for _, c := range candidates {
			if _, err := os.Stat(filepath.Join(c, "node.json")); err == nil {
				dir = c
				break
			}
		}
	}
	if err := unitFolderOK(dir, unit); err != nil { // before the join code is used up
		return err
	}
	if !kept && dir != saved {
		if err := nodeFolderOK(dir, filepath.Join(u.HomeDir, ".outpost", "node"), "/var/lib/outpost/node"); err != nil {
			return err
		}
	}
	// The installer is root, and the account it installs for owns its home folder and, after a first
	// install, the data folder. Everything below goes through os.Root, which refuses a link that leads
	// out of the folder, so a planted link cannot make root create, overwrite or hand over a file elsewhere.
	var nd *os.Root
	if kept = kept && *data != ""; kept { // the installed service's own folder, which nobody typed now
		nd, err = openKeptDir(savedAccount, dir)
	} else {
		nd, err = openNodeDir(u.HomeDir, dir, *data != "", uid, gid)
	}
	if err != nil {
		return err
	}
	defer nd.Close()
	for _, d := range []string{"work", "models", "agent"} {
		if fi, err := nd.Lstat(d); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			// The account pointed this folder elsewhere (models on another disk). The service follows
			// the link as that account; root does not touch what is behind it.
			fmt.Printf("%s is a link; left as it is.\n", filepath.Join(dir, d))
			continue
		}
		if err := nd.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("%s: %w", filepath.Join(dir, d), err)
		}
	}
	if *join != "" {
		cfg, joined, err := joinForInstall(*join, *name, joinedBefore(nd.ReadFile))
		if err != nil {
			return err
		}
		if joined {
			b, _ := json.MarshalIndent(cfg, "", "  ")
			if err := writeRootFile(nd, "node.json", b, 0o600); err != nil {
				return err
			}
			_ = nd.Remove("node.json.bak")     // an earlier join's copy must not come back as this node's identity
			_ = nd.Remove("node.json.removed") // nor its removal (markNodeRemoved)
			fmt.Printf("Joined %s as %s\n", cfg.Controller, cfg.NodeID)
		}
	} else if _, err := nd.Lstat("node.json"); err != nil {
		return fmt.Errorf("no node config in %s; add --join TOKEN (from Add node in the controller UI)", dir)
	} else {
		fmt.Printf("Using the existing node config in %s\n", dir)
	}
	// The service user owns its data so it can install updates without root.
	if left := chownTree(nd, uid, gid); len(left) > 0 {
		fmt.Printf("Left as it is in %s, because it is not Outpost's: %s\n", dir, strings.Join(left, ", "))
	}
	if err := copySelfToBin(); err != nil {
		return err
	}
	if agent, err := nd.OpenRoot("agent"); err == nil {
		endOldRollback(agent)
		agent.Close()
	}
	if err := writeUnit("node", "Outpost node", u.Username, u.HomeDir, []string{"node", "--data", dir}); err != nil {
		return err
	}
	fmt.Printf("The outpost-node service is running as %s and starts at boot.\n", u.Username)
	openPeerPort()
	if hasDesktop() {
		if err := installTrayAutostart(u, uid, gid, dir); err != nil {
			fmt.Println("Tray icon not set up:", err)
		} else {
			fmt.Println("Tray icon: starts when", u.Username, "logs in to the desktop; now:", launchTrayNow(uid, gid, u.HomeDir, dir))
			fmt.Println("If no icon shows, check the AppIndicator extension is on and read", filepath.Join(dir, "tray.log"))
		}
	}
	fmt.Println("If you also started `outpost node` by hand, stop that copy (Ctrl+C) so only the service runs.")
	fmt.Println("Logs: journalctl -u outpost-node -f")
	return nil
}

var askPassword = readPassword // tests replace it

// ignoreSignals is signal.Ignore for a command that ends soon after. It cannot be undone (signal.Reset does not) and
// every program started afterwards ignores the signals too, so the tests replace it.
var ignoreSignals = signal.Ignore

// killSignals end a command that a person started: Ctrl+C and Ctrl+\, a dropped SSH connection (SIGHUP, or SIGPIPE when
// the output goes through another program), and kill.
var killSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE, syscall.SIGQUIT}

// runResetPassword sets a new admin password and restarts the service so it
// takes effect. Existing browser sessions are signed out.
func runResetPassword(args []string) error {
	fsf := flag.NewFlagSet("reset-password", flag.ExitOnError)
	data := fsf.String("data", defaultDataDir("controller"), "controller data directory")
	clearPw := fsf.Bool("clear", false, "remove the password; choose a new one in the web UI (no prompt)")
	user := fsf.String("user", "", "reset this user instead of the first admin (needs a new password, or prints a one-time sign-in link with --clear)")
	_ = fsf.Parse(args)
	if _, err := os.Stat(filepath.Join(*data, "tls.crt")); err != nil {
		return fmt.Errorf("no controller data in %s (use --data DIR, or run with sudo for /var/lib/outpost/controller)", *data)
	}
	c := &Controller{dataDir: *data}
	var save func() error // what is written once the controller no longer runs
	var err error
	if *user != "" {
		save, err = resetUser(c, *user, *clearPw)
	} else {
		save, err = resetAdmin(c, *clearPw)
	}
	if err != nil {
		return err
	}
	if err := c.canSave("a new password"); err != nil {
		return err
	}
	// Stopped first: a controller that is told to stop still answers for some seconds, and when it saved an account in
	// them (somebody signed in), the old password was back.
	ignoreSignals(killSignals...) // any of them now would leave the controller stopped
	fmt.Println("Restarting the controller if it runs; this can take some seconds...")
	stopped := stopControllerService()
	err = save()
	if stopped {
		if out, serr := exec.Command("systemctl", "start", "outpost-controller").CombinedOutput(); serr != nil {
			serr = fmt.Errorf("the outpost-controller service could not be started again (%v: %s): run sudo systemctl start outpost-controller", serr, strings.TrimSpace(string(out)))
			if err == nil {
				return fmt.Errorf("saved, but %w", serr)
			}
			return errors.Join(err, serr)
		}
		if err == nil {
			fmt.Println("Restarted outpost-controller; sign in with the new password.")
		}
		return err
	}
	if err != nil {
		return err
	}
	return restartControllerService()
}

// resetAdmin asks for the first admin's new password and returns what stores it.
func resetAdmin(c *Controller, clear bool) (save func() error, err error) {
	pw := ""
	if err := c.loadUsers(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	others := len(c.users) > 1 // then the password cannot be cleared: the next visitor would be the admin
	c.mu.Unlock()
	if clear && others {
		return nil, errOtherUsers // now, and not once the controller was stopped for it
	}
	if !clear {
		ask := "New admin password (leave blank to choose it in the web UI instead): "
		if others {
			ask = "New admin password: "
		}
		pw = askPassword(ask)
		if pw == "" && others {
			return nil, errors.New("no password was typed; nothing changed")
		}
		if pw != "" {
			if err := checkTypedPassword(pw); err != nil {
				return nil, err
			}
		}
	}
	return func() error {
		if pw == "" {
			// Back to first-run state: the next visitor to the web UI chooses the password.
			if err := c.loadAdmin(true); err != nil {
				return err
			}
			fmt.Println("Admin password removed. Open the web UI right away to choose a new one (first-run setup).")
			return nil
		}
		if err := c.loadUsers(); err != nil { // as they are now: saving the new password writes the whole list
			return err
		}
		if err := c.setAdminPassword(pw); err != nil {
			return err
		}
		_ = os.Remove(c.sessionsPath())
		fmt.Println("Admin password changed.")
		return nil
	}, nil
}

func checkTypedPassword(pw string) error {
	if err := validNewPassword(pw); err != nil {
		return err
	}
	if again := askPassword("Repeat it: "); again != pw {
		return errors.New("the passwords do not match; nothing changed")
	}
	return nil
}

// restartControllerService restarts the systemd service when it is running, so a changed password takes effect.
func restartControllerService() error {
	if runtime.GOOS == "linux" && exec.Command("systemctl", "is-active", "--quiet", "outpost-controller").Run() == nil {
		if out, err := exec.Command("systemctl", "restart", "outpost-controller").CombinedOutput(); err != nil {
			return fmt.Errorf("saved, but restarting the service failed: %v: %s", err, strings.TrimSpace(string(out)))
		}
		fmt.Println("Restarted outpost-controller; sign in with the new password.")
	} else {
		if inContainer() {
			fmt.Println("Restart the container so the change takes effect.")
			return nil
		}
		fmt.Println("If a controller is running by hand, restart it so the change takes effect.")
	}
	return nil
}

// resetUser asks for one user's new password, or with clear makes a one-time sign-in link (24 hours), and returns what
// stores it.
func resetUser(c *Controller, name string, clear bool) (save func() error, err error) {
	if err := c.loadAdmin(false); err != nil {
		return nil, err
	}
	c.mu.Lock()
	known := c.userByNameLocked(name) != nil
	c.mu.Unlock()
	if !known {
		return nil, fmt.Errorf("there is no user called %q", name)
	}
	pw := ""
	if !clear {
		pw = askPassword("New password for " + name + ": ")
		if err := checkTypedPassword(pw); err != nil {
			return nil, err
		}
	}
	return func() error {
		if err := c.loadAdmin(false); err != nil { // as they are now
			return err
		}
		if clear {
			tok, hash := newInvite()
			c.mu.Lock()
			u := c.userByNameLocked(name)
			if u == nil {
				c.mu.Unlock()
				return fmt.Errorf("there is no user called %q", name)
			}
			u.InviteHash, u.InviteExp = hash, time.Now().Add(inviteLife)
			c.saveUsersLocked()
			c.mu.Unlock()
			c.usersSavedNow() // the command ends right after this
			fmt.Printf("One-time link for %s (valid 24 hours): open  https://<controller address>/#/invite/%s\n", u.Name, tok)
		} else {
			if err := c.setUserPassword(name, pw); err != nil {
				return err
			}
			fmt.Println("Password changed for", name)
		}
		_ = os.Remove(c.sessionsPath())
		return nil
	}, nil
}

// hasDesktop reports whether this Linux machine has a graphical session type
// installed, so a tray icon makes sense.
func hasDesktop() bool {
	for _, d := range []string{"/usr/share/xsessions", "/usr/share/wayland-sessions"} {
		if es, err := os.ReadDir(d); err == nil && len(es) > 0 {
			return true
		}
	}
	return false
}

// installTrayAutostart adds the tray icon to the user's desktop login and
// app menu (freedesktop autostart), with Outpost's icon.
func installTrayAutostart(u *user.User, uid, gid int, dataDir string) error {
	icon := filepath.Join(u.HomeDir, trayIconFile)
	entry := fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=Outpost node
Comment=Status icon for this Outpost node: pause work, join another controller, quit
Exec=%s tray --data %s
Icon=%s
Terminal=false
Categories=Utility;System;
X-GNOME-Autostart-enabled=true
`, installedBinary, systemdQuote(dataDir), icon)
	files := map[string][]byte{
		trayAutostartFile: []byte(entry),
		trayMenuFile:      []byte(entry),
		trayIconFile:      trayPNG(trayOnline),
	}
	// Root writes into a folder the account owns: stay inside it (see openNodeDir).
	hr, err := os.OpenRoot(u.HomeDir)
	if err != nil {
		return err
	}
	defer hr.Close()
	for rel, b := range files {
		if err := hr.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
			return err
		}
		if err := writeRootFile(hr, rel, b, 0o644); err != nil {
			return err
		}
		// Every folder created under the home directory belongs to the user.
		for d := rel; d != "."; d = filepath.Dir(d) {
			_ = hr.Lchown(d, uid, gid)
		}
	}
	return nil
}

// openNodeDir creates the node's data folder and opens it as an os.Root. The default folder lies in the
// account's home, which the account controls, so it is created through the home folder's own Root: a
// link on the way that leaves the home folder is refused. A folder given with --data is the admin's
// own choice and is used as given (it may be a link to another disk).
func openNodeDir(home, dir string, explicit bool, uid, gid int) (*os.Root, error) {
	rel, err := filepath.Rel(home, dir)
	underHome := err == nil && rel != "." && filepath.IsLocal(rel)
	if underHome && !explicit {
		hr, err := os.OpenRoot(home)
		if err != nil {
			return nil, err
		}
		defer hr.Close()
		if err := hr.MkdirAll(rel, 0o700); err != nil {
			return nil, homeLinkError(dir, err)
		}
		// Folders between the home and the data folder (~/.outpost) must belong to the user too,
		// or the service cannot reach its data.
		for p := filepath.Dir(rel); p != "."; p = filepath.Dir(p) {
			_ = hr.Lchown(p, uid, gid)
		}
		nd, err := hr.OpenRoot(rel)
		if err != nil {
			return nil, homeLinkError(dir, err)
		}
		return nd, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if underHome {
		for p := filepath.Dir(dir); p != home && len(p) > len(home); p = filepath.Dir(p) {
			_ = os.Lchown(p, uid, gid)
		}
	}
	return os.OpenRoot(dir)
}

// openKeptDir opens the data folder an installed service uses. An admin chose it once, but the service's account owns it
// and may have put a link in its place since, so root takes it only when what it opens belongs to that account.
func openKeptDir(owner *user.User, dir string) (*os.Root, error) {
	if owner == nil {
		return nil, fmt.Errorf("the account the installed service runs as does not exist; add --data %s to go on with its folder", dir)
	}
	uid, _ := strconv.Atoi(owner.Uid)
	gid, _ := strconv.Atoi(owner.Gid)
	var nd *os.Root
	var err error
	if rel, rerr := filepath.Rel(owner.HomeDir, dir); rerr == nil && rel != "." && filepath.IsLocal(rel) {
		nd, err = openNodeDir(owner.HomeDir, dir, false, uid, gid)
	} else {
		nd, err = os.OpenRoot(dir)
	}
	if err != nil {
		return nil, err
	}
	fi, err := nd.Stat(".")
	if err == nil && !ownedBy(fi, uid) {
		err = fmt.Errorf("%s does not belong to %s, the account the installed service runs as; if it is the right folder, add --data %s", dir, owner.Username, dir)
	}
	if err != nil {
		nd.Close()
		return nil, err
	}
	return nd, nil
}

func homeLinkError(dir string, err error) error {
	return fmt.Errorf("%s: %w (if this folder is a link to another disk, pass --data with the real path)", dir, err)
}

// writeRootFile writes a file inside r without following a link at its name: the data goes to a new
// file (created exclusively, so nothing planted is opened) that then replaces whatever is at name.
func writeRootFile(r *os.Root, name string, data []byte, mode os.FileMode) error {
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	tmp := filepath.Join(filepath.Dir(name), "."+filepath.Base(name)+".new-"+hex.EncodeToString(rnd[:]))
	f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = r.Rename(tmp, name)
	}
	if err != nil {
		_ = r.Remove(tmp)
	}
	return err
}

// chownTree hands the node's data folder to the account: the folder, and what is Outpost's in it (nodeOwnName). It
// returns the names of the rest, which keeps its owner: with --data on a shared disk that is other people's. Links are
// not followed: a link is given away itself, never what it points at, and the walk does not go through one.
func chownTree(r *os.Root, uid, gid int) (left []string) {
	_ = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if p != "." && !strings.Contains(p, "/") && !nodeOwnName(p) { // io/fs paths have "/" on every system
			left = append(left, p)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err == nil {
			_ = r.Lchown(p, uid, gid)
		}
		return nil
	})
	return left
}

// openPeerPort lets other nodes reach this node's model-sharing port (8444).
// It only touches a firewall that is already active (ufw or firewalld); with
// none, there is nothing to open. Best effort: a failure only means copies
// from this node fall back to the controller.
func openPeerPort() {
	port := strconv.Itoa(peerPort)
	if _, err := exec.LookPath("ufw"); err == nil {
		if out, _ := exec.Command("ufw", "status").Output(); strings.Contains(string(out), "Status: active") {
			if err := exec.Command("ufw", "allow", port+"/tcp", "comment", "Outpost model sharing").Run(); err == nil {
				fmt.Println("Opened TCP port", port, "in ufw so other nodes can copy models from this one.")
			} else {
				fmt.Println("Could not open port", port, "in ufw:", err)
			}
		}
	}
	if _, err := exec.LookPath("firewall-cmd"); err == nil {
		if out, _ := exec.Command("firewall-cmd", "--state").Output(); strings.TrimSpace(string(out)) == "running" {
			if exec.Command("firewall-cmd", "--permanent", "--add-port="+port+"/tcp").Run() == nil && exec.Command("firewall-cmd", "--reload").Run() == nil {
				fmt.Println("Opened TCP port", port, "in firewalld so other nodes can copy models from this one.")
			} else {
				fmt.Println("Could not open port", port, "in firewalld; run: firewall-cmd --permanent --add-port="+port+"/tcp && firewall-cmd --reload")
			}
		}
	}
}
