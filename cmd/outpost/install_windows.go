//go:build windows

package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

// installNodeWindows sets Outpost up for the signed-in user: the exe lives in
// C:\ProgramData\outpost (one folder to exclude from antivirus; windowsExe says where for another --data), and the tray
// icon starts at login and runs the node in the background.
func installNodeWindows(args []string) error {
	fsf := flag.NewFlagSet("install node", flag.ExitOnError)
	join := fsf.String("join", "", "join token from the controller UI (not needed if this machine already joined)")
	data := fsf.String("data", "", "data directory (default: the installed node's, else "+defaultDataDir("node")+")")
	name := fsf.String("name", "", "display name to register with (default: computer name)")
	noService := fsf.Bool("no-service", false, "run as a per-user background app instead of a Windows service")
	noDefender := fsf.Bool("no-defender-exclusion", false, "do not add the Microsoft Defender exclusion")
	_ = fsf.Parse(args)
	if err := needAdminForService(*noService, isElevated()); err != nil {
		return err // before the join code is used, so it still works
	}
	asService := !*noService
	oldExe, oldData := installedNode()
	kept := "" // the installed node's own folder, which nobody typed now
	if *data == "" {
		k, err := keptNodeData(oldData, defaultDataDir("node"))
		if err != nil {
			return err
		}
		*data, kept = k, k
	}
	given := *data != "" && *data != kept
	*data = installDataDir(*data, defaultDataDir("node"))
	if given && !strings.EqualFold(*data, oldData) {
		if err := nodeFolderOK(*data, defaultDataDir("node")); err != nil {
			return err
		}
		if err := lockRootOK(*data); err != nil && !strings.EqualFold(*data, defaultDataDir("node")) {
			return err
		}
	}

	for _, d := range []string{*data, filepath.Join(*data, "work"), filepath.Join(*data, "models"), filepath.Join(*data, "agent")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	cfgPath := filepath.Join(*data, "node.json")
	if *join != "" {
		cfg, joined, err := joinForInstall(*join, *name, joinedBeforeIn(*data))
		if err != nil {
			return err
		}
		if err := writeNodeConfig(cfgPath, cfg); err != nil {
			return err
		}
		if joined {
			fmt.Printf("Joined %s as %s\n", cfg.Controller, cfg.NodeID)
		}
	} else if _, err := os.Stat(cfgPath); err != nil {
		return fmt.Errorf("no node config in %s; add --join TOKEN (from Add node in the controller UI)", *data)
	} else {
		fmt.Printf("Using the existing node config in %s\n", *data)
	}

	exe := windowsExe(*data)
	// What runs now is stopped only here: with a wrong or expired join code the install ends above, and the running
	// node must go on. From here on every error starts it again.
	hadService := installedService() != nil
	restart := func() error { return nil }
	if asService {
		if hadService {
			stopInstalledService()
			restart = startServiceAsUser
		}
	}
	if asService || !hadService { // a per-user install leaves a service that is still there alone
		if quitUserNode(*data) && !hadService { // it holds the node lock, and its tray would start it again
			restart = func() error {
				startTrayDetached(launcherFor(*data, exe), *data)
				return nil
			}
		}
	}
	return orRestart(func() error {
		return finishNodeWindows(*data, exe, oldExe, asService, *noDefender)
	}, restart)
}

// finishNodeWindows is the part of the install during which no node runs. oldExe is the program an earlier install
// uses ("" without one).
func finishNodeWindows(data, exe, oldExe string, asService, noDefender bool) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if asService {
		// First, so that no other account can change the program between its copy and the lock: only SYSTEM and
		// administrators may write here (full review P2-16), or any local account could plant a program that runs
		// as SYSTEM. A folder that cannot be locked is reported below, where it is locked again for the new program.
		recordInstallingUser(data)
		_ = lockProgramFolder(data)
	}
	endOldRollbackIn(data)
	if !strings.EqualFold(filepath.Clean(self), filepath.Clean(exe)) {
		if err := putProgram(self, exe, os.Rename); err != nil {
			return err
		}
		fmt.Println("Installed", exe)
	}

	if isElevated() {
		openPeerPortWindows()
	}
	if asService {
		// Again: the new program gets its rights, before the Defender exclusion and the service.
		if err := lockProgramFolder(data); err != nil {
			fmt.Printf("Could not restrict %s to administrators (%v).\nOther accounts on this PC may be able to write there; fix the folder's permissions by hand.\n", lockRoot(data), err)
		}
		if !noDefender {
			addDefenderExclusion(lockRoot(data))
		}
		if err := installService(exe, data); err != nil {
			return err
		}
		if err := setRunKey(trayCommand(exe, data, true)); err != nil {
			return err
		}
		installStartMenuEntry(exe, data, true)
		startTrayDetached(exe, data, "--service")
		removeOldExe(oldExe, data)
		fmt.Println("The Outpost Node service is installed. It starts at boot, before anyone signs in, and restarts if it stops.")
		fmt.Println("Look for the tent icon in the notification area after you sign in (it may be under the ^ arrow).")
		fmt.Println("Stop or remove it: `outpost.exe uninstall node` (admin), or `sc stop OutpostNode`.")
		fmt.Printf("Logs: %s\n", nodeLogPath(data))
		return nil
	}

	// Per-user mode: the node runs as this person, and the folder is under C:\ProgramData, where any local
	// account may create files. Lock it to this person (full review P2-16, the part left open in the first fix).
	_ = os.Remove(filepath.Join(data, userACLMarker)) // lock again: an install is when a person looks at the result
	if fileExists(filepath.Join(data, aclMarker)) && !isElevated() {
		fmt.Printf("%s was locked for the Windows service earlier and only administrators may change it.\nRun this command from an Administrator PowerShell, or run `outpost.exe install node` there to use the service.\n", lockRoot(data))
	} else if err := lockUserFolder(data); err != nil {
		fmt.Printf("Could not restrict %s to your account (%v).\nOther accounts on this PC may be able to write there.\n", lockRoot(data), err)
	} else {
		// The service's marker, if any, stays: a service that is still installed would otherwise lock the
		// folder to SYSTEM and administrators again at its next start and shut this account out.
		fmt.Printf("Only your account and administrators can read or change %s.\n", lockRoot(data))
	}
	if err := setRunKey(trayCommand(exe, data, false)); err != nil {
		return err
	}
	installStartMenuEntry(exe, data, false)
	startTrayDetached(exe, data)
	if installedService() == nil { // or the service still starts it
		removeOldExe(oldExe, data)
	}
	fmt.Println("Outpost runs in the background and starts when you sign in to Windows.")
	fmt.Println("To run it as a Windows service (starts at boot, no sign-in needed), open an Administrator PowerShell and run this install command again without --no-service.")
	fmt.Println("Look for the tent icon in the notification area (it may be under the ^ arrow).")
	fmt.Println("If you started `outpost.exe node` in another window, close that window.")
	if !isElevated() {
		fmt.Println("Without administrator rights the installer cannot add a Windows Firewall rule, so Windows may ask to allow Outpost on the network after each update.\n" +
			"  Run this install command once in an Administrator PowerShell to stop those prompts.")
	}
	fmt.Printf("Logs: %s\n", nodeLogPath(data))
	fmt.Printf("If Microsoft Defender blocks updates, in an admin PowerShell run:\n  Add-MpPreference -ExclusionPath %s\n", psQuote(lockRoot(data)))
	return nil
}

