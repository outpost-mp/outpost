package main

// What a fix of failing checks is given besides their log, what its attempts remember of each other, and the
// button for a task whose fixing an earlier version left stuck.

import (
	"context"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// fixAid is what a fix of failing checks adds to the prompts of fixOnce, for as long as it runs. t.mu guards it.
type fixAid struct {
	brief string // the code at the places the log names, and the task's own change
	plain bool   // answer in one request without tools: the attempt before used them and ended changing nothing
}

func (t *Task) setFixAid(a fixAid) {
	if p := recover(); p != nil { // running after a fault (crash.go)
		defer crashAfterCleanup("a CI fix", p)()
	}
	t.mu.Lock()
	t.fixAid = a
	t.mu.Unlock()
}

func (t *Task) theFixAid() fixAid {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.fixAid
}

const maxCITried = 6 // attempts an attempt is told about

// ciRemember notes what an attempt did, for the prompts of the later ones.
func (t *Task) ciRemember(f string, a ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.CITried = append(t.CITried, fmt.Sprintf(f, a...))
	if n := len(t.CITried); n > maxCITried {
		t.CITried = slices.Clone(t.CITried[n-maxCITried:])
	}
	t.saveLocked()
}

func (t *Task) ciTried() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.CITried)
}

var (
	// ciPlaceRe is a file and line as compilers, linters and test runners write them: a.go:12, a.ts(12,3), File "a.py", line 12.
	ciPlaceRe  = regexp.MustCompile(`([A-Za-z0-9_@./\\-]+\.[A-Za-z0-9]{1,8})(?::|\(|", line )(\d{1,7})`)
	ciUnusedRe = regexp.MustCompile(`(?i)\bis unused\b|\(U1000\)|declared (and|but) not used|declared but (its value is )?never (used|read)|is never used|no-unused-`)
)

const (
	ciPlaces  = 4  // places of the log whose code is shown
	ciContext = 25 // lines shown before and after each
)

type ciPlace struct {
	file string
	line int
}

// ciPlacesIn finds the places a log names among files. A runner's path has folders of its own in front, and some tools
// leave folders out, so the longest ending that names exactly one file counts.
func ciPlacesIn(log string, files []string) []ciPlace {
	var out []ciPlace
	for _, m := range ciPlaceRe.FindAllStringSubmatch(log, 2000) {
		named := path.Clean(strings.ReplaceAll(m[1], `\`, "/"))
		line, _ := strconv.Atoi(m[2])
		best, ties := "", 0
		for _, f := range files {
			if named != f && !strings.HasSuffix(named, "/"+f) && !strings.HasSuffix(f, "/"+named) {
				continue
			}
			n := min(len(f), len(named))
			switch {
			case n > min(len(best), len(named)) || best == "":
				best, ties = f, 0
			case n == min(len(best), len(named)):
				ties++
			}
		}
		if best == "" || ties > 0 || line < 1 {
			continue
		}
		near := func(p ciPlace) bool { return p.file == best && line >= p.line-ciContext && line <= p.line+ciContext }
		if !slices.ContainsFunc(out, near) {
			out = append(out, ciPlace{best, line})
		}
		if len(out) == ciPlaces {
			break
		}
	}
	return out
}

// ciBrief is what a fix of failing checks reads besides their log. Only files a model may see are shown.
func (c *Controller) ciBrief(ctx context.Context, p *Project, t *Task, log string, limit int) string {
	var files []string
	for _, f := range promptFiles(t.repoDir()) {
		files = append(files, f.Path)
	}
	var b strings.Builder
	if ciUnusedRe.MatchString(log) {
		b.WriteString("\n\nA check says that something is unused. First decide from what the user asked for whether it was meant to be used: " +
			"new code that does what was asked was usually just never called, so call it from where it belongs. Remove it only when nothing asked for needs it. " +
			"Do not silence the check.")
	}
	for _, at := range ciPlacesIn(log, files) {
		full, err := safeJoin(t.repoDir(), at.file)
		if err != nil {
			continue
		}
		if st, err := os.Lstat(full); err != nil || !st.Mode().IsRegular() || st.Size() > 4<<20 {
			continue
		}
		text, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		lines := strings.Split(string(text), "\n")
		if at.line > len(lines) {
			continue
		}
		fmt.Fprintf(&b, "\n\n%s around line %d, which a check names:\n", at.file, at.line)
		for i := max(0, at.line-1-ciContext); i < min(len(lines), at.line+ciContext); i++ {
			fmt.Fprintf(&b, "%d\t%s\n", i+1, clipText(lines[i], 300))
		}
	}
	if d := c.ciOwnChange(ctx, p, t, files); d != "" {
		b.WriteString("\n\nThis task's own change, which the checks judge:\n" + d)
	}
	return clipText(b.String(), limit)
}

// ciOwnChange is the diff of the task's branch against its base, "" when it cannot be told.
func (c *Controller) ciOwnChange(ctx context.Context, p *Project, t *Task, files []string) string {
	t.mu.Lock()
	base := t.GitBase
	t.mu.Unlock()
	if base == "" {
		p.mu.Lock()
		base = p.GitBase
		p.mu.Unlock()
	}
	if base == "" {
		return ""
	}
	span := "refs/remotes/origin/" + base + "...HEAD"
	list, err := c.taskGit(ctx, p, t, "diff", "--name-only", "--no-renames", "-z", span)
	if err != nil {
		return ""
	}
	args := []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", span, "--"}
	n := len(args)
	for _, f := range strings.Split(list, "\x00") {
		if slices.Contains(files, f) && len(args)-n < 100 {
			args = append(args, ":(literal)"+f)
		}
	}
	if len(args) == n {
		return ""
	}
	out, err := c.taskGit(ctx, p, t, args...)
	if err != nil {
		return ""
	}
	return out
}

const ciStuckMaxAge = 14 * 24 * time.Hour

// ciStuckRe are the events an earlier version ended its fixing with, without a way to go on.
var ciStuckRe = regexp.MustCompile(`^(CI fix failed: |CI fix: the planner proposed no change|CI still fails )`)

// offerStuckCI gives a task whose fixing ended so the Try again button (handleCIMore), when its copy holds nothing that
// is not committed.
func (c *Controller) offerStuckCI(ctx context.Context, t *Task) {
	p := c.getProject(t.ProjectID)
	if p == nil || !t.idle() {
		return
	}
	t.mu.Lock()
	round := t.Round
	// Only a task with a branch of its own: on a shared branch the newest commit may be another task's. A pull request
	// that was merged, or a task left alone for long, is finished business.
	stuck := t.Status == "done" && t.CIStopped == "" && t.CIFixRun == 0 && t.CIRound == round && t.CIFixes > 0 && !t.deleted &&
		t.GitBranch != "" && t.MergedSHA == "" && (t.PR == "" || t.TreeMerged != t.PR) &&
		(t.Ended == nil || time.Since(*t.Ended) < ciStuckMaxAge)
	if stuck {
		stuck = false
		for i := len(t.Messages) - 1; i >= 0; i-- {
			if m := t.Messages[i]; m.Kind == "event" && strings.HasPrefix(m.Text, "CI") {
				stuck = ciStuckRe.MatchString(m.Text) && m.CIMore == ""
				break
			}
		}
	}
	t.mu.Unlock()
	if !stuck {
		return
	}
	head, err := c.taskGit(ctx, p, t, "rev-parse", "HEAD")
	sha := strings.TrimSpace(head)
	if err != nil || !c.unchangedSince(ctx, p, t, sha) {
		return
	}
	c.ciGaveUp(t, round, sha, "CI fixing stopped on this pull request before. It can be tried again.")
}
