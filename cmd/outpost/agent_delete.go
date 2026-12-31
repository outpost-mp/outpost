package main

// Agent mode's delete_file. A fix can find that a file should not be there at all: a second copy, a leftover. Without
// this tool the agent emptied it and asked a person to delete it, and the task waited.
//
// A deletion goes through removeFile, as a plan's do: the round keeps what the file had, so Undo, a later try and
// "Changes" know of it, and the commit has it. The guards are those of the write tools, plus three: one file at a time and
// never a folder, no test in a run that is there to make tests or checks pass, and a long file that was there before is not
// taken away on the agent's word alone (deleteLoses).

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
)

var toolDeleteFile = agentTool{Name: "delete_file", Description: "Delete one project file. Use when: a file should not exist any more, such as a duplicate or one that nothing uses (read it first). Not for: folders, or emptying a file (never leave an empty file in place of a deleted one).",
	Params: objSchema([]string{"path"}, map[string]any{"path": str("path of the file relative to the project root")})}

func (a *agentRun) deleteFile(ctx context.Context, p string) string {
	t, repo := a.t, a.t.repoDir()
	if p == "" {
		return "error: path is required"
	}
	full, err := safeJoin(repo, p)
	if err != nil {
		return "error: " + err.Error()
	}
	if inGitDir(p) || inGitDir(behindLinks(repo, full)) {
		return "error: nothing in .git can be deleted"
	}
	if why := agentMayWrite(repo, p); why != "" {
		return why
	}
	st, err := os.Lstat(full)
	switch {
	case err != nil:
		return "error: no such file " + p + " (use list_files)"
	case st.IsDir():
		return "error: not deleted: " + p + " is a folder. Name one file; a folder goes with its last file"
	case !st.Mode().IsRegular():
		return "error: not deleted: " + p + " is not an ordinary file"
	case !slices.ContainsFunc(listRepo(repo), func(f repoFile) bool { return f.Path == shortRel(p) }):
		// Through a link to a folder, or in other letters on a disk that takes them for the same: git and the round's
		// record know the file by its own path only.
		return "error: not deleted: give the exact path that list_files shows"
	case st.Size() > maxLossRead:
		return "error: not deleted: " + p + " is too large for you to look at, so only a person deletes it"
	}
	if a.keepTests && (isTestPath(p) || len(changedTests([]string{p})) > 0) {
		return "error: not deleted: " + p + " is a test, and a test is not deleted to settle a failure or a remark. Fix the code, or change what is wrong in the test"
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return "error: " + p + " could not be read, so it was not deleted"
	}
	if !bytesLookBinary(b) && a.unread(p, string(b)) != "" {
		return "error: not deleted: you have not read all of " + p + ". Read it with read_file first, to see that nothing in it is lost"
	}
	own := t.roundManifestNow().Files[shortRel(p)] == "added" || a.c.addedByPull(ctx, t, p)
	loses := t.deleteLoses(p, string(b), own)
	if loses && a.c.nobodyWatches(t) {
		return "error: not deleted: " + p + " has the text of a long file that was there before this task, and that text is nowhere else, so only a person deletes it. Nobody is watching now: leave it as it is, and say in your final answer that it can go"
	}
	if err := t.removeFile(p); err != nil {
		return "error: " + err.Error()
	}
	rel := shortRel(p)
	t.mu.Lock()
	t.Touched = slices.DeleteFunc(t.Touched, func(f string) bool { return f == rel })
	if !own { // looked at again at the end: where its text went to may be gone too by then
		t.Dropped = appendUnique(t.Dropped, rel)
		delete(t.LossOK, rel) // a person's yes to an earlier deletion of it was not for this one
	}
	t.saveLocked()
	t.mu.Unlock()
	delete(a.seen, rel)
	a.noteWritten(p)
	if loses {
		return fmt.Sprintf("deleted %s. Its text was there before and is nowhere else now, so a person looks at the result before it is committed", p)
	}
	return "deleted " + p
}

// deleteLoses reports whether deleting the file, which has text now, takes away a long file whose text went nowhere
// else: what holdLosses looks for in a file that is cut down. own: this task brought the file, so only what it holds of
// files that were deleted before it counts.
func (t *Task) deleteLoses(rel, text string, own bool) bool {
	rel = shortRel(rel)
	files := t.roundChanges(t.askedPlan())
	if i := slices.IndexFunc(files, func(f changedFile) bool { return shortRel(f.path) == rel }); i >= 0 {
		files[i].after = ""
	} else {
		files = append(files, changedFile{path: rel, before: text})
	}
	t.mu.Lock()
	dropped := slices.Clone(t.Dropped)
	t.mu.Unlock()
	return slices.ContainsFunc(lossesIn(files), func(l FileLoss) bool {
		p := shortRel(l.Path)
		return !own && p == rel || p != rel && slices.Contains(dropped, p)
	})
}

// addedByPull reports whether the task's own open pull request brought the file: the base branch does not have it, so
// taking it out again loses nothing that was there. False when that cannot be told.
func (c *Controller) addedByPull(ctx context.Context, t *Task, rel string) bool {
	if c == nil || t.GitBranch == "" {
		return false
	}
	t.mu.Lock()
	pr, base := t.PR, t.GitBase
	t.mu.Unlock()
	p := c.getProject(t.ProjectID)
	if p == nil || pr == "" || base == "" {
		return false
	}
	out, err := c.taskGit(ctx, p, t, "diff", "--name-only", "--no-renames", "--diff-filter=A", "-z", "refs/remotes/origin/"+base+"...HEAD")
	return err == nil && slices.Contains(strings.Split(out, "\x00"), shortRel(rel))
}

// nobodyWatches reports whether a question of an agent would wait for nobody: the task was started by a schedule, or
// Outpost is reviewing, repairing or merging the task's pull request by itself. A person asked for the end of that, not
// to be there meanwhile. Task.CIFixRun is the round such a run is for; a person's next request or Try again ends it.
func (c *Controller) nobodyWatches(t *Task) bool {
	t.mu.Lock()
	unattended, own, only := t.Unattended, t.CIFixRun > 0 && t.CIFixRun == t.Round, t.reviewOnlyLocked()
	t.mu.Unlock()
	if unattended || own && only {
		return true
	}
	if !own || c == nil {
		return false
	}
	p := c.getProject(t.ProjectID)
	return p != nil && c.finishes(t, p)
}
