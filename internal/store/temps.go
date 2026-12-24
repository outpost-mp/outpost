package store

// Temporary files that a crash left behind.
//
// Everything is written to a temporary file first and renamed into place (safefile.go), so a crash in the middle costs
// nothing but that file. Nobody removed it, though: each crash left a few, some with password hashes in them, one in a
// task's files went into its download, and a cut-off project upload left up to its whole size, unseen, because the web
// UI hides such names. SweepTemps removes them once, in the background after a start.

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// temps knows the temporary files this process made before its sweep was over, so that the sweep leaves them alone.
var temps struct {
	mu    sync.RWMutex
	swept bool
	mine  sync.Map
}

// CreateTemp is os.CreateTemp for a file in the data folder that SweepTemps may meet.
func CreateTemp(dir, pattern string) (*os.File, error) {
	temps.mu.RLock()
	defer temps.mu.RUnlock()
	f, err := os.CreateTemp(dir, pattern)
	if err == nil && !temps.swept {
		temps.mine.Store(filepath.Clean(f.Name()), true)
	}
	return f, err
}

var (
	stateTemp = regexp.MustCompile(`^\..+\.tmp-\d+$`) // writeAtomic and ProbeSave
	// Among a person's own files only the long numbers that nearly all of ours have: .report.tmp-2026 is theirs.
	stateTempSure = regexp.MustCompile(`^\..+\.tmp-\d{9,10}$`)
	uploadTemp    = regexp.MustCompile(`^\.upload-\d+$`) // a file sent to a project; no upload may have such a name
	zipTemp       = regexp.MustCompile(`^download(-\d+)?\.zip(\.\d+\.tmp)?$`)
	releaseTemp   = regexp.MustCompile(`^\.(upload|github)-\d+$`) // a program file on its way into releases/: as large as the program
)

// started is when this process began. The temporary files and folders that are not made with CreateTemp are told from a
// running controller's own by their age: a leftover was last written before this process began. The controller's lock
// on its data folder (controller.lock) keeps any other process from writing here meanwhile.
var started = time.Now()

// freshSlack covers file systems that keep times to the second or two (FAT), and clocks that differ a little: a
// leftover that young stays until the next start.
const freshSlack = 3 * time.Second

// mayBeLive says whether d was written since this process began, so it may be in use right now.
func mayBeLive(d fs.DirEntry) bool {
	st, err := d.Info()
	return err != nil || st.ModTime().After(started.Add(-freshSlack))
}

// byAge says whether the leftover file at rel is of a kind that is not made with CreateTemp, so that only its age tells
// it from one this process is writing.
func byAge(rel string) bool {
	dir, name, ok := strings.Cut(rel, "/")
	return ok && dir == "releases" && releaseTemp.MatchString(name)
}

// leftDir reports whether the folder at rel (slashes, below the data folder) is the scratch folder of work that was cut
// off: a task's new build output before it replaces the old (artifacts.new), or the clone made while a project is
// connected to a repository (.connect). Both sit beside a person's files, never among them.
func leftDir(rel string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) != 3 {
		return false
	}
	return parts[0] == "tasks" && parts[2] == "artifacts.new" || parts[0] == "projects" && parts[2] == ".connect"
}

// leftTemp reports whether the file at rel (slashes, below the data folder) is such a leftover.
func leftTemp(rel string) bool {
	parts := strings.Split(rel, "/")
	name := parts[len(parts)-1]
	switch {
	case stateTemp.MatchString(name):
		ours := len(parts) <= 2 || len(parts) == 3 && parts[0] != "archive"
		return ours || stateTempSure.MatchString(name)
	case len(parts) >= 4 && parts[0] == "projects" && parts[2] == "artifacts":
		return uploadTemp.MatchString(name)
	case len(parts) == 3 && parts[0] == "projects":
		return zipTemp.MatchString(name)
	case len(parts) == 2 && parts[0] == "releases":
		return releaseTemp.MatchString(name)
	}
	return false
}

// SweepTemps removes the temporary files, the scratch folders, and the folders of half finished removals, that earlier runs left below dir and returns how many and how large they were.
// skip names folders directly in dir that belong to somebody else.
func SweepTemps(dir string, skip ...string) (n int, size int64) {
	// With the separator a data folder that is a link to another disk is followed; the paths stay the ones CreateTemp noted.
	_ = filepath.WalkDir(dir+string(filepath.Separator), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // gone meanwhile, or not readable: the rest still counts
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			for _, s := range skip {
				if rel == s {
					return filepath.SkipDir
				}
			}
			if strings.Count(rel, "/") == 1 && BeingRemoved(rel) { // RemoveTree was cut off
				size += treeSize(p)
				if os.RemoveAll(p) == nil {
					n++
				}
				return filepath.SkipDir
			}
			if leftDir(rel) {
				if !mayBeLive(d) {
					size += treeSize(p)
					if os.RemoveAll(p) == nil {
						n++
					}
				}
				return filepath.SkipDir
			}
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !leftTemp(rel) || byAge(rel) && mayBeLive(d) {
			return nil
		}
		temps.mu.Lock() // no file is made and not yet noted while this is held
		defer temps.mu.Unlock()
		if _, mine := temps.mine.Load(p); mine {
			return nil
		}
		st, err := d.Info()
		if err == nil && os.Remove(p) == nil {
			n, size = n+1, size+st.Size()
		}
		return nil
	})
	temps.mu.Lock()
	temps.swept = true
	temps.mu.Unlock()
	temps.mine.Clear()
	return n, size
}

func treeSize(dir string) (size int64) {
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if st, err := d.Info(); err == nil {
				size += st.Size()
			}
		}
		return nil
	})
	return size
}
