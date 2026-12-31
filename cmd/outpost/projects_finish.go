package main

// "Merge finished pull requests" (docs/roadmap/finish-pull-requests.md): when a project's owner switched it on, the
// watch on a task's checks (projects_ci.go) goes on to merge the task's own pull request once they are green.
//
// No model decides here. What is merged is the exact commit Outpost pushed and saw pass, into the base branch the owner
// chose, and every condition is read again right before. Text from outside (comments, logs, titles, other people's
// commits) can only hold a merge back: it can neither switch this on nor speak for one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

// finishGrant is the owner's standing yes. It covers one repository and one base branch as they were when it was given:
// with another owner, repository or base it no longer counts.
type finishGrant struct {
	By     string    `json:"by"`
	Remote string    `json:"remote"`
	Base   string    `json:"base"`
	At     time.Time `json:"at"`
}

// finishOnLocked reports whether the project merges its tasks' pull requests by itself. p.mu is held.
func (p *Project) finishOnLocked() bool {
	g := p.Finish
	return g != nil && p.GitBase != "" && owns(g.By, p.Owner) && g.Remote == p.GitURL && g.Base == p.GitBase && p.GitPush && p.GitPR && p.GitTasks
}

func (p *Project) finishOn() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.finishOnLocked()
}

// handleProjectFinish: POST /api/projects/{id}/finish {"on": true}. Only the owner at the web UI: neither an API token
// nor a program may give this standing yes.
func (c *Controller) handleProjectFinish(w http.ResponseWriter, r *http.Request) {
	u, p := c.me(r), c.getProject(r.PathValue("id"))
	if p == nil || !owns(u.ID, p.Owner) {
		writeJSON(w, 404, map[string]string{"error": msgNotFound})
		return
	}
	var req struct {
		On bool `json:"on"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if req.On {
		if !c.byHand(r) {
			writeJSON(w, 403, map[string]string{"error": "only the project's owner, signed in at the web page, can turn this on"})
			return
		}
		if _, err := c.host(r.Context(), p); err != nil {
			writeJSON(w, 409, map[string]string{"error": "Outpost cannot follow this repository's checks: " + err.Error()})
			return
		}
	}
	p.mu.Lock()
	if req.On && (!p.GitPush || !p.GitPR || !p.GitTasks || p.GitBase == "") {
		p.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "merging by itself needs pushing, pull requests and a branch for each task turned on, and a base branch"})
		return
	}
	was, base := p.finishOnLocked(), p.GitBase
	p.Finish = nil
	if req.On {
		p.Finish = &finishGrant{By: ownerID(u.ID), Remote: p.GitURL, Base: base, At: time.Now().UTC()}
	}
	p.mu.Unlock()
	if err := p.save(); err != nil {
		writeJSON(w, 500, map[string]string{"error": explainErr(err)})
		return
	}
	if was != req.On {
		c.auditAs(u.ID, u.Name, "", "project.finish_pulls", fmt.Sprintf("%s %s: %v", p.ID, base, req.On))
	}
	writeJSON(w, 200, map[string]bool{"finish_pulls": req.On})
}

// handleTaskFinish: POST /api/tasks/{id}/finish {"on": false} leaves this task's pull request to the person;
// {"on": true} takes that back, or looks again after Outpost stopped.
func (c *Controller) handleTaskFinish(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": msgNotFound})
		return
	}
	var req struct {
		On bool `json:"on"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	p := c.getProject(t.ProjectID)
	if p == nil || t.GitBranch == "" {
		writeJSON(w, 409, map[string]string{"error": "this task has no pull request of its own"})
		return
	}
	t.mu.Lock()
	merged, base := t.MergedSHA != "", t.BaseWatch
	if base != nil && (base.Round != t.Round || !merged && t.PR != "") {
		base = nil // a repair with a pull request of its own went on from there
	}
	t.mu.Unlock()
	if merged && base == nil {
		writeJSON(w, 409, map[string]string{"error": "its pull request is merged already"})
		return
	}
	if !req.On {
		t.mu.Lock()
		was := t.FinishOff
		t.FinishOff, t.FinishStopped, t.ReviewOnly = true, "", false
		t.saveLocked()
		t.mu.Unlock()
		if !was {
			text := "Outpost leaves this pull request to you: it does not merge it by itself."
			if base != nil {
				text = "Outpost leaves " + base.Base.Branch + " to you: this task no longer watches or repairs it."
			}
			t.addMsg(TaskMessage{Role: "event", Kind: "event", Finish: finishStoppedMsg, Text: text})
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if !owns(c.me(r).ID, p.Owner) || !c.byHand(r) {
		writeJSON(w, 403, map[string]string{"error": "only the project's owner, signed in at the web page, can turn this on"})
		return
	}
	if !p.finishOn() {
		writeJSON(w, 409, map[string]string{"error": "merging by itself is off: turn it on in Project settings, Repository"})
		return
	}
	if !t.idle() {
		writeJSON(w, 409, map[string]string{"error": "this task is still working: its pull request is looked at when it has finished"})
		return
	}
	if base != nil {
		b := *base.Base
		if v, _ := ciWatching.Load(t.ID); v == b.key() {
			writeJSON(w, 200, map[string]bool{"ok": true}) // it is looking
			return
		}
		b.Asked = true
		b.Reran, b.Moves, b.Red = false, 0, time.Time{}
		t.mu.Lock()
		t.FinishOff, t.FinishStopped, t.BaseFixes = false, "", 0
		round := t.Round
		t.saveLocked()
		t.mu.Unlock()
		t.addMsg(TaskMessage{Role: "event", Kind: "event", Finish: finishOnMsg, Text: "Looking at the checks on " + b.Branch + " again."})
		c.rewatch(t, p, ciWatch{SHA: firstNonEmpty(c.newestBase(p, b.Branch), b.Merge), Round: round, Base: &b}, 0)
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	head, err := c.taskGit(r.Context(), p, t, "rev-parse", "HEAD")
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	t.mu.Lock()
	t.FinishOff, t.FinishStopped, t.ReviewOnly = false, "", false
	if t.SelfReview != nil {
		t.SelfReview.Fixes = 0
	}
	round, link := t.Round, t.PR
	text := "Looking at the pull request again. Outpost merges it once its checks are green."
	if !slices.ContainsFunc(t.Messages, func(m TaskMessage) bool { return m.Finish != "" }) { // opened before it was turned on
		text = finishOnText(t.GitBase)
	}
	t.saveLocked()
	t.mu.Unlock()
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Finish: finishOnMsg, FinishPR: link, Text: text})
	sha := strings.TrimSpace(head)
	if v, ok := ciWatching.Load(t.ID); !ok || v != sha { // else the watch that runs sees the change
		c.rewatchCI(t, p, sha, round, 0)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

const (
	finishOnMsg      = "on"      // TaskMessage.Finish: it will be merged by itself, with a button to leave it to the person
	finishStoppedMsg = "stopped" // it was not, with a button to look again
)

func finishOnText(base string) string {
	return "Outpost merges it into " + base + " by itself once its checks are green and its own review finds nothing more to fix."
}

// finishes reports whether this task's pull request is one that Outpost merges by itself.
func (c *Controller) finishes(t *Task, p *Project) bool {
	p.mu.Lock()
	on := t.GitBranch != "" && p.finishOnLocked() && p.Finish.Base == t.GitBase // a task from before the base changed has the old one
	p.mu.Unlock()
	if !on {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.FinishOff && !t.ReviewOnly && t.PR != "" && owns(t.Owner, p.Owner)
}

// finishSay tells the thread, after a push, that the pull request will be merged by itself: once, and again after Outpost
// had stopped at an earlier commit.
func (c *Controller) finishSay(t *Task, p *Project) {
	if !c.finishes(t, p) {
		return
	}
	t.mu.Lock()
	said := ""
	for _, m := range t.Messages {
		if m.Finish != "" && !m.Superseded {
			said = m.Finish + " " + m.FinishPR
		}
	}
	pr := t.PR
	t.FinishStopped = ""
	t.saveLocked()
	t.mu.Unlock()
	if said == finishOnMsg+" "+pr {
		return
	}
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Finish: finishOnMsg, FinishPR: pr, Text: finishOnText(t.GitBase)})
}

// finishStopped says why Outpost does not merge the pull request, with the button that has it look again.
func (c *Controller) finishStopped(t *Task, round int, sha, why string) {
	t.mu.Lock()
	if t.Round != round {
		t.mu.Unlock()
		return
	}
	if t.ReviewOnly {
		t.ReviewOnly = false
		t.saveLocked()
		t.mu.Unlock()
		msg := "The review of the pull request stopped: " + why + "."
		t.logf("warn", "%s", msg)
		t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: msg})
		c.notifyTask(t, "failed", "Its pull request needs a look. "+msg)
		return
	}
	t.FinishStopped = sha
	t.saveLocked()
	t.mu.Unlock()
	msg := "Not merged: " + why + "."
	t.logf("warn", "%s", msg)
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: msg, Finish: finishStoppedMsg})
	c.notifyTask(t, "failed", "Its pull request needs a look. "+msg)
}

