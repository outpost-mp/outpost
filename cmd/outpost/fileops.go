package main

// Plans can delete and rename files (idea 16). The plan lists them; they are
// shown on the plan card before approval and applied when the round starts,
// before any subtask runs. Each one is recorded in the round's kept copy, so
// Changes shows it and Undo puts the files back.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type PlanRename struct {
	From string `json:"from"`
	To   string `json:"to"`
}

const maxFileOps = 50

// maxFolderOps is how many files the folders in a plan's delete and rename lists may come to.
const maxFolderOps = 500

// expandFileOps is the plan's renames and deletes with every folder replaced by the files in it, as they are now. A file
// that a subtask writes, or that a rename puts there (also in an earlier try that was cut off), is not deleted with its
// folder. Links in a folder stay. What .outpostignore hides must stay hidden: the errors go to the planner, so they do
// not name such a file.
func expandFileOps(repo string, plan *Plan) (ren []PlanRename, del []string, err error) {
	ig := loadIgnore(repo)
	ignored := ig.each()
	filesIn := func(rel string) (files []string, folder bool, err error) {
		p, err := safeJoinLexical(repo, rel)
		if err != nil {
			return nil, false, err
		}
		if err := fileOpAllowed(rel); err != nil {
			return nil, false, err
		}
		if st, err := os.Lstat(p); err != nil || !st.IsDir() {
			return nil, false, nil
		}
		if _, err := safeJoin(repo, rel); err != nil {
			return nil, true, err
		}
		for _, f := range listRepo(p) {
			if ignored(shortRel(rel) + "/" + f.Path) {
				return nil, true, fmt.Errorf("the plan cannot delete or rename the whole folder %s: it holds files that are hidden from models (.outpostignore, or node_modules). Name the files in it that should go", shortRel(rel))
			}
			files = append(files, f.Path)
		}
		return files, true, nil
	}
	keep := map[string]bool{}
	for _, s := range plan.Subtasks {
		for _, f := range s.Files {
			keep[shortRel(f)] = true
		}
	}
	var moved []string // where renames put things: on a second try the source may be gone, and with it the list of its files
	for _, r := range plan.Rename {
		moved = append(moved, shortRel(r.To))
	}
	movedHere := func(f string) bool {
		return slices.ContainsFunc(moved, func(to string) bool { return strings.HasPrefix(f, to+"/") })
	}
	n := 0
	for _, r := range plan.Rename {
		if err := fileOpAllowed(r.To); err != nil {
			return nil, nil, err
		}
		files, folder, err := filesIn(r.From)
		if err != nil {
			return nil, nil, err
		}
		if !folder {
			if ig.ignored(shortRel(r.From)) && !ig.ignored(shortRel(r.To)) {
				return nil, nil, fmt.Errorf("the plan cannot rename %s to %s: .outpostignore hides the first path and not the second", r.From, r.To)
			}
			ren = append(ren, r)
			keep[shortRel(r.To)] = true
			continue
		}
		from, to := shortRel(r.From), shortRel(r.To)
		if from == to {
			continue
		}
		if strings.HasPrefix(to+"/", from+"/") {
			return nil, nil, fmt.Errorf("the folder %s cannot be moved into itself (%s): list its files in rename instead", from, to)
		}
		n += len(files)
		for _, f := range files {
			ren = append(ren, PlanRename{From: from + "/" + f, To: to + "/" + f})
			keep[to+"/"+f] = true
		}
	}
	for _, d := range plan.Delete {
		files, folder, err := filesIn(d)
		if err != nil {
			return nil, nil, err
		}
		if !folder {
			del = append(del, d)
			continue
		}
		n += len(files)
		for _, f := range files {
			if f = shortRel(d) + "/" + f; !keep[f] && !movedHere(f) {
				del = append(del, f)
			}
		}
	}
	if n > maxFolderOps {
		return nil, nil, fmt.Errorf("the folders the plan deletes or renames hold %d files; at most %d can go at once", n, maxFolderOps)
	}
	return ren, del, nil
}

// someOf joins a list for a log line, the first 20 of it.
func someOf(list []string) string {
	if len(list) > 20 {
		return strings.Join(list[:20], ", ") + fmt.Sprintf(" and %d more", len(list)-20)
	}
	return strings.Join(list, ", ")
}

