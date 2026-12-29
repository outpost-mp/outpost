package main

// Putting files back in a project that is linked to git. Its branch also gets the commits of others: what they pushed to
// it and what came into the base branch is taken in between requests (projects_trees.go), and the kept copies of the
// files know nothing of that. So before an undo those commits are looked at, and after one the versions that were on the
// branch before are noted as wanted, or the check for lost text (tasks_losses.go) would hold the next result for them.

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// roundTrailer is the last line of a round's commit (exportRound).
var roundTrailer = regexp.MustCompile(`(?m)^Outpost task (\S+), round (\d+)\s*\z`)

// gitProject is the task's project when it is linked to git and has a commit, else nil.
func (c *Controller) gitProject(ctx context.Context, t *Task) (*Project, error) {
	p := c.getProject(t.ProjectID)
	if p == nil || p.GitURL == "" {
		return nil, nil
	}
	if _, err := c.taskGit(ctx, p, t, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil {
		_, err = c.taskGit(ctx, p, t, "rev-parse", "--git-dir") // works in a repository that only has no commit yet
		return nil, err
	}
	return p, nil
}

// gitCommit is one commit as git log tells of it.
type gitCommit struct {
	sha   string
	at    int64
	task  string // whose round it is, "" for a commit of others and for a merge
	round int
	files []string
}

// gitCommits runs git log, newest first. more may hold --name-only.
func (c *Controller) gitCommits(ctx context.Context, p *Project, t *Task, more ...string) (out []gitCommit, err error) {
	s, err := c.taskGit(ctx, p, t, append([]string{"-c", "core.quotePath=false", "log", "--no-renames", "--format=%x1e%H%x1f%ct%x1f%B%x1f"}, more...)...)
	if err != nil {
		return nil, err
	}
	for _, rec := range strings.Split(s, "\x1e")[1:] {
		f := strings.SplitN(rec, "\x1f", 4)
		if len(f) < 4 {
			continue
		}
		k := gitCommit{sha: f[0]}
		k.at, _ = strconv.ParseInt(f[1], 10, 64)
		if m := roundTrailer.FindStringSubmatch(f[2]); m != nil {
			k.task = m[1]
			k.round, _ = strconv.Atoi(m[2])
		}
		for _, path := range strings.Split(f[3], "\n") {
			if q, err := strconv.Unquote(path); err == nil && strings.HasPrefix(path, `"`) {
				path = q // git quotes names with unusual characters
			}
			if path != "" {
				k.files = append(k.files, path)
			}
		}
		out = append(out, k)
	}
	return out, nil
}

// othersChanged refuses when the rounds in undo (ascending, all of one task) would put back a file that others' commits
// have changed since: the kept copy is from before them, so their work in that file would be gone, and the next commit
// would take it off the branch. pick: another version is written, not the kept copies.
func (c *Controller) othersChanged(t *Task, undo []keptRound, pick bool, done string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cannot := func(err error) error {
		return filesHeld{fmt.Sprintf("nothing was %s, because Outpost could not see whether others changed the same files since: %v. Try again in a moment", done, err)}
	}
	first := map[string]keptRound{} // the copy that an undo ends with
	for _, k := range undo {
		for path := range k.m.Files {
			if _, ok := first[path]; !ok {
				first[path] = k
			}
		}
	}
	for path, k := range first {
		if !pick && k.before(path) == t.fileNow(path) {
			delete(first, path) // it is like that already
		}
	}
	if len(first) == 0 {
		return nil
	}
	p, err := c.gitProject(ctx, t)
	if err != nil {
		return cannot(err)
	}
	if p == nil {
		return nil
	}
	// On a branch that the project's tasks share, a task's work can be committed with another one's round.
	shared, grep := t.GitBranch == "", "--grep=Outpost task "
	if !shared {
		grep += t.ID + ", round "
	}
	ours, err := c.gitCommits(ctx, p, t, "--fixed-strings", grep, "HEAD")
	if err != nil {
		return cannot(err)
	}
	// Commits of others say little by their own clock, so what counts is what came on top of the round's own commit: the
	// oldest one from the time the round wrote the file.
	since := map[string][]string{} // that commit, "" when there is none -> files
	for path, k := range first {
		sha, at := "", k.m.Times[path]
		for i := len(ours) - 1; i >= 0 && sha == ""; i-- {
			u := ours[i]
			if mine := u.task == t.ID && u.round >= k.n; mine && at.IsZero() || (mine || shared && u.task != "" && u.task != t.ID) && !at.IsZero() && u.at >= at.Unix() {
				sha = u.sha
			}
		}
		if sha != "" || shared && !at.IsZero() { // a task's own files that are not committed get no commits of others (updateTree)
			since[sha] = append(since[sha], path)
		}
	}
	line, err := c.taskGit(ctx, p, t, "rev-list", "--first-parent", "HEAD")
	if err != nil {
		return cannot(err)
	}
	var lost []string
	for sha, paths := range since {
		// Along the branch itself a merge shows as what it brought. That includes nothing of the task's own when its pull
		// request was squashed into the base branch (startOver).
		args := []string{"--name-only", "--first-parent", "-m"}
		if sha != "" {
			// When others merged the task's commits into their own line and this branch went forward to that, such a merge
			// shows the task's work as what it brought. Then the single commits are looked at.
			for _, u := range ours {
				if u.task != "" && !strings.Contains(line, u.sha) {
					args = []string{"--name-only", "--no-merges"}
				}
				if u.sha == sha {
					break
				}
			}
			args = append(args, sha+"..HEAD")
		} else { // not committed yet, or a while ago: only the time is known
			args = append(args, "-n", "1000", "HEAD")
		}
		commits, err := c.gitCommits(ctx, p, t, args...)
		if err != nil {
			return cannot(err)
		}
		changed := map[string]int64{}
		for _, k := range commits {
			if k.task == t.ID {
				continue
			}
			// The other tasks of a shared branch have kept copies, which laterWork looks at, until they are deleted.
			if mate := c.getTask(k.task); shared && mate != nil && mate.ProjectID == t.ProjectID && mate.GitBranch == "" {
				continue
			}
			for _, f := range k.files {
				changed[f] = max(changed[f], k.at)
			}
		}
		for _, path := range paths {
			if at, ok := changed[path]; ok && (sha != "" || at > first[path].m.Times[path].Unix()) {
				lost = append(lost, path)
			}
		}
	}
	if len(lost) == 0 {
		return nil
	}
	sort.Strings(lost)
	more := ""
	if len(lost) > 1 {
		more = " (and " + countOf(len(lost)-1, "other file") + ")"
	}
	return filesHeld{"nothing was " + done + ", because others changed " + lost[0] + more + " in the repository after this task did, and that work would be lost. Send a new request that says what to change"}
}

// acceptPutBack notes the files of the rounds just undone as wanted where the branch had that version before. One that
// it never had, such as the result of an earlier request that still waits for a person, goes on waiting.
func (c *Controller) acceptPutBack(t *Task, undone []keptRound) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	p, _ := c.gitProject(ctx, t)
	if p == nil {
		return
	}
	files, err := c.uncommitted(ctx, p, t, nil)
	if err != nil {
		log.Printf("task %s: %v", t.ID, explainErr(err)) // the next commit looks again
		return
	}
	sums := map[string]string{}
	var rels []string
	for _, f := range files {
		if isSmall(f.before) && f.was == 0 {
			continue // never a loss
		}
		if slices.ContainsFunc(undone, func(k keptRound) bool { return k.m.Files[f.path] != "" }) {
			rels, sums[f.path] = append(rels, f.path), contentSum(f.after)
		}
	}
	for batch := range slices.Chunk(rels, 100) {
		for _, rel := range c.onceCommitted(ctx, p, t, batch) {
			t.mu.Lock()
			t.wantedLocked(rel, sums[rel])
			t.mu.Unlock()
		}
	}
	t.mu.Lock()
	t.saveLocked()
	t.mu.Unlock()
}

