package main

// A branch and files of its own for each task (docs/roadmap/project-task-branches.md).
//
// In a project with GitTasks on, a task does not work in the project's own files. It gets its own copy of them in
// <task>/repo, made from the newest commit of the project's base branch, on a branch of its own that becomes one pull
// request. Follow-ups stay on that branch. So tasks start fresh, their work does not pile up in one pull request, and
// several tasks of one project can work at the same time: none of them sees or touches another's files.
//
// The copy is a git worktree of the project's repository, which costs only the files themselves. Its record is in
// projects/<id>/repo/.git/worktrees/<task id>. The ".git" file that git puts into a worktree is not kept: every call
// names both folders (taskGit), so nothing a task writes can point git elsewhere, the task's files are only its files
// for everything that lists, zips or sends them, and a data folder that moves needs no repair. The record is locked,
// because git would otherwise clear it away as one whose folder is gone.
//
// Locks, in this order: the task's slot, the project's gitMu, then a try (never a wait) for the project's slot.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// taskBranch names a new task's branch. It has no slash: a repository with a branch "outpost", the default name of a
// project's single branch, can have no "outpost/...".
func taskBranch(prompt, id string) string {
	s := slug(firstLine(strings.TrimSpace(prompt), 200))
	if len(s) > 40 {
		s = s[:40]
		if i := strings.LastIndexByte(s, '-'); i > 15 {
			s = s[:i] // whole words
		}
	}
	return strings.ReplaceAll("outpost-"+strings.Trim(s, "-")+"-"+id[max(0, len(id)-6):], "--", "-")
}

// taskSlot is what a task holds while it changes its files: the project's, or with files of its own only its own. nil
// for a task in no project.
func (c *Controller) taskSlot(t *Task) chan struct{} {
	p := c.getProject(t.ProjectID)
	if p == nil {
		return nil
	}
	if t.GitBranch == "" {
		return p.slot
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.slot == nil {
		t.slot = make(chan struct{}, 1)
	}
	return t.slot
}

// treeRecord is where git keeps what belongs to the task's copy: its HEAD and index.
func treeRecord(p *Project, t *Task) string {
	return filepath.Join(p.repoDir(), ".git", "worktrees", t.ID)
}

// taskGit runs git on the files the task works in: its own copy, or the project's.
func (c *Controller) taskGit(ctx context.Context, p *Project, t *Task, args ...string) (string, error) {
	if t.GitBranch == "" {
		return c.git(ctx, p, p.repoDir(), args...)
	}
	return c.git(ctx, p, t.repoDir(), append([]string{"--git-dir=" + treeRecord(p, t), "--work-tree=" + t.repoDir()}, args...)...)
}

// gitWho is the identity of commits git makes itself (merges), and the committer of a round's commit.
var gitWho = []string{"-c", "user.name=Outpost", "-c", "user.email=outpost@localhost"}

// prepareTree runs before a round is planned: it makes the copy of a task with files of its own, and brings its branch
// up to date for a follow-up. For a task that works in the project's files it makes sure they are on their branch.
// False: the task ended.
func (c *Controller) prepareTree(ctx context.Context, t *Task) bool {
	p := c.getProject(t.ProjectID)
	if p == nil {
		return true
	}
	if t.GitBranch == "" {
		p.mu.Lock()
		parked := p.GitParked != ""
		p.mu.Unlock()
		if !parked {
			return ctx.Err() == nil
		}
		select { // no task works in parked files, so whoever has them is done in a moment
		case p.slot <- struct{}{}:
			if err := c.unpark(ctx, p); err != nil {
				t.logf("warn", "Git: %v", err) // the run itself asks again, and fails then
			}
			<-p.slot
		case <-ctx.Done():
		}
		return ctx.Err() == nil
	}
	slot := c.taskSlot(t)
	select {
	case slot <- struct{}{}: // else a stopped run of this same task is still ending
	case <-ctx.Done():
		return false
	}
	defer func() { <-slot }()
	if ctx.Err() != nil {
		return false
	}
	if err := c.restoreTree(ctx, t); err != nil {
		c.failTask(t, err)
		return false
	}
	t.mu.Lock()
	round, ready := t.Round, t.GitRound
	t.mu.Unlock()
	if ready >= round {
		return true
	}
	var err error
	if ready == 0 {
		err = c.makeTree(ctx, p, t)
	} else {
		c.updateTree(ctx, p, t)
	}
	if ctx.Err() != nil {
		return false // half made: the next run makes it again
	}
	if err != nil {
		c.failTask(t, fmt.Errorf("the task could not get its copy of the repository: %w", err))
		return false
	}
	t.mu.Lock()
	t.GitRound = round
	t.saveLocked()
	t.mu.Unlock()
	return true
}

func (t *Task) gitNote(level, f string, a ...any) {
	t.logf(level, f, a...)
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: fmt.Sprintf(f, a...)})
}

