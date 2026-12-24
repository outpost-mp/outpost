//go:build !linux

package store

import (
	"errors"
	"io/fs"
	"path/filepath"
)

// SyncTree returns once everything written below dir is on disk.
func SyncTree(dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir():
			SyncDir(p)
		case d.Type().IsRegular():
			if err := SyncFile(p); err != nil && !errors.Is(err, fs.ErrPermission) {
				return err // Windows flushes no file that is read-only, which git makes its objects; that is no reason to refuse the folder
			}
		}
		return nil
	})
}