// checkFilesRe are files that say what the checks do. A change to them could turn them green by itself.
var checkFilesRe = regexp.MustCompile(`(?i)^(\.github/|\.gitea/|\.forgejo/|\.gitlab/|\.circleci/|\.buildkite/|\.woodpecker|\.drone\.|\.travis\.yml$|\.gitlab-ci\.ya?ml$|azure-pipelines|(.*/)?jenkinsfile)`)

// finishHeld is what about the task itself keeps its pull request for a person, "" when nothing does.
func (c *Controller) finishHeld(ctx context.Context, p *Project, t *Task, sha string) string {
	t.mu.Lock()
	why := ""
	switch {
	case t.HoldReason != "":
		why = "the task may hold text from outside (" + t.HoldReason + "), so a person decides"
	case t.MCPSteered:
		why = "a program connected over MCP answered or changed this task, so a person decides"
	case t.LinkAnswered:
		why = "its questions were answered through a notification link, which needs no sign-in, so a person decides"
	case t.GitOthers:
		why = "it has commits that somebody else pushed to the branch"
	case len(t.Losses) > 0:
		why = lossText(t.Losses)
	case t.Declined:
		why = "a command the task wanted to run was not approved, so the work may not be complete"
	case t.TestStatus == "failing":
		why = "the task's own tests fail"
	case t.BuildStatus == "failed":
		why = "the task's own build failed"
	}
	t.mu.Unlock()
	if why != "" {
		return why
	}
	if !c.unchangedSince(ctx, p, t, sha) {
		return "the task's files are no longer those of the commit that was checked"
	}
	out, err := c.taskGit(ctx, p, t, "diff", "--name-only", "--no-renames", "-z", "refs/remotes/origin/"+t.GitBase+"..."+sha)
	if err != nil {
		return "Outpost could not see which files it changes"
	}
	for _, f := range strings.Split(out, "\x00") {
		if checkFilesRe.MatchString(f) {
			return "it changes " + clip(oneLine(f), 120) + ", which is part of what the checks do, so green checks do not say enough"
		}
	}
	return ""
}