// fetchBranch brings origin/<branch> up to date. The caller holds gitMu.
func (c *Controller) fetchBranch(ctx context.Context, p *Project, branch string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	_, err := c.git(ctx, p, p.repoDir(), "fetch", "--quiet", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch)
	return err
}

// makeTree makes the task's copy from the newest commit of its base branch.
func (c *Controller) makeTree(ctx context.Context, p *Project, t *Task) error {
	p.gitMu.Lock()
	defer p.gitMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	repo, base := p.repoDir(), "refs/remotes/origin/"+t.GitBase
	fetched := c.fetchBranch(ctx, p, t.GitBase)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if fetched != nil {
		if _, err := c.git(ctx, p, repo, "rev-parse", "--verify", "-q", base); err != nil {
			return fetched
		}
	}
	c.forgetTree(ctx, p, t) // what a try that was cut off left
	if err := os.RemoveAll(t.repoDir()); err != nil {
		return err
	}
	// Git names its record after the folder it is given; the files go into <task>/repo with the next command.
	tmp := filepath.Join(t.dir, t.ID)
	defer os.RemoveAll(tmp)
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if _, err := c.git(ctx, p, repo, "worktree", "add", "--quiet", "--lock", "--no-checkout", "--no-track", "-b", t.GitBranch, tmp, base); err != nil {
		return err
	}
	if _, err := os.Stat(treeRecord(p, t)); err != nil {
		return err
	}
	if err := os.MkdirAll(t.repoDir(), 0o755); err != nil {
		return err
	}
	if _, err := c.taskGit(ctx, p, t, "reset", "--quiet", "--hard"); err != nil {
		return err
	}
	flattenRepoLinks(t.repoDir())
	sha, err := c.taskGit(ctx, p, t, "rev-parse", "--short", "HEAD")
	if err != nil {
		return err
	}
	seeded := len(listRepo(t.repoDir())) > 0
	t.mu.Lock()
	t.Seeded = t.Seeded || seeded
	t.mu.Unlock()
	if fetched != nil {
		t.gitNote("warn", "Could not get the newest %s (%v). This task starts from the last one Outpost has, %s, on branch %s.", t.GitBase, fetched, sha, t.GitBranch)
	} else {
		t.gitNote("info", "Started from the newest %s (%s) on branch %s.", t.GitBase, sha, t.GitBranch)
		c.parkFiles(ctx, p, t)
	}
	return nil
}

var gitSHA = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

// clearTreeLocks removes the lock files of a git command that was killed in the task's copy: with one left, nothing is
// committed there again. The caller holds the task's slot and gitMu, so no git command is at work in it.
func clearTreeLocks(p *Project, t *Task) {
	if t.GitBranch != "" {
		_ = os.Remove(filepath.Join(treeRecord(p, t), "index.lock"))
		_ = os.Remove(filepath.Join(treeRecord(p, t), "HEAD.lock"))
	}
}

// updateTree brings the task's branch up to date before a follow-up is planned: with what others pushed to it, and
// with what came into the base branch since. Nothing here fails the task: what cannot be merged stays out, and the
// thread says so.
func (c *Controller) updateTree(ctx context.Context, p *Project, t *Task) {
	pr := c.taskPull(ctx, p, t) // before the lock: a slow server must not hold up the project's other tasks
	p.gitMu.Lock()
	defer p.gitMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	clearTreeLocks(p, t)
	c.dropMerge(ctx, p, t)
	if st, err := c.taskGit(ctx, p, t, "status", "--porcelain"); err != nil || st != "" {
		t.logf("info", "Git: the last request left changes that are not committed, so the branch is not brought up to date with %s first.", t.GitBase)
		return
	}
	defer func() { flattenRepoLinks(t.repoDir()) }()
	if err := c.fetchBranch(ctx, p, t.GitBase); err != nil {
		t.gitNote("warn", "Could not get the newest %s (%v). This request goes on from what the branch has.", t.GitBase, err)
		return
	}
	c.parkFiles(ctx, p, t)
	if c.startOver(ctx, p, t, pr) || ctx.Err() != nil {
		return
	}
	if c.fetchBranch(ctx, p, t.GitBranch) == nil { // it fails when the branch was never pushed or is deleted by now
		c.mergeIn(ctx, p, t, t.GitBranch, "pushed to this branch by others")
	}
	c.mergeIn(ctx, p, t, t.GitBase, "from "+t.GitBase)
}

