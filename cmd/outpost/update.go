package main

// Self-update support shared by the controller and node:
//   - inspectBinary reads an uploaded Outpost binary's platform and version
//     without running it (it may be built for another OS).
//   - installRelease puts a verified copy in <data>/agent/outpost-<version>.
//   - launchNewest (at startup) and relaunch (after an update) switch to the
//     newest installed copy, so updates survive reboots and need no root.

import (
	"context"
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// relaunchExitCode is what a Windows child exits with to ask its launcher (or the service) to start the
// newest copy. It must stay 75: the launcher is the installed outpost.exe, which can be many releases
// older than the child it runs, and every launcher so far reads 75 as "start the newest copy".
// A deliberate quit under a launcher therefore uses exitQuitService (76), never 75 (quitExitCode).
const relaunchExitCode = 75

// quitCode is quitExitCode for this process.
func quitCode() int {
	return quitExitCode(runtime.GOOS, os.Getenv("OUTPOST_CHILD") == "1", os.Getenv("OUTPOST_SERVICE") == "1")
}

// childExitAction is what a Windows launcher does when its child exits with code: "quit" (stop, the
// person or a refused start asked for it), "relaunch" (start the newest copy) or "fail".
func childExitAction(code int) string {
	switch code {
	case exitQuitService:
		return "quit"
	case relaunchExitCode:
		return "relaunch"
	case 0:
		return "done"
	}
	return "fail"
}

// quitExitCode is the exit code for a deliberate stop that must not be followed by a restart.
// Under a Windows launcher or the Windows service (child) it is exitQuitService, because 75 means
// "relaunch" there; a launcher from before this rule logs 76 and exits without restarting.
// Everywhere else it is exitQuit, which installed systemd units name in RestartPreventExitStatus.
func quitExitCode(goos string, child, service bool) int {
	if service || (goos == "windows" && child) {
		return exitQuitService
	}
	return exitQuit
}

func platformKey(goos, goarch string) string { return goos + "-" + goarch }

func thisPlatform() string { return platformKey(runtime.GOOS, runtime.GOARCH) }

func exeSuffix(goos string) string {
	if goos == "windows" {
		return ".exe"
	}
	return ""
}

// compareVersions compares dotted numeric versions ("0.2.10" > "0.2.9"). A suffix after a hyphen
// ("0.12.18-dev.57", a branch build) makes a pre-release: it sorts below the same number without
// a suffix and above any lower number. Two suffixes compare dot part by dot part, numbers
// numerically, so -dev.9 < -dev.10. Builds of two different branches ("-dev.244" and
// "-premium-feel.241") are ordered by their build number alone: one workflow numbers every branch
// build, so the higher number is the later build. Ordering them by branch name left a cluster that
// had followed "premium-feel" unable to go back to "dev" (the owner's cluster, 2026-12-20).
func compareVersions(a, b string) int { return compareVersionsMode(a, b, true) }

// compareVersionsByName is the order builds before 2026-12-20 used: branch builds of the same number
// by branch name. A rollback target may be such a build and will judge the copies beside it this way.
func compareVersionsByName(a, b string) int { return compareVersionsMode(a, b, false) }

func compareVersionsMode(a, b string, byBuild bool) int {
	ca, sa, _ := strings.Cut(strings.TrimPrefix(a, "v"), "-")
	cb, sb, _ := strings.Cut(strings.TrimPrefix(b, "v"), "-")
	if c := compareDotted(ca, cb); c != 0 {
		return c
	}
	switch {
	case sa == sb:
		return 0
	case sa == "":
		return 1
	case sb == "":
		return -1
	}
	if na, ia, oka := branchBuild(sa); oka && byBuild {
		if nb, ib, okb := branchBuild(sb); okb && na != nb && ia != ib {
			if ia < ib {
				return -1
			}
			return 1
		}
	}
	return compareDotted(sa, sb)
}

// branchBuild splits a branch build's suffix ("premium-feel.241") into the branch and the build number.
func branchBuild(suffix string) (branch string, build int, ok bool) {
	i := strings.LastIndex(suffix, ".")
	if i <= 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(suffix[i+1:])
	return suffix[:i], n, err == nil && n >= 0
}

func compareDotted(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y string
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		nx, ex := strconv.Atoi(x)
		ny, ey := strconv.Atoi(y)
		if ex == nil && ey == nil || (x == "" && ey == nil) || (y == "" && ex == nil) {
			if nx != ny {
				if nx < ny {
					return -1
				}
				return 1
			}
			continue
		}
		if c := strings.Compare(x, y); c != 0 {
			return c
		}
	}
	return 0
}

// isPrerelease reports whether a version is a branch build ("0.12.18-dev.57").
func isPrerelease(v string) bool { return strings.Contains(v, "-") }

