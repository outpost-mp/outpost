package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// RestoreStagedChecked unpacks a backup next to dir first and only touches dir once the whole archive has been read
// cleanly, so a damaged or wrong-passphrase backup leaves dir exactly as it was. Then, for every item the backup
// holds, and every other item a backup would hold (state the backup does not know about: files deleted since
// the backup), the existing copy is moved to dir/.before-restore-<time>/ (nothing is deleted) and the restored
// one is moved in. Caches a normal backup leaves out (models, runtime, releases, agent...) stay in place; the
// restored model records are merged into models/ one by one. It returns how many files were restored and where
// the old copies went ("" when there was nothing to move aside). check, when set, runs on the unpacked backup
// before anything in dir is touched; an error from it stops the restore and leaves dir exactly as it was.
func RestoreStagedChecked(r io.Reader, dir, pass string, check func(stage string) error) (int, string, error) {
	return restoreStaged(r, dir, pass, check, false)
}

// RestoreStagedPartial does the same with a damaged backup, for as many files as can be read. The error is then a
// *DamagedBackup, with everything before the damage in place.
func RestoreStagedPartial(r io.Reader, dir, pass string, check func(stage string) error) (int, string, error) {
	return restoreStaged(r, dir, pass, check, true)
}

func restoreStaged(r io.Reader, dir, pass string, check func(stage string) error, partial bool) (int, string, error) {
	stamp := time.Now().Format("20060102-150405")
	stage := filepath.Join(dir, ".restore-"+stamp)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return 0, "", err
	}
	defer os.RemoveAll(stage)
	n, err := RestoreBackup(r, stage, pass)
	var damaged *DamagedBackup
	if err != nil && (!partial || n == 0 || !errors.As(err, &damaged)) {
		return 0, "", err
	}
	if check != nil {
		if err := check(stage); err != nil {
			return 0, "", err
		}
	}
	// On the disk before the old state is moved away: a power cut right after a restore must not leave empty files.
	if err := SyncTree(stage); err != nil {
		return 0, "", err
	}
	defer SyncDir(dir)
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
	kept := func() string { // on an error too, so the caller can say where the old copies went
		if moved {
			return aside
		}
		return ""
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
					return n, kept(), fmt.Errorf("moving %s aside: %w", name, err)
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
			// Merge: a restored file replaces the one on disk (a model's record is moved aside first, like other
			// state), and everything else in the cache stays. A full backup holds whole trees here (model files,
			// llama.cpp builds, release binaries), so the merge walks them; a normal one only holds model records.
			if err := os.MkdirAll(dst, 0o700); err != nil {
				return n, kept(), err
			}
			if err := mergeInto(src, dst, e.Name(), move); err != nil {
				return n, kept(), fmt.Errorf("putting %s in place: %w", e.Name(), err)
			}
			continue
		}
		if err := move(dst, e.Name()); err != nil {
			return n, kept(), fmt.Errorf("moving %s aside: %w", e.Name(), err)
		}
		if err := os.Rename(src, dst); err != nil {
			return n, kept(), fmt.Errorf("putting %s in place: %w", e.Name(), err)
		}
	}
	if damaged != nil {
		return n, kept(), damaged
	}
	return n, kept(), nil
}

// mergeInto moves the files under src into dst, keeping what dst holds besides. rel is dst's path below the data
// folder; a model.json that is about to be replaced goes through move (to the before-restore folder) first.
func mergeInto(src, dst, rel string, move func(from, toName string) error) error {
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range ents {
		s, d, r := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name()), filepath.Join(rel, e.Name())
		if e.IsDir() {
			if fi, err := os.Lstat(d); err == nil && !fi.IsDir() {
				if err := os.Remove(d); err != nil { // a file where the backup has a folder
					return err
				}
			}
			if err := os.MkdirAll(d, 0o700); err != nil {
				return err
			}
			if err := mergeInto(s, d, r, move); err != nil {
				return err
			}
			continue
		}
		if fi, err := os.Lstat(d); err == nil && fi.IsDir() {
			if err := os.RemoveAll(d); err != nil { // a folder where the backup has a file
				return err
			}
		}
		if e.Name() == "model.json" {
			if err := move(d, r); err != nil {
				return err
			}
		}
		if err := os.Rename(s, d); err != nil {
			return err
		}
	}
	return nil
}
