//go:build !windows

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A picture server that answered once and then hangs is replaced by the next picture. It was left running, and every
// further try waited 30 seconds for it and failed.
func TestHungPictureServerIsReplaced(t *testing.T) {
	old := sdAnswerLimit
	sdAnswerLimit = time.Second
	t.Cleanup(func() { sdAnswerLimit = old })
	n := sdTestNode(t, "b1")
	if res, _ := runGenJob(t, n, fluxSpec()); res.Status != "succeeded" {
		t.Fatalf("the first picture: %+v", res)
	}
	n.sd.mu.Lock()
	first := n.sd.srv
	n.sd.mu.Unlock()
	if err := first.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 500 * time.Millisecond}
	waitFor(t, func() bool { // the signal takes a moment: a server that still answers one question is not replaced
		if runtime.GOOS == "linux" { // a slow answer on a busy machine looks like none, so ask the kernel
			return allThreadsStopped(first.cmd.Process.Pid)
		}
		resp, err := client.Get(n.sd.baseURL())
		if err == nil {
			resp.Body.Close()
		}
		return err != nil
	})
	if res, _ := runGenJob(t, n, fluxSpec()); res.Status != "succeeded" {
		t.Errorf("the picture after it hung: %+v %v", res.Status, res.Error)
	}
	if !first.ended() {
		t.Error("the server that hangs still runs")
	}
}

// allThreadsStopped says that Linux has stopped every thread of a process (state T in its stat file).
func allThreadsStopped(pid int) bool {
	stats, _ := filepath.Glob("/proc/" + strconv.Itoa(pid) + "/task/*/stat")
	for _, p := range stats {
		b, err := os.ReadFile(p)
		if _, state, ok := strings.Cut(string(b), ") "); err != nil || !ok || !strings.HasPrefix(state, "T") {
			return false
		}
	}
	return len(stats) > 0
}

// An update replaces this process and leaves what it started: uv would go on downloading for hours into a folder that the new
// process has just cleared up.
func TestVLLMInstallEndsWithTheProcess(t *testing.T) {
	n := vllmNode(t)
	out := filepath.Join(t.TempDir(), "uv.log")
	t.Setenv("FAKE_UV_OUT", out)
	t.Setenv("FAKE_UV_HANG", out+".pid")
	ended := make(chan error, 1)
	go func() { ended <- n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}) }()
	pid := 0
	waitFor(t, func() bool {
		b, _ := os.ReadFile(out + ".pid")
		pid, _ = strconv.Atoi(string(b))
		return pid > 0
	})
	n.stopServers(false)
	if syscall.Kill(pid, 0) == nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Error("uv lives on")
	}
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "restart") {
			t.Errorf("the install ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the install goes on")
	}
}
