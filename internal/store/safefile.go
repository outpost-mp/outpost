package store

// Safe saves for state files (settings, nodes, sessions, tokens, tasks, models).
//
// WriteFileAtomic writes to a temporary file in the same folder, flushes it to
// disk, renames it over the target and flushes the folder, so a power cut, a
// crash or a full disk leaves either the old file or the new one, never half
// of each. Plain os.WriteFile truncates the target first, so a crash in the
// middle used to leave an empty or cut-off file.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// WriteFileAtomic replaces path with b. The file gets mode (subject to umask
// on creation, then set exactly with Chmod).
func WriteFileAtomic(path string, b []byte, mode os.FileMode) error {
	return noteSave(path, writeInTurn(path, b, mode, false))
}

// WriteFileAtomicBackup is WriteFileAtomic that first keeps the current file as
// path+".bak", so a file damaged later (by the disk, or a bug) can still be
// recovered from the previous save. See loadJSONWithBackup.
func WriteFileAtomicBackup(path string, b []byte, mode os.FileMode) error {
	return noteSave(path, writeInTurn(path, b, mode, true))
}

// writeInTurn writes one file. A good write replaces whatever unsaved.go still held for that path.
func writeInTurn(path string, b []byte, mode os.FileMode, backup bool) error {
	l := pathLock(path)
	l.Lock()
	defer l.Unlock()
	err := namedError(path, writeAtomic(path, b, mode, backup))
	if err == nil {
		dropUnsaved(path)
	}
	return err
}

// namedError names the file itself instead of the temporary one beside it, which means nothing to a person.
func namedError(path string, err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return &fs.PathError{Op: pe.Op, Path: path, Err: pe.Err}
	}
	return err
}

var saveState struct {
	mu    sync.Mutex
	fails int
	err   string
	dir   string // where the last failed save was meant to go
}

// noteSave counts consecutive failed saves so the web UI can say that the
// controller cannot save (disk full, read-only disk) instead of only logging it.
func noteSave(path string, err error) error {
	saveState.mu.Lock()
	defer saveState.mu.Unlock()
	if err == nil {
		saveState.fails, saveState.err = 0, ""
	} else {
		saveState.fails++
		saveState.err, saveState.dir = err.Error(), filepath.Dir(path)
	}
	return err
}

// SaveFailing reports the last error while a file is still waiting to be saved (unsaved.go), or once at least two
// saves in a row failed (one failure can be a passing glitch); otherwise it is empty.
func SaveFailing() string {
	if e := unsavedError(); e != "" {
		return e
	}
	saveState.mu.Lock()
	defer saveState.mu.Unlock()
	if saveState.fails >= 2 {
		return saveState.err
	}
	return ""
}

// tempPattern names the temporary file beside path. A name near the limit of 255 bytes is cut, or adding to it would fail.
func tempPattern(path string) string {
	n := filepath.Base(path)
	if len(n) > 200 {
		n = strings.ToValidUTF8(n[:200], "")
	}
	return "." + strings.ReplaceAll(n, "*", "_") + ".tmp-*"
}

func writeAtomic(path string, b []byte, mode os.FileMode, backup bool) error {
	if backup && len(b) == 0 {
		// The backup variant is only used for state files (nodes, settings,
		// tasks), which are never empty. Empty contents mean the caller's
		// encoding failed; keeping the last good file is better than blanking it.
		return errors.New("refusing to replace " + filepath.Base(path) + " with an empty file")
	}
	dir := filepath.Dir(path)
	f, err := CreateTemp(dir, tempPattern(path))
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(b); err != nil {
		return err
	}
	if err := Flush(f); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := f.Chmod(mode); err != nil {
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if backup {
		// Keep the current file as .bak. A hard link costs nothing and leaves
		// the target in place; where links are not supported (FAT, some
		// network shares) fall back to a copy.
		bak := path + ".bak"
		if st, err := os.Stat(path); err == nil && st.Size() > 0 {
			_ = os.Remove(bak)
			if os.Link(path, bak) != nil {
				if old, err := os.ReadFile(path); err == nil {
					_ = writeAtomic(bak, old, mode, false)
				}
			}
		}
	}
	if err := RenameOver(tmp, path); err != nil {
		return err
	}
	ok = true
	SyncDir(dir)
	return nil
}

// renamePatience is how long RenameOver waits for a reader to close the file.
const renamePatience = 500 * time.Millisecond

// RenameOver is os.Rename for a file that others may be reading. Windows refuses to replace a file while it is open, and
// a read takes a moment, so there the rename is tried again for a short while.
func RenameOver(from, to string) error {
	const accessDenied, sharingViolation = syscall.Errno(5), syscall.Errno(32) // the numbers of Windows
	err := os.Rename(from, to)
	for wait := time.Millisecond; runtime.GOOS == "windows" && wait < renamePatience && (errors.Is(err, accessDenied) || errors.Is(err, sharingViolation)); wait *= 2 {
		time.Sleep(wait)
		err = os.Rename(from, to)
	}
	return err
}

// SyncDir flushes a folder's entries (the rename) to disk. Windows cannot
// open a folder for this and NTFS journals renames itself, so it is skipped.
func SyncDir(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	if d, err := os.Open(dir); err == nil {
		_ = Flush(d)
		_ = d.Close()
	}
}

// ErrBothDamaged is returned when neither a file nor its .bak could be parsed.
var ErrBothDamaged = errors.New("the file and its backup are both unreadable: restore it from an Outpost backup")

// ReadWithBackup is ReadState for callers that only want to know whether the second copy was used.
func ReadWithBackup(path string, parse func([]byte) error) (usedBackup bool, err error) {
	st, err := ReadState(path, parse)
	return st.UsedBackup, err
}
