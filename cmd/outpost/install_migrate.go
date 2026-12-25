package main

// Keeps the controller's systemd unit confined on machines that were installed before the confinement
// existed (full review P2-17). The unit is only written by `outpost install controller`, which most
// people run once, while updates arrive through the web UI. So an updated controller that finds itself
// running from an old unit rewrites the unit itself and restarts once:
//
//   - only as root, as the outpost-controller service, and only when the unit is exactly what an older
//     installer wrote (every line is one it could have written, see oldControllerUnitArgs): a unit somebody
//     edited by hand is left alone, with one log line;
//   - only after a throwaway unit with the same rules has run on this machine (confinementWorks). Some
//     containers cannot set the rules up, and there the real unit would fail to start, over and over;
//   - a unit that is already confined is never rewritten here. A confined controller could not anyway:
//     /etc is read-only for it. Such a unit with older rules gets the current ones the next time the
//     install command runs, and a log line says so.
//
// The rewritten unit starts the same program with the same arguments. Rolling back to an older Outpost
// afterwards keeps the new unit; older versions write only inside the data folder, so they run under it.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// pathList is a flag that may be given more than once.
type pathList []string

func (p *pathList) String() string     { return strings.Join(*p, ",") }
func (p *pathList) Set(v string) error { *p = append(*p, filepath.Clean(v)); return nil }

var _ flag.Value = (*pathList)(nil)