// inspectBinary returns the platform ("linux-amd64") and Outpost version of a binary.
func inspectBinary(path string) (platform, version string, err error) {
	goos, goarch := "", ""
	if f, e := elf.Open(path); e == nil {
		goos = "linux"
		switch f.Machine {
		case elf.EM_X86_64:
			goarch = "amd64"
		case elf.EM_AARCH64:
			goarch = "arm64"
		}
		f.Close()
	} else if f, e := macho.Open(path); e == nil {
		goos = "darwin"
		switch f.Cpu {
		case macho.CpuAmd64:
			goarch = "amd64"
		case macho.CpuArm64:
			goarch = "arm64"
		}
		f.Close()
	} else if f, e := pe.Open(path); e == nil {
		goos = "windows"
		switch f.Machine {
		case pe.IMAGE_FILE_MACHINE_AMD64:
			goarch = "amd64"
		case pe.IMAGE_FILE_MACHINE_ARM64:
			goarch = "arm64"
		}
		f.Close()
	} else {
		return "", "", errors.New("not a Linux, macOS or Windows program: upload one of the files from an Outpost release")
	}
	if goarch == "" {
		return "", "", fmt.Errorf("unsupported CPU architecture for %s", goos)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	version, err = findBuildVersion(f)
	if err != nil {
		return "", "", err
	}
	if version == "" {
		return "", "", errors.New("this is not an Outpost program (or it is older than 0.2.0): upload one of the files from an Outpost release")
	}
	return platformKey(goos, goarch), version, nil
}

// findBuildVersion returns the version after the first build info marker in r, or "" without one. It reads a piece at
// a time (findMarker): a program is 30 to 40 MB, and holding five of them whole took 100 MB from a small controller.
// The pattern requires a version right after the marker, so the copy of the pattern that lives in the binary itself
// never matches.
func findBuildVersion(r io.Reader) (string, error) { return findMarker(r, buildInfoRe) }

var buildInfoRe = regexp.MustCompile(`OUTPOST_BUILD_INFO\|([0-9]+\.[0-9]+\.[0-9]+[0-9A-Za-z.+-]{0,24})\|`)

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

func agentBinaryName(version string) string { return "outpost-" + version + exeSuffix(runtime.GOOS) }

// installRelease copies a verified binary for this platform into agentDir and
// checks that it runs and reports the expected version before keeping it.
func installRelease(src, agentDir, version, wantSHA string) (string, error) {
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		return "", err
	}
	tmp := filepath.Join(agentDir, ".incoming"+exeSuffix(runtime.GOOS))
	if st, err := os.Stat(src); err == nil {
		if err := roomForUpdate(agentDir, st.Size()); err != nil {
			return "", err
		}
	}
	if err := copyFile(src, tmp, 0o755); err != nil {
		os.Remove(tmp) // half a copy only takes the space that is missing
		return "", err
	}
	if wantSHA != "" {
		got, _, err := fileSHA256(tmp)
		if err != nil || !strings.EqualFold(got, wantSHA) {
			os.Remove(tmp)
			return "", errf("checksum_mismatch", true, "the downloaded release is damaged (its SHA-256 differs) and was not installed: try again")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	check := exec.CommandContext(ctx, tmp, "version")
	check.WaitDelay = time.Second
	check.Env = envNoSecrets(os.Environ())
	out, err := check.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Outpost "+version) {
		os.Remove(tmp)
		return "", fmt.Errorf("new binary failed its self-check (output %q, err %v)", strings.TrimSpace(string(out)), err)
	}
	dst := filepath.Join(agentDir, agentBinaryName(version))
	if err := renameSynced(tmp, dst); err != nil {
		os.Remove(tmp)
		return "", err
	}
	// A fresh update replaces any earlier rollback.
	os.Remove(pinPath(agentDir))
	os.RemoveAll(heldDir(agentDir))
	pruneAgentDir(agentDir, 3)
	beginTrial(agentDir, Version, version)
	return dst, nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	// On disk before the caller renames it into place: after a power cut a program that was renamed but not
	// written is an empty file under the right name, and the service cannot start from it.
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

type agentCopy struct {
	path, version string
}

func installedCopies(agentDir string) []agentCopy {
	var out []agentCopy
	entries, _ := os.ReadDir(agentDir)
	suffix := exeSuffix(runtime.GOOS)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "outpost-") || !strings.HasSuffix(name, suffix) {
			continue
		}
		v := strings.TrimSuffix(strings.TrimPrefix(name, "outpost-"), suffix)
		if v == "" || strings.ContainsAny(v, " /\\") {
			continue
		}
		if strings.HasSuffix(v, ".tmp") {
			// A half-written copy left by an earlier release (it copied to outpost-<version>.tmp). Without a
			// file extension it looked like a version, and sorted above the real one.
			continue
		}
		out = append(out, agentCopy{filepath.Join(agentDir, name), v})
	}
	sort.Slice(out, func(i, j int) bool { return compareVersions(out[i].version, out[j].version) > 0 })
	return out
}

