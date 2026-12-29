//go:build linux

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// longJob is a job's folder with a path like those on a node, outside /tmp.
func longJob(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/var/tmp", "outpost-shorttmp")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	dir := filepath.Join(root, strings.Repeat("a-long-data-folder/", 4), "work", "ws1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// withoutPrivateRoot is a machine that blocks user namespaces, as Ubuntu does.
func withoutPrivateRoot(t *testing.T) {
	sandboxProbe()
	capsMu.Lock()
	was := capsVal
	capsVal.Root = false
	capsMu.Unlock()
	t.Cleanup(func() { capsMu.Lock(); capsVal = was; capsMu.Unlock() })
}

func runInJob(t *testing.T, mode, dir, script string, rw ...string) string {
	t.Helper()
	cmd := exec.Command("sh")
	cmd.Dir = dir
	pol := Build(Input{Mode: mode, Dir: dir, CacheDir: filepath.Join(dir, "..", "cache"), ExtraRW: rw, Argv: python(t, script).Argv})
	if err := Wrap(cmd, pol); err != nil {
		t.Skip(err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

const socketInTmp = `
import os, socket
d = os.environ["TMPDIR"]
os.makedirs(d + "/TestSomethingWithALongName/001")
socket.socket(socket.AF_UNIX).bind(d + "/TestSomethingWithALongName/001/a.sock")
open(d + "/note", "w").write("x")
print(d)`

func TestSandboxTmpHasAShortName(t *testing.T) {
	needLandlock(t)
	for _, mode := range []string{Basic, Strict} {
		t.Run(mode, func(t *testing.T) {
			needPrivateRoot(t)
			dir := longJob(t)
			if got := runInJob(t, mode, dir, socketInTmp); got != "/tmp" {
				t.Errorf("TMPDIR=%s", got)
			}
			if _, err := os.Stat(filepath.Join(dir, ".outpost-tmp", "note")); err != nil {
				t.Error("the files are not in the job's folder:", err)
			}
		})
		t.Run(mode+" without a private tree", func(t *testing.T) {
			withoutPrivateRoot(t)
			dir := longJob(t)
			got := runInJob(t, mode, dir, socketInTmp)
			if !strings.HasPrefix(got, "/tmp/"+shortTmpLinks) {
				t.Errorf("TMPDIR=%s", got)
			}
			if _, err := os.Lstat(got); !os.IsNotExist(err) {
				t.Error("the link stayed:", err)
			}
			if _, err := os.Stat(filepath.Join(dir, ".outpost-tmp", "note")); err != nil {
				t.Error("the files are not in the job's folder:", err)
			}
		})
	}
}

// What the node's owner opened in /tmp stays there, and the machine's /tmp stays closed.
func TestSandboxShortTmpBesideAnOpenedFolder(t *testing.T) {
	needPrivateRoot(t)
	open, closed := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(closed, "secret"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(open, "f"), []byte("open"), 0o600)
	got := runInJob(t, Basic, longJob(t), `
import os
print(os.environ["TMPDIR"], open("`+open+`/f").read(), os.path.exists("`+closed+`/secret"))`, open)
	if got != "/outpost-tmp open False" {
		t.Error(got)
	}
}

// The short name must not turn a link that an earlier command left inside the temporary folder into a way out.
func TestSandboxShortTmpPlantedLinks(t *testing.T) {
	needLandlock(t)
	outside := longJob(t)
	os.WriteFile(filepath.Join(outside, "secret"), []byte("tls-key"), 0o600)
	try := func(t *testing.T) {
		dir := longJob(t)
		os.MkdirAll(filepath.Join(dir, ".outpost-tmp"), 0o700)
		os.Symlink(outside, filepath.Join(dir, ".outpost-tmp", "out"))
		os.Symlink("/.outpost-old-root"+outside, filepath.Join(dir, ".outpost-tmp", "old"))
		got := runInJob(t, Basic, dir, `
import os
d = os.environ["TMPDIR"]
for n in ("out", "old"):
    for f in (lambda: open(d + "/" + n + "/secret").read(), lambda: open(d + "/" + n + "/new", "w")):
        try: f(); print("reached", n)
        except OSError: pass
for a in (lambda: os.remove(d), lambda: os.rename(d, "/tmp/x"), lambda: open(os.path.dirname(d) + "/new", "w")):
    try: a(); print("changed the folder above")
    except OSError: pass
print("end")`)
		if got != "end" {
			t.Error(got)
		}
	}
	t.Run("private tree", func(t *testing.T) { needPrivateRoot(t); try(t) })
	t.Run("without", func(t *testing.T) { withoutPrivateRoot(t); try(t) })
}

// With /tmp opened to commands a link there could be swapped for a real folder that stays.
func TestSandboxNoTmpLinkInAnOpenedTmp(t *testing.T) {
	needLandlock(t)
	withoutPrivateRoot(t)
	dir := longJob(t)
	for _, rw := range []string{"/tmp", "/tmp/"} {
		if got := runInJob(t, Basic, dir, `import os; print(os.environ["TMPDIR"])`, rw); got != filepath.Join(dir, ".outpost-tmp") {
			t.Errorf("%s: %s", rw, got)
		}
	}
}

func TestDeadTmpLinksAreRemoved(t *testing.T) {
	in, job := t.TempDir(), t.TempDir()
	os.Symlink(filepath.Join(job, "gone"), filepath.Join(in, shortTmpLinks+"1"))
	os.Symlink(job, filepath.Join(in, shortTmpLinks+"2"))
	os.WriteFile(filepath.Join(in, shortTmpLinks+"3"), nil, 0o600)
	os.Symlink("gone", filepath.Join(in, "other"))
	dropDeadLinks(in)
	left, _ := os.ReadDir(in)
	if len(left) != 3 || left[1].Name() != shortTmpLinks+"2" {
		t.Error(left)
	}
	p := &Policy{Tmp: job + strings.Repeat("/x", 20), Env: []string{"HOME=" + job + strings.Repeat("/x", 20)}}
	linkTmp(p, filepath.Join(in, "no such folder"))
	if p.TmpLink != "" {
		t.Error(p.TmpLink)
	}
}

func TestShortTmpEnv(t *testing.T) {
	p := Build(Input{Mode: Basic, Dir: "/data/work/ws1", CacheDir: "/data/cache", Argv: []string{"true"}})
	p.useTmp("/tmp")
	env := strings.Join(p.Env, "\n")
	for _, want := range []string{"TMPDIR=/tmp", "HOME=/data/work/ws1/.outpost-tmp", "-Djava.io.tmpdir=/tmp ", "-Duser.home=/data/work/ws1/.outpost-tmp"} {
		if !strings.Contains(env, want) {
			t.Errorf("no %s in\n%s", want, env)
		}
	}
	p = Build(Input{Mode: Basic, Dir: "/data/work/ws1", CacheDir: "/data/cache", Argv: []string{"true"}, Env: map[string]string{"TMPDIR": "/data/work/ws1/mine"}})
	p.useTmp("/tmp")
	if !strings.Contains(strings.Join(p.Env, "\n"), "TMPDIR=/data/work/ws1/mine") {
		t.Error("the job's own choice was replaced")
	}
}