// mergePaths joins lists of folders, dropping empty and repeated ones and keeping the order.
func mergePaths(lists ...[]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range lists {
		for _, p := range l {
			if p == "" || !filepath.IsAbs(p) {
				continue
			}
			p = filepath.Clean(p)
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// writableAllowed says whether a folder may be named in ReadWritePaths=. The root, the system folders
// and anything in them would hand back what the confinement takes away, so they are refused wherever
// the folder came from (a typing slip on the command line, or a settings file the confined service
// itself can write).
func writableAllowed(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	p = filepath.Clean(p)
	for _, whole := range []string{"/", "/var", "/home", "/opt", "/srv", "/mnt", "/media", "/tmp", "/var/lib", "/var/spool", "/var/tmp"} {
		if p == whole { // a folder inside these is fine; the whole of one is not a backup folder
			return false
		}
	}
	for _, sys := range []string{"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/boot", "/dev", "/proc", "/sys", "/run", "/root", "/var/spool", "/var/lib/dpkg", "/var/lib/systemd", "/snap"} {
		if p == sys || strings.HasPrefix(p, sys+"/") {
			return false
		}
	}
	return true
}

func readUnit(role string) string {
	b, err := os.ReadFile(unitPath(role))
	if err != nil {
		return ""
	}
	return string(b)
}

// savedBackupDir is the folder scheduled backups go to, read straight from settings.json (the installer
// and the migration run before the controller has loaded its settings). Empty when backups are off.
func savedBackupDir(dataDir string) string {
	b, err := os.ReadFile(filepath.Join(dataDir, "settings.json"))
	if err != nil {
		return ""
	}
	var s struct {
		On  bool   `json:"backup_enabled"`
		Dir string `json:"backup_dir"`
	}
	if json.Unmarshal(b, &s) != nil || !s.On || !filepath.IsAbs(s.Dir) {
		return ""
	}
	return filepath.Clean(s.Dir)
}

// unitWritable lists the extra folders a confined unit names in ReadWritePaths= lines (not the data
// folder and not the built-in /mnt and /media), so installing again keeps them.
func unitWritable(unit string) []string {
	if !strings.Contains(unit, unitFormatMark) {
		return nil
	}
	skip := map[string]bool{"/mnt": true, "/media": true}
	if a, ok := execStartArgs(unit); ok {
		skip[unitDataDir(a)] = true
	}
	var out []string
	for _, line := range strings.Split(unit, "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(line), "ReadWritePaths=")
		if !ok {
			continue
		}
		words, ok := splitUnitWords(v)
		if !ok {
			continue
		}
		for _, w := range words {
			w = strings.ReplaceAll(strings.TrimPrefix(w, "-"), "%%", "%")
			if filepath.IsAbs(w) && !skip[filepath.Clean(w)] {
				out = append(out, filepath.Clean(w))
			}
		}
	}
	return out
}

// splitUnitWords splits a unit value the way systemdQuote wrote it: words separated by spaces, a word
// with spaces or quotes in it written as a Go-quoted string (optionally after a "-"). ok is false for
// anything else, which callers treat as "not written by Outpost".
func splitUnitWords(s string) (words []string, ok bool) {
	s = strings.TrimSpace(s)
	for s != "" {
		prefix := ""
		if strings.HasPrefix(s, `-"`) {
			prefix, s = "-", s[1:]
		}
		if s[0] == '"' {
			q, err := strconv.QuotedPrefix(s)
			if err != nil {
				return nil, false
			}
			w, err := strconv.Unquote(q)
			if err != nil {
				return nil, false
			}
			words, s = append(words, prefix+w), s[len(q):]
			if s != "" && s[0] != ' ' {
				return nil, false
			}
		} else {
			i := strings.IndexByte(s, ' ')
			if i < 0 {
				i = len(s)
			}
			if strings.ContainsAny(s[:i], "\"'\\") {
				return nil, false
			}
			words, s = append(words, s[:i]), s[i:]
		}
		s = strings.TrimLeft(s, " ")
	}
	return words, true
}

// execStartArgs returns the arguments after the program in a unit's ExecStart= line, when that line
// starts the installed Outpost program.
func execStartArgs(unit string) ([]string, bool) {
	for _, line := range strings.Split(unit, "\n") {
		v, ok := strings.CutPrefix(line, "ExecStart=")
		if !ok {
			continue
		}
		words, ok := splitUnitWords(v)
		if !ok || len(words) < 2 || words[0] != installedBinary {
			return nil, false
		}
		return words[1:], true
	}
	return nil, false
}

// oldUnitLine matches every line an installer from before the confinement could have written for the
// controller, other than ExecStart= (checked by writing it again and comparing).
var oldUnitLine = regexp.MustCompile(`^(\[Unit\]|\[Service\]|\[Install\]|Description=Outpost controller|After=network(-online)?\.target|Wants=network-online\.target|Type=simple|Restart=(always|on-failure)|RestartSec=\d+|RestartPreventExitStatus=\d+|OOMPolicy=continue|WantedBy=multi-user\.target)$`)

// oldControllerUnitArgs reports whether unit is an unconfined controller unit exactly as an older
// installer wrote it, and returns the controller's arguments from it. A comment, an extra setting, a
// different program or a "%" in an argument all make it "not ours", and the migration leaves it alone.
func oldControllerUnitArgs(unit string) ([]string, bool) {
	exec := ""
	for _, line := range strings.Split(strings.ReplaceAll(unit, "\r\n", "\n"), "\n") {
		line = strings.TrimRight(line, " \t")
		switch {
		case line == "":
		case strings.HasPrefix(line, "ExecStart="):
			if exec != "" {
				return nil, false
			}
			exec = line
		case !oldUnitLine.MatchString(line):
			return nil, false
		}
	}
	args, ok := execStartArgs(exec)
	if !ok || len(args) == 0 || args[0] != "controller" || strings.Contains(exec, "%") || unitDataDir(args) == "" {
		return nil, false
	}
	parts := []string{installedBinary}
	for _, a := range args {
		parts = append(parts, systemdQuote(a))
	}
	if "ExecStart="+strings.Join(parts, " ") != exec { // writing it again must give the same line
		return nil, false
	}
	return args, true
}

// confinementProps turns the [Service] rules of a unit text into systemd-run properties.
func confinementProps(unit string) []string {
	var out []string
	for _, line := range strings.Split(unit, "\n") {
		k, _, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		switch k {
		case "Description", "After", "Wants", "Type", "ExecStart", "ExecStartPre", "Restart", "RestartSec", "RestartPreventExitStatus", "OOMPolicy", "WantedBy":
			continue
		}
		out = append(out, "--property="+line)
	}
	return out
}

// confinementWorks starts a throwaway unit with the same rules as unit and a program that does nothing.
// It returns an error when this machine cannot set the rules up (an unprivileged container, a very old
// systemd): the real service would then fail before Outpost even starts, and keep failing.
//
// program is an Outpost binary the confined unit can see: the installed one for the installer (its own
// file may sit in /tmp, which the unit does not share), the running one for the migration (the installed
// one may be too old to know "version").
var confinementWorks = func(unit, program string) error {
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return errors.New("systemd-run was not found")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := append([]string{"--wait", "--collect", "--quiet", "--unit=outpost-confinement-check-" + strconv.Itoa(os.Getpid())}, confinementProps(unit)...)
	args = append(args, program, "version")
	run := exec.CommandContext(ctx, "systemd-run", args...)
	run.WaitDelay = childWaitDelay
	out, err := run.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, shortText(strings.TrimSpace(string(out)), 300))
	}
	return nil
}

// runsAsControllerService reports whether this process is the outpost-controller systemd service.
func runsAsControllerService() bool {
	if os.Getenv("INVOCATION_ID") == "" {
		return false
	}
	b, err := os.ReadFile("/proc/self/cgroup")
	return err == nil && strings.Contains(string(b), "/outpost-controller.service")
}

// migrateControllerUnit is called once at controller start (see the comment at the top). When it
// rewrote the unit it asks systemd for a restart and waits for it, so nothing starts twice.
func migrateControllerUnit(dataDir string) {
	if runtime.GOOS != "linux" || os.Getuid() != 0 || !runsAsControllerService() {
		return
	}
	unit := readUnit("controller")
	switch {
	case unit == "" || strings.Contains(unit, unitFormatMark):
		return
	case strings.Contains(unit, "ProtectSystem="):
		log.Printf("service: this controller's systemd unit has the first, looser confinement rules; run `sudo outpost install controller` once to get the current ones (data and passwords are kept)")
		return
	}
	if fileExists(confinementFailedPath(dataDir)) {
		log.Printf("service: confining this controller was tried and undone (see %s); it runs unconfined. Run `sudo outpost install controller` to try again", confinementFailedPath(dataDir))
		return
	}
	args, ok := oldControllerUnitArgs(unit)
	if d, _ := filepath.Glob(unitPath("controller") + ".d/*.conf"); len(d) > 0 {
		ok = false // settings added in a drop-in were never run under the new rules
	}
	if !ok {
		log.Printf("service: the systemd unit %s was changed by hand, so it was not replaced; this controller runs unconfined. Run `sudo outpost install controller` to confine it", unitPath("controller"))
		return
	}
	if unitDataDir(args) != filepath.Clean(dataDir) {
		return // another controller's unit
	}
	// The backup folder is read from settings.json here only: this process is not confined yet, so the
	// file cannot have been written by a confined one. The installer never reads it (see installController).
	var writable []string
	if b := savedBackupDir(dataDir); b != "" && writableAllowed(b) {
		writable = append(writable, b)
	}
	text := unitTextWith("controller", "Outpost controller", "root", "", args, unitOpts{Writable: writable})
	self, err := os.Executable()
	if err != nil {
		return
	}
	if err := confinementWorks(text, self); err != nil {
		log.Printf("service: this machine cannot confine the controller service (%v); the unit is unchanged and the controller runs unconfined", explainErr(err))
		return
	}
	if err := os.WriteFile(unitPath("controller")+".before-confinement", []byte(unit), 0o644); err != nil {
		log.Printf("service: could not keep a copy of the old systemd unit (%v); the unit is unchanged", explainErr(err))
		return
	}
	if err := writeFileAtomic(unitPath("controller"), []byte(text), 0o644); err != nil {
		log.Printf("service: could not write the confined systemd unit (%v); the controller runs unconfined", explainErr(err))
		return
	}
	if out, err := exec.Command("systemctl", "daemon-reload").CombinedOutput(); err != nil {
		log.Printf("service: systemctl daemon-reload: %v: %s; the confined unit applies after the next restart of the machine or the service", explainErr(err), strings.TrimSpace(string(out)))
		return
	}
	// A check that runs outside the service two minutes from now: if the controller is not up and steady
	// under the new unit by then, it puts the old unit back (runUnitCheck).
	// It runs a copy of this program kept beside the installed one, which the confined service cannot
	// write: the copy in the data folder could be swapped by the very service the check is there to
	// judge. (/run would be the tidier place, but it is mounted noexec on most systems.)
	checker := unitCheckProgram
	_ = os.Remove(checker)
	if err := copyFile(self, checker, 0o700); err != nil {
		log.Printf("service: could not prepare the check that undoes a failed confinement (%v); putting the old unit back", explainErr(err))
		_ = writeFileAtomic(unitPath("controller"), []byte(unit), 0o644)
		_ = exec.Command("systemctl", "daemon-reload").Run()
		return
	}
	if out, err := exec.Command("systemd-run", "--quiet", "--collect", "--on-active=120", "--unit=outpost-unit-check-"+strconv.Itoa(os.Getpid()),
		checker, "unit-check", "--data", dataDir).CombinedOutput(); err != nil {
		_ = os.Remove(checker)
		log.Printf("service: could not schedule the check that undoes a failed confinement (%v: %s); putting the old unit back", explainErr(err), strings.TrimSpace(string(out)))
		_ = writeFileAtomic(unitPath("controller"), []byte(unit), 0o644)
		_ = exec.Command("systemctl", "daemon-reload").Run()
		return
	}
	log.Printf("service: the controller's systemd unit is now confined (the old one is kept as %s.before-confinement); restarting once to apply it", unitPath("controller"))
	if out, err := exec.Command("systemctl", "restart", "--no-block", "outpost-controller").CombinedOutput(); err != nil {
		log.Printf("service: systemctl restart: %v: %s; the confined unit applies after the next restart", explainErr(err), strings.TrimSpace(string(out)))
		return
	}
	time.Sleep(20 * time.Second) // systemd stops this process within moments; do not start work meanwhile
	log.Printf("service: the restart did not arrive; carrying on, the confined unit applies after the next restart")
}

// confinedHint adds what to do when a folder cannot be written because of the service's confinement.
func confinedHint(err error, dir string) string {
	msg := err.Error()
	if runtime.GOOS == "linux" && errors.Is(err, syscall.EROFS) {
		msg += fmt.Sprintf(". The controller service may only write its data folder, /mnt and /media. To allow this folder, run on the controller: sudo outpost install controller --allow-write %s (your data, passwords, address and port are kept)", systemdQuote(dir))
	}
	return msg
}

// keepInstalledFlags fills the options that were not given on the command line from the unit an earlier
// install wrote, so `outpost install controller` (or `--allow-write DIR` alone) run again keeps the
// address, data folder and port instead of quietly going back to the defaults.
func keepInstalledFlags(fsf *flag.FlagSet, unit string) {
	old, ok := execStartArgs(unit)
	if !ok || len(old) == 0 || old[0] != "controller" {
		return
	}
	given := map[string]bool{}
	fsf.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for i := 1; i+1 < len(old); i += 2 {
		name := strings.TrimLeft(old[i], "-")
		switch name {
		case "listen", "data", "advertise", "setup-allow-from":
		default:
			return // not a line this installer wrote
		}
		if given[name] || fsf.Lookup(name) == nil {
			continue
		}
		val := old[i+1]
		if name == "data" && !filepath.IsAbs(val) {
			val = filepath.Join("/", val) // an older install wrote it as typed, and systemd starts the service in /
		}
		if fsf.Lookup(name).Value.String() != val {
			fmt.Printf("Keeping --%s %s from the existing service.\n", name, val)
		}
		_ = fsf.Set(name, val)
	}
}

// unitCheckProgram is the copy of Outpost the check runs from; it deletes itself when it is done.
const unitCheckProgram = installedBinary + "-unit-check"

func confinementFailedPath(dataDir string) string {
	return filepath.Join(dataDir, "unit-confinement-failed")
}

// runUnitCheck is `outpost unit-check --data DIR`, started by systemd two minutes after the migration
// rewrote the unit, as root and outside the service. The controller must be running and must not have
// been restarted by systemd since. Otherwise the confined unit does not work on this machine in a way
// the throwaway check could not see: the old unit is put back, the service restarted, and a note left
// in the data folder so the next start does not try again.
func runUnitCheck(args []string) error {
	fsf := flag.NewFlagSet("unit-check", flag.ExitOnError)
	data := fsf.String("data", "", "the controller's data directory")
	_ = fsf.Parse(args)
	if runtime.GOOS != "linux" || os.Getuid() != 0 || *data == "" {
		return errors.New("unit-check is run by the controller service itself")
	}
	if self, err := os.Executable(); err == nil && self == unitCheckProgram {
		defer os.Remove(self) // the copy made for this one run
	}
	backup := unitPath("controller") + ".before-confinement"
	old, err := os.ReadFile(backup)
	if err != nil || !strings.Contains(readUnit("controller"), unitFormatMark) {
		return nil // nothing was migrated, or the unit was changed again since
	}
	if _, ok := oldControllerUnitArgs(string(old)); !ok {
		return nil // not a unit the migration kept
	}
	active := exec.Command("systemctl", "is-active", "--quiet", "outpost-controller").Run() == nil
	restarts, _ := exec.Command("systemctl", "show", "outpost-controller", "-p", "NRestarts", "--value").Output()
	if active && strings.TrimSpace(string(restarts)) == "0" {
		fmt.Println("the confined outpost-controller service is running; nothing to do")
		return nil
	}
	fmt.Printf("the confined outpost-controller service is not steady (active=%v, restarts=%s); putting the old unit back\n", active, strings.TrimSpace(string(restarts)))
	if err := writeFileAtomic(unitPath("controller"), old, 0o644); err != nil {
		return err
	}
	note := "The confined systemd unit did not keep the controller running on " + time.Now().Format(time.RFC3339) +
		", so the unit from before was put back.\nLook at: journalctl -u outpost-controller\nTo try again: sudo outpost install controller\n"
	// O_EXCL: never through a link. The service that just failed can write this folder.
	_ = os.Remove(confinementFailedPath(*data))
	if f, err := os.OpenFile(confinementFailedPath(*data), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		_, _ = f.WriteString(note)
		f.Close()
	}
	_ = exec.Command("systemctl", "daemon-reload").Run()
	if out, err := exec.Command("systemctl", "restart", "outpost-controller").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl restart: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// pathAllowedBy reports whether the confined service may write dir: inside the data folder, /mnt, /media
// or one of the extra folders.
func pathAllowedBy(dir, data string, extra []string) bool {
	dir = filepath.Clean(dir)
	for _, w := range append([]string{data, "/mnt", "/media"}, extra...) {
		w = filepath.Clean(w)
		if dir == w || strings.HasPrefix(dir, w+"/") {
			return true
		}
	}
	return false
}