// dropMerge takes back a merge that a restart cut off, before new work is done on top of it. Edits outside the merge
// stay, or it fails and exportRound commits nothing. The caller holds the task's slot and gitMu.
func (c *Controller) dropMerge(ctx context.Context, p *Project, t *Task) {
	if c.halfMerged(p, t) {
		_, _ = c.taskGit(ctx, p, t, "merge", "--abort")
	}
}

func (c *Controller) halfMerged(p *Project, t *Task) bool {
	dir := filepath.Join(p.repoDir(), ".git")
	if t.GitBranch != "" {
		dir = treeRecord(p, t)
	}
	_, err := os.Stat(filepath.Join(dir, "MERGE_HEAD"))
	return err == nil
}

// mergeIn merges origin/<branch> into the task's branch, or leaves everything as it was, and says so in the thread.
func (c *Controller) mergeIn(ctx context.Context, p *Project, t *Task, branch, what string) {
	n, err := c.mergeRemote(ctx, p, t, branch, t.GitBranch)
	if err != nil {
		t.gitNote("warn", "%s %s could not be merged without a conflict, so this request goes on without them. The pull request may need a hand-made merge.", countOf(n, "commit"), what)
	} else if n > 0 {
		t.gitNote("info", "Merged %s %s.", countOf(n, "new commit"), what)
	}
}

// mergeRemote merges origin/<branch>, as it was fetched last, into the branch the task works on, and says how many
// commits that brought. After an error nothing has changed, and n is how many there are. The caller holds the task's
// slot and gitMu, and everything of the task's is committed.
func (c *Controller) mergeRemote(ctx context.Context, p *Project, t *Task, branch, into string) (n int, err error) {
	ref := "refs/remotes/origin/" + branch
	out, err := c.taskGit(ctx, p, t, "rev-list", "--count", "HEAD.."+ref)
	n, _ = strconv.Atoi(strings.TrimSpace(out))
	if err != nil || n == 0 {
		return 0, nil
	}
	if branch == t.GitBranch { // everything of the task's is in HEAD, so these are somebody else's
		t.mu.Lock()
		t.GitOthers = true
		t.saveLocked()
		t.mu.Unlock()
	}
	// A Stop does not end git in the middle of these: they take a moment and would leave a half-merged copy.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	args := append(append([]string{}, gitWho...), "merge", "--quiet", "--no-edit", "-m", "Merge "+branch+" into "+into, ref)
	if _, err = c.taskGit(ctx, p, t, args...); err != nil {
		if _, aerr := c.taskGit(ctx, p, t, "merge", "--abort"); aerr != nil && t.GitBranch != "" {
			_, _ = c.taskGit(ctx, p, t, "reset", "--quiet", "--hard") // the project's own files may have edits by hand, a task's copy has none
		}
	}
	return n, err
}

