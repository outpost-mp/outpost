//go:build windows

package main

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// traySwitchToNewest starts the tray of the version the node runs and ends this one. The sign-in and Start menu
// entries run the installed outpost.exe, which web-UI updates rarely replace (launcher_refresh.go). If the newer
// one cannot be started, this one shows the icon.
func traySwitchToNewest(dataDir string, args []string) {
	const switched = "OUTPOST_TRAY_SWITCHED"
	if os.Getenv(switched) != "" {
		return
	}
	c, ok := selectTarget(filepath.Join(dataDir, "agent"))
	if !ok {
		return
	}
	cmd := exec.Command(c.path, append([]string{"tray"}, args...)...)
	cmd.Env = append(os.Environ(), switched+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow | syscall.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		log.Printf("tray: starting %s: %v; going on with %s", c.path, explainErr(err), Version)
		return
	}
	os.Exit(0)
}

func cliSwitchToNewest([]string) {}
