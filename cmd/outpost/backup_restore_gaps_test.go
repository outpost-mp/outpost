package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"outpost/internal/platform"
)

// A controller that runs from the folder would write its old state back over a restore, so the restore waits for
// nobody and refuses; once that controller has ended, its lock file alone is no obstacle.
func TestRestoreRefusesARunningController(t *testing.T) {
	t.Setenv("OUTPOST_BACKUP_PASSPHRASE", "12345678")
	c := updateController(t)
	os.WriteFile(filepath.Join(c.dataDir, "settings.json"), []byte(`{"restored":true}`), 0o600)
	b := filepath.Join(t.TempDir(), "b.opb")
	f, err := os.Create(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeBackup(f, c.dataDir, "12345678", false); err != nil {
		t.Fatal(err)
	}
	f.Close()

	dir := t.TempDir()
	lock := filepath.Join(dir, "controller.lock")
	free, err := platform.LockFile(lock, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := runRestore(b, dir, false, true, false); err == nil || !strings.Contains(err.Error(), "a controller is running on "+dir) {
		t.Errorf("restore under a running controller: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "settings.json")); err == nil {
		t.Error("the refused restore wrote something")
	}
	free()
	if err := runRestore(b, dir, false, true, false); err != nil {
		t.Fatalf("restore after that controller ended: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "settings.json")); string(got) != `{"restored":true}` {
		t.Errorf("settings after the restore: %s", got)
	}
	again, err := platform.LockFile(lock, 0)
	if err != nil {
		t.Fatalf("the restore kept the folder locked, so no controller could start: %v", err)
	}
	again()
}

// Only a scheduled backup's own part file goes, and only when nothing was written to it for a long time.
func TestOldBackupPartsAreRemoved(t *testing.T) {
	dir := t.TempDir()
	make := func(name string, age time.Duration) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		os.Chtimes(p, at, at)
		return p
	}
	old := make("outpost-backup-20261201-020000.opb.part", partLeftAfter+time.Hour)
	keep := []string{
		make("outpost-backup-20261202-020000.opb.part", partLeftAfter-time.Hour), // another controller may be writing it
		make("outpost-backup-20261201-020000.opb", 1000*time.Hour),
		make("mine.opb.part", 1000*time.Hour),
	}
	folder := filepath.Join(dir, "outpost-backup-20261203-020000.opb.part")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	long := time.Now().Add(-1000 * time.Hour)
	os.Chtimes(folder, long, long)
	keep = append(keep, folder)
	fresh, err := os.Create(filepath.Join(dir, "outpost-backup-20261225-020000.opb.part"))
	if err != nil {
		t.Fatal(err)
	}
	dropOldParts(dir, fresh)
	fresh.Close()
	if _, err := os.Stat(old); err == nil {
		t.Error("a part file nobody has touched for half a day stayed")
	}
	for _, p := range append(keep, fresh.Name()) {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was removed", filepath.Base(p))
		}
	}
	dropOldParts(dir, fresh) // closed: its time cannot be read, so nothing is judged
}
