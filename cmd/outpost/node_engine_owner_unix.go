//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

// fileOwner is the account a file belongs to. `outpost engine attach` is run with sudo, but a node
// installed with --user runs as that user and must be able to read engine.json.
func fileOwner(st os.FileInfo) (uid, gid int, ok bool) {
	if sys, isStat := st.Sys().(*syscall.Stat_t); isStat {
		return int(sys.Uid), int(sys.Gid), true
	}
	return 0, 0, false
}

// asNodeAccount gives up root's rights for those of the account the node runs as, for the
// rest of this process. `outpost engine status` is run with sudo, and it reads engine.json, then the key file that
// names, and sends that key to the address it names. The node's account can write engine.json (an admin's attach
// from the web UI does), so as root the command would read any one-line file on the machine for whoever got hold of
// that account, and hand it to a server of their choosing. With the node's own rights it reads what the node can
// read and nothing more, and its answer is also the true one: a key file the node cannot read shows as that.
func asNodeAccount(dataDir string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	// The node's account is whoever owns the data folder, or else node.json or engine.json: the command stays root
	// only when all three are root's. One file's owner alone would not do. The account that owns the folder can put
	// a file of root's under any name in it, and a root command that wrote node.json (repin) leaves it root's.
	uid, gid := 0, 0
	for i, name := range []string{"", "node.json", "engine.json"} {
		st, err := os.Lstat(filepath.Join(dataDir, name))
		if err != nil {
			if i == 0 {
				return err
			}
			continue
		}
		if u, g, ok := fileOwner(st); ok && u != 0 {
			uid, gid = u, g
			break
		}
	}
	if uid == 0 {
		return nil // the node runs as root too
	}
	groups := []int{gid}
	if u, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		if ids, err := u.GroupIds(); err == nil {
			for _, id := range ids {
				if g, err := strconv.Atoi(id); err == nil && g != gid {
					groups = append(groups, g)
				}
			}
		}
	}
	if err := syscall.Setgroups(groups); err != nil {
		return fmt.Errorf("taking the rights of the node's account: %w", err)
	}
	if err := syscall.Setgid(gid); err != nil {
		return fmt.Errorf("taking the rights of the node's account: %w", err)
	}
	if err := syscall.Setuid(uid); err != nil {
		return fmt.Errorf("taking the rights of the node's account: %w", err)
	}
	return nil
}

// ownLikeFolder gives files in dir the owner of dir, when root wrote them for a node that runs as another account
// (`sudo outpost repin`): the node could not read its own config otherwise. Names only, never a link's target.
func ownLikeFolder(dir string, names ...string) {
	if os.Geteuid() != 0 {
		return
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return
	}
	uid, gid, ok := fileOwner(st)
	if !ok || uid == 0 {
		return
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer r.Close()
	for _, name := range names {
		_ = r.Lchown(name, uid, gid)
	}
}

// ownedBy says whether a file belongs to an account.
func ownedBy(st os.FileInfo, uid int) bool {
	owner, _, ok := fileOwner(st)
	return ok && int(owner) == uid
}
