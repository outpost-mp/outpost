package main

import (
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Commands a person runs with sudo on the controller's machine (`outpost share ...`) run the program that
// `outpost install` put in /usr/local/bin, which only root can replace. The newer copies that updates from the web UI
// leave in <data>/agent are the service's own: a service that was broken into could have written them, and a command
// with sudo is outside the service's confinement. So no admin command starts one, and the UI never names one.
//
// The price is that the installed program stays at the version of the last install. adminExeUpdate finds that out and
// gives the command that brings it up to date. typed_command.go has the rest: what a typed command does then.

// exeUpdate is what the UI shows before an admin command when the installed program must be updated first.
type exeUpdate struct {
	Path    string `json:"path"`
	Have    string `json:"have"` // its version; "" when it is missing or does not run on this machine
	Want    string `json:"want"`
	File    string `json:"file"` // the release file for this machine
	Cmd     string `json:"cmd"`
	Fetches bool   `json:"fetches"` // Cmd downloads the file itself; otherwise the person puts it in their home folder
}

// adminExeUpdate is nil when the installed program is at least as new as this controller, and on Windows, which has
// no admin commands of this kind.
func (c *Controller) adminExeUpdate() *exeUpdate {
	if runtime.GOOS == "windows" {
		return nil
	}
	c.mu.Lock()
	src := c.updSourceLocked()
	c.mu.Unlock()
	return exeUpdateFor(installedVersions.read(installedBinary), Version, runtime.GOOS, runtime.GOARCH, src == defaultSource())
}

func exeUpdateFor(have, want, goos, goarch string, public bool) *exeUpdate {
	if have != "" && compareVersions(have, want) >= 0 {
		return nil
	}
	file := "outpost-" + platformKey(goos, goarch) // as build.sh names them
	put := "sudo install -m 755 " + file + " " + installedBinary
	sum := "sha256sum -c -"
	if goos == "darwin" { // a Mac may have no /usr/local/bin
		put = "sudo mkdir -p /usr/local/bin && " + put
		sum = "shasum -a 256 -c -"
	}
	u := &exeUpdate{Path: installedBinary, Have: have, Want: want, File: file, Fetches: public}
	if !public { // a fork or a private server: its addresses and sign-in are not ours to guess
		u.Cmd = "(cd ~ && " + put + ")"
		return u
	}
	base := defaultSource().URL() + "/releases/download/v" + want
	u.Cmd = strings.Join([]string{
		"(cd ~", "curl -fsSLO " + base + "/" + file,
		"curl -fsSL " + base + "/SHA256SUMS | grep ' " + file + "$' | " + sum, put + ")"}, " && ")
	return u
}

// versionCache keeps the version found in a program, because reading it goes through the whole file (30 to 40 MB) and
// the page asks every 10 seconds while it waits for a share.
type versionCache struct {
	mu      sync.Mutex
	path    string
	size    int64
	mod     time.Time
	version string
	typed   bool // it knows what to do when it is old (typedInfo)
}

var installedVersions versionCache

// read returns the Outpost version of the program at path, "" when there is none for this machine.
func (v *versionCache) read(path string) string {
	version, _ := v.readTyped(path)
	return version
}

// readTyped is read, and whether the program has typedInfo.
func (v *versionCache) readTyped(path string) (string, bool) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.path == path && v.size == st.Size() && v.mod.Equal(st.ModTime()) {
		return v.version, v.typed
	}
	platform, version, err := inspectBinary(path)
	if err != nil || platform != thisPlatform() {
		version = ""
	}
	v.path, v.size, v.mod, v.version, v.typed = path, st.Size(), st.ModTime(), version, version != "" && hasTypedInfo(path)
	return v.version, v.typed
}

func hasTypedInfo(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	s, err := findMarker(f, typedInfoRe)
	return err == nil && s != ""
}
