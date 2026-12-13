//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
)

// traySwitchToNewest makes the tray run the same Outpost version as the node.
// The login entry starts the binary that `install` copied (/usr/local/bin on
// Linux), but web-UI updates go to <data>/agent, so without this the tray kept
// running the version from the first install.
func traySwitchToNewest(dataDir string, args []string) {
	c, ok := selectTarget(filepath.Join(dataDir, "agent"))
	if !ok {
		return
	}
	if self, _ := os.Executable(); c.path == self {
		return
	}
	execTo(c.path, append([]string{"tray"}, args...))
}

// startNodeService is only used by the Windows tray (`tray --service`).
func startNodeService(dataDir string) error { return startNodeProcess(dataDir) }

// cliSwitchToNewest makes an admin command (`outpost share ...`) run the version the controller
// service runs. `sudo outpost` finds /usr/local/bin/outpost, the copy from the first install, which
// web-UI updates do not replace, so it may be too old to know the command.
func cliSwitchToNewest(args []string) {
	if os.Getenv("OUTPOST_CLI_SWITCHED") != "" {
		return
	}
	c, ok := selectTarget(filepath.Join(defaultDataDir("controller"), "agent"))
	if !ok || c.version == Version {
		return
	}
	if self, _ := os.Executable(); c.path == self {
		return
	}
	_ = os.Setenv("OUTPOST_CLI_SWITCHED", "1")
	execTo(c.path, args)
}