// fileOpAllowed says why a plan may not delete or rename something at rel, or to it: Git's own data, the whole project
// (which has it), and the list of what is hidden from models.
func fileOpAllowed(rel string) error {
	switch {
	case inGitDir(rel):
		return fmt.Errorf("the plan cannot delete or rename anything in .git (%s)", rel)
	case shortRel(rel) == ".":
		return fmt.Errorf("the plan cannot delete or rename the whole project: name the files or folders in it")
	case strings.EqualFold(shortRel(rel), ignoreFileName):
		return fmt.Errorf("the plan cannot delete or rename %s: it says which files are hidden from models", ignoreFileName)
	}
	return nil
}

func cleanRel(p string) string { return strings.TrimPrefix(strings.TrimSpace(p), "./") }

// validateFileOps cleans the delete and rename lists. owner maps the files the
// subtasks write to their subtask.
func validateFileOps(p *Plan, owner map[string]string) error {
	if len(p.Delete)+len(p.Rename) > maxFileOps {
		return fmt.Errorf("the plan deletes or renames more than %d files", maxFileOps)
	}
	seen := map[string]bool{}
	var del []string
	for _, f := range p.Delete {
		f = cleanRel(f)
		if f == "" {
			continue
		}
		if _, err := safeJoin("/repo", f); err != nil {
			return fmt.Errorf("delete has a bad file path %q", f)
		}
		if err := fileOpAllowed(f); err != nil {
			return err
		}
		if o, ok := owner[f]; ok {
			return fmt.Errorf("file %s is both deleted and written by %s", f, o)
		}
		if !seen[shortRel(f)] {
			seen[shortRel(f)] = true
			del = append(del, f)
		}
	}
	var ren []PlanRename
	for _, r := range p.Rename {
		r.From, r.To = cleanRel(r.From), cleanRel(r.To)
		if r.From == "" && r.To == "" {
			continue
		}
		if _, err := safeJoin("/repo", r.From); err != nil || r.From == "" {
			return fmt.Errorf("rename has a bad file path %q", r.From)
		}
		if _, err := safeJoin("/repo", r.To); err != nil || r.To == "" {
			return fmt.Errorf("rename has a bad file path %q", r.To)
		}
		if err := cmp.Or(fileOpAllowed(r.From), fileOpAllowed(r.To)); err != nil {
			return err
		}
		if r.From == r.To {
			continue
		}
		if seen[shortRel(r.From)] {
			return fmt.Errorf("file %s appears in more than one delete or rename", r.From)
		}
		if seen[shortRel(r.To)] {
			return fmt.Errorf("file %s appears in more than one delete or rename", r.To)
		}
		if o, ok := owner[r.From]; ok {
			return fmt.Errorf("file %s is renamed away but written by %s; have %s write %s instead", r.From, o, o, r.To)
		}
		for f, o := range owner {
			if strings.HasPrefix(f, strings.TrimSuffix(r.From, "/")+"/") {
				return fmt.Errorf("folder %s is renamed away but %s writes %s in it; give the file its new path under %s", r.From, o, f, r.To)
			}
		}
		seen[shortRel(r.From)], seen[shortRel(r.To)] = true, true
		ren = append(ren, r)
	}
	p.Delete, p.Rename = del, ren
	return nil
}

// applyFileOps runs the plan's renames, then its deletions, once for each approval: when the same plan goes on
// (Resume, Try again, Redo), a file that a fix or the person made again at one of those paths stays.
// It can run again on a round that was stopped halfway: a rename whose source is gone and a deletion of a
// file that is gone are skipped.
func (c *Controller) applyFileOps(t *Task, plan *Plan) error {
	if len(plan.Delete) == 0 && len(plan.Rename) == 0 {
		return nil
	}
	t.mu.Lock()
	approved := t.Approved
	done := approved != nil && t.FileOpsFor != nil && t.FileOpsFor.Equal(*approved)
	t.mu.Unlock()
	if done {
		return nil
	}
	repo := t.repoDir()
	renames, deletes, err := expandFileOps(repo, plan)
	if err != nil {
		return err
	}
	var did []string
	for _, r := range renames {
		from, err := safeJoin(repo, r.From)
		if err != nil {
			return err
		}
		to, err := safeJoin(repo, r.To)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(from)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("renaming %s: %w", r.From, err)
		}
		if _, err := os.Stat(to); err == nil && !t.halfRenamed(r.To, to, b) {
			return fmt.Errorf("cannot rename %s to %s: %s already exists", r.From, r.To, r.To)
		}
		if err := t.writeFile(r.To, string(b)); err != nil {
			return fmt.Errorf("renaming %s: %w", r.From, err)
		}
		if st, err := os.Stat(from); err == nil {
			_ = os.Chmod(to, st.Mode().Perm()) // a script stays executable
		}
		if err := t.removeFile(r.From); err != nil {
			return fmt.Errorf("renaming %s: %w", r.From, err)
		}
		did = append(did, r.From+" → "+r.To)
	}
	var gone []string
	for _, f := range deletes {
		if p, err := safeJoinLexical(repo, f); err == nil {
			if _, err := os.Stat(p); os.IsNotExist(err) { // a link to nothing too: safeJoin would refuse that one
				continue
			}
		}
		if _, err := safeJoin(repo, f); err != nil {
			return err
		}
		if err := t.removeFile(f); err != nil {
			return fmt.Errorf("deleting %s: %w", f, err)
		}
		gone = append(gone, f)
	}
	if len(did) > 0 {
		t.logf("info", "Renamed %s.", someOf(did))
	}
	if len(gone) > 0 {
		t.logf("info", "Deleted %s.", someOf(gone))
	}
	t.mu.Lock()
	for _, r := range renames {
		t.Touched = appendUnique(t.Touched, r.To)
	}
	t.Dropped = slices.DeleteFunc(t.Dropped, func(f string) bool { // the plan says so too, and that was approved
		return slices.ContainsFunc(deletes, func(d string) bool { return shortRel(d) == f })
	})
	t.FileOpsFor, t.FileOpsRound = approved, max(t.Round, 1)
	t.saveLocked()
	t.mu.Unlock()
	return nil
}