// onceCommitted lists those of the files that the task's branch once had as they are now.
func (c *Controller) onceCommitted(ctx context.Context, p *Project, t *Task, rels []string) (out []string) {
	s, err := c.taskGit(ctx, p, t, append([]string{"hash-object", "--"}, rels...)...)
	oids := slices.DeleteFunc(strings.Split(s, "\n"), func(l string) bool { return !gitSHA.MatchString(l) }) // without warnings of git's
	if err != nil || len(oids) != len(rels) {
		log.Printf("task %s: could not look up the files put back: %v", t.ID, explainErr(err))
		return nil
	}
	s, err = c.taskGit(ctx, p, t, append([]string{"--literal-pathspecs", "log", "-m", "--raw", "--no-abbrev", "--no-renames", "-z", "--format=", "HEAD", "--"}, rels...)...)
	if err != nil {
		log.Printf("task %s: could not look up the files put back: %v", t.ID, explainErr(err)) // they may be held as a loss once
		return nil
	}
	had := map[string]bool{} // content and path
	fields := strings.Split(s, "\x00")
	for i := 0; i+1 < len(fields); i++ { // ":<mode> <mode> <old> <new> <status>", then the path
		if m := strings.Fields(fields[i][strings.LastIndexByte(fields[i], '\n')+1:]); len(m) == 5 && m[0][0] == ':' {
			i++
			had[m[2]+fields[i]], had[m[3]+fields[i]] = true, true
		}
	}
	for i, rel := range rels {
		if had[oids[i]+rel] {
			out = append(out, rel)
		}
	}
	return out
}

// wantedText is the newest kept version of a file that a person wanted as it was (wantedLocked).
func wantedText(rounds []keptRound, rel, sum string) (string, bool) {
	for i := len(rounds) - 1; i >= 0; i-- {
		if v := rounds[i].before(rel); v.exists && contentSum(v.content) == sum {
			return v.content, true
		}
	}
	return "", false
}
