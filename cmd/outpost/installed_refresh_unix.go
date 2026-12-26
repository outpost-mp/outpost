//go:build !windows

package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
)

var installedRefreshOnce sync.Once

// refreshLauncher brings the installed program (/usr/local/bin/outpost) up to the version this node runs, when the node
// is a service that runs as root: every Mac, and a Linux node installed with --user root. Such a node could always
// change that file, so this gives it no new right. A node with an account of its own cannot and must not (admin_exe.go).
//
// It is called when the controller has accepted this version, so a version that fails its trial never gets there: at
// the next start the installed program is what starts the newest copy, or stands in for one that does not start.
// Rolling back works as before, because the installed program follows the pin whatever its own version is.
func refreshLauncher(data string) {
	installedRefreshOnce.Do(func() {
		if inContainer() || !mayReplaceInstalled(os.Geteuid(), data, serviceNodeDir(), readUnit("controller")) {
			return
		}
		self, err := os.Executable()
		if err != nil {
			return
		}
		adoptInstalledBinary(filepath.Join(data, "agent")) // the way back to it
		done, err := replaceInstalled(self, installedBinary, 0)
		if err != nil {
			log.Printf("%s stays an older version, so commands typed on this machine run that: %v", installedBinary, explainErr(err))
		} else if done {
			log.Printf("%s is now version %s too", installedBinary, Version)
		}
	})
}

// mayReplaceInstalled: only root, only for the node that is installed as a service (not a second one that somebody runs
// by hand), and not where a controller is installed too. The controller's service starts the same file, and would run
// this version at its next start without a trial.
func mayReplaceInstalled(euid int, data, serviceDir, controllerUnit string) bool {
	return euid == 0 && serviceDir != "" && serviceDir == filepath.Clean(data) && controllerUnit == ""
}

// replaceInstalled puts a copy of the running program self in the place of dst, an older Outpost. owner is the account
// that alone, beside root, may be able to change self (root; the tests have another).
func replaceInstalled(self, dst string, owner int) (bool, error) {
	st, err := os.Lstat(dst)
	if err != nil || !st.Mode().IsRegular() { // removed, or a link somebody made: theirs to decide
		return false, nil
	}
	platform, have, err := inspectBinary(dst)
	if err != nil || platform != thisPlatform() || compareVersions(have, Version) >= 0 {
		return false, nil
	}
	src, ok := onlyChangedBy(self, owner)
	if !ok {
		return false, fmt.Errorf("other accounts may be able to change %s", self)
	}
	in, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer in.Close()
	if fi, err := in.Stat(); err != nil {
		return false, err
	} else if err := roomForUpdate(filepath.Dir(dst), fi.Size()); err != nil {
		return false, err
	}
	// A new file under a name nobody can foresee: on a Mac with Homebrew /usr/local/bin belongs to a person, who could
	// have put a link under a fixed name for root to write through.
	out, err := os.CreateTemp(filepath.Dir(dst), ".outpost-new-*")
	if err != nil {
		return false, err
	}
	tmp := out.Name()
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(0o755)
	}
	if err == nil {
		err = out.Sync()
	}
	if e := out.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = renameSynced(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
		return false, err
	}
	return true, nil
}