// finishLook is one look at a pull request that is to be merged. With neither wait nor stop, it can be.
type finishLook struct {
	pr       hostPull
	merged   bool          // it is already
	wait     string        // not yet, because of this
	patience time.Duration // how long that may take
	stop     string        // not by itself, because of this
	behind   bool          // the host wants the base branch merged in first
}

func (c *Controller) lookToFinish(ctx context.Context, h codeHost, p *Project, t *Task, sha string) finishLook {
	later := func(why string) finishLook { return finishLook{wait: why, patience: ciDeadline} }
	t.mu.Lock()
	n := pullNumberOf(t.PR)
	t.mu.Unlock()
	pr, err := h.Pull(ctx, n)
	l := finishLook{pr: pr}
	switch {
	case errors.Is(err, errNoPull) || errors.Is(err, errPullUnreadable):
		l.stop = err.Error()
	case err != nil:
		return later("the pull request could not be read: " + err.Error())
	case !pr.SameRepo || pr.Branch != t.GitBranch || pr.Base != t.GitBase:
		l.stop = fmt.Sprintf("the pull request is not the one from %s into %s any more", t.GitBranch, t.GitBase)
	case pr.SHA != sha:
		l.stop = fmt.Sprintf("its branch is at %s, not at %s, which Outpost checked", shortSHA(pr.SHA), shortSHA(sha))
	case pr.Merged:
		l.merged = true
	case !pr.Open:
		l.stop = "the pull request was closed"
	case pr.Draft:
		l.stop = "the pull request is a draft"
	}
	if l.stop != "" || l.merged {
		return l
	}
	if l.stop = c.finishHeld(ctx, p, t, sha); l.stop != "" {
		if ctx.Err() != nil {
			return later("the look at it took too long")
		}
		return l
	}
	switch {
	case pr.Conflicts:
		l.stop = fmt.Sprintf("it has conflicts with %s. A follow-up starts by bringing the branch up to date", pr.Base)
	case pr.Behind:
		l.behind = true
	case pr.Unsettled && h.Label() == "GitHub":
		return later("GitHub has not worked out yet whether it can be merged")
	case pr.Blocked:
		return finishLook{pr: pr, wait: "a rule of the repository (a required review or check) is not met", patience: ciNoChecks}
	}
	if l.stop != "" || l.behind {
		return l
	}
	res, err := h.Checks(ctx, sha)
	switch state, passed := checkState(res, err); {
	case passed:
	case err != nil || res.Pending:
		return later("its checks: " + state)
	default:
		l.stop = "its checks: " + state
		return l
	}
	switch other := (&projectPulls{c: c, ctx: ctx, p: p, uid: p.Owner}).otherResult(ctx, sha); {
	case other.failed:
		l.stop = other.line
	case other.bad:
		return later(other.line)
	}
	if l.stop != "" {
		return l
	}
	if reader, ok := h.(commentHost); ok {
		list, all, err := reader.Comments(ctx, n)
		switch {
		case errors.Is(err, errCommentsUnreadable):
			l.stop = err.Error()
		case err != nil:
			return later("the review comments could not be read: " + err.Error())
		case slices.ContainsFunc(list, reviewComment.open):
			l.stop = "a reviewer's comment on it is not resolved"
		case !all:
			l.stop = "it has more review comments than Outpost reads"
		}
	}
	return l
}

