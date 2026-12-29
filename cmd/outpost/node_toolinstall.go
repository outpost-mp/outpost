package main

// Node side of the one-click Chromium and OpenSCAD install (controller side:
// controller_toolinstall.go). The archive is unpacked into toolchains/<tool>.new,
// started once, and only then swapped in, so a broken download never replaces a
// working copy. No admin rights are needed except to install system libraries.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"outpost/internal/netguard"
)

// chromeLibPkgs are the Debian/Ubuntu packages a minimal install usually lacks for headless Chromium.
// A name with "|" lists alternatives (the first the system knows is used).
var chromeLibPkgs = []string{"libnss3", "libnspr4", "libatk1.0-0t64|libatk1.0-0", "libatk-bridge2.0-0t64|libatk-bridge2.0-0", "libcups2t64|libcups2",
	"libdrm2", "libxkbcommon0", "libxcomposite1", "libxdamage1", "libxfixes3", "libxrandr2", "libgbm1", "libasound2t64|libasound2",
	"libpango-1.0-0", "libcairo2", "libx11-6", "libxcb1", "libxext6", "fonts-liberation"}

var loaderMissingRe = regexp.MustCompile(`error while loading shared libraries: (\S+):`)

var chromeMissingRe = regexp.MustCompile(`(\S+\.so[\w.]*) => not found`)

// parseMissingLibs reads the "not found" lines of ldd output: every missing library, once.
func parseMissingLibs(out string) []string {
	var libs []string
	seen := map[string]bool{}
	for _, m := range chromeMissingRe.FindAllStringSubmatch(out, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			libs = append(libs, m[1])
		}
	}
	return libs
}

// missingLibs lists the shared libraries a binary needs and the system lacks (Linux, via ldd).
func missingLibs(path string) []string {
	if runtime.GOOS != "linux" {
		return nil
	}
	ldd, done := toolCmd(quickTool, "ldd", path)
	ldd.Env = envNoSecrets(os.Environ()) // ldd runs the program's loader
	out, _ := ldd.CombinedOutput()
	done()
	libs := parseMissingLibs(string(out))
	if len(libs) == 0 { // no ldd: the loader names the first one it misses when the program starts
		// With a time limit: a browser that does start, and then waits for something, must not hold the install.
		probe, done := toolCmd(quickTool, path, "--version")
		probe.Env = envNoSecrets(os.Environ())
		b, _ := probe.CombinedOutput()
		done()
		if m := loaderMissingRe.FindStringSubmatch(string(b)); m != nil {
			libs = append(libs, m[1])
		}
	}
	return libs
}

// resolveChromePkgs picks, for each entry of chromeLibPkgs, the first package name
// this system's apt knows (Ubuntu 24.04 renamed several with a t64 suffix). Without
// apt-cache it returns the first name of each entry.
func resolveChromePkgs() []string {
	_, aptErr := exec.LookPath("apt-cache")
	var pkgs []string
	for _, alt := range chromeLibPkgs {
		names := strings.Split(alt, "|")
		if aptErr != nil {
			pkgs = append(pkgs, names[len(names)-1])
			continue
		}
		for _, p := range names {
			show, done := toolCmd(quickTool, "apt-cache", "show", p)
			err := show.Run()
			done()
			if err == nil {
				pkgs = append(pkgs, p)
				break
			}
		}
	}
	if len(pkgs) == 0 { // apt has no lists or may not read them: name the packages all the same
		for _, alt := range chromeLibPkgs {
			names := strings.Split(alt, "|")
			pkgs = append(pkgs, names[len(names)-1])
		}
	}
	return pkgs
}

