package main

// What the installers decide about folders, the program's place and an earlier install. No build tags: the parts for
// Windows and macOS are tested on every system.

import (
	"errors"
	"fmt"
	"html"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// installDataDir makes a --data folder absolute and clean. A service is started in another folder than the installer
// (/ or System32), so a relative folder would be looked for there. def is used when nothing was given.
func installDataDir(given, def string) string {
	if given == "" {
		given = def
	}
	return absDataDir(given)
}

// nodeOwnDirs and nodeOwnFiles are what a node keeps in its data folder (TestNodeOwnNamesAreComplete). A file can have
// copies beside it: node.json.bak, node.log.1.
var (
	nodeOwnDirs = []string{"agent", "cache", "engines", "kvcache", "llama", "mcp", "models", "package-store", "sandbox-cache",
		"sd", "servers", "toolchains", "work"}
	nodeOwnFiles = []string{"battery-ok", "control.json", "controller-line", "engine-net-lock", "engine.json", "engine.key",
		"graphics-cards.json", "joined-as", "keep-gpu-free", "node.json", "node.lock", "node.log", "paused", "peer.crt", "peer.key",
		"tray.lock", "tray.log"}
)

// nodeOwnName reports whether an entry of a node's data folder is Outpost's.
func nodeOwnName(name string) bool {
	return slices.Contains(nodeOwnDirs, name) || slices.ContainsFunc(nodeOwnFiles, func(f string) bool {
		return name == f || strings.HasPrefix(name, f+".")
	})
}

// systemsOwnNames are what a system puts into a folder or at the top of a disk by itself.
var systemsOwnNames = []string{"lost+found", "System Volume Information", "$RECYCLE.BIN", "desktop.ini", "Thumbs.db", ".DS_Store",
	".Spotlight-V100", ".fseventsd", ".Trashes", ".TemporaryItems", ".DocumentRevisions-V100"}

// nodeFolderOK refuses a --data folder that holds other things than a node's. The installer gives the folder to the
// service's account, or on Windows locks it for all but administrators, and on a shared disk that took other people's
// files away from them. usual are the folders the installer uses by itself.
func nodeFolderOK(dir string, usual ...string) error {
	if slices.Contains(usual, dir) {
		return nil
	}
	es, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	other := ""
	for _, e := range es {
		name := e.Name()
		switch {
		case strings.HasPrefix(name, "node.json") && nodeOwnName(name), name == "node.lock":
			return nil // a node's folder, also one that was moved here or whose node was removed
		case slices.Contains(systemsOwnNames, name) || strings.HasPrefix(name, ".Trash-"):
			continue // an empty disk, or a folder that somebody made in Finder or Explorer
		case name == "work" || name == "models" || name == "agent":
			if in, err := os.ReadDir(filepath.Join(dir, name)); err == nil && len(in) == 0 {
				continue // an install that ended before the node had joined
			}
		}
		if other == "" {
			other = name
		}
	}
	if other == "" {
		return nil
	}
	return fmt.Errorf("%s is not empty and is not a node's folder (it holds %s): the node's folder is taken over whole, so give it one of its own, e.g. --data %s", dir, other, systemdQuote(filepath.Join(dir, "outpost-node")))
}

// ---- an earlier install ----

// flagValue is the value of --name in a command line ("" without it).
func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == "--" {
			break
		}
		key, val, eq := strings.Cut(a, "=")
		if !strings.HasPrefix(key, "-") || strings.TrimLeft(key, "-") != name {
			continue
		}
		if eq {
			return val
		}
		if i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// installedNodeData is the --data folder of an installed node or tray command (without the program).
// Installs from before winQuote wrote D:\x\ as "D:\x\", which Windows reads as D:\x" and whatever comes after it; no
// folder has a quote in its name there.
func installedNodeData(args []string) string {
	if len(args) == 0 || (args[0] != "node" && args[0] != "service" && args[0] != "tray") {
		return ""
	}
	d, _, _ := strings.Cut(flagValue(args[1:], "data"), `"`)
	if d == "" || !filepath.IsAbs(d) { // a relative one never worked: the service looked for it in its own folder
		return ""
	}
	return filepath.Clean(d)
}

// keptNodeData chooses the data folder for an install without --data: the one the installed service uses, or "" for
// the usual folders. Without this a second `install node` would join as a new node in the usual folder and leave the
// old one, with its models, behind. defaults are the folders the installer finds by itself.
func keptNodeData(installed string, defaults ...string) (string, error) {
	if installed == "" {
		return "", nil
	}
	for _, d := range defaults {
		if installed == filepath.Clean(d) {
			return "", nil
		}
	}
	if fi, err := os.Stat(installed); errors.Is(err, fs.ErrNotExist) || (err == nil && !fi.IsDir()) {
		return "", fmt.Errorf("the installed node keeps its data in %s, and that folder is not there now. If it is on a disk that is not connected, connect it and run this again; to use another folder, add --data DIR", installed)
	}
	fmt.Printf("Keeping --data %s from the installed service.\n", installed)
	return installed, nil
}

// unitUser is the account a node's unit runs as ("" when unit is not one that starts Outpost).
func unitUser(unit string) string {
	if a, ok := execStartArgs(unit); !ok || a[0] != "node" {
		return ""
	}
	for _, line := range strings.Split(unit, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "User="); ok {
			return strings.TrimSpace(v)
		}
	}
	return "root" // the installer writes no User= line for root
}

