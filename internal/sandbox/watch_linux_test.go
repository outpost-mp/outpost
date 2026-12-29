//go:build linux

package sandbox

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// marked lists the running processes with mark in their command line.
func marked(mark string) (pids []int) {
	procs, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, p := range procs {
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), mark) && !strings.Contains(string(b), "sandbox-child") {
			n, _ := strconv.Atoi(strings.Split(p, "/")[2])
			pids = append(pids, n)
		}
	}
	return pids
}

// sleepMark is a sleep time no other test uses, so that marked finds this test's processes only.
func sleepMark(n int) string { return fmt.Sprintf("%d.%d", 300+n, os.Getpid()) }

// inEachSetup runs the test with the namespaces this machine allows, and as on one that blocks them.
func inEachSetup(t *testing.T, f func(t *testing.T)) {
	needLandlock(t)
	c := sandboxProbe()
	t.Run("as here", f)
	t.Run("no namespaces", func(t *testing.T) {
		c.Root, c.UserNetNS = false, false
		withCaps(t, c)
		f(t)
	})
}

// SB-4: a program started in a session of its own left the process group and outlived the job.
func TestNothingOutlivesTheCommand(t *testing.T) {
	inEachSetup(t, func(t *testing.T) {
		mark := sleepMark(1)
		start := time.Now()
		// A daemon, a daemon's child, and one that is orphaned twice over; all hold the command's output open.
		r, _ := runSandboxed(t, Basic, sh("setsid sleep "+mark+" & setsid sh -c 'sleep "+mark+" & sleep "+mark+"' & (setsid sh -c 'setsid sleep "+mark+" &' &); sleep 0.3; echo done; exit 7"))
		if r.err != nil || r.exit != 7 || r.stdout != "done\n" {
			t.Errorf("%+v", r)
		}
		if left := marked(mark); len(left) > 0 {
			t.Errorf("still running: %v", left)
			for _, p := range left {
				_ = syscall.Kill(p, syscall.SIGKILL)
			}
		}
		if d := time.Since(start); d > 4*time.Second {
			t.Errorf("took %s: the programs left behind held the output open", d)
		}
	})
}

