package platform

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestLockFileIsExclusiveAndLetsGo(t *testing.T) {
	p := filepath.Join(t.TempDir(), "controller.lock")
	release, err := LockFile(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := LockFile(p, 300*time.Millisecond); !errors.Is(err, ErrLocked) {
		t.Fatalf("a second lock: %v", err)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 5*time.Second {
		t.Errorf("it gave up after %s, not after the wait", d)
	}
	// A restart: the new program starts while the old one is still ending, and waits for it.
	go func() {
		time.Sleep(200 * time.Millisecond)
		release()
	}()
	again, err := LockFile(p, 20*time.Second)
	if err != nil {
		t.Fatalf("after the first one let go: %v", err)
	}
	again()
	// The file stays, and that blocks nobody.
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
	last, err := LockFile(p, 0)
	if err != nil {
		t.Fatalf("with the file left there: %v", err)
	}
	last()
	// A folder that is not there is not "held by another process".
	if _, err := LockFile(filepath.Join(t.TempDir(), "missing", "x.lock"), 0); err == nil || errors.Is(err, ErrLocked) {
		t.Errorf("a folder that is not there: %v", err)
	}
}

// A process that is killed, with no chance to clean up, leaves no lock behind. The test starts itself again as the
// process that holds the lock.
func TestLockFileGoesWithAKilledProcess(t *testing.T) {
	if p := os.Getenv("OUTPOST_TEST_HOLD_LOCK"); p != "" {
		release, err := LockFile(p, 0)
		if err != nil {
			os.Stdout.WriteString("failed: " + err.Error() + "\n")
			os.Exit(1)
		}
		os.Stdout.WriteString("locked\n")
		time.Sleep(time.Minute)
		runtime.KeepAlive(release) // the open file must not be collected, and the lock with it, while the test looks
		os.Exit(0)
	}
	p := filepath.Join(t.TempDir(), "controller.lock")
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockFileGoesWithAKilledProcess$")
	cmd.Env = append(os.Environ(), "OUTPOST_TEST_HOLD_LOCK="+p)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	killed := false
	defer func() {
		if !killed {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	line, _ := bufio.NewReader(out).ReadString('\n')
	if line != "locked\n" {
		t.Fatalf("the other process said %q", line)
	}
	if _, err := LockFile(p, 0); !errors.Is(err, ErrLocked) {
		t.Fatalf("while the other process runs: %v", err)
	}
	if err := cmd.Process.Kill(); err != nil { // SIGKILL on Unix
		t.Fatal(err)
	}
	cmd.Wait()
	killed = true
	release, err := LockFile(p, 5*time.Second)
	if err != nil {
		t.Fatalf("after the other process was killed: %v", err)
	}
	release()
}