// ---- version selection, rollback ----
//
// <data>/agent holds every Outpost version this machine has run
// (outpost-<version>). At startup the process switches to the target version:
//   - the pinned version (<data>/agent/pin), set by a rollback, as long as no
//     copy newer than it has been installed since, else
//   - the newest copy, if it is newer than the running binary.
// A rollback also moves the copies newer than the target into agent/held, so
// that versions older than 0.3.1 (which do not read the pin) do not jump
// forward again. Installing an update clears the pin and held/.

func pinPath(agentDir string) string { return filepath.Join(agentDir, "pin") }
func heldDir(agentDir string) string { return filepath.Join(agentDir, "held") }
func readPin(agentDir string) string {
	b, _ := os.ReadFile(pinPath(agentDir))
	return strings.TrimSpace(string(b))
}

// trustedCopy says whether a program in agent/ may be started. Always true except in the Windows service,
// which skips programs owned by an ordinary account (datalock_windows.go).
var trustedCopy = func(path string) bool { return true }

func trustedCopies(in []agentCopy) []agentCopy {
	out := in[:0:0]
	for _, c := range in {
		if trustedCopy(c.path) {
			out = append(out, c)
		}
	}
	return out
}

// endOldRollback forgets an earlier rollback to an older version. "outpost install" calls it: a person who installs a
// newer program by hand wants that one, and with the pin left in place the machine would go on starting the old one.
// agent is the agent folder, opened so that a link in it cannot lead elsewhere (the install runs as root).
func endOldRollback(agent *os.Root) {
	b, err := agent.ReadFile("pin")
	pin := strings.TrimSpace(string(b))
	if err != nil || pin == "" || compareVersions(Version, pin) <= 0 {
		return
	}
	if err := agent.Remove("pin"); err != nil {
		return
	}
	_ = agent.RemoveAll("held")
	fmt.Printf("This machine had been rolled back to %s; it now runs %s.\n", pin, Version)
}

// endOldRollbackIn is endOldRollback for a data folder.
func endOldRollbackIn(dataDir string) {
	if r, err := os.OpenRoot(filepath.Join(dataDir, "agent")); err == nil {
		endOldRollback(r)
		r.Close()
	}
}

// selectTarget returns the copy this process should switch to, if any.
func selectTarget(agentDir string) (agentCopy, bool) {
	if inContainer() {
		return agentCopy{}, false // the image decides (container.go)
	}
	all := installedCopies(agentDir)
	copies := trustedCopies(all)
	if pin := readPin(agentDir); pin != "" {
		// A pinned copy the service does not trust (planted or foreign-owned) is never started, and the
		// rollback state around it is left alone for a person to look at.
		if len(copies) != len(all) {
			for _, c := range all {
				if c.version == pin && !trustedCopy(c.path) {
					return agentCopy{}, false
				}
			}
		}
		var pinned *agentCopy
		newer := false
		for i := range copies {
			if copies[i].version == pin {
				pinned = &copies[i]
			} else if compareVersions(copies[i].version, pin) > 0 {
				newer = true
			}
		}
		if pinned != nil && !newer {
			if pinned.version == Version {
				return agentCopy{}, false
			}
			return *pinned, true
		}
		// Stale pin: an update was installed after the rollback.
		os.Remove(pinPath(agentDir))
		os.RemoveAll(heldDir(agentDir))
	}
	if len(copies) == 0 || compareVersions(copies[0].version, Version) <= 0 {
		return agentCopy{}, false
	}
	return copies[0], true
}

// newestCopy is kept for the Windows launcher; it follows the same rules.
func newestCopy(agentDir string) (agentCopy, bool) { return selectTarget(agentDir) }

// ensureSelfCopy keeps a copy of the running version in agentDir, so it can be
// rolled back to after a later update.
func ensureSelfCopy(agentDir string) {
	for _, c := range installedCopies(agentDir) {
		if c.version == Version {
			return
		}
	}
	self, err := os.Executable()
	if err != nil {
		return
	}
	if os.MkdirAll(agentDir, 0o755) != nil {
		return
	}
	copyIntoAgentDir(self, agentDir, agentBinaryName(Version))
}

// copyIntoAgentDir copies src to agentDir/name through a temporary file that no release lists as an
// installed copy: its name does not start with "outpost-", which installedCopies has always required,
// so a launcher from an older release ignores a leftover too. A failed copy is removed.
func copyIntoAgentDir(src, agentDir, name string) {
	tmp := filepath.Join(agentDir, ".selfcopy")
	if err := copyFile(src, tmp, 0o755); err != nil {
		os.Remove(tmp)
		return
	}
	if err := renameSynced(tmp, filepath.Join(agentDir, name)); err != nil {
		os.Remove(tmp)
	}
}

