//go:build windows

package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// A node that is ended outright takes its servers with it: they are in a job object that only the node holds.
func TestKilledNodeTakesItsServers(t *testing.T) {
	if os.Getenv("OUTPOST_TEST_NODE_KILLED") != "" { // the node
		cmd := exec.Command("ping", "-n", "300", "127.0.0.1")
		cmd.Stderr = os.Stderr // the server holds this pipe for as long as it runs
		if _, err := (&Node{}).startChild(cmd, llamaStop); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(os.Stderr, "ready")
		time.Sleep(time.Minute)
		os.Exit(1)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestKilledNodeTakesItsServers$")
	cmd.Env = append(os.Environ(), "OUTPOST_TEST_NODE_KILLED=1")
	cmd.Stderr = w
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	out := bufio.NewReader(r)
	for {
		line, err := out.ReadString('\n')
		if err != nil {
			t.Fatalf("the node did not come up: %v", err)
		}
		if strings.Contains(line, "not tied") {
			t.Fatal(line)
		}
		if strings.TrimSpace(line) == "ready" {
			break
		}
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	gone := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, out); close(gone) }()
	select {
	case <-gone:
	case <-time.After(testPatience):
		t.Fatal("the server outlived its node")
	}
}
