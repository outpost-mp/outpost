package main

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

// A crash report that cannot be put aside is added to, never emptied, and the time a report counts is kept to the point.
func TestACrashReportThatCannotBeNamedIsKept(t *testing.T) {
	t.Cleanup(func() {
		crashMu.Lock()
		if crashFile != nil {
			_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
			crashFile.Close()
			crashFile = nil
		}
		crashMu.Unlock()
		debug.SetTraceback("single")
		crashCareful.Store(false)
		crashRepeat.Store(false)
	})
	dir, now := t.TempDir(), time.Now().Truncate(time.Second)
	open := filepath.Join(dir, crashOpenName)
	if err := os.WriteFile(open, []byte("panic: the only copy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(open, now, now); err != nil {
		t.Fatal(err)
	}
	inWay := filepath.Join(dir, "crash-"+now.Format("20060102-150405")+".txt")
	if err := os.MkdirAll(filepath.Join(inWay, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	startCrashReports(dir, now, true)
	crashMu.Lock()
	if crashFile == nil {
		t.Fatal("no report is open for this run")
	}
	_, err := crashFile.WriteString("panic: the next one\n")
	crashMu.Unlock()
	if b, _ := os.ReadFile(open); err != nil || string(b) != "panic: the only copy\npanic: the next one\n" {
		t.Errorf("%v: the report holds %q", err, b)
	}
	os.RemoveAll(inWay)
	// Two crashes: the first one just an hour ago, or a moment less. The second one ended the run before this start.
	for ago, want := range map[time.Duration]bool{crashRepeatWindow: false, crashRepeatWindow - time.Second: true} {
		dir := t.TempDir()
		for i, d := range []time.Duration{ago, time.Minute} {
			f := filepath.Join(dir, []string{"crash-20260101-000000.txt", crashOpenName}[i])
			if err := os.WriteFile(f, []byte("panic: x"), 0o600); err != nil {
				t.Fatal(err)
			}
			_ = os.Chtimes(f, now.Add(-d), now.Add(-d))
		}
		startCrashReports(dir, now, true)
		if crashRepeat.Load() != want || crashCareful.Load() {
			t.Errorf("one %s ago: tasks wait %v, want %v", ago, crashRepeat.Load(), want)
		}
		// That run ended well: a restart or an update within the hour is no third crash.
		startCrashReports(dir, now, true)
		if crashRepeat.Load() {
			t.Error("tasks wait for Resume after a normal restart")
		}
	}
	// A folder that takes no file: the controller starts all the same.
	startCrashReports(filepath.Join(dir, "missing"), now, true)
	crashMu.Lock()
	if crashFile != nil {
		t.Error("a report is open in a folder that is not there")
	}
	crashMu.Unlock()
}

// What a person reads of a fault that passed a clean-up step is the fault, and the stack is the first one.
func TestAFaultThatPassedACleanUpKeepsItsStack(t *testing.T) {
	f := &crashFault{p: "index out of range", stack: []byte("first stack")}
	if crashMsg(f) != "index out of range" || string(crashStack(f)) != "first stack" || !strings.Contains(f.Error(), "first stack") {
		t.Errorf("%q, %q", crashMsg(f), crashStack(f))
	}
	if crashMsg("x") != "x" || !strings.Contains(string(crashStack("x")), "crashStack") {
		t.Error("a plain fault lost its text or its stack")
	}
}
