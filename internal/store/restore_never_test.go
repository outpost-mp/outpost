package store

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// What a backup never holds is not taken from one either: a file made by hand to look like a backup must
// not be able to put programs or keys where the controller starts or uses them.
func TestRestoreLeavesOutWhatABackupNeverHolds(t *testing.T) {
	src := t.TempDir()
	for _, f := range []string{"settings.json", "agent/outpost-linux-amd64", "Agent/other", "agent./dot", "agent /blank", "local-node/config.json", "git-keys/k", "chats/c1.json"} {
		os.MkdirAll(filepath.Dir(filepath.Join(src, f)), 0o700)
		if err := os.WriteFile(filepath.Join(src, f), []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	never := backupNever
	backupNever = nil // as a file made by hand would be
	var buf bytes.Buffer
	err := WriteBackup(&buf, src, "pass", false)
	backupNever = never
	if err != nil {
		t.Fatal(err)
	}
	for _, staged := range []bool{false, true} {
		dst := t.TempDir()
		var n int
		if staged {
			n, _, err = RestoreStagedChecked(bytes.NewReader(buf.Bytes()), dst, "pass", nil)
		} else {
			n, err = RestoreBackup(bytes.NewReader(buf.Bytes()), dst, "pass")
		}
		if err != nil || n != 2 {
			t.Fatalf("staged %v: restored %d files, %v", staged, n, err)
		}
		for _, gone := range []string{"agent", "Agent", "agent.", "agent ", "local-node", "git-keys"} {
			if _, err := os.Lstat(filepath.Join(dst, gone)); err == nil {
				t.Errorf("staged %v: %s was restored", staged, gone)
			}
		}
		for _, there := range []string{"settings.json", "chats/c1.json"} {
			if _, err := os.Stat(filepath.Join(dst, there)); err != nil {
				t.Errorf("staged %v: %v", staged, err)
			}
		}
	}
}
