package store

// Files that are already bad when they are read: bad blocks, a copy that was cut off, a file somebody deleted or whose
// permissions went wrong. ReadState uses the second copy (.bak) and puts it back in the file's place, and the damaged
// file is kept beside it as .damaged (.bad when there was no copy to use): it can hold more than the copy, and the next save would have written over it.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// StateRead says how ReadState got its contents.
type StateRead struct {
	UsedBackup bool   // from path+".bak"
	Missing    bool   // path itself was not there
	Kept       string // where the damaged file is kept now, "" when there was nothing worth keeping
}

// ReadState reads path with parse. When path is missing, unreadable or does not parse and its .bak does, that is used and
// becomes path again. An error means that neither could be used, and both are left as they are; os.ErrNotExist means there is neither.
// parse can be called twice, so it must start from nothing each time.
func ReadState(path string, parse func([]byte) error) (st StateRead, err error) {
	st, bb, err := readEither(path, parse)
	if err != nil || !st.UsedBackup {
		return st, err
	}
	if !st.Missing {
		var kerr error
		if st.Kept, kerr = KeepDamaged(path); kerr != nil {
			return st, nil // in use all the same; the file stays as it is until the next save
		}
	}
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path + ".bak"); err == nil {
		mode = fi.Mode().Perm()
	}
	_ = writeInTurn(path, bb, mode, false)
	return st, nil
}

// ReadEither is ReadState without putting anything back, for files that are read again and again while Outpost runs: another
// goroutine may be writing the same file. The next save repairs it.
func ReadEither(path string, parse func([]byte) error) (usedBackup bool, err error) {
	st, _, err := readEither(path, parse)
	return st.UsedBackup, err
}

func readEither(path string, parse func([]byte) error) (st StateRead, bak []byte, err error) {
	b, rerr := os.ReadFile(path)
	if err = rerr; err == nil {
		if err = parse(b); err == nil {
			return st, nil, nil
		}
	}
	st.Missing = errors.Is(rerr, os.ErrNotExist)
	bak, berr := os.ReadFile(path + ".bak")
	if berr != nil {
		return st, nil, err
	}
	if perr := parse(bak); perr != nil {
		return st, nil, ErrBothDamaged
	}
	st.UsedBackup = true
	return st, bak, nil
}

// KeepBad keeps a damaged file as path+".bad" (with the time in the name when there is another one already) and returns
// that name, "" for an empty file. A file that can be read is copied and stays where it is; one that cannot is moved.
func KeepBad(path string) (string, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) { // missing, and its copy cannot be used
		if _, err := os.Lstat(path + ".bak"); err != nil {
			return "", nil
		}
		bad := path + ".bad"
		if _, err := os.Lstat(bad); err == nil {
			bad += "-" + time.Now().Format("20060102-150405.000")
		}
		return bad, os.Rename(path+".bak", bad)
	}
	return keepAs(path, ".bad")
}

// KeepDamaged is KeepBad for a file whose copy is in use: it is path+".damaged", so that nobody takes it for the only one.
func KeepDamaged(path string) (string, error) { return keepAs(path, ".damaged") }

func keepAs(path, suffix string) (string, error) {
	b, err := os.ReadFile(path)
	if err == nil && len(b) == 0 {
		return "", nil
	}
	bad := path + suffix
	if old, oerr := os.ReadFile(bad); oerr == nil || !errors.Is(oerr, os.ErrNotExist) {
		if err == nil && oerr == nil && bytes.Equal(old, b) {
			return bad, nil
		}
		bad += "-" + time.Now().Format("20060102-150405.000")
	}
	if err != nil {
		if err := os.Rename(path, bad); err != nil {
			return "", err
		}
		SyncDir(filepath.Dir(bad))
		return bad, nil
	}
	return bad, writeInTurn(bad, b, 0o600, false)
}

// WriteFileAtomicTwice replaces path and its .bak with b, for lists where the previous copy must not bring back what was
// just removed (a token, a memory, a server). The error is that of path: a .bak that could not be written is not worth one.
func WriteFileAtomicTwice(path string, b []byte, mode os.FileMode) error {
	if err := WriteFileAtomicBackup(path, b, mode); err != nil {
		return err
	}
	_ = writeInTurn(path+".bak", b, mode, false)
	return nil
}
