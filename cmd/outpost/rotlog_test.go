package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// When the log cannot be moved, the older log must not be thrown away for it.
func TestRotatingFileKeepsTheOldLogWhenItCannotMove(t *testing.T) {
	unixOnly(t) // removes a file that is open
	p := filepath.Join(t.TempDir(), "node.log")
	r, err := openRotating(p, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.Write([]byte(strings.Repeat("a", 90)))
	os.WriteFile(p+".old", []byte("yesterday"), 0o600)
	os.Remove(p) // nothing to rename, as when Windows refuses it
	if _, err := r.Write([]byte(strings.Repeat("b", 90))); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p + ".old"); string(b) != "yesterday" {
		t.Errorf("the old log is now %q", b)
	}
}

func TestCopyLogAside(t *testing.T) {
	p := filepath.Join(t.TempDir(), "node.log")
	os.WriteFile(p, []byte("today"), 0o600)
	os.WriteFile(p+".old", []byte("yesterday"), 0o600)
	other, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0o600) // the launcher from before this
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := copyLogAside(p); err != nil {
		t.Fatal(err)
	}
	other.WriteString("later")
	now, _ := os.ReadFile(p)
	old, _ := os.ReadFile(p + ".old")
	if string(now) != "later" || string(old) != "today" || fileExists(p+".old.tmp") {
		t.Errorf("log %q, old %q", now, old)
	}
}

func TestLauncherLetsGoOfTheLog(t *testing.T) {
	was := log.Writer()
	defer func() { log.SetOutput(was); envLog = nil }()
	p := filepath.Join(t.TempDir(), "node.log")
	t.Setenv("OUTPOST_LOG_FILE", p)
	logToFileFromEnv()
	log.Print("one")
	f := envLog.f
	releaseEnvLog()
	if f.Close() == nil {
		t.Error("the launcher still had the log open")
	}
	log.Print("two")
	releaseEnvLog() // twice is harmless
	log.Print("three")
	b, _ := os.ReadFile(p)
	for _, want := range []string{"one\n", "two\n", "three\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %q in %q", want, b)
		}
	}
	// A log that goes somewhere else is not touched.
	log.SetOutput(was)
	releaseEnvLog()
	if log.Writer() != was {
		t.Error("the log was pointed elsewhere")
	}
}