// unitNodeData is the data folder in a node's unit.
func unitNodeData(unit string) string {
	a, _ := execStartArgs(unit)
	return installedNodeData(a)
}

var (
	plistArgsRe   = regexp.MustCompile(`(?s)<key>ProgramArguments</key>\s*<array>(.*?)</array>`)
	plistStringRe = regexp.MustCompile(`(?s)<string>(.*?)</string>`)
)

// plistNodeData is the data folder in a LaunchDaemon's property list.
func plistNodeData(plist string) string {
	m := plistArgsRe.FindStringSubmatch(plist)
	if m == nil {
		return ""
	}
	var args []string
	for _, s := range plistStringRe.FindAllStringSubmatch(m[1], -1) {
		args = append(args, html.UnescapeString(s[1]))
	}
	if len(args) < 2 {
		return ""
	}
	return installedNodeData(args[1:])
}

// ---- joining ----

// joinForInstall joins with the code unless this machine has joined with it already (joinedWith): a code works once,
// so after an install that failed later on, the same command could otherwise never be run again. joined is false when
// the config that is there stays.
func joinForInstall(code, name string, was *NodeConfig) (cfg NodeConfig, joined bool, err error) {
	if joinedWith(was, code) {
		fmt.Println("This machine has already joined with this code; keeping its config.")
		return *was, false, nil
	}
	cfg, err = doJoin(code, name, was)
	return cfg, err == nil, err
}

// ---- the program on Windows ----

// lockRoot is the folder a lock applies to: C:\ProgramData\outpost when the data folder sits in a folder of
// that name, otherwise the data folder itself (never a parent that may hold other things).
func lockRoot(data string) string {
	parent := filepath.Dir(data)
	if strings.EqualFold(filepath.Base(parent), "outpost") && filepath.Dir(parent) != parent {
		return parent
	}
	return data
}

// lockRootOK is nodeFolderOK for the folder above the data folder, where that is the one Windows locks (D:\outpost for
// D:\outpost\node).
func lockRootOK(data string) error {
	root := lockRoot(data)
	if root == data {
		return nil
	}
	es, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range es {
		name := strings.ToLower(e.Name())
		if name == strings.ToLower(filepath.Base(data)) || name == "node" || name == "controller" || strings.HasPrefix(name, "outpost.exe") || slices.Contains(systemsOwnNames, e.Name()) {
			continue
		}
		return fmt.Errorf("%s holds other things than Outpost's (%s), and the install would lock all of it for other accounts: choose a folder that is not directly in one called outpost", root, e.Name())
	}
	return nil
}

// windowsExe is where the installer puts outpost.exe: inside the locked folder, because the service runs it as SYSTEM.
func windowsExe(data string) string { return filepath.Join(lockRoot(data), "outpost.exe") }

// oldWindowsExe is where installers before 2026-12-25 put it. The two differ for a data folder outside a folder called
// "outpost" (D:\ai\node): there the program lay in D:\ai, which every account may be able to write.
func oldWindowsExe(data string) string { return filepath.Join(filepath.Dir(data), "outpost.exe") }

// launcherFor is the program a Windows tray starts the node with: the installed outpost.exe, wherever the installer
// that ran here put it, or self where there is none.
func launcherFor(data, self string) string {
	if exe := windowsExe(data); fileExists(exe) {
		return exe
	}
	return nodeLauncher(data, self)
}

