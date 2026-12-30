package main

// Removing the copy of the repository that a finished task keeps (docs/roadmap/remove-merged-task-copies.md).
//
// A week after a task's pull request has merged, and only when everything in <task>/repo is in that pull request, the
// files go (and result.zip, which is a zip of them). git's record of the copy and the task's branch stay, so anything
// that looks at the task's files, or works in them again, gets them back with one checkout first (restoreTree), without
// the network. Whatever cannot be told for sure keeps the copy.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

const (
	treeKeep       = 7 * 24 * time.Hour // after the merge was seen, and after the files were last used
	treeSweepFirst = 30 * time.Minute   // after a new version has had its trial (update_trial.go)
	treeSweepEvery = 6 * time.Hour
)

// noTreeTidy: nothing is removed, from restoreAllTrees until this process is replaced.
var noTreeTidy atomic.Bool

func (c *Controller) treeLoop() {
	for wait := treeSweepFirst; ; wait = treeSweepEvery {
		time.Sleep(wait)
		c.tidyTrees(context.Background(), time.Now())
	}
}

// tidyTrees removes the copies that may go.
func (c *Controller) tidyTrees(ctx context.Context, now time.Time) {
	c.mu.Lock()
	var tasks []*Task
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock()
	for _, t := range tasks {
		c.tidyTree(ctx, t, now)
	}
}

// finishedTree says whether the task's work is over, as far as the task itself knows.
func finishedTree(t *Task) (pr string, ok bool) {
	if t.running() {
		return "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ok = t.GitBranch != "" && !t.TreeGone && !t.deleted && t.Status == "done" && t.PR != "" && t.CIFixRun == 0 && t.GitRound > 0 && t.GitRound >= t.Round
	return t.PR, ok
}

// tidyTree removes one task's copy, when it may go. The first time its pull request is seen merged only starts the week.
func (c *Controller) tidyTree(ctx context.Context, t *Task, now time.Time) {
	pr, ok := finishedTree(t)
	p := c.getProject(t.ProjectID)
	if !ok || p == nil {
		return
	}
	t.mu.Lock()
	seen, since, keptAt := t.TreeMerged == pr, t.TreeSince, t.treeKeptAt
	t.mu.Unlock()
	if seen && (now.Sub(since) < treeKeep || now.Sub(keptAt) < 24*time.Hour) {
		return
	}
	st, err := c.askPull(ctx, p, pr)
	if err != nil || !st.Merged || st.Base != t.GitBase || !gitSHA.MatchString(st.Head) || !gitSHA.MatchString(st.MergedAs) {
		return
	}
	if !seen {
		t.mu.Lock()
		t.TreeMerged, t.TreeSince = pr, now
		t.saveLocked()
		t.mu.Unlock()
		return
	}

	if !t.actMu.TryLock() { // somebody is asking something of the task
		return
	}
	defer t.actMu.Unlock()
	slot := c.taskSlot(t)
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	default:
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	// Never a wait for gitMu: treeMu below is what every look at the task takes, and another task's checkout holds gitMu
	// for minutes. The next sweep tries again.
	if !p.gitMu.TryLock() {
		return
	}
	err = c.fetchBranch(ctx, p, t.GitBase)
	p.gitMu.Unlock()
	if err != nil {
		return
	}
	t.treeMu.Lock()
	defer t.treeMu.Unlock()
	if noTreeTidy.Load() || !p.gitMu.TryLock() {
		return
	}
	defer p.gitMu.Unlock()
	if again, ok := finishedTree(t); !ok || again != pr {
		return
	}
	t.mu.Lock()
	used := t.TreeSince
	t.mu.Unlock()
	if now.Sub(used) < treeKeep {
		return
	}
	if err := c.treeIsPushed(ctx, p, t, st); err != nil {
		t.mu.Lock()
		said := t.treeKept
		t.treeKept, t.treeKeptAt = err.Error(), now
		t.mu.Unlock()
		if said != err.Error() { // not at every sweep: the task's own log keeps only its newest lines
			log.Printf("task %s: its copy of the files is kept: %v", t.ID, err)
		}
		return
	}
	// Saved before anything is removed: a controller that stops in the middle puts the files back when they are used.
	t.mu.Lock()
	t.TreeGone = true
	err = t.saveErrLocked()
	if err != nil || t.deleted {
		t.TreeGone = false
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()
	if err := os.RemoveAll(t.repoDir()); err != nil {
		log.Printf("task %s: its copy of the files was not removed in full: %v", t.ID, explainErr(err))
	}
	t.zipMu.Lock()
	_ = os.Remove(filepath.Join(t.dir, "result.zip"))
	t.zipMu.Unlock()
	t.logf("info", "Git: removed this task's copy of the files, a week after %s was merged. They come back when they are next used.", pr)
}

// treeIsPushed returns nil only when removing the task's copy loses nothing: each file in it is as the last commit has
// it, and that commit is in the merged pull request, whose merge the base branch has. The caller has just fetched the
// base branch, and holds the task's slot and gitMu.
func (c *Controller) treeIsPushed(ctx context.Context, p *Project, t *Task, st pullFacts) error {
	if c.halfMerged(p, t) {
		return errors.New("a merge in it is not finished")
	}
	on, err := c.taskGit(ctx, p, t, "symbolic-ref", "HEAD")
	if err != nil || on != "refs/heads/"+t.GitBranch {
		return errors.New("it is not on the task's branch")
	}
	changed, err := c.taskGit(ctx, p, t, "status", "--porcelain", "--untracked-files=all")
	if err != nil || changed != "" {
		return errors.New("it has changes that are not committed")
	}
	head, err := c.taskGit(ctx, p, t, "rev-parse", "HEAD")
	if err != nil || !gitSHA.MatchString(head) {
		return errors.New("git cannot read it")
	}
	if head != st.Head { // only when others added commits on top of the task's before it was merged
		if _, err := c.git(ctx, p, p.repoDir(), "merge-base", "--is-ancestor", head, st.Head); err != nil {
			return errors.New("it has commits that are not in the merged pull request")
		}
	}
	if _, err := c.git(ctx, p, p.repoDir(), "merge-base", "--is-ancestor", st.MergedAs, "refs/remotes/origin/"+t.GitBase); err != nil {
		return fmt.Errorf("the merge is not in %s", t.GitBase)
	}
	// status says nothing of ignored files, or of what is inside a submodule's folder: every file there is must be one
	// that git has.
	list, err := c.taskGit(ctx, p, t, "ls-files", "-z")
	if err != nil {
		return errors.New("git cannot list its files")
	}
	has := map[string]bool{}
	for _, f := range strings.Split(list, "\x00") {
		has[f] = true
	}
	root := t.repoDir()
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return errors.New("not all of it can be read")
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || !d.Type().IsRegular() || !has[filepath.ToSlash(rel)] {
			return fmt.Errorf("%s is not in the repository", filepath.ToSlash(rel))
		}
		return nil
	})
}