// open reports whether a reviewer still wants something: a comment on a line that is neither resolved nor outdated, or a
// review that asks for changes. Its text is not read for that.
func (m reviewComment) open() bool {
	return m.Kind == commentLine && !m.Resolved && !m.Outdated || m.Asks
}

// finisher is what the watch on one commit remembers between its looks.
type finisher struct {
	greens  int       // looks in a row that found the checks green
	since   time.Time // when wait was first said
	wait    string
	first   time.Time // when it first had to wait, whatever for
	refused int       // merges the host refused
	faults  int       // merges that failed because the host did not answer properly
	next    time.Time // not merged before this
}

// finish goes on with a pull request whose checks were just seen to pass. True: the watch on this commit is over.
func (c *Controller) finish(h codeHost, p *Project, t *Task, sha string, round int, f *finisher) bool {
	// A second workflow may start a moment after the first one is green: only two green looks in a row count.
	if f.greens++; f.greens < 2 {
		return false
	}
	if c.projectPaused(p.ID) { // nothing is merged, and the server is not asked more than whether the checks are green
		*f = finisher{greens: f.greens, refused: f.refused, faults: f.faults, next: f.next}
		return false
	}
	if time.Now().Before(f.next) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	l := c.lookToFinish(ctx, h, p, t, sha)
	if l.wait == "" && l.stop == "" && !l.behind && !l.merged {
		look, done := context.WithTimeout(context.Background(), 2*time.Minute)
		ok, err := c.reviewed(look, p, t, sha)
		late := look.Err() != nil
		done()
		switch {
		case late:
			l.wait, l.patience = "it took too long to see what the pull request changes", ciNoChecks
		case err != nil:
			l.stop = "Outpost could not see what the pull request changes: " + firstLine(err.Error(), 200)
		case ok:
		case c.startReview(t, p, sha, round):
			return true // it watches again when it is through
		default:
			l.wait, l.patience = "the task is working again", ciDeadline
		}
	}
	if l.wait == "" && l.stop == "" && !l.behind {
		before := ""
		if !l.merged && h.MergeMethod(ctx) == "rebase" { // else the merge is one commit, which knows what was before it
			before = c.newestBase(p, t.GitBase) // here, because it may wait for other tasks' git commands
		}
		l = c.finishMerge(h, p, t, sha, before, round, f)
	}
	if l.behind && c.finishes(t, p) {
		pushed, why := c.finishUpdate(p, t, round)
		if pushed {
			return true // with a watch of its own
		}
		if l.stop = why; why == "" {
			l.wait, l.patience = "the server says that its branch is out of date", ciNoChecks // it is not: the server lags
		}
	}
	switch {
	case !c.finishes(t, p):
		return true // switched off meanwhile
	case l.stop != "":
		c.finishStopped(t, round, sha, l.stop)
		return true
	case l.wait != "":
		if f.wait != l.wait {
			f.wait, f.since = l.wait, time.Now()
			t.logf("info", "Merging waits: %s.", l.wait)
		}
		if f.first.IsZero() {
			f.first = time.Now()
		}
		if time.Since(f.since) >= l.patience || time.Since(f.first) >= ciDeadline {
			c.finishStopped(t, round, sha, l.wait)
			return true
		}
		return false
	}
	return true
}

