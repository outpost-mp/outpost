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
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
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
		return errors.New("systemctl not found; install needs systemd")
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
	if err := checkInstallable(); err != nil {
		return err
	}
	if args[0] == "controller" {
		return installController(args[1:])
	}
	return installNode(args[1:])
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
	_ = exec.Command("systemctl", "disable", "--now", "outpost-"+role).Run()
	if err := os.Remove(unitPath(role)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_ = exec.Command("systemctl", "daemon-reload").Run()
	fmt.Printf("Removed the outpost-%s service. Its data directory was kept.\n", role)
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
	tmp := installedBinary + ".new"
	if err := copyFile(self, tmp, 0o755); err != nil {
		return fmt.Errorf("copy to %s: %w", installedBinary, err)
	}
	if err := os.Rename(tmp, installedBinary); err != nil {
		return err
	}
	fmt.Printf("Installed %s (Outpost %s)\n", installedBinary, Version)
	return nil
}

func systemdQuote(s string) string {
	if s == "" || strings.ContainsAny(s, " \t\"'\\") {
		return strconv.Quote(s)
	}
	return s
}

// controllerHardening is added to the controller's systemd unit. The controller reads files and pages
// from people and the internet and runs git, so a parsing bug should not be a free hand on the machine:
// the system folders and the home folders become read-only for it, it gets a private /tmp and it can
// never gain privileges (setuid files, new capabilities). Everything it writes lives in its data folder,
// which stays writable, as do /mnt, /srv, /var and /opt, so a backup folder on a mounted share keeps working
// (a backup folder under /home needs a drop-in with ReadWritePaths=, see docs/operations.md). Left out on
// purpose: PrivateDevices and ProtectKernelModules (the built-in node's GPU driver may load a module on first use) and a dedicated user (file ownership, its own plan).
const controllerHardening = `NoNewPrivileges=yes
ProtectSystem=full
ProtectHome=read-only
PrivateTmp=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
LockPersonality=yes
`

// unitText is the systemd unit for a role.
func unitText(role, description, userName, home string, execArgs []string) string {
	parts := []string{installedBinary}
	for _, a := range execArgs {
		parts = append(parts, systemdQuote(a))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Unit]\nDescription=%s\nAfter=network-online.target\nWants=network-online.target\n\n[Service]\nType=simple\n", description)
	if userName != "" && userName != "root" {
		fmt.Fprintf(&b, "User=%s\nEnvironment=HOME=%s\n", userName, home)
	}
	if role == "controller" {
		b.WriteString(controllerHardening)
		for i, a := range execArgs { // a data folder under /home must stay writable
			if a == "--data" && i+1 < len(execArgs) {
				fmt.Fprintf(&b, "ReadWritePaths=%s\n", systemdQuote(strings.ReplaceAll(execArgs[i+1], "%", "%%")))
			}
		}
	}
	// Exit code 75 is a deliberate quit from the tray icon: stay stopped.
	fmt.Fprintf(&b, "ExecStart=%s\nRestart=always\nRestartSec=3\nRestartPreventExitStatus=%d\n\n[Install]\nWantedBy=multi-user.target\n", strings.Join(parts, " "), exitQuit)
	return b.String()
}

