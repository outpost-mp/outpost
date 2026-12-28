package store

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// What a backup never holds is not taken from one either: a file made by hand to look like a backup must
// not be able to put programs or keys where the controller starts or uses them.
func TestRestoreLeavesOutWhatABackupNeverHolds(t *testing.T) {
	files := []string{"settings.json", "agent/outpost-linux-amd64", "Agent/other", "agent./dot", "agent /blank", "local-node/config.json", "git-keys/k", "chats/c1.json"}
	if runtime.GOOS == "windows" { // other spellings of the same folders
		files = append(files, "agent::$INDEX_ALLOCATION/x", "agent:$I30:$INDEX_ALLOCATION/x", "LOCAL-~1/x")
	}
	var hdr []*tar.Header
	for _, f := range files { // made by hand: Windows cannot have all of these names in a folder
		hdr = append(hdr, &tar.Header{Name: f, Typeflag: tar.TypeReg})
	}
	b := sealArchive(t, hdr, "x")
	for _, staged := range []bool{false, true} {
		dst := t.TempDir()
		var n int
		var err error
		if staged {
			n, _, err = RestoreStagedChecked(bytes.NewReader(b), dst, gapPass, nil)
		} else {
			n, err = RestoreBackup(bytes.NewReader(b), dst, gapPass)
		}
		if err != nil || n != 2 {
			t.Fatalf("staged %v: restored %d files, %v", staged, n, err)
		}
		for _, gone := range []string{"LOCAL-~1", "agent", "Agent", "agent.", "agent ", "local-node", "git-keys"} {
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