// installChromeLibs installs every package headless Chromium needs with one apt-get
// call, so the node never needs a round trip per library. Only a root node on Debian
// or Ubuntu can.
func installChromeLibs() error {
	manual := "sudo apt-get install " + strings.Join(resolveChromePkgs(), " ")
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return fmt.Errorf("this node does not run as root, so it cannot install system libraries; run: %s", manual)
	}
	apt, err := exec.LookPath("apt-get")
	if err != nil {
		return errors.New("this node has no apt-get; install the libraries headless Chromium needs with its package manager (on Debian and Ubuntu: " + manual + ")")
	}
	pkgs := resolveChromePkgs()
	if len(pkgs) == 0 {
		return errors.New("apt does not know the Chromium libraries; run apt-get update first")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, apt, append([]string{"install", "-y", "-q", "--no-install-recommends"}, pkgs...)...)
	cmd.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
	// Only apt-get itself is ended at the limit, not its group: dpkg is left to finish the package it is in the
	// middle of. The output goes to a file, not a pipe: the wait then ends with apt-get, whatever its helpers still
	// hold open, and dpkg can go on writing (a closed pipe would end it in the middle of a package).
	logf, err := os.CreateTemp("", "outpost-apt-*.log")
	if err != nil {
		return err
	}
	defer os.Remove(logf.Name())
	defer logf.Close()
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.WaitDelay = childWaitDelay
	if err := cmd.Run(); err != nil {
		b, _ := os.ReadFile(logf.Name())
		return fmt.Errorf("apt-get install failed: %v: %s", err, shortText(string(b), 400))
	}
	return nil
}

// chromeWrapper is the script that starts Chromium with the fetched libraries on its library path.
func chromeWrapper() string {
	var dirs []string
	for _, d := range chromeLibDirs {
		dirs = append(dirs, `"$d/libs/root/`+d+`"`)
	}
	return "#!/bin/sh\nd=\"$(cd \"$(dirname \"$0\")/..\" && pwd)\"\nLD_LIBRARY_PATH=" + strings.Join(dirs, ":") +
		"${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH} exec \"$d/chrome-linux64/chrome\" \"$@\"\n"
}

var debNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*$`)

// chromeLibDirs are the folders under libs/root that hold the unpacked libraries.
var chromeLibDirs = []string{"usr/lib/x86_64-linux-gnu", "lib/x86_64-linux-gnu", "usr/lib/x86_64-linux-gnu/nss"}

// installChromeLibsLocal fetches the libraries headless Chromium misses as .deb files,
// with their missing dependencies, and unpacks them under stage/libs/root with dpkg -x.
// That needs no root and nothing outside the node's data folder; a small wrapper in
// stage/bin starts Chromium with LD_LIBRARY_PATH pointing there. Debian and Ubuntu only.
func installChromeLibsLocal(stage string) error {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return errors.New("fetching libraries needs a Debian or Ubuntu (amd64) node")
	}
	for _, t := range []string{"apt-get", "apt-cache", "dpkg", "dpkg-query"} {
		if _, err := exec.LookPath(t); err != nil {
			return fmt.Errorf("no %s on this node (not Debian or Ubuntu)", t)
		}
	}
	// Everything the packages need, minus what is installed already.
	args := append([]string{"depends", "--recurse", "--no-recommends", "--no-suggests", "--no-conflicts", "--no-breaks", "--no-replaces", "--no-enhances"}, resolveChromePkgs()...)
	deps, done := toolCmd(quickTool, "apt-cache", args...)
	out, err := deps.Output()
	done()
	if err != nil {
		return fmt.Errorf("apt-cache depends: %v", err)
	}
	seen := map[string]bool{}
	var want []string
	for _, ln := range strings.Split(string(out), "\n") {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "<") || ln == "" || strings.ContainsAny(ln, " :") || !debNameRe.MatchString(ln) || seen[ln] {
			continue
		}
		seen[ln] = true
		q, done := toolCmd(quickTool, "dpkg-query", "-W", "-f=${db:Status-Abbrev}", ln)
		b, _ := q.Output()
		done()
		if strings.HasPrefix(string(b), "ii") {
			continue
		}
		want = append(want, ln)
	}
	root := filepath.Join(stage, "libs")
	debs := filepath.Join(root, "debs")
	if err := os.MkdirAll(debs, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(debs)
	if len(want) > 0 {
		if netguard.On() {
			return errors.New("local-only mode is on: packages cannot be downloaded")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "apt-get", append([]string{"download", "-q"}, want...)...)
		cmd.Dir = debs
		setProcGroup(cmd) // apt-get fetches through helper programs that hold its output too
		cmd.WaitDelay = childWaitDelay
		if b, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("apt-get download: %v: %s (if the package lists are out of date, run sudo apt-get update once)", err, shortText(string(b), 300))
		}
		files, _ := filepath.Glob(filepath.Join(debs, "*.deb"))
		for _, f := range files {
			x, done := toolCmd(3*time.Minute, "dpkg", "-x", f, filepath.Join(root, "root"))
			b, err := x.CombinedOutput()
			done()
			if err != nil {
				return fmt.Errorf("dpkg -x %s: %v: %s", filepath.Base(f), err, shortText(string(b), 200))
			}
		}
	}
	if err := os.MkdirAll(filepath.Join(stage, "bin"), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(stage, "bin", "chrome"), []byte(chromeWrapper()), 0o755)
}

// nodeWrapper is the script that starts Node.js with the libraries of supplyNodeLibs. What Node.js starts itself
// (process.execPath) is libexec/node, which inherits the library path; only a program that gives its child an
// environment of its own has to start "node" from PATH instead.
const nodeWrapper = "#!/bin/sh\nd=\"$(dirname \"$(readlink -f \"$0\")\")/..\"\nLD_LIBRARY_PATH=\"$d/syslib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}\" exec \"$d/libexec/node\" \"$@\"\n"

// supplyNodeLibs gives an unpacked Node.js the libraries that this machine lacks and Outpost carries. All
// stays inside the tool's folder. It reports whether Node.js has everything it needs now.
func supplyNodeLibs(stage string) bool {
	bin, dir, real := filepath.Join(stage, "bin"), filepath.Join(stage, "syslib"), filepath.Join(stage, "libexec")
	libs := missingLibs(filepath.Join(bin, "node"))
	if len(libs) == 0 {
		return false
	}
	for _, l := range libs {
		if bundledLibs[l] == nil {
			return false
		}
	}
	err := errors.Join(os.MkdirAll(dir, 0o755), os.MkdirAll(real, 0o755))
	for _, l := range libs {
		if err == nil {
			err = writeGunzip(filepath.Join(dir, l), bundledLibs[l])
		}
	}
	if err == nil {
		err = os.Rename(filepath.Join(bin, "node"), filepath.Join(real, "node"))
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(bin, "node"), []byte(nodeWrapper), 0o755)
	}
	if err != nil {
		log.Printf("the libraries Node.js needs were not supplied: %v", explainErr(err))
		return false
	}
	log.Printf("supplied %s for Node.js from the Outpost binary", strings.Join(libs, ", "))
	return true
}

// missingLibsText says which libraries a tool lacks, and the command that installs them where that is known.
func missingLibsText(name string, libs []string) string {
	msg := fmt.Sprintf("%s cannot start on this node: missing %s", name, strings.Join(libs, ", "))
	var pkgs []string
	for _, l := range libs {
		if aptPackage[l] == "" {
			return msg + ". Install them with the system's package manager, then install " + name + " again"
		}
		pkgs = append(pkgs, aptPackage[l])
	}
	return msg + ". On Debian and Ubuntu run: sudo apt-get install " + strings.Join(pkgs, " ") + ", then install " + name + " again"
}

func toolSpecFor(name string) toolSpec {
	for _, s := range toolSpecs {
		if s.name == name {
			return s
		}
	}
	return toolSpec{}
}

// ccMinDisk is room for the C compiler's archive and what it unpacks to, with some to spare.
const ccMinDisk = 1 << 30

// toolTestPath is the program to start once to check an unpacked tool works.
func toolTestPath(tool, dir string) string {
	win := runtime.GOOS == "windows"
	switch {
	case tool == "node":
		return filepath.Join(dir, "bin", "node")
	case tool == "gcc":
		return filepath.Join(dir, "bin", "gcc")
	case tool == "uv":
		return filepath.Join(dir, "bin", "uv"+exeSuffix(runtime.GOOS))
	case tool == "chromium" && win:
		return filepath.Join(dir, "chrome-win64", "chrome.exe")
	case tool == "chromium":
		if w := filepath.Join(dir, "bin", "chrome"); fileExists(w) { // libraries were fetched: start it through the wrapper
			return w
		}
		return filepath.Join(dir, "chrome-linux64", "chrome")
	case win:
		for _, f := range []string{"openscad.com", "openscad.exe"} {
			if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
				return filepath.Join(dir, f)
			}
		}
		return filepath.Join(dir, "openscad.com")
	}
	return filepath.Join(dir, "bin", "openscad")
}

// unpackTool unpacks an archive downloaded for tool into stage.
func unpackTool(tool, archive, stage string) error {
	if tool == "uv" {
		return unpackUV(archive, stage)
	}
	if tool == "node" {
		return unpackNodeJS(archive, stage)
	}
	if tool == "gcc" {
		return unpackCC(archive, stage)
	}
	if strings.HasSuffix(archive, ".zip") {
		if err := extractZip(archive, stage); err != nil {
			return err
		}
		if tool == "openscad" { // the Windows zip holds one folder; lift its contents
			ents, _ := os.ReadDir(stage)
			if len(ents) == 1 && ents[0].IsDir() {
				top := filepath.Join(stage, ents[0].Name())
				inner, _ := os.ReadDir(top)
				for _, e := range inner {
					if err := os.Rename(filepath.Join(top, e.Name()), filepath.Join(stage, e.Name())); err != nil {
						return err
					}
				}
				os.Remove(top)
			}
		}
		return nil
	}
	// OpenSCAD's Linux build is an AppImage. Unpack it instead of running it so
	// the node does not need FUSE; a small wrapper starts it headless.
	img := filepath.Join(stage, "OpenSCAD.AppImage")
	src, err := os.Open(archive)
	if err != nil {
		return err
	}
	dst, err := os.OpenFile(img, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		src.Close()
		return err
	}
	_, err = io.Copy(dst, src)
	src.Close()
	dst.Close()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, img, "--appimage-extract")
	cmd.Dir = stage
	cmd.Env = envNoSecrets(os.Environ()) // a downloaded program: it gets no token or key of the node's account
	setProcGroup(cmd)
	cmd.WaitDelay = childWaitDelay
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("unpack AppImage: %v: %s", err, shortText(string(b), 300))
	}
	os.Remove(img)
	if err := os.MkdirAll(filepath.Join(stage, "bin"), 0o755); err != nil {
		return err
	}
	wrapper := "#!/bin/sh\nQT_QPA_PLATFORM=${QT_QPA_PLATFORM:-offscreen} exec \"$(dirname \"$0\")/../squashfs-root/AppRun\" \"$@\"\n"
	return os.WriteFile(filepath.Join(stage, "bin", "openscad"), []byte(wrapper), 0o755)
}

// installTool installs Chromium or OpenSCAD from an archive the controller serves.
func (n *Node) installTool(ti ToolInstall) {
	n.toolMu.Lock()
	defer n.toolMu.Unlock()
	const op = "toolchain"
	name := installableTools[ti.Tool]
	fail := func(hint, format string, a ...any) {
		msg := advised(fmt.Sprintf(format, a...))
		log.Printf("toolchain %s %s: %s", ti.Tool, ti.Version, msg)
		st := OpStatus{Op: op, Target: ti.Tool, State: "failed", BytesTotal: ti.Bytes, Error: msg, Hint: hint}
		_ = n.send("node.op_status", st)
	}
	if name == "" || ti.Tool == "go" {
		fail("", "bad toolchain request")
		return
	}
	root := n.toolchainDir()
	final := filepath.Join(root, ti.Tool)
	stage := filepath.Join(root, ti.Tool+".new")
	if ti.Libs {
		if _, err := os.Stat(stage); err != nil || ti.Tool != "chromium" {
			fail("", "nothing is waiting for libraries; install %s again", name)
			return
		}
		n.opStatus(op, ti.Tool, "installing", 0, 0, "")
		if err := installChromeLibs(); err != nil {
			fail("", "%v", err)
			return
		}
	} else {
		if !validName(ti.Archive) || strings.ContainsAny(ti.Archive, `/\`) {
			fail("", "bad toolchain request")
			return
		}
		if err := os.MkdirAll(root, 0o755); err != nil {
			fail("", "%v", err)
			return
		}
		if free := diskLeft(root); ti.Tool == "gcc" && free > 0 && free < ccMinDisk {
			fail("", "not enough disk space: the C compiler needs %s free while it installs, this node has %s", humanBytes(ccMinDisk), humanBytes(int64(free)))
			return
		}
		archive := filepath.Join(root, ti.Archive)
		n.opStatus(op, ti.Tool, "downloading", 0, ti.Bytes, "")
		err := n.fetchFile("/v1/toolchain/"+ti.Tool+"/"+ti.Archive, archive, ti.SHA256, ti.Bytes, func(d int64) {
			n.opStatus(op, ti.Tool, "downloading", d, ti.Bytes, "")
		})
		if err != nil {
			fail("", "%s", withDefenderHint("download: "+err.Error(), n.dataDir))
			return
		}
		n.opStatus(op, ti.Tool, "installing", ti.Bytes, ti.Bytes, "")
		os.RemoveAll(stage)
		if err := os.MkdirAll(stage, 0o755); err != nil {
			fail("", "%v", err)
			return
		}
		err = unpackTool(ti.Tool, archive, stage)
		os.Remove(archive)
		if err != nil {
			os.RemoveAll(stage)
			fail("", "unpack: %v", err)
			return
		}
	}
	// Start it once. Chromium on a bare Linux install usually fails here for want of libraries.
	test := toolTestPath(ti.Tool, stage)
	ver, ok := toolVersion(test, toolSpecFor(ti.Tool))
	if !ok && ti.Tool == "chromium" && !ti.Libs {
		if libs := missingLibs(test); len(libs) > 0 {
			// Fetch what it misses without root, into the tool's own folder, and try again.
			n.opStatus(op, ti.Tool, "installing", 0, 0, "")
			log.Printf("chromium misses %s; fetching them as .deb files into %s", strings.Join(libs, ", "), stage)
			if err := installChromeLibsLocal(stage); err != nil {
				log.Printf("the libraries Chromium needs were not fetched: %v", explainErr(err))
			}
			test = toolTestPath(ti.Tool, stage)
			ver, ok = toolVersion(test, toolSpecFor(ti.Tool))
		}
	}
	if !ok && ti.Tool == "node" {
		if supplied := supplyNodeLibs(stage); supplied {
			ver, ok = toolVersion(test, toolSpecFor(ti.Tool))
		}
	}
	if !ok {
		libs := missingLibs(test)
		if len(libs) > 0 && ti.Tool != "chromium" {
			os.RemoveAll(stage)
			fail("", "%s", missingLibsText(name, libs))
			return
		}
		if len(libs) > 0 {
			fail("libs", "%s is unpacked but cannot start: missing %s. Outpost could not fetch them itself; all of them can be installed at once with: sudo apt-get install %s",
				name, strings.Join(libs, ", "), strings.Join(resolveChromePkgs(), " "))
			return // the unpacked copy stays for the retry
		}
		os.RemoveAll(stage)
		fail("", "the unpacked %s does not start on this node", name)
		return
	}
	if err := n.swapTool(stage, final, filepath.Join(root, "."+ti.Tool+"-old")); err != nil {
		os.RemoveAll(stage)
		fail("", "%v", err)
		return
	}
	log.Printf("%s %s installed at %s", ti.Tool, ver, final)
	n.toolInventory(true)
	n.opStatus(op, ti.Tool, "done", ti.Bytes, ti.Bytes, "")
	n.resendHello()
}

// removeTool deletes a tool Outpost installed. Copies found on the system are never touched.
func (n *Node) removeTool(tool string) {
	if !n.removeToolFiles(tool) {
		return
	}
	log.Printf("removed %s installed by Outpost", tool)
	n.toolInventory(true)
	n.resendHello()
}

func (n *Node) removeToolFiles(tool string) bool {
	if installableTools[tool] == "" {
		return false
	}
	for _, d := range []string{tool, tool + ".new", "." + tool + "-old"} {
		os.RemoveAll(filepath.Join(n.toolchainDir(), d))
	}
	return true
}
