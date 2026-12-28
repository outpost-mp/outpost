package main

// Reading the controller's own files when they may be damaged (internal/store/damaged.go). The rule for every file: use the
// second copy when there is one, never lose more than the file itself, keep what is damaged, and say what is missing at the
// top of the web UI. testing/damage_drill.py damages every file and checks this.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"outpost/internal/store"
)

// decodeInto parses a file into *v from nothing, and leaves nothing of a file that does not parse.
func decodeInto[T any](v *T) func([]byte) error {
	return func(b []byte) error {
		var x T
		err := json.Unmarshal(b, &x)
		if err != nil {
			var none T
			x = none
		}
		*v = x
		return err
	}
}

// decodeList is decodeInto for a list of pointers. A null entry, which only an edit by hand leaves, is dropped: every loop over the list would trip on it.
func decodeList[T any](v *[]*T) func([]byte) error {
	return func(b []byte) error {
		err := decodeInto(v)(b)
		*v = slices.DeleteFunc(*v, func(x *T) bool { return x == nil })
		return err
	}
}

// loadItem reads the record of one thing (a chat, a project), which nothing writes over when it cannot be read. It says so
// when the second copy was used; the caller says what it means that there is none. what starts the notice.
func (c *Controller) loadItem(what func() string, path string, parse func([]byte) error) error {
	st, err := store.ReadState(path, parse)
	if err != nil || !st.UsedBackup {
		return err
	}
	state := "damaged"
	if st.Missing {
		state = "missing"
	}
	msg := fmt.Sprintf("%s: %s was %s; loaded the previous copy, so the last change may be missing.", what(), filepath.Base(path), state)
	if st.Kept != "" {
		msg += " The damaged file is kept as " + c.relPath(st.Kept) + "."
	}
	c.noteRecovered(msg)
	return nil
}

// loadList reads a file that holds all of something. When neither it nor its second copy can be used, the damaged file is
// kept before the next save writes over it. then says what follows from starting empty.
func (c *Controller) loadList(what, path, then string, parse func([]byte) error) error {
	err := c.loadItem(func() string { return what }, path, parse)
	if err == nil {
		refreshCopy(path)
	}
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return err
	}
	c.noteLost(what, path, err, then)
	return err
}

// refreshCopy makes the second copy the same as a file that was read well. There is none yet after an update from an older
// version, and after a rollback to one and back it can hold what was removed meanwhile: a token, an account, a server.
func refreshCopy(path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if bak, err := os.ReadFile(path + ".bak"); err == nil && bytes.Equal(b, bak) {
		return
	}
	if err := writeFileAtomic(path+".bak", b, 0o600); err != nil {
		log.Printf("no second copy of %s could be kept: %v", path, explainErr(err))
	}
}

// noteLost keeps a damaged file that is about to be replaced and says that what it held is gone for now.
func (c *Controller) noteLost(what, path string, why error, then string) {
	msg := fmt.Sprintf("%s: %s could not be read (%s), so nothing of it is loaded.", what, filepath.Base(path), explainErr(why))
	if then != "" {
		msg += " " + then
	}
	switch kept, err := store.KeepBad(path); {
	case err != nil:
		msg += " No copy of it could be kept: " + explainErr(err) + "."
	case kept != "":
		msg += " It is kept as " + c.relPath(kept) + "."
	}
	c.noteRecovered(msg + " To get it back, take " + c.relPath(path) + " from a backup.")
}

func (c *Controller) relPath(p string) string {
	if r, err := filepath.Rel(c.dataDir, p); err == nil {
		return filepath.ToSlash(r)
	}
	return p
}

// checkDataFolders refuses a start when a folder that holds people's work is there but cannot be listed. Going on would show an
// empty Outpost, and save tasks without the projects they belong to.
func checkDataFolders(dataDir string) error {
	for _, name := range []string{"chats", "projects", "tasks"} {
		p := filepath.Join(dataDir, name)
		_, err := os.ReadDir(p)
		if err == nil {
			continue
		}
		if _, there := os.Lstat(p); there == nil || !errors.Is(err, os.ErrNotExist) { // Windows says "not found" for a file in the folder's place
			return fmt.Errorf("the folder %s cannot be read (%s). Nothing was changed: give it back to the account that runs Outpost, or check the disk, then start again", p, explainErr(err))
		}
	}
	return nil
}

// noteItemsLost says in one notice which things of a kind are left out. Their files stay where they are: nothing writes over
// them, so a repaired one is back at the next start.
func (c *Controller) noteItemsLost(kind string, files []string) {
	if len(files) == 0 {
		return
	}
	show := strings.Join(files[:min(len(files), 5)], ", ")
	if len(files) > 5 {
		show += fmt.Sprintf(" and %d more (the log names each)", len(files)-5)
	}
	c.noteRecovered(countOf(len(files), kind) + " could not be read and left out: " + show + ". To get them back, take the files from a backup and restart the controller; to stop this notice, delete them.")
}

// loadItems reads <dir>/<id>/<file> of every folder in dir: one record per thing, checked by its id. use gets the ones that are whole.
func loadItems[T any](c *Controller, kind, dir, file string, id func(*T) string, use func(folder string, x *T)) {
	ents, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		c.noteRecovered(fmt.Sprintf("%s: the folder %s could not be read (%s), so none is listed.", kind, c.relPath(dir), explainErr(err)))
	}
	var lost []string
	for _, e := range ents {
		if !e.IsDir() || beingRemoved(e.Name()) {
			continue
		}
		var x *T
		p := filepath.Join(dir, e.Name(), file)
		err := c.loadItem(func() string { return kind + " " + e.Name() }, p, func(b []byte) error {
			x = new(T)
			if err := json.Unmarshal(b, x); err != nil {
				return err
			}
			if got := id(x); got != e.Name() {
				return fmt.Errorf("it belongs to %q", got)
			}
			return nil
		})
		switch {
		case err == nil:
			use(filepath.Join(dir, e.Name()), x)
		case errors.Is(err, os.ErrNotExist): // a folder somebody made, or one that was being made when Outpost was cut off
			log.Printf("%s: %s has no %s and is left out", kind, filepath.Join(dir, e.Name()), file)
		default:
			lost = append(lost, c.relPath(p))
			log.Printf("%s: %s could not be read and is left out: %v", kind, p, explainErr(err))
		}
	}
	c.noteItemsLost(kind, lost)
}

// loadLazyLists reads what is otherwise read when it is first asked for, so that damage is said at the start and not whenever
// somebody opens the page.
func (c *Controller) loadLazyLists() {
	c.mem()
	c.skillDB()
	c.bgStore()
	c.conn.mu.Lock()
	c.connLoadLocked()
	c.conn.mu.Unlock()
	c.apis.mu.Lock()
	c.apiLoadLocked()
	c.apis.mu.Unlock()
	c.sshs.mu.Lock()
	c.sshLoadLocked()
	c.sshs.mu.Unlock()
	// The records only: their indexes can be large and are read when a stash is used.
	loadItems(c, "Artifacts folder", c.stashDir(), "stash.json", func(s *Stash) string { return s.ID }, func(folder string, _ *Stash) { refreshCopy(filepath.Join(folder, "stash.json")) })
}