// Cancelling reaches a program in a session of its own even when the command ignores SIGTERM.
func TestCancelEndsTheWholeTree(t *testing.T) {
	inEachSetup(t, func(t *testing.T) {
		mark := sleepMark(2)
		dir := t.TempDir()
		cmd := exec.Command("sh")
		cmd.Dir = dir
		setProcGroup(cmd)
		if err := Wrap(cmd, Build(Input{Mode: Basic, Dir: dir, CacheDir: t.TempDir(),
			Argv: []string{"sh", "-c", "trap '' TERM; setsid sleep " + mark + " & touch up; while :; do sleep 0.1; done"}})); err != nil {
			t.Fatal(err)
		}
		var se bytes.Buffer
		cmd.Stderr = &se
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer killProcGroup(cmd)
		for i := 0; ; i++ {
			if _, err := os.Stat(filepath.Join(dir, "up")); err == nil && len(marked(mark)) > 0 {
				break
			}
			if i > 1000 {
				t.Fatalf("the command did not start: %s", se.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
		start := time.Now()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		_ = cmd.Wait()
		if d := time.Since(start); d > watchGrace+2*time.Second {
			t.Errorf("took %s", d)
		}
		if left := marked(mark); len(left) > 0 {
			t.Errorf("still running: %v", left)
		}
	})
}

// A shell ends at the signal; the program it started gets the same time to finish as without the sandbox.
func TestCancelLetsTheChildFinish(t *testing.T) {
	inEachSetup(t, func(t *testing.T) {
		dir := t.TempDir()
		cmd := exec.Command("sh")
		cmd.Dir = dir
		setProcGroup(cmd)
		if err := Wrap(cmd, Build(Input{Mode: Basic, Dir: dir, CacheDir: t.TempDir(), Argv: []string{"sh", "-c",
			"sh -c 'trap \"sleep 0.5; touch saved; exit\" TERM; touch up; while :; do sleep 0.05; done' & wait"}})); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer killProcGroup(cmd)
		for i := 0; ; i++ {
			if _, err := os.Stat(filepath.Join(dir, "up")); err == nil {
				break
			}
			if i > 1000 {
				t.Fatal("the command did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
		start := time.Now()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		_ = cmd.Wait()
		if _, err := os.Stat(filepath.Join(dir, "saved")); err != nil {
			t.Error("the program was killed while it was saving")
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("took %s: it goes on as soon as nothing is left", d)
		}
	})
}

// SB-4: a command could stop the node, its model server or another job.
func TestCommandCannotSignalOutside(t *testing.T) {
	if sandboxProbe().ABI < 6 {
		t.Skip("needs Landlock ABI 6 (Linux 6.12)")
	}
	inEachSetup(t, func(t *testing.T) {
		victim := exec.Command("sleep", "300")
		if err := victim.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = victim.Process.Kill(); _ = victim.Wait() }()
		r, _ := runSandboxed(t, Basic, sh(fmt.Sprintf("kill -9 %d; kill -9 $PPID; sleep 300 & kill $! && wait $!; echo own $?", victim.Process.Pid)))
		if r.err != nil || r.stdout != "own 143\n" {
			t.Errorf("a command must be able to stop its own programs, and only those: %+v", r)
		}
		if err := victim.Process.Signal(syscall.Signal(0)); err != nil {
			t.Error("the program outside was stopped")
		}
		var ws syscall.WaitStatus
		if pid, _ := syscall.Wait4(victim.Process.Pid, &ws, syscall.WNOHANG, nil); pid != 0 {
			t.Errorf("the program outside was stopped: %v", ws)
		}
	})
}

// A script may stop its helpers with "kill 0" and go on; where Landlock does not keep signals in, that
// must not reach the watcher.
func TestCommandMaySignalItsOwnGroup(t *testing.T) {
	c := sandboxProbe()
	c.ABI, c.Root = 0, false
	withCaps(t, c)
	r, _ := runSandboxed(t, Basic, sh("trap 'echo got it' TERM; sleep 60 & sleep 0.3; kill 0; wait; sleep 4; echo finished; exit 3"))
	if r.err != nil || r.exit != 3 || !strings.HasSuffix(r.stdout, "finished\n") {
		t.Errorf("%+v", r)
	}
}

// The node reads "ended by a signal" from the missing exit code.
func TestWatcherPassesOnHowTheCommandEnded(t *testing.T) {
	needLandlock(t)
	for script, want := range map[string]int{"exit 0": 0, "exit 143": 143, "kill -9 $$": -1, "kill -TERM $$": -1} {
		if r, _ := runSandboxed(t, Basic, sh(script)); r.err != nil || r.exit != want {
			t.Errorf("%s: %+v, want %d", script, r, want)
		}
	}
}

// A test program that crashed, or that the kernel ended for want of memory, came back as "exit code -1" and nothing else.
func TestWatcherNamesTheSignal(t *testing.T) {
	needLandlock(t)
	for script, want := range map[string]string{"kill -SEGV $$": "segmentation fault", "kill -KILL $$": "memory"} {
		if r, _ := runSandboxed(t, Basic, sh(script)); r.err != nil || !strings.Contains(r.stderr, want) {
			t.Errorf("%s: %+v, want %q on stderr", script, r, want)
		}
	}
}

// SB-10: without a /dev/shm of its own, what a command leaves in shared memory goes when it ends.
func TestSharedMemoryIsCleaned(t *testing.T) {
	real, link := t.TempDir(), filepath.Join(t.TempDir(), "shm")
	if err := os.Symlink(real, link); err != nil { // as /dev/shm is on some machines
		t.Fatal(err)
	}
	k := &shmKeeper{dir: link}
	put := func(name string) string {
		p := filepath.Join(k.dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, bytes.Repeat([]byte("x"), 4096), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	there := func(name string) bool { _, err := os.Lstat(filepath.Join(k.dir, name)); return err == nil }
	want := func(when string, names map[string]bool) {
		t.Helper()
		for n, w := range names {
			if there(n) != w {
				t.Errorf("%s: %s there %v, want %v", when, n, !w, w)
			}
		}
	}

	put("before")
	put("psm_before")
	k.begin()
	put("psm_left")
	put("ob12/sock")
	put("someone's file")
	put("obsidian")
	own := fmt.Sprintf("joblib_memmapping_folder_%d_ab", os.Getpid()) // of a program that still runs, so not a job's
	put(own + "/a.pkl")
	put("torch_999999999_1")
	late := exec.Command("sleep", "60") // started after the job began: could be a number the job had
	if err := late.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { late.Process.Kill(); late.Wait() }()
	lateName := fmt.Sprintf("torch_%d_1", late.Process.Pid)
	put(lateName)
	os.Symlink(k.dir+"/before", filepath.Join(k.dir, "torch_link"))
	open, err := os.Open(put("psm_open"))
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	m, err := os.Open(put("torch_mapped/seg"))
	if err != nil {
		t.Fatal(err)
	}
	mem, err := syscall.Mmap(int(m.Fd()), 0, 4096, syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Munmap(mem)
	m.Close()
	k.begin() // a second command
	k.end()
	want("one still runs", map[string]bool{"psm_left": true})
	k.end()
	want("none runs", map[string]bool{"before": true, "psm_before": true, "psm_left": false, "ob12": false, "torch_link": false,
		own: true, "torch_999999999_1": false, lateName: false,
		"psm_open": true, "torch_mapped": true, "someone's file": true, "obsidian": true})
}

func TestTerminalsAreNotShared(t *testing.T) {
	needLandlock(t)
	c := sandboxProbe()
	c.Root = false
	withCaps(t, c)
	r, _ := runSandboxed(t, Basic, sh("ls /dev/pts"))
	if r.err != nil || r.exit == 0 {
		t.Errorf("the account's terminals can be opened: %+v", r)
	}
}
