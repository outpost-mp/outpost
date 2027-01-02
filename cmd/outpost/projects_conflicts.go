package main

// A task's pull request that conflicts with its base branch (docs/roadmap/finish-pull-requests.md).
//
// A server runs no checks on such a pull request and will not merge it, so the watch on the checks (projects_ci.go)
// asks about it at every look: after a push, while checks run and while a merge waits. The task then takes the newest
// base branch in, has the planner solve each conflicting place, runs its tests and pushes. It counts as one of the
// attempts to fix the checks (Project.ciLimit) and its calls count towards the spending caps like any other.
//
// The merge stays open only for as long as the conflicts are being solved: it is committed or taken back before the run
// goes on, and a run that a pause or a restart cuts off is taken back like a fix (Task.CIBack).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxConflictFiles  = 10
	maxConflictHunks  = 30
	maxConflictFile   = 2 << 20
	conflictAround    = 20 // lines shown before and after a conflict
	conflictAsksAgain = 1
)

// mergeState is what the server says about merging a watched commit.
type mergeState int

const (
	mergeFine     mergeState = iota // it can be merged, or nothing says otherwise
	mergeUnknown                    // the server has not worked it out, or did not answer
	mergeClaimed                    // the server says it conflicts, but the base has nothing new here, or could not be fetched
	mergeConflict                   // it conflicts with the base branch, which has commits the branch lacks
)

// conflictState asks about the task's own pull request at commit sha. A pull request that is gone, closed or at another
// commit is for the checks and the merge to speak about, so it is "fine" here.
func (c *Controller) conflictState(ctx context.Context, h codeHost, p *Project, t *Task, sha string) (mergeState, hostPull) {
	t.mu.Lock()
	link, branch, base := t.PR, t.GitBranch, t.GitBase
	t.mu.Unlock()
	if link == "" || branch == "" {
		return mergeFine, hostPull{}
	}
	pr, err := h.Pull(ctx, pullNumberOf(link))
	switch {
	case errors.Is(err, errNoPull) || errors.Is(err, errPullUnreadable):
		return mergeFine, pr
	case err != nil:
		return mergeUnknown, pr
	case !pr.Open || pr.Merged || !pr.SameRepo || pr.Branch != branch || pr.Base != base || pr.SHA != sha:
		return mergeFine, pr
	case !pr.Conflicts:
		if pr.MergeUnknown {
			return mergeUnknown, pr
		}
		return mergeFine, pr
	}
	// The server may still be saying what was true before the last push: only a base with something new to take in
	// counts.
	if c.newestBase(p, base) == "" {
		return mergeClaimed, pr
	}
	out, err := c.taskGit(ctx, p, t, "rev-list", "--count", sha+"..refs/remotes/origin/"+base)
	if n, _ := strconv.Atoi(strings.TrimSpace(out)); err != nil || n == 0 {
		return mergeClaimed, pr
	}
	return mergeConflict, pr
}

// conflictStop says why a conflict is left to a person.
func (c *Controller) conflictStop(t *Task, round int, sha, why string) {
	t.mu.Lock()
	link, base, branch := t.PR, t.GitBase, t.GitBranch
	t.mu.Unlock()
	rest := fmt.Sprintf("conflicts with %s, and Outpost did not solve it: %s. Take %s into %s by hand, or send a follow-up", base, why, base, branch)
	msg := fmt.Sprintf("Pull request #%d %s.", pullNumberOf(link), rest)
	t.logf("warn", "%s", msg)
	t.mu.Lock()
	if t.Round == round {
		t.CIStopped = sha // the later look (projects_conflicts_later.go) does not try this commit again
		t.saveLocked()
	}
	t.mu.Unlock()
	p := c.getProject(t.ProjectID)
	switch {
	case p != nil && c.finishes(t, p):
		c.finishStopped(t, round, sha, "it "+rest)
	case c.reviewStopped(t, round, "it "+rest):
	default:
		c.ciGaveUp(t, round, sha, msg)
		c.notifyTask(t, "failed", msg)
	}
}

