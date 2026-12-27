package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeSystemctl puts a systemctl on PATH that says the controller service runs, writes down what it is asked, and runs
// onStop (shell) when the service is stopped or restarted.
func fakeSystemctl(t *testing.T, onStop string) (asked func() string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the controller is a service on Linux only")
	}
	dir := t.TempDir()
	logf := filepath.Join(dir, "asked")
	script := "#!/bin/sh\necho \"$*\" >> '" + logf + "'\ncase \"$1\" in stop|restart) " + onStop + " ;; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return func() string { b, _ := os.ReadFile(logf); return string(b) }
}

// `install controller --restore FILE --force` stops the running controller first. A wrong passphrase or a damaged
// backup changes nothing, so the controller must run again afterwards.
func TestFailedRestoreStartsTheControllerAgain(t *testing.T) {
	asked := fakeSystemctl(t, ":")
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "settings.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "b.opb")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeBackup(f, src, "the right one", false); err != nil {
		t.Fatal(err)
	}
	f.Close()
	t.Setenv("OUTPOST_BACKUP_PASSPHRASE", "the wrong one")
	for _, noService := range []bool{false, true} {
		before := len(asked())
		if err := runRestore(file, src, true, noService, false); err == nil {
			t.Fatal("restored with the wrong passphrase")
		}
		if got := asked()[before:]; !strings.Contains(got, "stop outpost-controller\nstart outpost-controller") {
			t.Errorf("--no-service=%v: the controller was stopped and stays so; systemctl was asked:\n%s", noService, got)
		}
	}
}
