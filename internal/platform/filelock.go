package platform

import (
	"errors"
	"os"
	"time"
)

// ErrLocked is LockFile's answer when another process holds the lock.
var ErrLocked = errors.New("the lock is held by another process")

// LockFile takes an exclusive lock on the file at path, which it makes when it is missing. The lock belongs to the open
// file, not to the file's being there: the system drops it when the process ends, however it ends, so a crash or a
// power cut leaves nothing that blocks the next start. The file is opened close-on-exec, so a restart in place (exec)
// drops the lock and the new program takes it again.
//
// While another process holds the lock it tries again for up to wait and then returns ErrLocked. Any other error
// means the lock could not be tried at all (a folder that cannot be written, a network folder without file locks):
// the caller decides whether to go on without one.
func LockFile(path string, wait time.Duration) (release func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		held, err := tryLockFile(f)
		if err == nil && !held {
			return func() { f.Close() }, nil
		}
		if err != nil {
			f.Close()
			return nil, err
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, ErrLocked
		}
		time.Sleep(min(250*time.Millisecond, time.Until(deadline)+time.Millisecond))
	}
}