// conflictFound starts the run that solves a conflict, as ciFailed starts a fix.
func (c *Controller) conflictFound(t *Task, p *Project, sha string, round int) {
	limit := p.ciLimit()
	t.actMu.Lock()
	defer t.actMu.Unlock()
	idle := t.idle()
	t.mu.Lock()
	if t.Round != round || !idle || t.deleted {
		t.mu.Unlock()
		return
	}
	if t.CIRound != round {
		t.CIRound, t.CIFixes, t.CITried = round, 0, nil
	}
	n, plan, base := t.CIFixes, t.Plan, t.GitBase
	if n < limit && plan != nil {
		t.CIBack = &ciWatch{SHA: sha, Round: round}
		t.CIStopped = ""
		t.CIFixes++
		t.CIFixRun = round
		t.Status = "queued"
		t.saveLocked()
	}
	t.mu.Unlock()
	switch {
	case plan == nil:
		c.conflictStop(t, round, sha, "the task has no plan to work from")
		return
	case n >= limit:
		c.conflictStop(t, round, sha, fmt.Sprintf("its %d fix attempts are used up", limit))
		return
	}
	t.gitNote("warn", "The pull request conflicts with %s. Outpost takes %s in and solves the conflict, attempt %d of %d.", base, base, n+1, limit)
	c.startTask(t, func(ctx context.Context, t *Task) { c.conflictRun(ctx, t, p, plan, sha, round) })
}

func (c *Controller) conflictRun(ctx context.Context, t *Task, p *Project, plan *Plan, sha string, round int) {
	slot := c.taskSlot(t)
	if slot == nil {
		return // the project was deleted
	}
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-slot }()
	if ctx.Err() != nil || c.holdForProject(t) {
		return
	}
	// Whatever ends this run, no half-made merge is left behind: the task's copy holds nothing but its commits.
	undo := func() {
		p.gitMu.Lock()
		defer p.gitMu.Unlock()
		if !c.halfMerged(p, t) {
			return
		}
		quiet, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := c.taskGit(quiet, p, t, "merge", "--abort"); err != nil {
			_, _ = c.taskGit(quiet, p, t, "reset", "--quiet", "--hard")
		}
		flattenRepoLinks(t.repoDir())
	}
	defer undo()
	stopped := func(why string) {
		if ctx.Err() != nil {
			return
		}
		undo() // before it is said: by then the task's files are as they were
		t.actEnd("bad", "Solving the conflict: "+firstLine(why, 120))
		t.endCIRun(round)
		c.conflictStop(t, round, sha, why)
	}
	if !t.statusUnlessStopped(ctx, "fixing") {
		return
	}
	t.mu.Lock()
	base, branch := t.GitBase, t.GitBranch
	t.mu.Unlock()
	t.actBegin("Solving the conflict with "+base, "")
	if err := c.restoreTree(ctx, t); err != nil {
		stopped(err.Error())
		return
	}
	files, err := c.startConflictMerge(ctx, p, t, sha)
	if err != nil {
		stopped(err.Error())
		return
	}
	retries := 0
	for {
		err = c.solveConflicts(ctx, t, plan, files)
		if err != nil && isNodeProblem(err) && c.waitPlannerBack(ctx, t, err, &retries) {
			continue
		}
		break
	}
	switch {
	case errors.Is(err, errCancelled) || ctx.Err() != nil:
		return
	case err != nil:
		stopped(firstLine(err.Error(), 300))
		return
	}
	if err := c.commitConflictMerge(ctx, p, t, files); err != nil {
		stopped("the merge could not be committed: " + firstLine(err.Error(), 200))
		return
	}
	t.mu.Lock()
	t.CIBack = nil // from here on a pause holds the task like any other: Resume tests and pushes the merge
	t.saveLocked()
	t.mu.Unlock()
	var names []string
	for _, f := range files {
		names = append(names, f.path)
	}
	said := "Took " + base + " into " + branch
	if len(names) > 0 {
		said += " and solved the conflicts in " + fewOf(names)
	}
	t.actEnd("ok", said)
	t.gitNote("info", "%s. Now the tests run.", said)
	c.testAndFix(ctx, t)
	t.mu.Lock()
	finished := t.Status == "done"
	t.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if !finished {
		if t.idle() {
			c.conflictStop(t, round, sha, "the task failed after it was solved, so nothing was pushed")
		}
		return
	}
	if !c.exportRound(t, p) {
		c.conflictStop(t, round, sha, "it is solved here, but was not pushed")
	}
}

type conflictFile struct {
	path   string
	text   string // with the markers until solved
	solved bool
}

