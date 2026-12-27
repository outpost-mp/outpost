package main

// A command that a person types (`outpost repin ...`) starts the program that `outpost install` put on the machine,
// and updates from the web UI do not replace that program: they put the new version into <data>/agent, where the
// service switches to it. So a typed command could be many releases older than the node beside it, and not know
// what its guide says. What happens about that:
//
//   - Without sudo, the installed program passes the command on to the copy the node runs, if nobody but root and the
//     person who typed it can change that copy (passOn). It then does nothing that person could not do anyway.
//   - With sudo it never does (admin_exe.go says why). It says that it is old and gives the command that updates it.
//   - A node that runs as root (every Mac) replaces the installed program itself, once a new version has proved
//     itself (installed_refresh_unix.go).
//   - An installed program from before all this can do none of it. The Nodes page then says so (oldTypedProgram).

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
)

// typedInfo is how a program file says that it does what is described above. The Nodes page asks for an update by hand
// only where the installed program does not have it. It is also the value of passedOnEnv, which keeps the text in the
// program file (build.sh checks that it is there).
const typedInfo = "OUTPOST_TYPED|1|"

// passedOnEnv is set for a command that was passed on, so that it is never passed on twice.
const passedOnEnv = "OUTPOST_PASSED_ON"

var typedInfoRe = regexp.MustCompile(`OUTPOST_TYPED\|([0-9]{1,6})\|`)

// typedKind is what the installed program does with a command when the node runs a newer version.
type typedKind int

const (
	typedPass  typedKind = iota // pass it on; also a command this version does not know, which a newer one may
	typedStay                   // run it here and say that this program is old: it needs root, or is about this program
	typedQuiet                  // not typed by a person (a service, a child process): run it here and say nothing
)

var typedKinds = map[string]typedKind{
	"controller": typedQuiet, "node": typedQuiet, "service": typedQuiet, "tray": typedQuiet, "unit-check": typedQuiet,
	"sandbox-child": typedQuiet, "script-child": typedQuiet, "sealed-box": typedQuiet, "browse-driver": typedQuiet, "pdf-text": typedQuiet,
	"install": typedStay, "uninstall": typedStay, "reset-password": typedStay, "share": typedStay,
	"version": typedStay, "--version": typedStay, "-v": typedStay,

	"repin": typedPass, "licenses": typedPass, "catalog-json": typedPass, "hwinfo": typedPass, "engine": typedPass, "doctor": typedPass,
	"status": typedPass, "task": typedPass, "nodes": typedPass, "models": typedPass, "saved": typedPass, "ask": typedPass, "exec": typedPass,
	"ssh": typedPass, "spending": typedPass, "updates": typedPass, "completion": typedPass, "projects": typedPass, "launch": typedPass,
	"help": typedPass, "--help": typedPass, "-h": typedPass,
}

// typedCommand is called first for every command. It returns when this program is the one to run it.
func typedCommand(args []string) {
	if os.Getenv(passedOnEnv) != "" {
		_ = os.Unsetenv(passedOnEnv) // not for the programs this command starts (`outpost launch`)
		return
	}
	kind := typedKinds[args[0]]
	if kind == typedQuiet || inContainer() || !isInstalledProgram() {
		return
	}
	if kind == typedPass {
		for _, dir := range installedNodeDirs() {
			for _, c := range newerCopies(filepath.Join(dir, "agent")) {
				passOn(c.path, args) // returns only if it did not
			}
		}
	}
	if args[0] != "completion" { // a shell reads that at every start
		sayOldProgram(os.Stderr)
	}
}

// versionNameRe is a version as it may stand in a file name. The service can write the names in its folder, and they
// end up in a command that somebody pastes with sudo.
var versionNameRe = regexp.MustCompile(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(-[0-9A-Za-z][0-9A-Za-z.-]{0,40})?$`)

// newerCopies are the versions in a service's folder that are newer than this program, newest first; the service runs
// the first. After a rollback that holds too, because the newer ones are moved out of the folder (prepareRollback). It
// only looks: selectTarget, which the service uses, also tidies. A version that is still on trial is left out.
func newerCopies(agentDir string) []agentCopy {
	var trial updateTrial
	b, _ := readPlainFile(trialPath(agentDir), 64<<10) // a command with sudo must not wait on a pipe that somebody put there
	_ = json.Unmarshal(b, &trial)
	var out []agentCopy
	for _, c := range installedCopies(agentDir) {
		if versionNameRe.MatchString(c.version) && c.version != trial.To && compareVersions(c.version, Version) > 0 {
			out = append(out, c)
		}
	}
	return out
}

// sayOldProgram tells the person who typed a command that this program is older than what runs here.
func sayOldProgram(w io.Writer) {
	who, best := "", ""
	look := func(name, dir string) {
		if dir == "" {
			return
		}
		if c := newerCopies(filepath.Join(dir, "agent")); len(c) > 0 && (best == "" || compareVersions(c[0].version, best) > 0) {
			who, best = name, c[0].version
		}
	}
	for _, d := range installedNodeDirs() {
		look("node", d)
	}
	look("controller", installedControllerDir())
	if best != "" {
		fmt.Fprint(w, oldProgramText(who, best, runtime.GOOS, runtime.GOARCH))
	}
}

func oldProgramText(who, runs, goos, goarch string) string {
	if goos == "windows" { // outpost.exe is the launcher, stays old on purpose (launcher_refresh.go) and passes on what it can
		return ""
	}
	u := exeUpdateFor(Version, runs, goos, goarch, true)
	if u == nil {
		return ""
	}
	return fmt.Sprintf("Note: this program (%s) is Outpost %s, but the %s on this machine runs %s. Updates from the web UI do not replace it. To update it, run:\n  %s\n"+
		"(If your updates do not come from %s, install the file from there the same way.)\n\n", u.Path, Version, who, runs, u.Cmd, defaultSource().Host)
}

// ---- what the Nodes page shows ----

// oldTypedProgram is the version of this machine's installed program when typed commands would run it although it is older
// than this version and too old to say so or to pass them on. "" when there is nothing to do.
func oldTypedProgram() string {
	if runtime.GOOS == "windows" || inContainer() { // on Windows see launcher_refresh.go
		return ""
	}
	return oldTypedProgramAt(installedBinary, &installedVersions)
}

func oldTypedProgramAt(path string, cache *versionCache) string {
	v, passes := cache.readTyped(path)
	if v == "" || passes || compareVersions(v, Version) >= 0 {
		return ""
	}
	return v
}

// nodeExeUpdate is the command for a node that reports an old installed program. What a node says about itself goes
// into a command that a person pastes with sudo, so only known systems and plain versions pass, and the version it
// installs is this controller's own: a node must not be able to ask for an old release with known faults.
func nodeExeUpdate(h *Hello, hb *Heartbeat, public bool) *exeUpdate {
	if h == nil || hb == nil || !versionNameRe.MatchString(hb.OldProgram) {
		return nil
	}
	if (h.OS != "linux" && h.OS != "darwin") || (h.Arch != "amd64" && h.Arch != "arm64") {
		return nil
	}
	return exeUpdateFor(hb.OldProgram, Version, h.OS, h.Arch, public)
}
