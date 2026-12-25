package main

import (
	"log"
	"os"
	"path/filepath"
)

// keepRunningVersion keeps a copy of the running program in agentDir, so that an update has a version to go back to.
// For a program that a launcher started: nobody else makes the copy. A failure costs only the way back and never the
// start; it is tried again at the next one. ensureSelfCopy writes under a name no launcher takes for a program, and
// gives the copy its own name when it is whole and on disk.
//
// Not while an older version is pinned: then this program only stands in for one that did not start, and a copy newer
// than the pin would end that rollback (selectTarget).
func keepRunningVersion(agentDir string) {
	if pin := readPin(agentDir); pin != "" && compareVersions(Version, pin) > 0 {
		return
	}
	for _, c := range installedCopies(agentDir) {
		if c.version != Version {
			continue
		}
		if trustedCopy(c.path) {
			return
		}
		_ = os.Remove(c.path) // the service would never start it, so it is no way back
	}
	self, err := os.Executable()
	if err != nil {
		return
	}
	if fi, err := os.Stat(self); err == nil {
		if err := roomForUpdate(agentDir, fi.Size()); err != nil {
			log.Printf("no copy of version %s was kept to go back to after an update: %v", Version, explainErr(err))
			return
		}
	}
	_ = os.Remove(filepath.Join(agentDir, ".selfcopy")) // one that another account left there would keep its owner
	ensureSelfCopy(agentDir)
}