// restoreTree is called before a task's files are read or changed: it puts back a copy that tidyTree removed, and
// starts the week anew.
func (c *Controller) restoreTree(ctx context.Context, t *Task) error {
	if t.GitBranch == "" { // set when the task is made, and never changed
		return nil
	}
	t.treeMu.Lock()
	defer t.treeMu.Unlock()
	t.mu.Lock()
	gone, deleted := t.TreeGone, t.deleted
	// Also without the mark: an older version saves a task without it, and it would take the missing files for deleted.
	if !gone && t.GitRound > 0 {
		_, err := os.Stat(t.repoDir())
		gone = errors.Is(err, fs.ErrNotExist)
	}
	if !gone && t.TreeMerged != "" && time.Since(t.TreeSince) > time.Hour {
		t.TreeSince = time.Now()
		t.saveLocked()
	}
	t.mu.Unlock()
	if !gone || deleted {
		return nil
	}
	p := c.getProject(t.ProjectID)
	if p == nil {
		return nil
	}
	p.gitMu.Lock()
	defer p.gitMu.Unlock()
	t.mu.Lock()
	deleted = t.deleted // while this waited: its folder is not made again
	t.mu.Unlock()
	if deleted {
		return nil
	}
	// Not ended by a browser that goes away: half a checkout would be done again, but nothing needs that.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	clearTreeLocks(p, t)
	err := os.MkdirAll(t.repoDir(), 0o755)
	if err == nil {
		_, err = c.taskGit(ctx, p, t, "reset", "--quiet", "--hard")
	}
	if err == nil {
		flattenRepoLinks(t.repoDir())
		t.mu.Lock()
		t.TreeGone, t.TreeSince = false, time.Now()
		// On disk before anything works in the files: a mark that stayed would check them out again over that work.
		if err = t.saveErrLocked(); err != nil {
			t.TreeGone = true
		}
		t.mu.Unlock()
	}
	if err != nil {
		t.mu.Lock()
		said := t.treeErr
		t.treeErr = err.Error()
		t.mu.Unlock()
		if said != err.Error() { // once on the task's page, not at every look
			t.logf("warn", "Git: this task's copy of the files could not be made again: %v", explainErr(err))
		}
		return fmt.Errorf("this task's copy of the files could not be made again: %w", err)
	}
	return nil
}

// restoreAllTrees puts back every removed copy before the controller goes back to an older version, which would take
// the missing files for deleted ones. It fails when a copy that git can still make did not come back.
func (c *Controller) restoreAllTrees(ctx context.Context) error {
	noTreeTidy.Store(true)
	c.mu.Lock()
	var tasks []*Task
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock()
	for _, t := range tasks {
		err := c.restoreTree(ctx, t)
		if p := c.getProject(t.ProjectID); err != nil && p != nil {
			if _, serr := os.Stat(treeRecord(p, t)); serr == nil { // without git's record no version commits from it
				noTreeTidy.Store(false)
				return fmt.Errorf("task %s: %w", t.ID, err)
			}
		}
	}
	return nil
}

// withTree is for a request that reads a task's files.
func (c *Controller) withTree(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if t := c.getTask(r.PathValue("id")); t != nil {
			if err := c.restoreTree(r.Context(), t); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
		}
		h(w, r)
	}
}