// startConflictMerge merges the newest base branch into the task's branch and leaves the conflicting files for
// solveConflicts, with a marker for what both started from (diff3).
func (c *Controller) startConflictMerge(ctx context.Context, p *Project, t *Task, sha string) ([]conflictFile, error) {
	p.gitMu.Lock()
	defer p.gitMu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute) // a Stop must not end git in the middle of it
	defer cancel()
	clearTreeLocks(p, t)
	c.dropMerge(ctx, p, t)
	if c.halfMerged(p, t) { // a run that was killed while it wrote the solved files
		_, _ = c.taskGit(ctx, p, t, "reset", "--quiet", "--hard")
	}
	// A run that was killed or paused right after it committed its merge: the merge is made again.
	if first, err := c.taskGit(ctx, p, t, "rev-parse", "--verify", "-q", "HEAD^1"); err == nil && strings.TrimSpace(first) == sha {
		if _, err := c.taskGit(ctx, p, t, "rev-parse", "--verify", "-q", "HEAD^2"); err == nil {
			if st, err := c.taskGit(ctx, p, t, "status", "--porcelain"); err == nil && strings.TrimSpace(st) == "" {
				_, _ = c.taskGit(ctx, p, t, "reset", "--quiet", "--hard", sha)
			}
		}
	}
	if !c.unchangedSince(ctx, p, t, sha) {
		return nil, errors.New("the task's files are no longer those of the commit on the pull request")
	}
	if err := c.fetchBranch(ctx, p, t.GitBase); err != nil {
		return nil, fmt.Errorf("the newest %s could not be fetched: %w", t.GitBase, err)
	}
	args := append(append([]string{}, gitWho...), "-c", "merge.conflictStyle=diff3", "merge", "--quiet", "--no-commit", "--no-ff", "refs/remotes/origin/"+t.GitBase)
	_, merr := c.taskGit(ctx, p, t, args...)
	flattenRepoLinks(t.repoDir())
	list, err := c.taskGit(ctx, p, t, "ls-files", "-u", "-z")
	if err != nil {
		return nil, err
	}
	stages, mode := map[string]string{}, map[string]string{}
	var order []string
	for _, e := range strings.Split(list, "\x00") {
		meta, path, ok := strings.Cut(e, "\t") // "<mode> <hash> <stage>"
		f := strings.Fields(meta)
		if !ok || len(f) != 3 {
			continue
		}
		if stages[path] == "" {
			order = append(order, path)
		}
		stages[path] += f[2]
		if mode[path] == "" || !strings.HasPrefix(f[0], "100") {
			mode[path] = f[0]
		}
	}
	if merr != nil && len(order) == 0 {
		return nil, fmt.Errorf("git could not merge it: %w", merr)
	}
	if len(order) > maxConflictFiles {
		return nil, fmt.Errorf("%d files conflict, which is more than Outpost takes on", len(order))
	}
	ignored := loadIgnore(t.repoDir()).each()
	var files []conflictFile
	for _, path := range order {
		name := clip(oneLine(path), 120)
		if !strings.Contains(stages[path], "2") || !strings.Contains(stages[path], "3") {
			return nil, fmt.Errorf("%s was deleted on one side and changed on the other", name)
		}
		if !strings.HasPrefix(mode[path], "100") {
			return nil, fmt.Errorf("%s is a link or another repository", name)
		}
		full, err := safeJoin(t.repoDir(), path)
		if err != nil {
			return nil, err
		}
		if st, err := os.Lstat(full); err != nil || !st.Mode().IsRegular() || st.Size() > maxConflictFile {
			return nil, fmt.Errorf("%s is too large to solve", name)
		}
		b, err := os.ReadFile(full)
		if err != nil {
			return nil, err
		}
		if strings.IndexByte(string(b), 0) >= 0 || ignored(path) {
			return nil, fmt.Errorf("%s is not a file a model may read and write as text", name)
		}
		// Without markers (a file .gitattributes keeps git from merging) the text is one side alone, not a merge.
		if _, err := conflictHunks(strings.Split(string(b), "\n")); err != nil {
			return nil, fmt.Errorf("git does not merge %s line by line", name)
		}
		files = append(files, conflictFile{path: path, text: string(b)})
	}
	return files, nil
}

// commitConflictMerge writes the solved files and commits the merge.
func (c *Controller) commitConflictMerge(ctx context.Context, p *Project, t *Task, files []conflictFile) error {
	p.gitMu.Lock()
	defer p.gitMu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	for _, f := range files {
		// Not t.writeFile: it would keep the text with the markers for Undo. The merge is not undone with a round.
		if err := writeRepoFile(t.repoDir(), f.path, f.text); err != nil {
			return err
		}
		if _, err := c.taskGit(ctx, p, t, "add", "--", ":(literal)"+f.path); err != nil {
			return err
		}
	}
	args := append(append([]string{}, gitWho...), "commit", "--quiet", "--no-verify", "-m", "Merge "+t.GitBase+" into "+t.GitBranch)
	_, err := c.taskGit(ctx, p, t, args...)
	return err
}

