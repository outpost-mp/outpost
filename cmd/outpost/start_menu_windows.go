//go:build windows

package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// startMenuMarker is written after the node added the entry, so an entry somebody deleted stays deleted.
const startMenuMarker = ".start-menu-v1"

// startMenuLink is the entry's file: in every account's Start menu for the service, in this person's own for
// a per-user install.
func startMenuLink(everyone bool) (string, error) {
	base := os.Getenv("APPDATA")
	if everyone {
		base = os.Getenv("ProgramData")
	}
	if base == "" {
		return "", errors.New("Windows did not say where the Start menu is")
	}
	return filepath.Join(base, `Microsoft\Windows\Start Menu\Programs`, "Outpost.lnk"), nil
}

func addStartMenuEntry(exe, data string, service bool) error {
	lnk, err := startMenuLink(service)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(lnk), 0o755); err != nil {
		return err
	}
	out, err := hiddenCmd("powershell", "-NoProfile", "-NonInteractive", "-Command",
		startMenuScript(lnk, exe, filepath.Dir(exe), startMenuArgs(data, service))).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func removeStartMenuEntry(everyone bool) {
	if lnk, err := startMenuLink(everyone); err == nil {
		_ = os.Remove(lnk)
	}
}

// installStartMenuEntry is the installer's call. A failure only costs the entry, so it is printed and the
// install goes on.
func installStartMenuEntry(exe, data string, service bool) {
	if service {
		removeStartMenuEntry(false) // from an earlier per-user install by this person: there would be two
	}
	if err := addStartMenuEntry(exe, data, service); err != nil {
		fmt.Printf("Could not add Outpost to the Start menu: %v\n", err)
		return
	}
	if service {
		_ = os.WriteFile(filepath.Join(data, startMenuMarker), []byte("1\n"), 0o600)
	}
	fmt.Println("Outpost is in the Start menu. Open it there to bring the tray icon back.")
}

// ensureStartMenuEntry adds the entry once on a service node that was installed before there was one: web-UI
// updates do not run the installer again. It runs as SYSTEM, after the node folder was locked.
func ensureStartMenuEntry(data string) {
	marker, exe := filepath.Join(data, startMenuMarker), filepath.Join(filepath.Dir(data), "outpost.exe")
	if os.Getenv("OUTPOST_SERVICE") != "1" || fileExists(marker) || !fileExists(exe) {
		return
	}
	if err := addStartMenuEntry(exe, data, true); err != nil {
		log.Printf("could not add Outpost to the Start menu (trying again at the next start): %v", explainErr(err))
		return
	}
	_ = os.WriteFile(marker, []byte("1\n"), 0o600)
	log.Printf("added Outpost to the Start menu; it opens the tray icon")
}
