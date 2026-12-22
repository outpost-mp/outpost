package main

import (
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseShareTarget(t *testing.T) {
	cases := []struct{ kind, in, server, path string }{
		{"nfs", "192.0.2.20:/volume1/models", "192.0.2.20", "/volume1/models"},
		{"nfs", "[2001:db8::1]:/export", "[2001:db8::1]", "/export"},
		{"smb", "//nas.example.local/models/gguf", "nas.example.local", "models/gguf"},
		{"smb", `\\nas\models`, "nas", "models"},
	}
	for _, c := range cases {
		s, p, err := parseShareTarget(c.kind, c.in)
		if err != nil || s != c.server || p != c.path {
			t.Errorf("%s %s: %q %q %v", c.kind, c.in, s, p, err)
		}
	}
	for _, bad := range [][2]string{{"nfs", "nas/models"}, {"smb", "//nas"}, {"ftp", "x"}} {
		if _, _, err := parseShareTarget(bad[0], bad[1]); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestShareSpecCheck(t *testing.T) {
	good := shareSpec{Kind: "smb", Server: "192.0.2.20", Path: "AI Models/gguf", User: "admin"}
	if err := good.check(); err != nil || good.Name != "gguf" {
		t.Fatalf("%v %+v", err, good)
	}
	bad := []shareSpec{
		{Kind: "nfs", Server: "nas;rm", Path: "/x"},
		{Kind: "nfs", Server: "nas", Path: "relative"},
		{Kind: "nfs", Server: "nas", Path: "/a/../etc"},
		{Kind: "nfs", Server: "nas", Path: "/a,uid=0"},
		{Kind: "nfs", Server: "nas", Path: "/a\nb"},
		{Kind: "nfs", Server: "nas", Path: "/a#b"},
		{Kind: "smb", Server: "nas", Path: "m", User: ""},
		{Kind: "smb", Server: "nas", Path: "m", User: "a b"},
		{Kind: "nfs", Server: "nas", Path: "/m", Name: "../etc"},
	}
	for _, s := range bad {
		if err := s.check(); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
}

func TestFstabEntryAndEdit(t *testing.T) {
	unixOnly(t)
	// fstabWith finds an entry by its mount point under shareMountBase(), which differs on macOS.
	nasMP, modelsMP := path.Join(shareMountBase(), "nas"), path.Join(shareMountBase(), "models")
	s := shareSpec{Kind: "smb", Server: "192.0.2.20", Path: "AI Models", User: "admin", Name: "nas"}
	e := s.fstabEntry(nasMP, "/etc/outpost/shares/nas.cred")
	lines := strings.Split(strings.TrimSpace(e), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], shareFstabMark+"nas ") {
		t.Fatalf("entry: %q", e)
	}
	f := strings.Fields(lines[1])
	if len(f) != 6 || f[0] != `//192.0.2.20/AI\040Models` || f[1] != nasMP || f[2] != "cifs" || !strings.Contains(f[3], "credentials=/etc/outpost/shares/nas.cred") || strings.Contains(e, "password") {
		t.Fatalf("fields: %q", f)
	}
	n := shareSpec{Kind: "nfs", Server: "192.0.2.20", Path: "/volume1/models", Name: "models"}
	if f := strings.Fields(strings.Split(n.fstabEntry(modelsMP, ""), "\n")[1]); f[2] != "nfs" || !strings.Contains(f[3], "soft") || !strings.Contains(f[3], "nofail") {
		t.Fatalf("nfs: %q", f)
	}
	base := "UUID=abc / ext4 defaults 0 1\n"
	one, found := fstabWith(base, "nas", e)
	if found || !strings.HasPrefix(one, base) || !strings.HasSuffix(one, e) {
		t.Fatalf("add: %q", one)
	}
	two, _ := fstabWith(one, "models", n.fstabEntry(modelsMP, ""))
	again, found := fstabWith(two, "nas", e) // replaced, not doubled
	if !found || strings.Count(again, shareFstabMark+"nas ") != 1 || !strings.Contains(again, "models") {
		t.Fatalf("replace: %q", again)
	}
	gone, found := fstabWith(again, "nas", "")
	if !found || strings.Contains(gone, "192.0.2.20/AI") || !strings.Contains(gone, "UUID=abc") || !strings.Contains(gone, "/volume1/models") {
		t.Fatalf("remove: %q", gone)
	}
	if _, found := fstabWith(gone, "na", ""); found {
		t.Fatal("a prefix of another name matched")
	}
	// a mark whose entry was deleted by hand: the next, unrelated line stays
	odd := shareFstabMark + "old (added by outpost share mount)\nUUID=xyz /home ext4 defaults 0 2\n"
	kept, found := fstabWith(odd, "old", "")
	if !found || kept != "UUID=xyz /home ext4 defaults 0 2\n" {
		t.Fatalf("hand-edited: %q", kept)
	}
}

func TestShareCredAndAutofs(t *testing.T) {
	s := shareSpec{Kind: "smb", Server: "nas.example.local", Path: "models", User: "admin", Domain: "HOME", Name: "nas"}
	if _, err := s.shareCredText("a\nb"); err == nil {
		t.Fatal("line break accepted")
	}
	txt, _ := s.shareCredText("p@ss word")
	if txt != "username=admin\npassword=p@ss word\ndomain=HOME\n" {
		t.Fatalf("%q", txt)
	}
	a := s.autofsEntry("/System/Volumes/Data/outpost-shares/nas", "p@ss/w:rd")
	if !strings.Contains(a, "-fstype=smbfs") || strings.Contains(a, "p@ss/w:rd@") || !strings.Contains(a, "@nas.example.local/models") {
		t.Fatalf("autofs: %q", a)
	}
}

// Between making the folder and mounting it, or after a failed mount, the mount point is an empty folder on the
// controller's own disk. It must read as not mounted, never as a reachable share.
func TestShareAwaitsMount(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fstab is Linux")
	}
	old := shareFstabFile
	defer func() { shareFstabFile = old }()
	shareFstabFile = filepath.Join(t.TempDir(), "fstab")
	const p = "/mnt/outpost/outpost-unit-test"
	if shareAwaitsMount(p) {
		t.Fatal("no fstab: nothing is set up")
	}
	s := shareSpec{Kind: "nfs", Server: "192.0.2.20", Path: "/volume1/models", Name: "outpost-unit-test"}
	if err := os.WriteFile(shareFstabFile, []byte(s.fstabEntry(p, "")), 0o644); err != nil {
		t.Fatal(err)
	}
	if !shareAwaitsMount(p) {
		t.Fatal("set up but not mounted: must wait")
	}
	for _, other := range []string{"/mnt/outpost/other", "/mnt/nas/outpost-unit-test", "/mnt/outpost/outpost-unit-test/sub"} {
		if shareAwaitsMount(other) {
			t.Fatalf("%s is not that share", other)
		}
	}
	if backupDirAwaitsMount(p) == nil || backupDirWritable(p+"/outpost-backups") == nil {
		t.Fatal("a backup must not be written under an unmounted share")
	}
	for _, d := range []string{"/mnt/outpost", "/mnt/nas/backups", "/var/backups"} {
		if err := backupDirAwaitsMount(d); err != nil {
			t.Fatalf("%s: %v", d, err)
		}
	}
}