// pushRound pushes the task's commits to the branch. When the server refuses because others pushed to that branch
// (GitHub's "Update branch" button does), their commits are merged in first; they are never overwritten.
func (c *Controller) pushRound(ctx context.Context, p *Project, t *Task, branch string) error {
	for try := 1; ; try++ {
		out, err := c.taskGit(ctx, p, t, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
		if err == nil {
			return nil
		}
		if m := workflowRefused.FindStringSubmatch(out); m != nil {
			return workflowRefusal{file: m[1], err: err}
		}
		if try == 3 {
			return err
		}
		n, merr := func() (int, error) {
			p.gitMu.Lock()
			defer p.gitMu.Unlock()
			if c.fetchBranch(ctx, p, branch) != nil {
				return 0, nil
			}
			n, merr := c.mergeRemote(ctx, p, t, branch, branch)
			if t.GitBranch != "" {
				flattenRepoLinks(t.repoDir())
			} else {
				flattenRepoLinks(p.repoDir())
			}
			return n, merr
		}()
		if merr != nil {
			return fmt.Errorf("others pushed %s to %s that conflict with this work. Theirs are untouched and the work is kept here: merge the two by hand, or ask for a follow-up that leaves those lines alone", countOf(n, "commit"), branch)
		}
		if n == 0 {
			return err // refused for another reason
		}
		t.gitNote("info", "Merged %s pushed to this branch by others. The tests did not run on the result.", countOf(n, "new commit"))
	}
}

// waitingCommits says whether an earlier round's commit never reached the server, because its push failed.
func (c *Controller) waitingCommits(ctx context.Context, p *Project, t *Task, branch, base string) bool {
	run := func(args ...string) string {
		out, _ := c.taskGit(ctx, p, t, args...)
		return strings.TrimSpace(out)
	}
	t.mu.Lock()
	missing := t.GitRetry != ""
	t.mu.Unlock()
	if missing {
		return true
	}
	if n, _ := strconv.Atoi(run("rev-list", "--count", "HEAD", "--not", "--remotes=origin")); n == 0 {
		return false
	}
	t.mu.Lock()
	open := t.PR != ""
	t.mu.Unlock()
	if run("rev-parse", "-q", "--verify", "refs/remotes/origin/"+branch) != "" && (t.GitBranch == "" || open) {
		return true
	}
	// A branch that only follows the base (startOver) has nothing to show yet.
	return run("rev-parse", "HEAD^{tree}") != run("rev-parse", "refs/remotes/origin/"+base+"^{tree}")
}

// taskPull looks up what became of the task's pull request; nothing when it has none or the server does not say.
func (c *Controller) taskPull(ctx context.Context, p *Project, t *Task) pullFacts {
	t.mu.Lock()
	pr := t.PR
	t.mu.Unlock()
	if pr == "" {
		return pullFacts{}
	}
	st, _ := c.askPull(ctx, p, pr)
	return st
}

// askPull looks up a pull request of the project's repository by its address.
func (c *Controller) askPull(ctx context.Context, p *Project, link string) (pullFacts, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	h, err := c.repoHost(ctx, p)
	if err != nil {
		return pullFacts{}, err
	}
	return h.pullFacts(ctx, link)
}

// startOver is for a follow-up on a task whose pull request was merged. The branch goes on from the newest base
// branch: a commit with exactly the base branch's files, on top of both. A squashed merge leaves the branch's own
// commits unknown to the base, where an ordinary merge can end in conflicts with the task's own work, and the next
// pull request would show that work again. Being on top of both, it can be pushed without force.
func (c *Controller) startOver(ctx context.Context, p *Project, t *Task, st pullFacts) bool {
	if !st.Merged || st.Base != t.GitBase || !gitSHA.MatchString(st.MergedAs) || !gitSHA.MatchString(st.Head) {
		return false
	}
	base := "refs/remotes/origin/" + t.GitBase
	// The base that was fetched must have the merge: it may have come a moment after the fetch, and going on from a base
	// without the task's work would take that work out again.
	if _, err := c.git(ctx, p, p.repoDir(), "merge-base", "--is-ancestor", st.MergedAs, base); err != nil {
		return false
	}
	head, err := c.taskGit(ctx, p, t, "rev-parse", "HEAD")
	if err != nil {
		return false
	}
	if head != st.Head { // commits that were not in it: only when others added theirs on top before it was merged is nothing of ours left out
		if _, err := c.git(ctx, p, p.repoDir(), "merge-base", "--is-ancestor", head, st.Head); err != nil {
			return false
		}
	}
	args := append(append([]string{}, gitWho...), "commit-tree", base+"^{tree}", "-p", head, "-p", base, "-m", "Go on from "+t.GitBase+" after "+st.Link+" was merged")
	sha, err := c.taskGit(ctx, p, t, args...)
	if err != nil {
		return false
	}
	if _, err := c.taskGit(context.WithoutCancel(ctx), p, t, "reset", "--quiet", "--hard", sha); err != nil {
		t.gitNote("warn", "Git: %v", err)
		return false
	}
	t.mu.Lock()
	t.PR, t.PRFrom = "", t.Round
	t.MergedSHA, t.GitOthers, t.FinishStopped, t.GitRetry = "", false, "", ""
	t.saveLocked()
	t.mu.Unlock()
	t.gitNote("info", "The last pull request was merged, so this request goes on from the newest %s and gets a pull request of its own.", t.GitBase)
	return true
}

// dropTree forgets a deleted task's copy: git's record of it and its branch here. A branch that was pushed stays on
// the remote.
func (c *Controller) dropTree(t *Task) {
	p := c.getProject(t.ProjectID)
	if p == nil || t.GitBranch == "" {
		return
	}
	p.gitMu.Lock()
	defer p.gitMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c.forgetTree(ctx, p, t)
}

func (c *Controller) forgetTree(ctx context.Context, p *Project, t *Task) {
	if err := os.RemoveAll(treeRecord(p, t)); err != nil {
		log.Printf("task %s: its git record was not removed: %v", t.ID, explainErr(err))
	}
	_, merge := mergeCopy(p, t)
	_ = os.RemoveAll(merge)
	for _, ref := range []string{"refs/heads/" + t.GitBranch, "refs/remotes/origin/" + t.GitBranch} {
		if _, err := c.git(ctx, p, p.repoDir(), "rev-parse", "--verify", "-q", ref); err == nil {
			if _, err := c.git(ctx, p, p.repoDir(), "update-ref", "-d", ref); err != nil {
				log.Printf("task %s: %v", t.ID, err)
			}
		}
	}
}

// ---------- the project's own files ----------
//
// With a copy per task nothing writes into projects/<id>/repo any more, but the project chat, the file list and the
// download read it. It is "parked" on the newest base branch after each fetch, unless something would be lost or
// disturbed: work that is not committed or not on the remote, or a task from before that works in it.

// parkFiles puts the project's files at the newest base branch. The caller holds gitMu; t is for the log.
func (c *Controller) parkFiles(ctx context.Context, p *Project, t *Task) {
	select {
	case p.slot <- struct{}{}:
		defer func() { <-p.slot }()
	default:
		return
	}
	p.mu.Lock()
	on, base, was := p.GitTasks, p.GitBase, p.GitParked
	p.mu.Unlock()
	if !on || base != t.GitBase {
		return
	}
	c.mu.Lock()
	var mates []*Task
	for _, o := range c.tasks {
		if o.ProjectID == p.ID && o.GitBranch == "" {
			mates = append(mates, o)
		}
	}
	c.mu.Unlock()
	for _, o := range mates {
		if taskActive(o) {
			return
		}
	}
	repo := p.repoDir()
	if why := c.ownWork(ctx, p); why != "" {
		t.logf("info", "The project's own files stay as they are, because they have %s. The project chat and the project's file list show those, not the newest %s. Tasks are not affected.", why, base)
		return
	}
	if was == "" {
		cur, err := c.git(ctx, p, repo, "symbolic-ref", "--short", "HEAD")
		if err != nil {
			return
		}
		p.mu.Lock()
		p.GitParked = strings.TrimSpace(cur) // saved first: a branch that is named here and still checked out does no harm
		p.mu.Unlock()
		if err := p.save(); err != nil {
			return
		}
	}
	if _, err := c.git(ctx, p, repo, "checkout", "--quiet", "--detach", "refs/remotes/origin/"+base); err != nil {
		t.logf("info", "The project's own files were not brought up to date: %v", err)
	}
	flattenRepoLinks(repo)
}

// ownWork says what the project's own files have that the remote does not, "" when nothing.
func (c *Controller) ownWork(ctx context.Context, p *Project) string {
	st, err := c.git(ctx, p, p.repoDir(), "status", "--porcelain")
	if err != nil {
		return "a state git cannot read"
	}
	if st != "" {
		return "changes that are not committed"
	}
	out, err := c.git(ctx, p, p.repoDir(), "rev-list", "--count", "HEAD", "--not", "--remotes=origin")
	if n, _ := strconv.Atoi(strings.TrimSpace(out)); err != nil || n > 0 {
		return countOf(n, "commit") + " that " + map[bool]string{true: "is", false: "are"}[n == 1] + " not pushed"
	}
	return ""
}

// unpark puts the project's files back on the branch they were on, for a task that works in them. The caller holds the
// project's slot.
func (c *Controller) unpark(ctx context.Context, p *Project) error {
	p.mu.Lock()
	branch := p.GitParked
	p.mu.Unlock()
	if branch == "" {
		return nil
	}
	p.gitMu.Lock()
	defer p.gitMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := c.git(ctx, p, p.repoDir(), "checkout", "--quiet", branch); err != nil {
		return fmt.Errorf("the project's files could not go back to branch %s: %w", branch, err)
	}
	flattenRepoLinks(p.repoDir())
	p.mu.Lock()
	p.GitParked = ""
	p.mu.Unlock()
	return p.save()
}

// checkGitTasks refuses a branch per task where the branches could never leave the controller: the next task starts
// from the remote's base branch and would not have the work of the one before.
func checkGitTasks(tasks, push bool, gitURL string) error {
	if tasks && (gitURL == "" || !push) {
		return errors.New("a new branch for each task needs a git repository and pushing turned on: the next task starts from the repository, so work that is not pushed would be missing there")
	}
	return nil
}

// refuseTreeProject answers a request that would change the project's own files by hand, which no task commits.
func (p *Project) refuseTreeProject(w http.ResponseWriter) bool {
	p.mu.Lock()
	on := p.GitTasks
	p.mu.Unlock()
	if on {
		writeJSON(w, 409, map[string]string{"error": "this project's files come from its repository, and each task changes them on a branch of its own: ask for the change as a task"})
	}
	return on
}