// finishMerge looks once more with every action of a person held off, for a few seconds as a rule, and merges.
func (c *Controller) finishMerge(h codeHost, p *Project, t *Task, sha, before string, round int, f *finisher) finishLook {
	t.actMu.Lock()
	defer t.actMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	t.mu.Lock()
	moved := t.Round != round || t.deleted
	t.mu.Unlock()
	if moved || !t.idle() {
		return finishLook{wait: "the task is working again", patience: ciDeadline} // the watch ends by itself
	}
	method := h.MergeMethod(ctx)
	l := c.lookToFinish(ctx, h, p, t, sha)
	if l.wait != "" || l.stop != "" || l.behind {
		return l
	}
	if now, ok := c.hostFor(ctx, p); !ok || now != h || !c.finishes(t, p) || c.accountOff(p.Owner) || c.getProject(p.ID) != p {
		return finishLook{stop: "the project's settings changed"}
	}
	if c.projectPaused(p.ID) {
		return finishLook{wait: "the project is paused", patience: ciDeadline}
	}
	by := "It was merged outside this task"
	if !l.merged {
		if err := h.Merge(ctx, l.pr.Number, sha, method); err != nil {
			// The answer may have been lost after the merge was made, and a host refuses for a moment while its base
			// branch moves: the next look tells.
			if mayPass(err) && f.faults < len(hostWaits) {
				f.next = time.Now().Add(hostWaits[f.faults])
				f.faults++
				return finishLook{wait: "the server had trouble with the merge: " + err.Error(), patience: ciDeadline}
			}
			if f.refused++; f.refused >= 3 {
				return finishLook{stop: err.Error()}
			}
			return finishLook{wait: "the merge did not go through: " + err.Error(), patience: ciDeadline}
		}
		by = "Merged by itself " + mergeMethodWords[method]
		if u := c.currentUser(p.Owner); u != nil {
			c.auditAs(u.ID, u.Name, "", "pull.merge", clipText(fmt.Sprintf("%s #%d into %s at %s by itself (project setting), task %s", h.Repo(), l.pr.Number, l.pr.Base, shortSHA(sha), t.ID), 400))
		}
	} else if f.refused+f.faults > 0 {
		by = "Merged by itself"
	}
	ours := !l.merged || f.refused+f.faults > 0
	t.mu.Lock()
	t.MergedSHA, t.FinishStopped, t.BaseWatch = sha, "", nil
	link := t.PR
	if t.BaseFixes > 0 && t.BaseFixIn == t.Round {
		before = t.BaseBefore // a repair: the branch was red just before it, because of this task
	}
	t.saveLocked()
	t.mu.Unlock()
	msg := fmt.Sprintf("Pull request #%d is in %s. %s: its checks were green on %s.", l.pr.Number, l.pr.Base, by, shortSHA(sha))
	if ours { // what a person merged is theirs to look after
		msg += " Outpost now watches the checks on " + l.pr.Base + "."
		w := ciWatch{Round: round, Since: time.Now(), Base: &baseWatch{Branch: l.pr.Base, Pull: l.pr.Number, PR: link, Head: sha, Before: before}}
		t.mu.Lock()
		t.BaseWatch = &w // before the button that ends it is shown
		t.saveLocked()
		t.mu.Unlock()
		c.rewatch(t, p, w, 0)
	}
	t.logf("info", "%s", msg)
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: msg, Finish: finishOnMsg})
	c.projectEvent(p, "git", fmt.Sprintf("Merged pull request #%d into %s: %s", l.pr.Number, l.pr.Base, clip(oneLine(t.Title), 100)))
	return l
}