// removeOldExe removes the program an earlier install put beside the data folder instead of inside it (oldWindowsExe).
// oldExe is what the service or the sign-in entry started until now, so no other file is touched.
func removeOldExe(oldExe, data string) {
	if !strings.EqualFold(oldExe, oldWindowsExe(data)) || strings.EqualFold(oldExe, windowsExe(data)) || !fileExists(oldExe) {
		return
	}
	fmt.Printf("Outpost's program moved from %s into the node's own folder, which other accounts cannot change.\n", oldExe)
	if os.Remove(oldExe) != nil { // a tray icon still runs from it
		// Under a name of its own: Windows remembers the name, and an older release installed again before the
		// restart would put its program back under the usual one.
		left := launcherSwap{exe: oldExe}.oldName()
		if os.Rename(oldExe, left) != nil {
			left = oldExe
		}
		p, err := windows.UTF16PtrFromString(left)
		if err == nil {
			err = windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
		}
		if err == nil {
			fmt.Println("  The old file is still in use; Windows removes it at the next restart.")
		} else {
			fmt.Println("  The old file is still in use; delete it after the next restart.")
		}
	}
	if isElevated() {
		dir := filepath.Dir(oldExe)
		fmt.Printf("  If the earlier install made Microsoft Defender skip all of %s, undo that with: Remove-MpPreference -ExclusionPath %s\n", dir, psQuote(dir))
	}
}

func setRunKey(cmdline string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("adding Outpost to sign-in: %w", err)
	}
	defer k.Close()
	if err := k.SetStringValue("Outpost", cmdline); err != nil {
		return fmt.Errorf("adding Outpost to sign-in: %w", err)
	}
	return nil
}

func removeRunKey() {
	if k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE); err == nil {
		_ = k.DeleteValue("Outpost")
		k.Close()
	}
}

// startTrayDetached starts the tray icon now, detached from this window.
func startTrayDetached(exe, data string, extra ...string) {
	cmd := exec.Command(exe, append([]string{"tray", "--data", data}, extra...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow | syscall.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		fmt.Println("Could not start the tray icon:", err)
		return
	}
	_ = cmd.Process.Release()
	time.Sleep(time.Second)
}

// openPeerPortWindows lets other nodes reach this node's model-sharing port (8444),
// on private and domain networks and from the local subnet only. The rule is by
// port, not by exe, so it keeps working after updates without firewall prompts.
// Best effort: without it copies fall back to the controller.
func openPeerPortWindows() {
	_ = hiddenCmd("netsh", peerFirewallDeleteArgs()...).Run()
	err := hiddenCmd("netsh", peerFirewallAddArgs(peerPort)...).Run()
	if err != nil {
		fmt.Printf("Could not open TCP port %d in Windows Firewall (%v); other nodes will copy models from the controller instead.\n", peerPort, err)
		return
	}
	fmt.Printf("Opened TCP port %d in Windows Firewall (private and domain networks, local subnet) so other nodes can copy models from this one.\n"+
		"  The rule covers every Outpost version, so updates do not bring up firewall prompts.\n", peerPort)
}