func writeUnit(role, description, userName, home string, execArgs []string) error {
	if err := os.WriteFile(unitPath(role), []byte(unitText(role, description, userName, home, execArgs)), 0o644); err != nil {
		return err
	}
	for _, c := range [][]string{{"daemon-reload"}, {"enable", "outpost-" + role}, {"restart", "outpost-" + role}} {
		if out, err := exec.Command("systemctl", c...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(c, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func installController(args []string) error {
	fsf := flag.NewFlagSet("install controller", flag.ExitOnError)
	listen := fsf.String("listen", ":8443", "address to listen on")
	data := fsf.String("data", "/var/lib/outpost/controller", "data directory")
	advertise := fsf.String("advertise", "", "URL nodes use to reach the controller, e.g. https://192.0.2.10:8443")
	restore := fsf.String("restore", "", "restore this backup file (.opb) into the data directory first")
	force := fsf.Bool("force", false, "with --restore: overwrite an existing controller's data")
	noService := fsf.Bool("no-service", false, "with --restore: only restore the data; do not install the program or the service (for tests and for restoring into a folder to inspect)")
	setupFrom := fsf.String("setup-allow-from", "", "who may choose the first admin password: comma-separated CIDRs, or \"any\" (default: private/LAN addresses only)")
	_ = fsf.Parse(args)

	if _, err := parseSetupAllow(*setupFrom); err != nil {
		return err
	}
	if *noService {
		if *restore == "" {
			return errors.New("--no-service goes with --restore")
		}
		return runRestore(*restore, *data, *force, true)
	}
	if err := copySelfToBin(); err != nil {
		return err
	}
	if err := os.MkdirAll(*data, 0o700); err != nil {
		return err
	}
	if *restore != "" {
		if err := runRestore(*restore, *data, *force, false); err != nil {
			return err
		}
	}
	if _, _, err := loadOrCreateCert(*data); err != nil {
		return err
	}
	c := &Controller{dataDir: *data}
	if err := c.loadAdmin(false); err != nil {
		return err
	}
	execArgs := []string{"controller", "--data", *data, "--listen", *listen}
	if *setupFrom != "" {
		execArgs = append(execArgs, "--setup-allow-from", *setupFrom)
	}
	if *advertise != "" {
		execArgs = append(execArgs, "--advertise", *advertise)
	}
	if err := writeUnit("controller", "Outpost controller", "root", "", execArgs); err != nil {
		return err
	}
	fmt.Println("The outpost-controller service is running and starts at boot.")
	url := *advertise
	if url == "" {
		_, port, _ := net.SplitHostPort(*listen)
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

	if *userName == "" {
		*userName = os.Getenv("SUDO_USER")
	}
	if *userName == "" {
		*userName = "root"
	}
	u, err := user.Lookup(*userName)
	if err != nil {
		return fmt.Errorf("user %q: %w", *userName, err)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)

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
	// The installer is root, and the account it installs for owns its home folder and, after a first
	// install, the data folder. Everything below goes through os.Root, which refuses a link that leads
	// out of the folder, so a planted link cannot make root create, overwrite or hand over a file elsewhere.
	nd, err := openNodeDir(u.HomeDir, dir, *data != "", uid, gid)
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
		cfg, err := doJoin(*join, *name)
		if err != nil {
			return err
		}
		b, _ := json.MarshalIndent(cfg, "", "  ")
		if err := writeRootFile(nd, "node.json", b, 0o600); err != nil {
			return err
		}
		_ = nd.Remove("node.json.bak") // an earlier join's copy must not come back as this node's identity
		fmt.Printf("Joined %s as %s\n", cfg.Controller, cfg.NodeID)
	} else if _, err := nd.Lstat("node.json"); err != nil {
		return fmt.Errorf("no node config in %s; add --join TOKEN (from Add node in the controller UI)", dir)
	} else {
		fmt.Printf("Using the existing node config in %s\n", dir)
	}
	// The service user owns its data so it can install updates without root.
	chownTree(nd, uid, gid)
	if err := copySelfToBin(); err != nil {
		return err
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
	if *user != "" {
		if err := c.loadAdmin(false); err != nil {
			return err
		}
		if err := resetUser(c, *user, *clearPw); err != nil {
			return err
		}
		_ = os.Remove(filepath.Join(*data, "sessions.json"))
		return restartControllerService()
	}
	pw := ""
	if !*clearPw {
		pw = readPassword("New admin password (leave blank to choose it in the web UI instead): ")
		if pw != "" {
			if err := validNewPassword(pw); err != nil {
				return err
			}
			if again := readPassword("Repeat it: "); again != pw {
				return errors.New("the passwords do not match; nothing changed")
			}
		}
	}
	if pw == "" {
		// Back to first-run state: the next visitor to the web UI chooses the password.
		if err := c.loadAdmin(true); err != nil {
			return err
		}
		fmt.Println("Admin password removed. Open the web UI right away to choose a new one (first-run setup).")
	} else {
		if err := c.setAdminPassword(pw); err != nil {
			return err
		}
		_ = os.Remove(filepath.Join(*data, "sessions.json"))
		fmt.Println("Admin password changed.")
	}
	return restartControllerService()
}

// restartControllerService restarts the systemd service when it is running, so a changed password takes effect.
func restartControllerService() error {
	if runtime.GOOS == "linux" && exec.Command("systemctl", "is-active", "--quiet", "outpost-controller").Run() == nil {
		if out, err := exec.Command("systemctl", "restart", "outpost-controller").CombinedOutput(); err != nil {
			return fmt.Errorf("saved, but restarting the service failed: %v: %s", err, strings.TrimSpace(string(out)))
		}
		fmt.Println("Restarted outpost-controller; sign in with the new password.")
	} else {
		fmt.Println("If a controller is running by hand, restart it so the change takes effect.")
	}
	return nil
}

// resetUser sets one user's password from the terminal, or with clear prints a one-time sign-in link path (24 hours).
func resetUser(c *Controller, name string, clear bool) error {
	c.mu.Lock()
	u := c.userByNameLocked(name)
	c.mu.Unlock()
	if u == nil {
		return fmt.Errorf("there is no user called %q", name)
	}
	if clear {
		tok, hash := newInvite()
		c.mu.Lock()
		u.InviteHash, u.InviteExp = hash, time.Now().Add(inviteLife)
		c.saveUsersLocked()
		c.mu.Unlock()
		fmt.Printf("One-time link for %s (valid 24 hours): open  https://<controller address>/#/invite/%s\n", u.Name, tok)
		return nil
	}
	pw := readPassword("New password for " + u.Name + ": ")
	if err := validNewPassword(pw); err != nil {
		return err
	}
	if again := readPassword("Repeat it: "); again != pw {
		return errors.New("the passwords do not match; nothing changed")
	}
	if err := c.setUserPassword(u.Name, pw); err != nil {
		return err
	}
	fmt.Println("Password changed for", u.Name)
	return nil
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
	const iconRel = ".local/share/icons/hicolor/64x64/apps/outpost.png"
	icon := filepath.Join(u.HomeDir, iconRel)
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
		".config/autostart/outpost-tray.desktop":         []byte(entry),
		".local/share/applications/outpost-tray.desktop": []byte(entry),
		iconRel: trayPNG(trayOnline),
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

// chownTree hands everything in r to the account. Links are not followed: a link is given away itself,
// never what it points at, and the walk does not go through one.
func chownTree(r *os.Root, uid, gid int) {
	_ = fs.WalkDir(r.FS(), ".", func(p string, _ fs.DirEntry, err error) error {
		if err == nil {
			_ = r.Lchown(p, uid, gid)
		}
		return nil
	})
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
