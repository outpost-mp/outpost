package store

// State that could not be saved yet.
//
// Most state (accounts, tokens, chats, tasks) lives in memory and is written out after each change. When that write
// fails because the disk is full, the change is still in effect, so it must reach the disk later: it used to be lost
// at the next restart even when space had been freed long before. WriteFileKept holds the newest contents of a file
// that could not be written, and RetryUnsaved, which the controller calls every few seconds, writes them once it can.
// Use it where the caller keeps its change in memory whatever happens; a caller that undoes the change and reports the
// error uses WriteFileAtomic, so that nothing it called a failure is saved behind its back.

import (
	"errors"
	"hash/fnv"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Kept says how WriteFileKept writes a file.
type Kept struct {
	Backup bool // keep the previous copy, as WriteFileAtomicBackup does
	Twice  bool // write twice, so that the previous copy is the same: what was removed, such as an account, is in neither
	Folder bool // the file has a folder of its own, which is made when it is missing (that can be what a full disk refused)
}

type unsavedFile struct {
	b    []byte
	mode os.FileMode
	how  Kept
	err  string
}

var unsaved struct {
	mu sync.Mutex
	m  map[string]*unsavedFile // by path
}

// pathLocks make the writes of one path take turns, so that an older copy that is being retried never lands on top of
// a newer one. Nothing else is locked while one is held but the two small mutexes of this package.
var pathLocks [64]sync.Mutex

func pathLock(path string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(path))
	return &pathLocks[h.Sum32()%uint32(len(pathLocks))]
}

func dropUnsaved(path string) {
	unsaved.mu.Lock()
	delete(unsaved.m, path)
	unsaved.mu.Unlock()
}

func unsavedError() string {
	unsaved.mu.Lock()
	defer unsaved.mu.Unlock()
	first := ""
	for p := range unsaved.m {
		if first == "" || p < first {
			first = p
		}
	}
	if first == "" {
		return ""
	}
	return unsaved.m[first].err
}

// WriteFileKept is WriteFileAtomic for contents that must be saved later if they cannot be saved now. again is true when this path was already waiting, so that a caller logs the trouble once.
func WriteFileKept(path string, b []byte, mode os.FileMode, how Kept) (again bool, err error) {
	if len(b) == 0 {
		return false, errors.New("refusing to replace " + filepath.Base(path) + " with an empty file") // the caller's encoding failed
	}
	l := pathLock(path)
	l.Lock()
	defer l.Unlock()
	unsaved.mu.Lock()
	if u := unsaved.m[path]; u != nil && u.how.Twice {
		how.Twice = true // what the waiting contents removed must still leave the previous copy
	}
	unsaved.mu.Unlock()
	err = noteSave(path, writeKept(path, b, mode, how))
	unsaved.mu.Lock()
	defer unsaved.mu.Unlock()
	again = unsaved.m[path] != nil
	if err == nil {
		delete(unsaved.m, path)
		return again, nil
	}
	if unsaved.m == nil {
		unsaved.m = map[string]*unsavedFile{}
	}
	unsaved.m[path] = &unsavedFile{b, mode, how, err.Error()}
	return again, err
}

func writeKept(path string, b []byte, mode os.FileMode, how Kept) error {
	if how.Folder {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
	}
	err := writeAtomic(path, b, mode, how.Backup)
	if err == nil && how.Twice {
		err = writeAtomic(path, b, mode, how.Backup)
	}
	return namedError(path, err)
}

// RetryUnsaved tries every waiting file once, the smallest first (accounts before long chats), and returns how many it
// saved and which are left. It also clears a failure that SaveFailing still reports although the disk takes files again.
func RetryUnsaved() (saved int, left []string) {
	type item struct {
		path string
		size int
	}
	unsaved.mu.Lock()
	list := make([]item, 0, len(unsaved.m))
	for p, u := range unsaved.m {
		list = append(list, item{p, len(u.b)})
	}
	unsaved.mu.Unlock()
	sort.Slice(list, func(i, j int) bool {
		if list[i].size != list[j].size {
			return list[i].size < list[j].size
		}
		return list[i].path < list[j].path
	})
	for _, it := range list {
		if retryOne(it.path) {
			saved++
		} else {
			left = append(left, it.path)
		}
	}
	saveState.mu.Lock()
	stale, dir := saveState.fails > 0 && len(left) == 0, saveState.dir
	saveState.mu.Unlock()
	if stale && ProbeSave(dir) == nil {
		_ = noteSave("", nil)
	}
	return saved, left
}

func retryOne(path string) bool {
	l := pathLock(path)
	l.Lock()
	defer l.Unlock()
	unsaved.mu.Lock()
	u := unsaved.m[path]
	unsaved.mu.Unlock()
	if u == nil {
		return true // saved or forgotten meanwhile
	}
	err := writeKept(path, u.b, u.mode, u.how)
	unsaved.mu.Lock()
	defer unsaved.mu.Unlock()
	if err != nil {
		u.err = err.Error()
		return false
	}
	delete(unsaved.m, path)
	return true
}

// ForgetUnsaved drops what waits for path and for everything below it. Call it before the file or folder is deleted,
// once nothing can save there any more: a later retry would bring it back.
func ForgetUnsaved(path string) {
	unsaved.mu.Lock()
	var gone []string
	for p := range unsaved.m {
		if p == path || strings.HasPrefix(p, path+string(filepath.Separator)) {
			gone = append(gone, p)
		}
	}
	unsaved.mu.Unlock()
	for _, p := range gone {
		l := pathLock(p) // waits for a retry of it that is under way
		l.Lock()
		dropUnsaved(p)
		l.Unlock()
	}
}

// probeBytes is a little more than the state files a single change writes.
const probeBytes = 64 << 10

// ProbeSave reports whether a small file can be written in dir now.
func ProbeSave(dir string) error {
	f, err := CreateTemp(dir, ".save-check.tmp-*")
	if err != nil {
		return namedError(dir, err)
	}
	defer os.Remove(f.Name())
	_, err = f.Write(make([]byte, probeBytes))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return namedError(dir, err)
}
