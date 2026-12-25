//go:build windows

package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc/mgr"
	"outpost/internal/platform"
)

var launcherRefreshOnce sync.Once

// refreshLauncher replaces the installed outpost.exe if it is of an older launcher generation. It is called when the
// controller accepted this version, so a version that fails its trial never gets here. Only for the service, which
// runs as SYSTEM; a per-user node has no service setting that could cover a swap that is cut off.
func refreshLauncher(data string) {
	if os.Getenv("OUTPOST_SERVICE") != "1" {
		return
	}
	launcherRefreshOnce.Do(func() {
		root := lockRoot(data)
		self, err := os.Executable()
		if err != nil {
			return
		}
		if old := oldWindowsExe(data); !strings.EqualFold(old, windowsExe(data)) {
			if p, err := serviceProgram(data); err == nil && strings.EqualFold(p, old) {
				log.Printf("the service starts %s, and other accounts on this PC may be able to change that file: run the install command again as administrator to move it into %s", old, root)
				return
			}
		}
		if !markerTrusted(filepath.Join(data, aclMarker), readTraySID(data)) {
			log.Printf("not replacing the installed outpost.exe if it is old: %s is not locked to administrators", root)
			return
		}
		s := launcherSwap{
			exe: windowsExe(data), self: self,
			servicePath:    func() (string, error) { return serviceProgram(data) },
			setServicePath: func(p string) error { return setServiceProgram(p, data) },
			prepare:        prepareLauncher,
			rename:         os.Rename,
		}
		logLauncherSwap(s.run())
	})
}

// serviceProgram is the program the service starts, or "" when its command is not one the installer writes.
func serviceProgram(data string) (string, error) {
	var cmd string
	err := withService(func(s *mgr.Service) error {
		c, err := s.Config()
		cmd = c.BinaryPathName
		return err
	})
	if err != nil {
		return "", err
	}
	args, err := windows.DecomposeCommandLine(cmd)
	if err != nil || len(args) != 4 || args[1] != "service" || args[2] != "--data" || !strings.EqualFold(filepath.Clean(args[3]), filepath.Clean(data)) {
		return "", nil
	}
	return filepath.Clean(args[0]), nil
}

func setServiceProgram(exe, data string) error {
	return withService(func(s *mgr.Service) error {
		c, err := s.Config()
		if err != nil {
			return err
		}
		c.BinaryPathName = serviceCommand(exe, data)
		if err := s.UpdateConfig(c); err != nil {
			return err
		}
		return flushServiceKey()
	})
}

// flushServiceKey puts the service's settings on disk now. Windows writes the registry a while later by itself, and
// after a power cut the files could be a step ahead of the setting.
func flushServiceKey() error {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+serviceName, registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if r, _, _ := procRegFlushKey.Call(uintptr(k)); r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

var procRegFlushKey = windows.NewLazySystemDLL("advapi32.dll").NewProc("RegFlushKey")

func withService(f func(*mgr.Service) error) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return err
	}
	defer s.Close()
	return f(s)
}

// prepareLauncher gives every account the right to run the file (the tray does, as the signed-in person; the
// folder itself lets only SYSTEM and administrators in) and checks that Windows and antivirus let it run.
func prepareLauncher(path string) error {
	if !platform.OwnerTrusted(path) { // made by another account before the folder was locked, and kept open since
		return fmt.Errorf("%s belongs to another account", path)
	}
	if err := platform.ICACLS(platform.GrantArgs(path, platform.SIDUsers, "(RX)")...); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	cmd.WaitDelay = childWaitDelay
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "Outpost "+Version) {
		return fmt.Errorf("the new outpost.exe did not run (output %q, err %v)", strings.TrimSpace(string(out)), err)
	}
	return nil
}
