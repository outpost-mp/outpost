//go:build windows

package main

// Locks down the Windows node's folders (full review P2-16). The service runs as SYSTEM and starts the
// newest program in <data>\agent, so whoever can write there becomes SYSTEM. A folder made under
// C:\ProgramData inherits that folder's rules, which let every local account create files in it. So:
//
//   - C:\ProgramData\outpost (the folder holding outpost.exe and node\) is cut off from the inherited
//     rules and writable by SYSTEM and Administrators only;
//   - everyone may list that folder and run outpost.exe (the tray and the sign-in Run key start it as the
//     signed-in person), nothing more;
//   - inside node\ only SYSTEM and Administrators may read (node.json holds the node's key), except that the
//     person who installed it may list node\, read agent\ and read control.json, which is all the tray
//     needs; an install from before this change has no such person on record, so every user keeps those
//     three read rights until the install command is run again;
//   - the service ignores programs in agent\ whose owner is not SYSTEM, Administrators or that person.
//
// Untested on a real Windows machine (see testing/README.md for the hand test).

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/svc"
	"outpost/internal/platform"
)

const (
	aclMarker  = ".acl-v1"  // written after a successful lock; the service locks again only when it is missing
	traySIDKey = "tray-sid" // the SID of the person who ran the installer, one line
)

func init() {
	trustedCopy = func(path string) bool {
		if !windowsServiceMode() {
			return true // the tray and a person's own run are not what the lock protects
		}
		var extra []string // the program sits in <data>\agent, tray-sid in <data>
		if s := readTraySID(filepath.Dir(filepath.Dir(path))); s != "" {
			extra = append(extra, s)
		}
		ok := platform.OwnerTrusted(path, extra...)
		if !ok {
			log.Printf("service: ignoring %s: its owner is not SYSTEM, Administrators or the installing user", path)
		}
		return ok
	}
}

func windowsServiceMode() bool {
	if os.Getenv("OUTPOST_SERVICE") == "1" {
		return true
	}
	ok, _ := svc.IsWindowsService()
	return ok
}

// readTraySID is the person who installed the node (empty on installs from before this change).
func readTraySID(data string) string {
	if data == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(data, traySIDKey))
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(b))
	if !strings.HasPrefix(s, "S-1-") || strings.ContainsAny(s, " \r\n\t:()*") {
		return ""
	}
	return s
}

// recordInstallingUser stores who ran the installer, so the lock can leave that person's tray working.
func recordInstallingUser(data string) {
	sid, err := platform.CurrentUserSID()
	if err != nil || sid == "" {
		log.Printf("could not tell which account installs the node: %v", err)
		return
	}
	if err := os.WriteFile(filepath.Join(data, traySIDKey), []byte(sid+"\n"), 0o600); err != nil {
		log.Printf("could not record the installing account: %v", err)
	}
	_ = os.Remove(filepath.Join(data, aclMarker)) // the rules depend on it: lock again
}

// lockProgramFolder applies the rules above to filepath.Dir(data). It is safe to run again. A failure is
// returned and logged, and leaves the node working with the folder's old rules.
func lockProgramFolder(data string) error {
	root := filepath.Dir(data)
	agent := filepath.Join(data, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		return err
	}
	if err := platform.ICACLS(platform.LockTreeArgs(root)...); err != nil {
		return err
	}
	reader := platform.SIDUsers // installs from before tray-sid: every user keeps what the tray reads
	if s := readTraySID(data); s != "" {
		reader = s
	}
	steps := [][]string{
		platform.GrantArgs(root, platform.SIDUsers, "(RX)"), // list the folder, nothing inherited
		platform.GrantArgs(data, reader, "(RX)"),            // list node\ (the tray looks for node.json by name)
		platform.GrantArgs(agent, reader, "(OI)(CI)RX"),     // the tray switches to the newest copy
	}
	if exe := filepath.Join(root, "outpost.exe"); fileExists(exe) {
		steps = append(steps, platform.GrantArgs(exe, platform.SIDUsers, "(RX)")) // the tray and the Run key run it
	}
	if fileExists(controlPath(data)) {
		steps = append(steps, platform.GrantArgs(controlPath(data), reader, "(R)"))
	}
	for _, a := range steps {
		if err := platform.ICACLS(a...); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(data, aclMarker), []byte("1\n"), 0o600)
}

// ensureProgramFolderLocked runs when the service starts: an install from before this change is locked by
// the first update that reaches it, without anyone running the installer again.
func ensureProgramFolderLocked(data string) {
	if fileExists(filepath.Join(data, aclMarker)) {
		return
	}
	if err := lockProgramFolder(data); err != nil {
		log.Printf("service: could not restrict %s to administrators (%v); the node keeps working, run the install command again as an administrator", filepath.Dir(data), err)
		return
	}
	log.Printf("service: %s is now writable by SYSTEM and administrators only", filepath.Dir(data))
}

// grantTrayControlFile lets the tray (running as the signed-in person) read control.json, which the service
// has just written. Only under the service: a per-user node writes it as that person.
func grantTrayControlFile(data string) {
	if os.Getenv("OUTPOST_SERVICE") != "1" {
		return
	}
	reader := platform.SIDUsers
	if s := readTraySID(data); s != "" {
		reader = s
	}
	if err := platform.ICACLS(platform.GrantArgs(controlPath(data), reader, "(R)")...); err != nil {
		log.Printf("tray control: %v", err)
	}
}
