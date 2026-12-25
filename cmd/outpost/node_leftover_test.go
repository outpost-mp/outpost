package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Faults that reviews of the node had written down and left (docs/roadmap, "Found and left").

// A picture server that never answers is stopped when its time is up.
func TestPictureServerThatNeverAnswersIsStopped(t *testing.T) {
	old := sdReadyLimit
	sdReadyLimit = 1500 * time.Millisecond
	t.Cleanup(func() { sdReadyLimit = old })
	n := sdTestNode(t, "b1")
	dir := filepath.Join(n.sdDir(), "b1-linux-x64-cpu")
	os.Remove(filepath.Join(dir, "sd-server"))
	pidFile := filepath.Join(dir, "pid")
	writeAt(t, filepath.Join(dir, "sd-server"), "#!/bin/sh\ncase \"$*\" in *--listen-port*) ;; *) exit 0;; esac\necho $$ > '"+pidFile+"'\nexec sleep 60\n")
	if err := os.Chmod(filepath.Join(dir, "sd-server"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, _ := runGenJob(t, n, fluxSpec())
	if res.Status != "failed" || res.Error == nil || !strings.Contains(res.Error.Message, "timed out waiting") {
		t.Fatalf("%+v %v", res, res.Error)
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Fatal("the picture server was never started")
	}
	if n.sd.running() {
		t.Error("the picture server is left running")
	}
}