// adoptInstalledBinary keeps a copy of the binary that "outpost install" put in
// /usr/local/bin when it is an older Outpost for this platform, so machines
// installed before rollback support can still roll back to it.
func adoptInstalledBinary(agentDir string) { adoptBinary(agentDir, installedBinary) }

func adoptBinary(agentDir, installed string) {
	platform, version, err := inspectBinary(installed)
	if err != nil || platform != thisPlatform() || compareVersions(version, Version) >= 0 {
		return
	}
	if pin := readPin(agentDir); pin != "" && compareVersions(version, pin) > 0 {
		return // a copy newer than the pin would end the rollback (selectTarget)
	}
	for _, c := range installedCopies(agentDir) {
		if c.version == version {
			return
		}
	}
	copyIntoAgentDir(installed, agentDir, agentBinaryName(version))
}

// previousVersion is the newest installed version older than the running one.
func previousVersion(agentDir string) string {
	if inContainer() {
		return ""
	}
	for _, c := range installedCopies(agentDir) {
		if compareVersions(c.version, Version) < 0 {
			return c.version
		}
	}
	return ""
}

// heldName is where prepareRollback sets a copy aside. On Windows a copy held by an earlier rollback can still be
// there, because a tray icon is running from it: such a file can be neither removed nor replaced.
func heldName(agentDir, path string) string {
	dst := filepath.Join(heldDir(agentDir), filepath.Base(path))
	os.Remove(dst)
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Sprintf("%s.%d", dst, time.Now().UnixNano())
	}
	return dst
}

// nodeLauncher is the program a Windows tray starts the node with: the installed outpost.exe beside the data folder,
// or self where there is none (a data folder somebody keeps elsewhere).
func nodeLauncher(dataDir, self string) string {
	if exe := filepath.Join(filepath.Dir(dataDir), "outpost.exe"); fileExists(exe) {
		return exe
	}
	return self
}

// prepareRollback pins version and sets newer copies aside. It returns the
// copy to start.
func prepareRollback(agentDir, version string) (agentCopy, error) {
	var target *agentCopy
	copies := installedCopies(agentDir)
	for i := range copies {
		if copies[i].version == version {
			target = &copies[i]
		}
	}
	if target == nil {
		return agentCopy{}, fmt.Errorf("version %s is not kept on this machine, so there is nothing to go back to", version)
	}
	if compareVersions(version, Version) >= 0 {
		return agentCopy{}, fmt.Errorf("%s is not older than the running %s: use Update instead", version, Version)
	}
	if err := os.MkdirAll(heldDir(agentDir), 0o755); err != nil {
		return agentCopy{}, err
	}
	var moved [][2]string // from, to
	putBack := func() {   // or the next start would run an older version although the rollback was refused
		for _, m := range moved {
			if err := os.Rename(m[1], m[0]); err != nil {
				log.Printf("rollback to %s failed, and %s could not be put back: %v", version, m[0], explainErr(err))
			}
		}
	}
	for _, c := range copies {
		// Held: every copy the target would see as newer than itself. The target may be a build that
		// still orders branch builds by name; a copy it ranks above its pin would make it drop the pin,
		// delete held/ and start that copy instead.
		if compareVersions(c.version, version) > 0 || compareVersionsByName(c.version, version) > 0 {
			held := heldName(agentDir, c.path)
			if err := os.Rename(c.path, held); err != nil {
				putBack()
				return agentCopy{}, err
			}
			moved = append(moved, [2]string{c.path, held})
		}
	}
	if err := writeFileAtomic(pinPath(agentDir), []byte(version+"\n"), 0o644); err != nil {
		putBack()
		return agentCopy{}, err
	}
	os.Remove(trialPath(agentDir)) // a deliberate rollback ends any trial
	return *target, nil
}

// pruneAgentDir keeps the newest `keep` copies plus the pinned and running ones.
func pruneAgentDir(agentDir string, keep int) {
	self, _ := os.Executable()
	pin := readPin(agentDir)
	for i, c := range installedCopies(agentDir) {
		if i >= keep && c.path != self && c.version != pin && c.version != Version {
			os.Remove(c.path)
		}
	}
}

// stripJoin removes --join TOKEN / --join=TOKEN so a relaunch does not re-join.
func stripJoin(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--join" || a == "-join" {
			i++
			continue
		}
		if strings.HasPrefix(a, "--join=") || strings.HasPrefix(a, "-join=") {
			continue
		}
		out = append(out, a)
	}
	return out
}
