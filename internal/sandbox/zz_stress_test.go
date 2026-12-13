//go:build linux

package sandbox

// TEMPORARY: hunts the CI hang on the runner itself. Removed before merge.

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestZZStressHang(t *testing.T) {
	mins, _ := strconv.Atoi(os.Getenv("SB_STRESS_MIN"))
	if mins == 0 {
		mins = 7
	}
	needLandlock(t)
	sandboxedRunLimit = 40 * time.Second
	fromGoroutine = true
	dumpExtra = func(td string) string {
		out := ""
		for _, f := range []string{"stack", "syscall", "status"} {
			b, _ := exec.Command("sudo", "-n", "cat", td+"/"+f).CombinedOutput()
			out += fmt.Sprintf("      [sudo %s]\n%s\n", f, b)
		}
		return out
	}
	t.Logf("caps %+v uid %d", sandboxProbe(), os.Getuid())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	script := fmt.Sprintf("exec 3<>/dev/tcp/127.0.0.1/%d && echo connected", ln.Addr().(*net.TCPAddr).Port)
	cases := []struct{ mode, net string }{{Basic, ""}, {Basic, "deny"}, {Strict, ""}, {Strict, "allow"}}
	var counts [4]atomic.Int64
	var slow atomic.Int64
	end := time.Now().Add(time.Duration(mins) * time.Minute)
	var wg sync.WaitGroup
	for w := 0; w < 12; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := w; time.Now().Before(end) && !t.Failed(); i++ {
				c := cases[i%4]
				st := time.Now()
				r, _ := runSandboxedE(t, c.mode, ExecSpec{Argv: []string{"bash", "-c", script}, Network: c.net})
				if d := time.Since(st); d > 15*time.Second {
					slow.Add(1)
					t.Logf("slow run %s/%s: %v %+v", c.mode, c.net, d, r)
				}
				counts[i%4].Add(1)
			}
		}(w)
	}
	wg.Wait()
	t.Logf("runs per case: %d %d %d %d, slow %d", counts[0].Load(), counts[1].Load(), counts[2].Load(), counts[3].Load(), slow.Load())
}
