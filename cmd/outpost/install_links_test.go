package main

import (
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// The installer runs as root inside folders the account owns. A link planted there must never make
// it create, overwrite or give away a file outside them (review finding P2-18).

func skipNoSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege on Windows; the installer path under test is Linux only")
	}
}

func TestOpenNodeDirRefusesLinkOutOfHome(t *testing.T) {
	skipNoSymlinks(t)
	home, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(home, ".outpost")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".outpost", "node")
	nd, err := openNodeDir(home, dir, false, os.Getuid(), os.Getgid())
	if err == nil {
		nd.Close()
		t.Fatal("followed a link out of the home folder")
	}
	if !strings.Contains(err.Error(), "--data") {
		t.Fatalf("the error should say how to proceed: %v", err)
	}
	if es, _ := os.ReadDir(outside); len(es) != 0 {
		t.Fatalf("created %v behind the link", es)
	}
	// Named with --data, the same folder is the admin's own choice.
	nd, err = openNodeDir(home, dir, true, os.Getuid(), os.Getgid())
	if err != nil {
		t.Fatal(err)
	}
	nd.Close()
	if _, err := os.Stat(filepath.Join(outside, "node")); err != nil {
		t.Fatal("--data folder not created")
	}
}

func TestOpenNodeDirDefault(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".outpost", "node")
	nd, err := openNodeDir(home, dir, false, os.Getuid(), os.Getgid())
	if err != nil {
		t.Fatal(err)
	}
	defer nd.Close()
	if err := nd.MkdirAll("work", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeRootFile(nd, "node.json", []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, "node.json"))
	if err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("node.json: %v %v", err, fi)
	}
	chownTree(nd, os.Getuid(), os.Getgid()) // must not fail on "." or on the files
	if es, _ := os.ReadDir(dir); len(es) != 2 {
		t.Fatalf("temp file left behind: %v", es)
	}
	// A folder outside the home is used as given.
	other := filepath.Join(t.TempDir(), "node")
	nd2, err := openNodeDir(home, other, false, os.Getuid(), os.Getgid())
	if err != nil {
		t.Fatal(err)
	}
	nd2.Close()
}

func TestWriteRootFileReplacesALinkInsteadOfFollowingIt(t *testing.T) {
	skipNoSymlinks(t)
	dir, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "node.json")); err != nil {
		t.Fatal(err)
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := writeRootFile(r, "node.json", []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("wrote through the link: %q", b)
	}
	fi, err := os.Lstat(filepath.Join(dir, "node.json"))
	if err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("the link was not replaced by a file: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "node.json")); string(b) != "new" {
		t.Fatalf("content: %q", b)
	}
}

func TestChownTreeDoesNotLeaveTheFolder(t *testing.T) {
	skipNoSymlinks(t)
	if os.Getuid() != 0 {
		t.Skip("needs root to change an owner")
	}
	dir, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(victim, filepath.Join(dir, "node.log"))
	_ = os.Symlink(outside, filepath.Join(dir, "models"))
	_ = os.WriteFile(filepath.Join(dir, "node.json"), nil, 0o644)
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	chownTree(r, 12345, 12345)
	if uid := fileUID(t, filepath.Join(dir, "node.json")); uid != 12345 {
		t.Fatalf("file in the folder: owner %d", uid)
	}
	if uid := fileUID(t, dir); uid != 12345 {
		t.Fatalf("the folder itself: owner %d", uid)
	}
	for _, p := range []string{victim, outside} {
		if uid := fileUID(t, p); uid == 12345 {
			t.Fatalf("%s behind a link changed owner", p)
		}
	}
}

func TestTrayAutostartRefusesLinkOutOfHome(t *testing.T) {
	skipNoSymlinks(t)
	home, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(home, ".config")); err != nil {
		t.Fatal(err)
	}
	u := &user.User{Username: "testuser", HomeDir: home}
	if err := installTrayAutostart(u, os.Getuid(), os.Getgid(), filepath.Join(home, ".outpost/node")); err == nil {
		t.Fatal("followed ~/.config out of the home folder")
	}
	if es, _ := os.ReadDir(outside); len(es) != 0 {
		t.Fatalf("created %v behind the link", es)
	}
}

// A second install without --data takes the folder from the installed unit. The service's account owns that folder and may
// have put a link in its place, so root must not hand over what is behind it.
func TestOpenKeptDirRefusesWhatTheAccountDoesNotOwn(t *testing.T) {
	skipNoSymlinks(t)
	home, disk := t.TempDir(), t.TempDir()
	me := &user.User{Username: "me", HomeDir: home, Uid: strconv.Itoa(os.Getuid()), Gid: strconv.Itoa(os.Getgid())}
	other := &user.User{Username: "anna", HomeDir: "/nonexistent", Uid: strconv.Itoa(os.Getuid() + 1), Gid: "1"}
	for _, dir := range []string{filepath.Join(home, "big", "node"), filepath.Join(disk, "node")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		nd, err := openKeptDir(me, dir)
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		nd.Close()
	}
	link := filepath.Join(home, "linked")
	if err := os.Symlink(disk, link); err != nil {
		t.Fatal(err)
	}
	for name, open := range map[string]func() (*os.Root, error){
		"a link out of the home folder":        func() (*os.Root, error) { return openKeptDir(me, link) },
		"a folder of another account":          func() (*os.Root, error) { return openKeptDir(other, disk) },
		"a service whose account is not there": func() (*os.Root, error) { return openKeptDir(nil, disk) },
	} {
		nd, err := open()
		if err == nil {
			nd.Close()
			t.Errorf("%s was taken", name)
		} else if !strings.Contains(err.Error(), "--data") {
			t.Errorf("%s: the error should say how to go on: %v", name, err)
		}
	}
}
