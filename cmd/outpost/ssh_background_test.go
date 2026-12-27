package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func sshShortDrain(t *testing.T, quiet, most time.Duration) {
	q, m := sshDrainQuiet, sshDrainMax
	sshDrainQuiet, sshDrainMax = quiet, most
	t.Cleanup(func() { sshDrainQuiet, sshDrainMax = q, m })
}

// A command that starts a program and leaves it running has finished when the server says how it ended, not when
// that program lets go of the output.
func TestSSHCommandLeavesProgramRunning(t *testing.T) {
	c, srv, do := sshFixture(t)
	id := sshAddTrusted(t, srv, do, "nas")
	sshShortDrain(t, 300*time.Millisecond, 1500*time.Millisecond)
	run := func(cmd string) (*sshResult, time.Duration) {
		t.Helper()
		start := time.Now()
		res, err := c.sshRun(context.Background(), c.sshByID(id), cmd, 20*time.Second)
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		return res, time.Since(start)
	}
	if res, took := run("bg"); res.TimedOut || res.ExitCode != 0 || !res.Background || res.Stdout != "started\n" || took > 10*time.Second {
		t.Fatalf("a quiet program: %+v after %v", res, took)
	}
	if res, _ := run("bg fail"); res.TimedOut || res.ExitCode != 3 || !res.Background {
		t.Fatalf("its own exit code: %+v", res)
	}
	// One that prints all the time does not hold the call either.
	if res, took := run("bg prints on"); res.TimedOut || res.ExitCode != 0 || !res.Background || !strings.HasPrefix(res.Stdout, "started\ntick 0\n") || took > 10*time.Second {
		t.Fatalf("a program that prints on: %+v after %v", res, took)
	}
	sshShortDrain(t, time.Second, 20*time.Second)
	// Output that is still on its way when the exit code comes is waited for, and nothing is said to run on.
	if res, _ := run("bg late output"); res.Background || res.ExitCode != 0 || !strings.HasSuffix(res.Stdout, "part 7\n") {
		t.Fatalf("late output: %+v", res)
	}
	if res, _ := run("echo hi"); res.Background || res.ExitCode != 0 || res.Stdout != "ran: echo hi\n" {
		t.Fatalf("a plain command: %+v", res)
	}
	if res, _ := run("killed"); res.Background || res.ExitCode != -1 || res.TimedOut {
		t.Fatalf("a killed command: %+v", res)
	}
	if res, _ := run("dropped"); res.Background || res.ExitCode != -1 || res.TimedOut || res.Stdout != "half\n" || res.Stderr == "" {
		t.Fatalf("no exit code: %+v", res)
	}
	if len(c.sshs.sem) != 0 {
		t.Fatalf("%d slots still held", len(c.sshs.sem))
	}
}

// The command had finished when the request ended or the time limit came: that is its result, not "stopped".
func TestSSHFinishedCommandIsNotStopped(t *testing.T) {
	c, srv, do := sshFixture(t)
	id := sshAddTrusted(t, srv, do, "nas")
	sshShortDrain(t, 1500*time.Millisecond, 5*time.Second)
	res, err := c.sshRun(context.Background(), c.sshByID(id), "bg", time.Second)
	if err != nil || res.TimedOut || res.ExitCode != 0 || !res.Background {
		t.Fatalf("time limit after the end: %+v %v", res, err)
	}
	sshShortDrain(t, time.Minute, time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	res, err = c.sshRun(ctx, c.sshByID(id), "bg", time.Minute)
	if err != nil || res.ExitCode != 0 || !res.Background || time.Since(start) > 20*time.Second {
		t.Fatalf("request ended after the command: %+v %v after %v", res, err, time.Since(start))
	}
	sshShortDrain(t, 100*time.Millisecond, time.Second)
	if code, v := do("POST", "/api/ssh-servers/nas/run", `{"command":"bg"}`); code != 200 || v["background"] != true {
		t.Fatalf("run route: %d %v", code, v)
	}
	if log, _ := os.ReadFile(c.dataDir + "/audit.log"); !strings.Contains(string(log), "exit 0, something it started runs on") {
		t.Fatalf("audit log:\n%s", log)
	}
}