// winQuote quotes one argument of a Windows command line. Backslashes in front of the closing quote are doubled, or
// Windows would read \" as a quote that belongs to the name.
func winQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			slashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, slashes+1))
			slashes = 0
		default:
			slashes = 0
		}
		b.WriteByte(s[i])
	}
	b.WriteString(strings.Repeat(`\`, slashes))
	b.WriteByte('"')
	return b.String()
}

func serviceCommand(exe, data string) string {
	return winQuote(exe) + " service --data " + winQuote(data)
}

// trayCommand is what Windows runs at sign-in.
func trayCommand(exe, data string, service bool) string {
	s := winQuote(exe) + " tray --data " + winQuote(data)
	if service {
		s += " --service"
	}
	return s
}

// putProgram puts a copy of self at exe. A tray or a node may be running from exe, and Windows neither overwrites nor
// removes a running program but does let it be renamed, so the old one is set aside first. It is put back when the
// new one cannot go in its place. The names are launcherSwap's, so that its tidy removes what still runs now.
func putProgram(self, exe string, rename func(from, to string) error) error {
	s := launcherSwap{exe: exe}
	for _, p := range s.oldExes() { // from an earlier install
		os.Remove(p)
	}
	tmp := exe + ".new"
	_ = os.Remove(tmp) // a file left there by someone else would keep its owner
	if err := copyFile(self, tmp, 0o755); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("copy to %s: %w", exe, err)
	}
	aside := ""
	if fileExists(exe) {
		aside = s.oldName()
		if err := rename(exe, aside); err != nil {
			os.Remove(tmp)
			return fmt.Errorf("the old %s could not be moved out of the way (%w); close the program that uses it and run install again", exe, err)
		}
	}
	if err := rename(tmp, exe); err != nil {
		if aside != "" {
			if back := rename(aside, exe); back != nil {
				err = fmt.Errorf("%w; the old program is now %s", err, aside)
			}
		}
		os.Remove(tmp)
		return fmt.Errorf("could not put the new program at %s: %w", exe, err)
	}
	_ = flushNames(filepath.Dir(exe))
	if aside != "" {
		os.Remove(aside) // fails while it runs
	}
	return nil
}

// orRestart runs the part of an install for which the node was stopped. When it fails, restart brings back what ran
// before: a failed install must not leave the machine without its node.
func orRestart(install func() error, restart func() error) error {
	err := install()
	if err == nil {
		return nil
	}
	if rerr := restart(); rerr != nil {
		return fmt.Errorf("%w (and the node that was stopped for this could not be started again: %v)", err, rerr)
	}
	return err
}

// trayOf reports whether a process with this command line is a tray icon of the node in data. A tray without --service
// starts the node again when it stops; one with it only watches, and counts when all is set.
func trayOf(cmdline []string, data, defaultData string, all bool) bool {
	if len(cmdline) < 2 || cmdline[1] != "tray" {
		return false
	}
	d := installedNodeData(cmdline[1:])
	if d == "" {
		d = defaultData
	}
	if !strings.EqualFold(d, filepath.Clean(data)) {
		return false
	}
	for _, a := range cmdline[2:] {
		if strings.TrimLeft(a, "-") == "service" && !all {
			return false
		}
	}
	return true
}

// ---- folders in a person's home ----

// mkdirFor is MkdirAll by root in a person's home: the folders it had to create are given to that person. A
// ~/Library/LaunchAgents that belongs to root would keep every other program from adding a login item.
func mkdirFor(home *os.Root, dir string, chown func(dir string) error) error {
	var made []string
	for d := dir; d != filepath.Dir(d); d = filepath.Dir(d) { // ends at "."
		if _, err := home.Lstat(d); err == nil {
			break
		}
		made = append(made, d)
	}
	if err := home.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, d := range made {
		_ = chown(d)
	}
	return nil
}

// removeInHome removes a file from a home folder by root. As in removeTrayAutostart, a link that leads out is refused.
func removeInHome(home, rel string) error {
	hr, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer hr.Close()
	return hr.Remove(rel)
}

// trayFiles are what installTrayAutostart puts into a Linux account's home folder.
const (
	trayAutostartFile = ".config/autostart/outpost-tray.desktop"
	trayMenuFile      = ".local/share/applications/outpost-tray.desktop"
	trayIconFile      = ".local/share/icons/hicolor/64x64/apps/outpost.png"
)

// removeTrayAutostart takes the tray's files out of a home folder and reports whether there were any. It runs as root
// in a folder the account owns, so it goes through os.Root: a link that leads out of the home folder is refused.
func removeTrayAutostart(home string) bool {
	hr, err := os.OpenRoot(home)
	if err != nil {
		return false
	}
	defer hr.Close()
	found := false
	for _, f := range []string{trayAutostartFile, trayMenuFile, trayIconFile} {
		if hr.Remove(f) == nil {
			found = true
		}
	}
	return found
}
