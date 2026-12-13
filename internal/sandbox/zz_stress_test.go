//go:build linux

package sandbox

// TEMPORARY: hunts the CI hang on the runner itself. Removed before merge.

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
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
	os.Setenv("SB_OLD_PROBE", "1")
	defer os.Unsetenv("SB_OLD_PROBE")
	osr, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	aa, _ := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns")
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
	var slow, bad atomic.Int64
	end := time.Now().Add(time.Duration(mins) * time.Minute)
	var wg sync.WaitGroup
	for w := 0; w < 24; w++ {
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
				want := c.net != "deny" && (c.mode == Basic || c.net == "allow")
				if got := r.exit == 0 && strings.Contains(r.stdout, "connected"); got != want || r.err != nil {
					if bad.Add(1) < 5 {
						t.Logf("unexpected %s/%s: %+v", c.mode, c.net, r)
					}
				}
			}
		}(w)
	}
	wg.Wait()
	t.Errorf("TEMP report: kernel %s apparmor_userns %s caps %+v uid %d", osr, aa, sandboxProbe(), os.Getuid())
	t.Logf("runs per case: %d %d %d %d, slow %d bad %d", counts[0].Load(), counts[1].Load(), counts[2].Load(), counts[3].Load(), slow.Load(), bad.Load())
}