// conflictHunk is one conflicting place. ours is the task's side, theirs the base branch's, base what both started from.
type conflictHunk struct {
	from, to           int // the lines it replaces, the markers with them
	ours, base, theirs []string
}

// conflictHunks reads the diff3 markers of a file. It refuses markers that are not in the shape git writes.
func conflictHunks(lines []string) ([]conflictHunk, error) {
	bad := errors.New("its conflict markers could not be read")
	mark := func(l, m string) bool {
		l = strings.TrimSuffix(l, "\r")
		return l == m || strings.HasPrefix(l, m+" ")
	}
	var out []conflictHunk
	var h *conflictHunk
	part := 0
	for i, l := range lines {
		switch {
		case mark(l, "<<<<<<<"):
			if h != nil {
				return nil, bad
			}
			h, part = &conflictHunk{from: i}, 0
		case h != nil && part == 0 && mark(l, "|||||||"):
			part = 1
		case h != nil && part == 1 && strings.TrimSuffix(l, "\r") == "=======":
			part = 2
		case h != nil && mark(l, ">>>>>>>"):
			if part != 2 {
				return nil, bad
			}
			h.to = i + 1
			out, h = append(out, *h), nil
		case h != nil:
			switch part {
			case 0:
				h.ours = append(h.ours, l)
			case 1:
				h.base = append(h.base, l)
			default:
				h.theirs = append(h.theirs, l)
			}
		}
	}
	if h != nil || len(out) == 0 {
		return nil, bad
	}
	return out, nil
}

