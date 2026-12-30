package main

// Per-round file history. Before a round writes a file for the first time, the
// controller keeps the file's previous content in tasks/<id>/rounds/<n>/, so the
// web UI can show what the round changed and put the files back (Undo a round).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"
)

// snapMu serialises snapshots: subtasks of one round write files in parallel.
var snapMu sync.Mutex

type roundManifest struct {
	Files map[string]string `json:"files"` // path -> "modified" | "added"
	// Modes holds the permission bits of the changed files, so that Undo gives a script its executable bit
	// back. Rounds kept by older versions have none.
	Modes map[string]os.FileMode `json:"modes,omitempty"`
	// Times says when the round first wrote each file: the tasks of a project change the same files, and this puts
	// their changes in order (tasks_putback.go). Rounds kept by older versions have none.
	Times map[string]time.Time `json:"times,omitempty"`
	// Last says when the round last wrote a file (or removed it) that it had written before: another task may have
	// changed it since Times.
	Last map[string]time.Time `json:"last,omitempty"`
}

var errTaskDeleted = errors.New("the task was deleted")

func (t *Task) isDeleted() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.deleted
}

// shortRel gives a path its shortest form, so that src//app.py and app.py/../src/app.py count as one file.
// safeJoin still decides whether the path may be used.
func shortRel(rel string) string {
	if rel == "" {
		return rel
	}
	return path.Clean(filepath.ToSlash(rel))
}

func (t *Task) roundsDir() string { return filepath.Join(t.dir, "rounds") }

func (t *Task) roundDir(n int) string { return filepath.Join(t.roundsDir(), strconv.Itoa(n)) }

func readManifest(dir string) roundManifest {
	m := roundManifest{Files: map[string]string{}}
	if b, err := os.ReadFile(filepath.Join(dir, "manifest.json")); err == nil {
		_ = json.Unmarshal(b, &m)
		if m.Files == nil {
			m.Files = map[string]string{}
		}
	}
	return m
}

// snapshot keeps the current content of rel the first time the current round
// writes it, and notes the time of every write.
func (t *Task) snapshot(rel string) error {
	t.mu.Lock()
	n := t.Round
	t.mu.Unlock()
	if t.isDeleted() { // a late worker must not make the removed folder again
		return errTaskDeleted
	}
	dir := t.roundDir(max(n, 1))
	snapMu.Lock()
	defer snapMu.Unlock()
	m := manifestToWriteLocked(dir)
	if err := t.keepLocked(dir, &m, shortRel(rel), time.Now()); err != nil {
		return err
	}
	if err := saveManifest(dir, m); err != nil {
		return err
	}
	if st, err := os.Stat(filepath.Join(dir, "manifest.json")); err == nil {
		if len(lastManifests) >= 8 { // tasks that write at the same time
			clear(lastManifests)
		}
		lastManifests[dir] = savedManifest{m, st}
	}
	return nil
}

// lastManifests are the manifests that snapshot saved last, by folder: a task that writes thousands of files would
// otherwise read a growing list again for each of them. snapMu guards it, and only snapshot uses it.
var lastManifests = map[string]savedManifest{}

type savedManifest struct {
	m    roundManifest
	file os.FileInfo
}

// manifestToWriteLocked is readManifest for snapshot, which changes what it gets and saves it. It takes the manifest out
// of lastManifests, so that nothing is left there when that fails. A file that is not the one snapshot saved (each save
// makes a new one) is read. snapMu is held.
func manifestToWriteLocked(dir string) roundManifest {
	last, ok := lastManifests[dir]
	delete(lastManifests, dir)
	if ok {
		st, err := os.Stat(filepath.Join(dir, "manifest.json"))
		if err == nil && os.SameFile(st, last.file) && st.ModTime().Equal(last.file.ModTime()) && st.Size() == last.file.Size() {
			return last.m
		}
	}
	return readManifest(dir)
}

// keepStart keeps what the files of an attached zip are about to replace, as round 0. After a restart on the way the
// round may list a file already: one that has the zip's content was put there by us, so its original stays; anything
// else there now, perhaps the work of another task since, is what this run replaces, and is kept instead.
func (t *Task) keepStart(ctx context.Context, rels []string) error {
	dir := t.roundDir(0)
	m := readManifest(dir) // nothing else writes round 0 while placeMu is held, so other tasks' writes need not wait for all of it
	for _, rel := range rels {
		if err := t.placeStopped(ctx); err != nil {
			return err
		}
		rel = shortRel(rel)
		if _, listed := m.Files[rel]; listed && !t.startPlaced(rel) {
			delete(m.Files, rel)
			delete(m.Modes, rel)
		}
		snapMu.Lock()
		err := t.keepLocked(dir, &m, rel, time.Now())
		snapMu.Unlock()
		if err != nil {
			return err
		}
	}
	return saveManifest(dir, m)
}

