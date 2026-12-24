//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	procCreateMutexW          = kernel32.NewProc("CreateMutexW")
	procGetConsoleWindow      = kernel32.NewProc("GetConsoleWindow")
	procGetConsoleProcessList = kernel32.NewProc("GetConsoleProcessList")
	procFreeConsole           = kernel32.NewProc("FreeConsole")
	user32                    = syscall.NewLazyDLL("user32.dll")
	procShowWindow            = user32.NewProc("ShowWindow")
)

const createNoWindow = 0x08000000

// trayLock keeps one tray per node data folder (a named mutex).
func trayLock(dataDir string) (func(), error) {
	h := sha256.Sum256([]byte(dataDir))
	name, _ := syscall.UTF16PtrFromString(`Local\OutpostTray-` + hex.EncodeToString(h[:8]))
	r, _, err := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if r == 0 {
		return nil, err
	}
	if err == syscall.ERROR_ALREADY_EXISTS {
		syscall.CloseHandle(syscall.Handle(r))
		return nil, fmt.Errorf("the Outpost tray icon is already running")
	}
	return func() { syscall.CloseHandle(syscall.Handle(r)) }, nil
}

// trayDetachConsole hides the console window Windows opened for the tray at
// login. A console the user opened themselves (more than one process
// attached) is left alone. The tray then logs to <data>/tray.log.
func trayDetachConsole(dataDir string) {
	var pids [4]uint32
	n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), 4)
	if n != 1 && os.Getenv(traySwitched) == "" { // a switched tray has no window, whoever started the first one
		return
	}
	// The node's folder is not writable by the signed-in person (data-folder lock), so the tray's own log
	// goes under their profile when that fails.
	if f, err := openRotating(filepath.Join(dataDir, "tray.log"), logMaxBytes); err == nil {
		log.SetOutput(f)
	} else if la := os.Getenv("LOCALAPPDATA"); la != "" {
		_ = os.MkdirAll(filepath.Join(la, "Outpost"), 0o700)
		if f, err := openRotating(filepath.Join(la, "Outpost", "tray.log"), logMaxBytes); err == nil {
			log.SetOutput(f)
		}
	}
	if hwnd, _, _ := procGetConsoleWindow.Call(); hwnd != 0 {
		procShowWindow.Call(hwnd, 0) // SW_HIDE
	}
	procFreeConsole.Call()
}

// startNodeProcess runs the node in the background with no window; its log
// goes to <data>/node.log.
//
// It starts the installed outpost.exe, not this program: the tray may run from <data>\agent (tray_newest_windows.go),
// and a node started from there has no launcher above it, so it could neither be rolled back nor end a failed trial.
func startNodeProcess(dataDir string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	self = nodeLauncher(dataDir, self)
	logf, err := openNodeConsoleLog(dataDir)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.Command(self, "node", "--data", dataDir)
	cmd.Stdout, cmd.Stderr = logf, logf // crashes only; the node writes node.log itself and rotates it
	cmd.Env = append(os.Environ(), "OUTPOST_LOG_FILE="+nodeLogPath(dataDir))
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow | syscall.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func openURL(u string) {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	if err := cmd.Start(); err == nil {
		go cmd.Wait()
	}
}

// startNodeService starts the Outpost Node service again (after Quit), with
// the start right the installer gives signed-in users.
func startNodeService(string) error { return startServiceAsUser() }
