package store

// Finished files that did not go through WriteFileAtomic because they are too large to hold in memory: models, programs,
// uploads. Written and renamed only, such a file has its final name and its full size while its contents are still in
// the machine's memory; a power cut in the next half minute or so then left an empty or partly zero file that everything took for whole.

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
)

// Flush returns once what was written to f is on disk. Every flush of saved data goes through it, so that tests can leave it
// out: only a power cut shows a missing one, which no test makes, and one flush can hold a save up for half a minute on a
// machine whose disk is busy.
func Flush(f *os.File) error {
	if h := onFlush.Load(); h != nil {
		(*h)(f.Name())
	}
	return flush(f)
}

var flush = (*os.File).Sync

var onFlush atomic.Pointer[func(path string)]

// OnFlushInTests has h called before every flush, with the name of the file (a temporary one that begins with the name of
// the file it will replace), until undo is called. A test makes a disk that stalls of it.
func OnFlushInTests(h func(path string)) (undo func()) {
	onFlush.Store(&h)
	return func() { onFlush.Store(nil) }
}

// NoFlushInTests is for a TestMain, before any test runs.
func NoFlushInTests() { flush = func(*os.File) error { return nil } }

// SyncFile returns once what was written to path is on disk.
func SyncFile(path string) error {
	mode := os.O_RDONLY
	if runtime.GOOS == "windows" {
		mode = os.O_RDWR // FlushFileBuffers wants a handle that may write
	}
	f, err := os.OpenFile(path, mode, 0)
	if err != nil {
		return err
	}
	err = Flush(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// RenameSynced puts a finished file in its place: its contents reach the disk before its name does.
func RenameSynced(tmp, dst string) error {
	if err := SyncFile(tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	SyncDir(filepath.Dir(dst))
	return nil
}

// SwapDir puts the finished folder at fresh in the place of dir. The old folder is only removed once the new one is
// there: a crash in between is put right by FinishSwap.
func SwapDir(fresh, dir string) error {
	FinishSwap(dir) // the folder of an earlier swap may be the only copy
	if err := SyncTree(fresh); err != nil {
		return err
	}
	old := dir + oldSuffix
	if _, err := os.Lstat(old); err == nil {
		return errors.New("the previous " + filepath.Base(dir) + " folder could not be put away: close the programs that use it and try again")
	}
	if err := os.Rename(dir, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(fresh, dir); err != nil {
		_ = os.Rename(old, dir) // put the original back
		return err
	}
	SyncDir(filepath.Dir(dir))
	_ = os.RemoveAll(old)
	return nil
}

const oldSuffix = ".outpost-old"

// FinishSwap ends a SwapDir that a crash cut off: the old folder goes back when the new one never got its name, and
// is removed when it did. Call it at a start, before dir is used.
func FinishSwap(dir string) {
	old := dir + oldSuffix
	if _, err := os.Lstat(old); err != nil {
		return
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		_ = os.Rename(old, dir)
		return
	}
	_ = os.RemoveAll(old)
}

const goneSuffix = ".outpost-gone"

// RemoveTree deletes a whole project, task or the like for good. The folder gets another name first, because removing its
// files one by one can be cut off half way: what was left, with the backup of its state file, then came back at the next
// start as a damaged item. And it returns once that is on disk, or a power cut would bring back what somebody deleted.
// SweepTemps ends a removal that was cut off.
func RemoveTree(dir string) error {
	gone := dir + goneSuffix
	_ = os.RemoveAll(gone)
	if err := os.Rename(dir, gone); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		gone = dir // Windows does not rename a folder while a file in it is open
	} else {
		SyncDir(filepath.Dir(dir))
	}
	err := os.RemoveAll(gone)
	if gone == dir {
		SyncDir(filepath.Dir(dir))
	}
	return err
}

// BeingRemoved says whether a folder name is one that RemoveTree gave, so whoever reads the parent leaves it alone.
func BeingRemoved(name string) bool { return strings.HasSuffix(name, goneSuffix) }

// A file that arrives in parts (<name>.part) and goes on after a restart: after a power cut its last part can have its size
// but not its contents, and going on from there made a damaged model that looked whole. MarkPart notes how much is
// surely on disk, and TrimPart cuts the file back to that before anybody goes on with it.
const partMark = ".ok"

// MarkPart notes that the first n bytes of part are on disk. Call it with 0 before part is started anew.
func MarkPart(part string, n int64) { MarkPartOf(part, n, "") }

// MarkPartOf is MarkPart that also notes which version of the source file the part comes from (an ETag or a date),
// so a later run does not go on with another one. "" when the source names none.
func MarkPartOf(part string, n int64, version string) {
	s := strconv.FormatInt(n, 10)
	if version != "" {
		s += "\n" + version
	}
	_ = writeAtomic(part+partMark, []byte(s), 0o600, false)
}

// PartVersion is the version MarkPartOf noted for part, or "".
func PartVersion(part string) string {
	b, _ := os.ReadFile(part + partMark)
	_, v, _ := strings.Cut(string(b), "\n")
	return v
}

// TrimPart cuts part back to what MarkPart noted. A part without a note (from an older version) stays as it is.
// Nobody may be writing to it.
func TrimPart(part string) {
	b, err := os.ReadFile(part + partMark)
	if err != nil {
		return
	}
	size, _, _ := strings.Cut(string(b), "\n")
	n, err := strconv.ParseInt(size, 10, 64)
	if err != nil || n < 0 {
		return
	}
	if st, err := os.Stat(part); err == nil && st.Size() > n {
		_ = os.Truncate(part, n)
	}
}

// DropPart removes part and its note.
func DropPart(part string) {
	_ = os.Remove(part)
	_ = os.Remove(part + partMark)
}
