//go:build windows

package main

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"outpost/internal/platform"
)

// traySwitched is set for a tray that another one started, so that it does not look for a newer one again.
const traySwitched = "OUTPOST_TRAY_SWITCHED"

// traySwitchToNewest starts the tray of the version the node runs and ends this one. The sign-in and Start menu
// entries run the installed outpost.exe, which web-UI updates rarely replace (launcher_refresh.go). If the newer
// one cannot be started, this one shows the icon.
func traySwitchToNewest(dataDir string, args []string) {
	if os.Getenv(traySwitched) != "" {
		return
	}
	agent := filepath.Join(dataDir, "agent")
	c, ok := selectTarget(agent)
	if !ok {
		return
	}
	// Another account's program must not run as this person. Once the folder is locked nobody can leave one there,
	// but the lock can fail. (The lock's own marker cannot be checked here: an ordinary account may not read it.)
	me, _ := platform.CurrentUserSID()
	if !platform.OwnerTrusted(agent, me) || !platform.OwnerTrusted(c.path, me) {
		log.Printf("tray: not switching to %s: it or its folder belongs to another account", c.path)
		return
	}
	// A tray from before launcher generations would start the node without its launcher (startNodeProcess).
	if gen, err := launcherGenerationOf(c.path); err != nil || gen < 1 {
		return
	}
	cmd := exec.Command(c.path, append([]string{"tray"}, args...)...)
	cmd.Env = append(os.Environ(), traySwitched+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow | syscall.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		log.Printf("tray: starting %s: %v; going on with %s", c.path, explainErr(err), Version)
		return
	}
	os.Exit(0)
}

// trayFollow does nothing on Windows: a new tray cannot start while this one holds the icon's lock, so the tray changes
// to the node's version at the next sign-in.
func trayFollow(string, []string) {}