const maxFinishUpdates = 5 // times in one round that the base branch is merged in because the host asks for it

// finishUpdate merges the newest base branch into the task's branch and pushes it, for a repository that merges only
// branches that are up to date. The checks then run again, with a new watch. Not pushed: why not, or "" when
// there was nothing to bring in.
func (c *Controller) finishUpdate(p *Project, t *Task, round int) (pushed bool, why string) {
	t.actMu.Lock()
	defer t.actMu.Unlock()
	t.mu.Lock()
	moved := t.Round != round || t.deleted
	if t.FinishUpdatesIn != round {
		t.FinishUpdatesIn, t.FinishUpdates = round, 0
	}
	n := t.FinishUpdates
	t.mu.Unlock()
	if moved || !t.idle() {
		return false, ""
	}
	if n >= maxFinishUpdates {
		return false, fmt.Sprintf("%s moved on %d times while the checks ran, and this repository merges only branches that are up to date", t.GitBase, maxFinishUpdates)
	}
	slot := c.taskSlot(t)
	if slot == nil {
		return false, ""
	}
	slot <- struct{}{} // the task is idle and actMu is held: at most a run that is just ending has it
	defer func() { <-slot }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute) // a person's action on the task waits for it
	defer cancel()
	brought, err := func() (int, error) {
		p.gitMu.Lock()
		defer p.gitMu.Unlock()
		clearTreeLocks(p, t)
		if err := c.fetchBranch(ctx, p, t.GitBase); err != nil {
			return 0, err
		}
		n, err := c.mergeRemote(ctx, p, t, t.GitBase, t.GitBranch)
		flattenRepoLinks(t.repoDir())
		if err != nil {
			return 0, fmt.Errorf("it has conflicts with the newest %s", t.GitBase)
		}
		return n, nil
	}()
	if err != nil {
		return false, err.Error()
	}
	if brought == 0 {
		return false, ""
	}
	if err := c.pushRound(ctx, p, t, t.GitBranch); err != nil {
		return false, "the branch could not be brought up to date: " + err.Error()
	}
	t.mu.Lock()
	t.FinishUpdates++
	t.saveLocked()
	t.mu.Unlock()
	head, err := c.taskGit(ctx, p, t, "rev-parse", "HEAD")
	if err != nil {
		return false, err.Error()
	}
	t.gitNote("info", "Brought the branch up to date with %s (%s), because this repository asks for it. The checks run again.", t.GitBase, countOf(brought, "commit"))
	go c.watchCI(t, p, strings.TrimSpace(head), round)
	return true, ""
}