// linesLost says what a solution leaves out that it must not: with nothing there before, every line either side added;
// otherwise a whole side's additions, when the answer is only the other side.
func linesLost(h conflictHunk, got []string) string {
	trimmed := func(lines []string) []string {
		var out []string
		for _, l := range lines {
			if s := strings.TrimSpace(l); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	o, b, th, g := trimmed(h.ours), trimmed(h.base), trimmed(h.theirs), trimmed(got)
	missing := func(from []string) string {
		for _, l := range from {
			if !slices.Contains(b, l) && !slices.Contains(g, l) {
				return clip(l, 200)
			}
		}
		return ""
	}
	if len(b) == 0 {
		return firstNonEmpty(missing(o), missing(th))
	}
	// An answer that is empty, or what was there before both changes, drops both.
	if len(o) > 0 && len(th) > 0 && (len(g) == 0 || slices.Equal(g, b)) {
		return firstNonEmpty(missing(o), missing(th), clip(o[0], 200))
	}
	if slices.Equal(g, o) && !slices.Equal(th, b) {
		return missing(th)
	}
	if slices.Equal(g, th) && !slices.Equal(o, b) {
		return missing(o)
	}
	return ""
}

// linesBack is a line that one side took out and that is there again because the answer is only the other side; "" for none.
func linesBack(h conflictHunk, got []string) string {
	trimmed := func(lines []string) (out []string) {
		for _, l := range lines {
			if s := strings.TrimSpace(l); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	o, b, th, g := trimmed(h.ours), trimmed(h.base), trimmed(h.theirs), trimmed(got)
	other := th
	if !slices.Equal(g, o) {
		if other = o; !slices.Equal(g, th) {
			return ""
		}
	}
	for _, l := range b {
		if slices.Contains(g, l) && !slices.Contains(other, l) {
			return clip(l, 200)
		}
	}
	return ""
}

const (
	resolvedOpen  = "<<<RESOLVED>>>"
	resolvedClose = "<<<END>>>"
)

const conflictSystem = `You solve one place where two changes to a file conflict in git. You are shown the lines both started from, the lines as the NEWER BASE BRANCH has them, and the lines as THIS TASK has them.
Write the lines that must stand there now, so that what both changes did is kept. Never drop one side's work. Change nothing that neither side changed.
Answer with exactly those lines between a line "` + resolvedOpen + `" and a line "` + resolvedClose + `", with their indentation, without conflict markers and without the lines shown around them.`

// resolvedLines is what stands between the answer's two marker lines.
func resolvedLines(answer string) ([]string, bool) {
	lines := strings.Split(strings.ReplaceAll(answer, "\r\n", "\n"), "\n")
	from := -1
	for i, l := range lines {
		switch strings.TrimSpace(l) {
		case resolvedOpen:
			from = i + 1
		case resolvedClose:
			if from >= 0 {
				return lines[from:i], true
			}
		}
	}
	return nil, false
}

// solveConflicts has the planner solve each conflicting place, one at a time, and writes the solutions into the files'
// texts. A file it has been through stays solved, so a call again after a lost node goes on where it was.
func (c *Controller) solveConflicts(ctx context.Context, t *Task, plan *Plan, files []conflictFile) error {
	total := 0
	for i := range files {
		f := &files[i]
		name := clip(oneLine(f.path), 120)
		lines := strings.Split(f.text, "\n")
		if f.solved {
			continue
		}
		hunks, err := conflictHunks(lines)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if total += len(hunks); total > maxConflictHunks {
			return fmt.Errorf("there are more than %d conflicting places", maxConflictHunks)
		}
		crlf := strings.Contains(f.text, "\r\n")
		solved := make([][]string, len(hunks))
		for n, h := range hunks {
			got, err := c.solveHunk(ctx, t, plan, name, lines, h)
			if err != nil {
				return err
			}
			if crlf {
				for j := range got {
					got[j] += "\r"
				}
			}
			solved[n] = got
		}
		for n := len(hunks) - 1; n >= 0; n-- {
			lines = slices.Concat(lines[:hunks[n].from], solved[n], lines[hunks[n].to:])
		}
		f.text, f.solved = strings.Join(lines, "\n"), true
	}
	return nil
}

func (c *Controller) solveHunk(ctx context.Context, t *Task, plan *Plan, name string, lines []string, h conflictHunk) ([]string, error) {
	part := func(l []string) string { return strings.ReplaceAll(strings.Join(l, "\n"), "\r", "") }
	user := fmt.Sprintf("File: %s\n\nWhat this task was asked to do:\n%s\n\nLines before the place:\n%s\n\n=== What both started from ===\n%s\n=== As the newer base branch has it ===\n%s\n=== As this task has it ===\n%s\n=== End ===\n\nLines after the place:\n%s",
		name, clipText(roundRequestText(t), 3000), part(lines[max(0, h.from-conflictAround):h.from]), part(h.base), part(h.theirs), part(h.ours), part(lines[h.to:min(len(lines), h.to+conflictAround)]))
	if budget := c.plannerBudget(t); len(user) > budget*2/3 {
		return nil, fmt.Errorf("a conflicting place in %s is too large for the planner", name)
	}
	again := ""
	for try := 0; ; try++ {
		if ctx.Err() != nil {
			return nil, errCancelled
		}
		resp, err := c.plannerCall(ctx, t, llmRequest{System: conflictSystem, User: user + again, MaxTokens: t.plannerOut(16000, cloudWriteOut), MinTokens: writeNeed, Temperature: 0.1, Label: "Solving a conflict in " + name})
		if err != nil {
			return nil, err
		}
		got, ok := resolvedLines(resp.Text)
		why := ""
		switch {
		case !ok || resp.Cut:
			why = "there was no complete answer between the two marker lines"
		case slices.ContainsFunc(got, func(l string) bool {
			return strings.HasPrefix(l, "<<<<<<<") || strings.HasPrefix(l, "|||||||") || strings.HasPrefix(l, ">>>>>>>")
		}):
			why = "the answer still had conflict markers"
		default:
			if lost := linesLost(h, got); lost != "" {
				why = "the answer left out this line, which must be kept: " + lost
			} else if back := linesBack(h, got); back != "" {
				why = "the answer still has this line, which one of the two changes took out: " + back
			} else {
				return got, nil
			}
		}
		t.logf("warn", "Solving a conflict in %s: %s.", name, why)
		if try >= conflictAsksAgain {
			// Both only added: one after the other loses nothing, and the tests judge the result.
			if ok && len(strings.TrimSpace(part(h.base))) == 0 {
				t.logf("warn", "Both sides only added lines in %s, so both are kept, one after the other.", name)
				var both []string
				for _, l := range slices.Concat(h.theirs, h.ours) {
					both = append(both, strings.TrimSuffix(l, "\r"))
				}
				return both, nil
			}
			return nil, fmt.Errorf("the planner did not solve a place in %s: %s", name, why)
		}
		again = "\n\nYour last answer was not used: " + why + ". Answer again."
	}
}