// halfRenamed says whether the file at a rename's new path (p on disk) is this rename's own, cut off before the old
// file was removed: this round added it, and it still has exactly what the old one has.
func (t *Task) halfRenamed(rel, p string, old []byte) bool {
	t.mu.Lock()
	n := max(t.Round, 1)
	t.mu.Unlock()
	snapMu.Lock()
	added := readManifest(t.roundDir(n)).Files[shortRel(rel)] == "added"
	snapMu.Unlock()
	b, err := os.ReadFile(p)
	return added && err == nil && bytes.Equal(b, old)
}

// removeFile deletes a project file, keeping its content for the round so Undo
// can put it back.
func (t *Task) removeFile(rel string) error {
	rel = shortRel(rel)
	if err := t.snapshot(rel); err != nil {
		return err
	}
	t.markDeleted(rel)
	p, err := safeJoin(t.repoDir(), rel)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	pruneEmptyDirs(filepath.Dir(p), t.repoDir())
	return nil
}

// deletedFiles are the files that this round deleted and nobody wrote again since. A renamed file is not
// one of them while its new name is there: what it had can be read under that name.
func (t *Task) deletedFiles() []string {
	t.mu.Lock()
	n := max(t.Round, 1)
	var renames []PlanRename
	if t.Plan != nil {
		renames = slices.Clone(t.Plan.Rename)
	}
	t.mu.Unlock()
	moved := func(f string) bool {
		for _, r := range renames {
			rest, ok := strings.CutPrefix(f, shortRel(r.From)) // the file itself, or one in a renamed folder
			if !ok || rest != "" && rest[0] != '/' {
				continue
			}
			if p, err := safeJoinLexical(t.repoDir(), shortRel(r.To)+rest); err == nil {
				if _, err := os.Lstat(p); err == nil {
					return true
				}
			}
		}
		return false
	}
	snapMu.Lock()
	defer snapMu.Unlock()
	var out []string
	for f, what := range readManifest(t.roundDir(n)).Files {
		p, err := safeJoinLexical(t.repoDir(), f)
		if err != nil || what != "deleted" || moved(f) {
			continue
		}
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// deletedDir holds what the files deleted this round had.
func (t *Task) deletedDir() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return filepath.Join(t.roundDir(max(t.Round, 1)), "orig")
}

// deletedFile is the content that a file deleted this round had.
func (t *Task) deletedFile(rel string) ([]byte, error) {
	p, err := safeJoin(t.deletedDir(), rel)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

// markDeleted turns the round's "modified" entry for rel into "deleted".
func (t *Task) markDeleted(rel string) {
	t.mu.Lock()
	n := t.Round
	t.mu.Unlock()
	if n == 0 {
		n = 1
	}
	dir := t.roundDir(n)
	snapMu.Lock()
	defer snapMu.Unlock()
	m := readManifest(dir)
	if m.Files[rel] == "modified" {
		m.Files[rel] = "deleted"
		writeManifest(dir, m)
	} else if m.Files[rel] == "added" {
		delete(m.Files, rel) // added and removed in the same round: nothing to undo
		writeManifest(dir, m)
	}
}

// writeManifest saves a manifest that did not come from manifestToWriteLocked. snapMu is held.
func writeManifest(dir string, m roundManifest) {
	delete(lastManifests, dir)
	b, _ := json.Marshal(m)
	_ = writeFileAtomic(filepath.Join(dir, "manifest.json"), b, 0o644)
}

func appendUnique(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

// ---------- edit_file ----------

// applyEdit replaces the one place in content where oldText occurs with
// newText. Agent mode's edit_file tool uses it so a small change does not mean
// writing the whole file again. The old text must match exactly once; the
// error says what to do next, in words a small model can follow.
func applyEdit(content, oldText, newText string) (string, error) {
	// A file that uses CRLF throughout is matched with LF and gets CRLF back. A file with mixed
	// endings is matched as it is, so nothing outside the edit changes.
	crlf := strings.Contains(content, "\r\n") && strings.Count(content, "\r\n") == strings.Count(content, "\n")
	if crlf {
		content = strings.ReplaceAll(content, "\r\n", "\n")
	}
	if crlf || !strings.Contains(content, "\r\n") {
		oldText = strings.ReplaceAll(oldText, "\r\n", "\n")
		newText = strings.ReplaceAll(newText, "\r\n", "\n")
	}
	if strings.TrimSpace(oldText) == "" {
		return "", fmt.Errorf("old_text is empty: give the exact existing text to replace (use write_file to create a file, append_file to add to the end)")
	}
	if oldText == newText {
		return "", fmt.Errorf("old_text and new_text are the same, so nothing would change")
	}
	switch n := strings.Count(content, oldText); {
	case n == 1:
		out := strings.Replace(content, oldText, newText, 1)
		if crlf {
			out = strings.ReplaceAll(out, "\n", "\r\n")
		}
		return out, nil
	case n > 1:
		var at []string
		for i, from := 0, 0; i < 6 && from <= len(content); i++ {
			j := strings.Index(content[from:], oldText)
			if j < 0 {
				break
			}
			at = append(at, fmt.Sprint(1+strings.Count(content[:from+j], "\n")))
			from += j + len(oldText)
		}
		return "", fmt.Errorf("old_text matches %d places (lines %s). Include more surrounding lines so it matches exactly one place", n, strings.Join(at, ", "))
	}
	return "", fmt.Errorf("old_text was not found in the file. %s Copy the text exactly from read_file, including spaces and indentation", nearestLines(content, oldText))
}

// nearestLines points at the line of content that looks most like the first
// non-blank line of want, so the model can read that area and try again.
func nearestLines(content, want string) string {
	first := ""
	for _, l := range strings.Split(want, "\n") {
		if strings.TrimSpace(l) != "" {
			first = strings.TrimSpace(l)
			break
		}
	}
	if first == "" {
		return ""
	}
	lines := strings.Split(content, "\n")
	best, bestScore := -1, 0
	for i, l := range lines {
		l = strings.TrimSpace(l)
		score := 0
		switch {
		case l == first:
			score = 1000
		case strings.Contains(l, first) || (len(l) > 8 && strings.Contains(first, l)):
			score = 500
		default:
			for k := 0; k < len(l) && k < len(first) && l[k] == first[k]; k++ {
				score++
			}
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 || bestScore < 8 {
		return "Nothing like it is in the file."
	}
	lo, hi := best-2, best+4
	if lo < 0 {
		lo = 0
	}
	if hi > len(lines) {
		hi = len(lines)
	}
	near := strings.TrimSpace(lines[best])
	if len(near) > 100 {
		near = near[:cutRune(near, 100)] + "…"
	}
	return fmt.Sprintf("The nearest match is line %d: %q. Read lines %d-%d with read_file.", best+1, near, lo+1, hi)
}

// shrinkGuard refuses a write_file that cuts an existing file of more than
// shrinkGuardLines lines to less than half its size: that is almost always a
// model dropping code it was not asked to touch. The call can say "shrink":
// true when the file really is meant to get that much smaller.
const (
	shrinkGuardLines = 40
	shrinkGuardBytes = 4000 // or this long: a text may have few and long lines
)

// isSmall says that a file is short enough to see at a glance what a change took from it.
func isSmall(text string) bool {
	return strings.Count(text, "\n") < shrinkGuardLines && len(text) < shrinkGuardBytes
}

func shrinkRefusal(old, new string) string {
	if isSmall(old) || len(new)*2 >= len(old) {
		return ""
	}
	return fmt.Sprintf("error: not written. The file has %d bytes and this version has only %d, so most of it would be lost. To change part of a file use edit_file (old_text, new_text). If the file really should shrink this much, call write_file again with \"shrink\": true.", len(old), len(new))
}
