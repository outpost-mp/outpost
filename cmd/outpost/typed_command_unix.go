//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

func isInstalledProgram() bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	if s, err := filepath.EvalSymlinks(self); err == nil {
		self = s
	}
	return self == installedBinary
}

// installedNodeDirs are the data folders the node on this machine may have: the installed service's and the usual one.
func installedNodeDirs() []string {
	dir, usual := serviceNodeDir(), defaultDataDir("node")
	if dir == "" || dir == usual {
		return []string{usual}
	}
	return []string{dir, usual}
}

// serviceNodeDir is the data folder of the node that is installed as a service here, "" without one.
func serviceNodeDir() string {
	if runtime.GOOS == "darwin" {
		b, _ := os.ReadFile(launchDaemonPath)
		return plistNodeData(string(b))
	}
	return unitNodeData(readUnit("node"))
}

// installedControllerDir is "" for anybody but root, who alone can look into it.
func installedControllerDir() string {
	if os.Geteuid() != 0 {
		return ""
	}
	if a, ok := execStartArgs(readUnit("controller")); ok {
		return unitDataDir(a)
	}
	return ""
}

// passOn runs a typed command with the newer copy at path, in place of this process. Never as root: with sudo only
// the installed program runs (admin_exe.go).
func passOn(path string, args []string) {
	if uid := os.Getuid(); uid == os.Geteuid() {
		passOnAs(uid, path, args)
	}
}

func passOnAs(uid int, path string, args []string) {
	if uid == 0 {
		return
	}
	real, ok := onlyChangedBy(path, uid)
	if !ok {
		return
	}
	if err := execProgram(real, append([]string{real}, args...), append(os.Environ(), passedOnEnv+"="+typedInfo)); err != nil {
		fmt.Fprintf(os.Stderr, "Could not start %s (%v); going on with Outpost %s.\n", real, explainErr(err), Version)
	}
}

// onlyChangedBy reports whether nobody but root and the account uid can change the program at path or put another in
// its place: the file and every folder above it belong to one of the two and are writable for their owner only. That
// goes for the path as given and for the one behind its links; otherwise another account's folder could hold a link
// to any program of root's. It returns the path without links.
func onlyChangedBy(path string, uid int) (string, bool) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) || !filepath.IsAbs(real) {
		return "", false
	}
	if st, err := os.Lstat(real); err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	for _, p := range []string{filepath.Clean(path), real} {
		for ; ; p = filepath.Dir(p) {
			st, err := os.Lstat(p)
			if err != nil || (!ownedBy(st, 0) && !ownedBy(st, uid)) {
				return "", false
			}
			if st.Mode()&os.ModeSymlink == 0 && st.Mode().Perm()&0o022 != 0 { // a link's own mode means nothing
				return "", false
			}
			if p == filepath.Dir(p) {
				break
			}
		}
	}
	return real, true
}
