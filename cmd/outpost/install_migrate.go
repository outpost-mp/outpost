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
var oldUnitLine = regexp.MustCompile(`^(\[Unit\]|\[Service\]|\[Install\]|Description=Outpost controller|After=network(-online)?\.target|Wants=network-online\.target|Type=simple|Restart=(always|on-failure)|RestartSec=\d+|RestartPreventExitStatus=\d+|WantedBy=multi-user\.target)$`)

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
		case "Description", "After", "Wants", "Type", "ExecStart", "ExecStartPre", "Restart", "RestartSec", "RestartPreventExitStatus", "WantedBy":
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
	out, err := exec.CommandContext(ctx, "systemd-run", args...).CombinedOutput()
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
	args, ok := oldControllerUnitArgs(unit)
	if !ok {
		log.Printf("service: the systemd unit %s was changed by hand, so it was not replaced; this controller runs unconfined. Run `sudo outpost install controller` to confine it", unitPath("controller"))
		return
	}
	if unitDataDir(args) != filepath.Clean(dataDir) {
		return // another controller's unit
	}
	text := unitTextWith("controller", "Outpost controller", "root", "", args, unitOpts{Writable: mergePaths([]string{savedBackupDir(dataDir)})})
	self, err := os.Executable()
	if err != nil {
		return
	}
	if err := confinementWorks(text, self); err != nil {
		log.Printf("service: this machine cannot confine the controller service (%v); the unit is unchanged and the controller runs unconfined", err)
		return
	}
	if err := os.WriteFile(unitPath("controller")+".before-confinement", []byte(unit), 0o644); err != nil {
		log.Printf("service: could not keep a copy of the old systemd unit (%v); the unit is unchanged", err)
		return
	}
	if err := writeFileAtomic(unitPath("controller"), []byte(text), 0o644); err != nil {
		log.Printf("service: could not write the confined systemd unit (%v); the controller runs unconfined", err)
		return
	}
	if out, err := exec.Command("systemctl", "daemon-reload").CombinedOutput(); err != nil {
		log.Printf("service: systemctl daemon-reload: %v: %s; the confined unit applies after the next restart of the machine or the service", err, strings.TrimSpace(string(out)))
		return
	}
	log.Printf("service: the controller's systemd unit is now confined (the old one is kept as %s.before-confinement); restarting once to apply it", unitPath("controller"))
	if out, err := exec.Command("systemctl", "restart", "--no-block", "outpost-controller").CombinedOutput(); err != nil {
		log.Printf("service: systemctl restart: %v: %s; the confined unit applies after the next restart", err, strings.TrimSpace(string(out)))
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
		if fsf.Lookup(name).Value.String() != old[i+1] {
			fmt.Printf("Keeping --%s %s from the existing service.\n", name, old[i+1])
		}
		_ = fsf.Set(name, old[i+1])
	}
}
