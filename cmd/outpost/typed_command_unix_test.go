//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// ownTempDir is a folder whose whole path only this account and root can change; the usual temporary folder is
// everybody's.
func ownTempDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	dir, err := os.MkdirTemp(home, ".outpost-test-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Skip(err)
	}
	if _, ok := onlyChangedBy(writeProgram(t, dir, "probe"), os.Getuid()); !ok {
		t.Skip("others can change this machine's home folder")
	}
	return dir
}

func writeProgram(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOnlyChangedBy(t *testing.T) {
	dir, me := ownTempDir(t), os.Getuid()
	sub := filepath.Join(dir, "agent")
	os.Mkdir(sub, 0o755)
	p := writeProgram(t, sub, "outpost-900.0.0")
	link := filepath.Join(dir, "link")
	os.Symlink(p, link)
	if got, ok := onlyChangedBy(link, me); !ok || got != p {
		t.Errorf("through a link: %q %v", got, ok)
	}
	if _, ok := onlyChangedBy(sub, me); ok {
		t.Error("a folder is no program")
	}
	if _, ok := onlyChangedBy(filepath.Join(sub, "gone"), me); ok {
		t.Error("a missing file passed")
	}
	if me != 0 {
		if _, ok := onlyChangedBy(p, me+1); ok {
			t.Error("a program of another account passed")
		}
	}
	shared := filepath.Join(dir, "shared") // where another account could put a link to a program that is itself fine
	os.Mkdir(shared, 0o777)
	os.Chmod(shared, 0o777)
	os.Symlink(p, filepath.Join(shared, "outpost-999.0.0"))
	if _, ok := onlyChangedBy(filepath.Join(shared, "outpost-999.0.0"), me); ok {
		t.Error("a link in a folder of everybody's passed")
	}
	for _, x := range []struct {
		path string
		mode os.FileMode
	}{{p, 0o775}, {p, 0o757}, {sub, 0o775}, {sub, 0o777 | os.ModeSticky}, {dir, 0o777}} {
		old, _ := os.Stat(x.path)
		os.Chmod(x.path, x.mode)
		if _, ok := onlyChangedBy(p, me); ok {
			t.Errorf("%s with mode %v passed", x.path, x.mode)
		}
		os.Chmod(x.path, old.Mode())
	}
	if _, ok := onlyChangedBy(p, me); !ok {
		t.Error("refused after all was put back")
	}
}

// With sudo only the program in /usr/local/bin runs (the owner's decision of 2026-12-25).
func TestRootNeverPassesACommandOn(t *testing.T) {
	p := writeProgram(t, ownTempDir(t), "outpost-900.0.0")
	was := execProgram
	defer func() { execProgram = was }()
	var ran []string
	execProgram = func(path string, argv, env []string) error {
		ran = append([]string{path}, argv[1:]...)
		if !slices.Contains(env, passedOnEnv+"="+typedInfo) {
			t.Error("the next program is not told that the command was passed on")
		}
		return os.ErrPermission
	}
	passOnAs(0, p, []string{"repin", "--controller", "https://192.0.2.1:8443"})
	if ran != nil {
		t.Fatalf("root started %v", ran)
	}
	uid := os.Getuid()
	if uid == 0 {
		uid = 12345 // root's files are as good as one's own
	}
	passOnAs(uid, p, []string{"repin", "--controller", "https://192.0.2.1:8443"})
	if strings.Join(ran, " ") != p+" repin --controller https://192.0.2.1:8443" {
		t.Fatalf("started %v", ran)
	}
	ran = nil
	os.Chmod(p, 0o777)
	passOnAs(uid, p, []string{"repin"})
	if ran != nil {
		t.Fatalf("started a program everybody can write: %v", ran)
	}
}

func TestReplaceInstalled(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	whole, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir, me := ownTempDir(t), os.Getuid()
	src := filepath.Join(dir, "running")
	if err := os.WriteFile(src, whole, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0o755)
	dst := filepath.Join(bin, "outpost")
	old := strings.ReplaceAll(string(whole), "OUTPOST_BUILD_INFO|"+Version+"|", "OUTPOST_BUILD_INFO|"+olderSameLength(t)+"|")
	put := func(content string) {
		t.Helper()
		os.Remove(dst)
		if err := os.WriteFile(dst, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	versionAt := func() string { return new(versionCache).read(dst) }

	if done, err := replaceInstalled(src, dst, me); done || err != nil {
		t.Errorf("no installed program: %v %v", done, err)
	}
	put("somebody's script")
	if done, err := replaceInstalled(src, dst, me); done || err != nil {
		t.Errorf("not an Outpost: %v %v", done, err)
	}
	put(old)
	os.Chmod(src, 0o777)
	if done, err := replaceInstalled(src, dst, me); done || err == nil || versionAt() == Version {
		t.Errorf("a source everybody can write: %v %v", done, err)
	}
	os.Chmod(src, 0o755)
	os.Remove(dst)
	real := filepath.Join(dir, "elsewhere")
	os.WriteFile(real, []byte(old), 0o755)
	os.Symlink(real, dst)
	if done, _ := replaceInstalled(src, dst, me); done {
		t.Error("replaced a link")
	}
	put(old)
	if done, err := replaceInstalled(src, dst, me); !done || err != nil || versionAt() != Version {
		t.Fatalf("an older one: %v %v, now %q", done, err, versionAt())
	}
	if st, _ := os.Stat(dst); st.Mode().Perm() != 0o755 {
		t.Errorf("mode %v", st.Mode())
	}
	if done, err := replaceInstalled(src, dst, me); done || err != nil {
		t.Errorf("the same version again: %v %v", done, err)
	}
	if left, _ := os.ReadDir(bin); len(left) != 1 {
		t.Errorf("left behind: %v", left)
	}
}

func TestMayReplaceInstalled(t *testing.T) {
	const data = "/root/.outpost/node"
	for _, tc := range []struct {
		name             string
		euid             int
		service, ctlUnit string
		want             bool
	}{
		{"root's installed node", 0, data, "", true},
		{"a node with an account of its own", 1000, data, "", false},
		{"no installed node", 0, "", "", false},
		{"a second node run by hand", 0, "/srv/node", "", false},
		{"beside an installed controller", 0, data, "[Unit]", false},
	} {
		if got := mayReplaceInstalled(tc.euid, data, tc.service, tc.ctlUnit); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// The installed program can be newer than the version a machine was rolled back to. When that one does not start, the
// installed one stands in, and must not leave a copy of itself that ends the rollback.
func TestStandInKeepsTheRollback(t *testing.T) {
	dir := agentWith(t, "0.0.1")
	if err := os.WriteFile(pinPath(dir), []byte("0.0.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	was := execProgram
	defer func() { execProgram = was }()
	tried := ""
	execProgram = func(path string, _, _ []string) error { tried = path; return os.ErrPermission }
	launchNewest(dir, []string{"node"})
	if filepath.Base(tried) != "outpost-0.0.1" {
		t.Fatalf("tried %q", tried)
	}
	if c, ok := selectTarget(dir); !ok || c.version != "0.0.1" || readPin(dir) != "0.0.1" {
		t.Fatalf("the next start takes %q %v, pin %q", c.version, ok, readPin(dir))
	}
}

// A machine can have an old program in /usr/local/bin, newer than the version it was rolled back to. Its copy among the
// installed ones would end the rollback.
func TestAdoptedProgramKeepsTheRollback(t *testing.T) {
	whole, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	older := olderSameLength(t)
	installed := filepath.Join(t.TempDir(), "outpost")
	if err := os.WriteFile(installed, []byte(strings.ReplaceAll(string(whole), "OUTPOST_BUILD_INFO|"+Version+"|", "OUTPOST_BUILD_INFO|"+older+"|")), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := agentWith(t, "0.0.1")
	if err := os.WriteFile(pinPath(dir), []byte("0.0.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	adoptBinary(dir, installed)
	if c, ok := selectTarget(dir); !ok || c.version != "0.0.1" || readPin(dir) != "0.0.1" {
		t.Errorf("rolled back: the next start takes %q %v, pin %q", c.version, ok, readPin(dir))
	}
	os.Remove(pinPath(dir))
	adoptBinary(dir, installed)
	if !slices.ContainsFunc(installedCopies(dir), func(c agentCopy) bool { return c.version == older }) {
		t.Errorf("without a rollback version %s must be kept to go back to", older)
	}
}
