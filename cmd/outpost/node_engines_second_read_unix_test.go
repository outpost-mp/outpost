//go:build !windows

package main

import (
	"os"
	"path/filepath"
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
	if res, _ := runGenJob(t, n, fluxSpec()); res.Status != "succeeded" {
		t.Errorf("the picture after it hung: %+v %v", res.Status, res.Error)
	}
	if !first.ended() {
		t.Error("the server that hangs still runs")
	}
}
