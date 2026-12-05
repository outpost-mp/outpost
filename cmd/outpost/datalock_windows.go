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
//   - inside node\ only SYSTEM and Administrators may read (node.json holds the node's key), except that
//     every signed-in user may list node\, read agent\ and read control.json, which is all the tray
//     needs (owner's decision: every account's tray works; control.json's token can move the node to
//     another controller, which is the cost);
//   - the service ignores programs in agent\ whose owner is not SYSTEM, Administrators or the account that
//     ran the installer (recorded in tray-sid).
//
// Known limits: a program in agent\ that SYSTEM owns but an ordinary account rewrote through a planted rule
// before the lock existed cannot be told apart; nor can a file such an account creates in the instant between
// noting the untrusted programs and taking ownership.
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
	aclMarker  = ".acl-v2"  // written after a successful lock; the service locks again only when it is missing (v2: explicit rules are cleared too)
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
	path := filepath.Join(data, traySIDKey)
	if !platform.OwnerTrusted(path) { // a file an ordinary account made could name that account
		return ""
	}
	b, err := os.ReadFile(path)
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
	_ = os.Remove(filepath.Join(data, traySIDKey)) // a planted file would keep its owner
	if err := os.WriteFile(filepath.Join(data, traySIDKey), []byte(sid+"\n"), 0o600); err != nil {
		log.Printf("could not record the installing account: %v", err)
	}
	_ = os.Remove(filepath.Join(data, aclMarker)) // the rules depend on it: lock again
}

// lockProgramFolder applies the rules above. It is safe to run again. A failure is returned and logged, and
// leaves the node working with the folder's old rules. The folder that is locked is C:\ProgramData\outpost
// (the parent of data) only when it really is a folder called "outpost" of its own; for a data folder somebody
// put elsewhere (D:\ai\node), only the data folder itself is locked, never a parent that holds other things.
func lockProgramFolder(data string) error {
	parent := filepath.Dir(data)
	ownParent := strings.EqualFold(filepath.Base(parent), "outpost") && filepath.Dir(parent) != parent
	root := data
	if ownParent {
		root = parent
	}
	agent := filepath.Join(data, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		return err
	}
	// Another local account may have made this folder before Outpost was installed and, as its owner, set
	// explicit rules for itself on it or on anything inside it. /grant:r keeps such rules, and programs the
	// service writes later would inherit them. So, in this order:
	//  1. programs in agent\ that an untrusted account owns are noted, and the whole tree is given to
	//     Administrators, so the earlier owner can no longer change any rule;
	//  2. every rule in the tree is reset to what it inherits (this drops the explicit rules), and the root
	//     is cut off from C:\ProgramData and given to SYSTEM and Administrators only;
	//  3. the noted programs, and anything an ordinary account created while the root briefly inherited
	//     C:\ProgramData's rules in step 2, are removed (the owner check runs again before the last
	//     setowner below).
	planted := untrustedCopies(agent, readTraySID(data))
	if err := platform.ICACLS(platform.SetOwnerArgs(root, platform.SIDAdmins)...); err != nil {
		log.Printf("service: taking ownership of %s: %v", root, err)
	}
	if err := platform.ICACLS(platform.ResetTreeArgs(root)...); err != nil {
		log.Printf("service: clearing the rules under %s: %v", root, err)
	}
	if err := platform.ICACLS(platform.LockTreeArgs(root)...); err != nil {
		return err
	}
	for _, p := range planted {
		log.Printf("service: removing %s: its owner was not SYSTEM, Administrators or the installing account", p)
		_ = os.Remove(p)
	}
	removeUntrustedCopies(agent, readTraySID(data))
	// Every signed-in user may list node\, read agent\ and read control.json, so every account's tray works
	// (owner's decision 2026-12-05). control.json holds the tray's control token, which can move the node to
	// another controller; that is the cost of letting any local account's tray work.
	reader := platform.SIDUsers
	var steps [][]string
	if ownParent {
		steps = append(steps, platform.GrantArgs(root, platform.SIDUsers, "(RX)")) // list the folder, nothing inherited
		if exe := filepath.Join(root, "outpost.exe"); fileExists(exe) {
			steps = append(steps, platform.GrantArgs(exe, platform.SIDUsers, "(RX)")) // the tray and the Run key run it
		}
	}
	steps = append(steps, platform.GrantArgs(data, reader, "(RX)"))        // list node\ (the tray looks for node.json by name)
	steps = append(steps, platform.GrantArgs(agent, reader, "(OI)(CI)RX")) // the tray switches to the newest copy
	if fileExists(controlPath(data)) {
		steps = append(steps, platform.GrantArgs(controlPath(data), reader, "(R)"))
	}
	for _, a := range steps {
		if err := platform.ICACLS(a...); err != nil {
			return err
		}
	}
	// Last: everything under the folder belongs to Administrators, so nothing an ordinary account created
	// before the lock can change its own rules any more. This must come after the planted programs are gone.
	if err := platform.ICACLS(platform.SetOwnerArgs(root, platform.SIDAdmins)...); err != nil {
		log.Printf("service: taking ownership of %s: %v", root, err)
	}
	return os.WriteFile(filepath.Join(data, aclMarker), []byte("1\n"), 0o600)
}

// untrustedCopies lists programs in agent\ whose owner is not SYSTEM, Administrators or the installing account.
func untrustedCopies(agent, installer string) []string {
	var extra []string
	if installer != "" {
		extra = append(extra, installer)
	}
	var out []string
	for _, c := range installedCopies(agent) {
		if !platform.OwnerTrusted(c.path, extra...) {
			out = append(out, c.path)
		}
	}
	return out
}

// removeUntrustedCopies deletes those programs.
func removeUntrustedCopies(agent, installer string) {
	for _, p := range untrustedCopies(agent, installer) {
		log.Printf("service: removing %s: its owner is not SYSTEM, Administrators or the installing account", p)
		_ = os.Remove(p)
	}
}

// ensureProgramFolderLocked locks the folder once (marker file). The service calls it; so does the node it
// starts, because a service that has only had updates still runs the launcher it was installed with, which
// predates this code, while the updated node (which runs as SYSTEM too) is the part that can lock the folder.
func ensureProgramFolderLocked(data string) {
	if fileExists(filepath.Join(data, aclMarker)) {
		return
	}
	if err := lockProgramFolder(data); err != nil {
		log.Printf("service: could not restrict %s to administrators (%v); the node keeps working, run the install command again as an administrator", data, err)
		return
	}
	log.Printf("service: the node folder is now writable by SYSTEM and administrators only")
}

// ensureProgramFolderLockedByNode is the node's call (see above); a per-user node does nothing.
func ensureProgramFolderLockedByNode(data string) {
	if os.Getenv("OUTPOST_SERVICE") == "1" {
		ensureProgramFolderLocked(data)
	}
}

// grantTrayControlFile lets the tray (running as the signed-in person) read control.json, which the service
// has just written. Only under the service: a per-user node writes it as that person.
func grantTrayControlFile(data string) {
	if os.Getenv("OUTPOST_SERVICE") != "1" {
		return
	}
	if err := platform.ICACLS(platform.GrantArgs(controlPath(data), platform.SIDUsers, "(R)")...); err != nil {
		log.Printf("tray control: %v", err)
	}
}