// keepLocked keeps one file for the round in dir and notes it in m. snapMu is held.
func (t *Task) keepLocked(dir string, m *roundManifest, rel string, now time.Time) error {
	cur, err := safeJoin(t.repoDir(), rel)
	if err != nil {
		return err
	}
	if _, done := m.Files[rel]; done {
		if m.Last == nil {
			m.Last = map[string]time.Time{}
		}
		m.Last[rel] = now
		return nil
	}
	old, err := os.ReadFile(cur)
	switch {
	case err == nil:
		keep := filepath.Join(dir, "orig", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(keep), 0o755); err != nil {
			return err
		}
		if err := writeFileAtomic(keep, old, 0o600); err != nil {
			return err
		}
		m.Files[rel] = "modified"
		if st, err := os.Stat(cur); err == nil {
			if m.Modes == nil {
				m.Modes = map[string]os.FileMode{}
			}
			m.Modes[rel] = st.Mode().Perm()
		}
	case os.IsNotExist(err):
		m.Files[rel] = "added"
	default:
		return err
	}
	if m.Times == nil {
		m.Times = map[string]time.Time{}
	}
	m.Times[rel] = now
	delete(m.Last, rel)
	return nil
}

func saveManifest(dir string, m roundManifest) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, _ := json.Marshal(m)
	return writeFileAtomic(filepath.Join(dir, "manifest.json"), b, 0o600)
}

// writeFile writes a project file, keeping its previous content for the round.
func (t *Task) writeFile(rel, content string) error {
	rel = shortRel(rel)
	if err := t.snapshot(rel); err != nil {
		return err
	}
	return writeRepoFile(t.repoDir(), rel, content)
}

