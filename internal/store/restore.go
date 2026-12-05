package store

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// RestoreStaged unpacks a backup next to dir first and only touches dir once the whole archive has been read
// cleanly, so a damaged or wrong-passphrase backup leaves dir exactly as it was. Then, for every item the backup
// holds, and every other item a backup would hold (state the backup does not know about: files deleted since
// the backup), the existing copy is moved to dir/.before-restore-<time>/ (nothing is deleted) and the restored
// one is moved in. Caches a normal backup leaves out (models, runtime, releases, agent...) stay in place; the
// restored model records are merged into models/ one by one. It returns how many files were restored and where
// the old copies went ("" when there was nothing to move aside).
func RestoreStaged(r io.Reader, dir, pass string) (int, string, error) {
	stamp := time.Now().Format("20060102-150405")
	stage := filepath.Join(dir, ".restore-"+stamp)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return 0, "", err
	}
	defer os.RemoveAll(stage)
	n, err := RestoreBackup(r, stage, pass)
	if err != nil {
		return 0, "", err
	}
	aside := filepath.Join(dir, ".before-restore-"+stamp)
	moved := false
	move := func(from, toName string) error {
		if _, err := os.Lstat(from); err != nil {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(aside, toName)), 0o700); err != nil {
			return err
		}
		moved = true
		return os.Rename(from, filepath.Join(aside, toName))
	}
	restored := map[string]bool{}
	ents, _ := os.ReadDir(stage)
	for _, e := range ents {
		restored[e.Name()] = true
	}
	// State the backup does not hold.
	if cur, err := backupItems(dir, false); err == nil {
		for _, name := range cur {
			if !restored[name] {
				if err := move(filepath.Join(dir, name), name); err != nil {
					return n, "", fmt.Errorf("moving %s aside: %w", name, err)
				}
			}
		}
	}
	cache := map[string]bool{}
	for _, c := range backupBigDirs {
		cache[c] = true
	}
	for _, e := range ents {
		dst := filepath.Join(dir, e.Name())
		src := filepath.Join(stage, e.Name())
		if cache[e.Name()] && e.IsDir() {
			// Merge: a model's record replaces the one on disk, its big files stay.
			subs, _ := os.ReadDir(src)
			for _, sub := range subs {
				if err := move(filepath.Join(dst, sub.Name(), "model.json"), filepath.Join(e.Name(), sub.Name(), "model.json")); err != nil {
					return n, "", err
				}
				_ = os.MkdirAll(filepath.Join(dst, sub.Name()), 0o700)
				if err := mergeInto(filepath.Join(src, sub.Name()), filepath.Join(dst, sub.Name())); err != nil {
					return n, "", err
				}
			}
			continue
		}
		if err := move(dst, e.Name()); err != nil {
			return n, "", fmt.Errorf("moving %s aside: %w", e.Name(), err)
		}
		if err := os.Rename(src, dst); err != nil {
			return n, "", fmt.Errorf("putting %s in place: %w", e.Name(), err)
		}
	}
	if !moved {
		aside = ""
	}
	return n, aside, nil
}

func mergeInto(src, dst string) error {
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if err := os.Rename(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}
