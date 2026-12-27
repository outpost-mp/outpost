//go:build !windows

package platform

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestProcessBirth(t *testing.T) {
	me := ProcessBirth(os.Getpid())
	if me == "" || me != ProcessBirth(os.Getpid()) {
		t.Fatalf("this program's birth: %q, then %q", me, ProcessBirth(os.Getpid()))
	}
	time.Sleep(50 * time.Millisecond)                         // two programs started in the same clock tick (10 ms) have the same birth, and different numbers
	cmd := exec.Command("sh", "-c", "read x; exec sleep 300") // it becomes another program when told to
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	born := ProcessBirth(cmd.Process.Pid)
	if born == "" || born == me {
		t.Errorf("a new program's birth is %q, this one's %q", born, me)
	}
	_, _ = in.Write([]byte("go\n"))
	time.Sleep(200 * time.Millisecond)
	if b := ProcessBirth(cmd.Process.Pid); b != born {
		t.Errorf("born %q, and %q after exec", born, b)
	}
	_ = cmd.Process.Kill()
	for end := time.Now().Add(10 * time.Second); ProcessBirth(cmd.Process.Pid) != ""; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a killed program that nobody waited for yet counts as running")
		}
	}
	_ = cmd.Wait()
	if b := ProcessBirth(cmd.Process.Pid); b != "" {
		t.Errorf("a program that is gone has birth %q", b)
	}
}