// roundNumbers lists the rounds that have a kept copy, ascending, without round 0 (placeStart), which is no request.
func (t *Task) roundNumbers() []int {
	ents, _ := os.ReadDir(t.roundsDir())
	var out []int
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil && n > 0 && e.IsDir() {
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

func (t *Task) idle() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch t.Status {
	case "done", "failed", "cancelled", "interrupted":
		return true
	}
	return false
}

type roundInfo struct {
	Round    int  `json:"round"`
	Files    int  `json:"files"`
	Undoable bool `json:"undoable"`
}

func (c *Controller) handleTaskRounds(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	nums := t.roundNumbers()
	idle := t.idle()
	out := []roundInfo{}
	for i, n := range nums {
		m := readManifest(t.roundDir(n))
		out = append(out, roundInfo{Round: n, Files: len(m.Files), Undoable: idle && i == len(nums)-1 && len(m.Files) > 0})
	}
	writeJSON(w, 200, map[string]any{"rounds": out})
}

type fileChange struct {
	Path   string `json:"path"`
	Status string `json:"status"` // modified | added
	Before string `json:"before"`
	After  string `json:"after"` // the file now
	Gone   bool   `json:"gone,omitempty"`
}

func readCapped(p string) (string, bool) {
	b, err := os.ReadFile(p)
	if err != nil {
		return "", false
	}
	if len(b) > maxRepoFileSize {
		b = b[:maxRepoFileSize]
	}
	return string(b), true
}

func (c *Controller) handleTaskChanges(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	n, err := strconv.Atoi(r.URL.Query().Get("round"))
	if err != nil || n < 1 {
		writeJSON(w, 400, map[string]string{"error": "that round is not in this task: reload the page"})
		return
	}
	dir := t.roundDir(n)
	if _, err := os.Stat(dir); err != nil {
		writeJSON(w, 404, map[string]string{"error": "no changes were kept for that round"})
		return
	}
	m := readManifest(dir)
	paths := make([]string, 0, len(m.Files))
	for p := range m.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	out := []fileChange{}
	for _, p := range paths {
		fc := fileChange{Path: p, Status: m.Files[p]}
		if fc.Status == "modified" || fc.Status == "deleted" {
			fc.Before, _ = readCapped(filepath.Join(dir, "orig", filepath.FromSlash(p)))
		}
		if cur, err := safeJoin(t.repoDir(), p); err == nil {
			var ok bool
			if fc.After, ok = readCapped(cur); !ok {
				fc.Gone = true
			}
		}
		out = append(out, fc)
	}
	nums := t.roundNumbers()
	writeJSON(w, 200, map[string]any{"round": n, "files": out,
		"undoable": t.idle() && len(nums) > 0 && nums[len(nums)-1] == n && len(m.Files) > 0, "rewindable": t.rewindable(n)})
}

// handleUndoRound puts back the files the latest round changed.
func (c *Controller) handleUndoRound(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	n, err := strconv.Atoi(r.URL.Query().Get("round"))
	if err != nil || n < 1 {
		writeJSON(w, 400, map[string]string{"error": "that round is not in this task: reload the page"})
		return
	}
	if !t.idle() {
		writeJSON(w, 409, map[string]string{"error": "the task is still working: press Stop, or wait until it has finished"})
		return
	}
	if nums := t.roundNumbers(); len(nums) == 0 || nums[len(nums)-1] != n {
		writeJSON(w, 409, map[string]string{"error": "only the latest round with changes can be undone"})
		return
	}
	restored, err := c.putBack(t, n-1) // n is the latest
	if err != nil {
		writeFilesErr(w, err)
		return
	}
	t.mu.Lock()
	t.Touched = nil
	t.redoUndoneLocked(n)
	t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Undid request " + strconv.Itoa(n) + ": " + countOf(restored, "file") + " put back to the state before it."})
	t.ResultBytes = 0
	t.mu.Unlock()
	c.noteLosses(t) // an earlier request's loss still waits
	t.logf("info", "Undid request %d (%d files).", n, restored)
	writeJSON(w, 200, map[string]any{"ok": true, "files": restored})
}

// redoUndoneLocked makes the plan's subtasks pending again when round n, now undone, is the one the plan ran in: their
// work is gone, and left as done, a Redo or Retry of one would pass over the others. A round of changes by hand has no
// plan of its own. t.mu must be held.
func (t *Task) redoUndoneLocked(n int) {
	ran := 0
	for _, m := range t.Messages {
		if m.Kind == "plan" && !m.Superseded {
			ran = m.Round
		}
	}
	if max(ran, 1) != n {
		return
	}
	for i, s := range t.Subtasks {
		t.Subtasks[i] = &SubtaskState{ID: s.ID, Status: "pending"}
	}
}

// undoRound restores round n's files and removes its kept copy.
func (t *Task) undoRound(n int) (count int, err error) {
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("undoRound", p)()
			if err == nil { // the clean-up below reads err, and a fault is not a success
				err = errInternal
			}
		}
		// after snapMu is free: t.mu is never taken under it
		if count == 0 && err != nil {
			return // nothing was undone
		}
		t.mu.Lock()
		if t.FileOpsRound == n {
			t.FileOpsFor = nil // the plan's deletes and renames are undone too
		}
		if t.TryRound == n {
			t.TryNow = 0 // nothing of a further try is left to end (tasks_tries.go)
		}
		t.mu.Unlock()
	}()
	dir := t.roundDir(n)
	snapMu.Lock()
	defer snapMu.Unlock()
	m := readManifest(dir)
	for p := range m.Files { // before anything changes: the kept originals go at the end, so none may be passed over
		if _, err := safeJoin(t.repoDir(), p); err != nil && !t.underAddedFile(p, m) {
			return 0, fmt.Errorf("nothing was undone, because %s cannot be put back: %w", p, err)
		}
	}
	for p, status := range m.Files { // first what the round added: a new file may stand where a folder was, or the other way round
		if status != "added" {
			continue
		}
		if cur, err := safeJoin(t.repoDir(), p); err == nil {
			if err := os.Remove(cur); err != nil && !os.IsNotExist(err) {
				return count, err
			}
			pruneEmptyDirs(filepath.Dir(cur), t.repoDir())
		} else if !t.underAddedFile(p, m) {
			return count, err
		}
		count++
	}
	for p, status := range m.Files {
		if status == "added" {
			continue
		}
		cur, err := safeJoin(t.repoDir(), p)
		if err != nil {
			return count, err
		}
		b, err := os.ReadFile(filepath.Join(dir, "orig", filepath.FromSlash(p)))
		if err != nil {
			return count, err
		}
		if err := os.MkdirAll(filepath.Dir(cur), 0o755); err != nil {
			return count, err
		}
		mode, ok := m.Modes[p]
		if !ok {
			mode = 0o644
			if st, err := os.Stat(cur); err == nil {
				mode = st.Mode().Perm()
			}
		}
		if err := writeFileAtomic(cur, b, mode); err != nil {
			return count, err
		}
		count++
	}
	return count, os.RemoveAll(dir)
}

// underAddedFile reports whether a file that the round added stands where a folder above p was. Undoing the
// round removes that file, so p can be put back then.
func (t *Task) underAddedFile(p string, m roundManifest) bool {
	for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
		if m.Files[d] != "added" {
			continue
		}
		st, err := os.Lstat(filepath.Join(t.repoDir(), filepath.FromSlash(d)))
		return err == nil && st.Mode().IsRegular()
	}
	return false
}

func pruneEmptyDirs(dir, root string) {
	for dir != root && len(dir) > len(root) {
		if os.Remove(dir) != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
