package main

// Peer review of finished subtasks.
// Split out of tasks.go; see that file for the task model and overview.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const reviewSystem = `You are a careful senior engineer reviewing a teammate's code for one subtask of a larger project. Check it against the subtask instructions and the project's interfaces: names, signatures, imports, file paths, data formats, and obvious bugs.

If the files are correct, answer with exactly:
<<<OK>>>

If something is wrong, output the corrected files, each one complete, and nothing else.
` + fileFormatHelp + `
Only output files that belong to this subtask. Do not rewrite code that is already correct. When the request shows a file as too long to write out again, change that file with edit blocks as described there, not as a complete file.

For a file that existed before, you are also shown what your teammate changed: lines that start with - were removed, lines that start with + were added. Check the removed lines too. A line that was removed although the instructions do not ask for it is a mistake: put it back.`

// reviewSubtask asks a different node to check a subtask's files and fix them.
// A review never fails the subtask: if no second node is free, the reviewer
// errors, or its answer looks broken, the writer's files are kept.
func (c *Controller) reviewSubtask(ctx context.Context, t *Task, spec PlanSubtask, writer string) {
	note := func(msg string) {
		t.mu.Lock()
		t.subtask(spec.ID).ReviewNote = msg
		t.saveLocked()
		t.mu.Unlock()
	}
	reviewer := ""
	spot := c.line.join(t.Owner)
	defer c.leaveLine(spot)
	deadline := time.Now().Add(2 * time.Minute)
	for reviewer == "" {
		woke := c.nodeWake.wait()
		scores := c.scoreNodes(c.taskWorkers(t))
		var ws nodeScore
		for _, s := range scores {
			if s.ID == writer {
				ws = s
			}
		}
		weak := 0
		for _, s := range scores {
			if s.ID != writer && s.Tiny {
				weak++
			}
		}
		scores = withoutTiny(scores)
		for _, s := range scores {
			if s.ID != writer && s.Tiny {
				weak-- // still among them, and counted below
			}
		}
		others := 0
		for _, s := range scores {
			switch {
			case s.ID == writer:
			case mayReview(ws, s):
				others++
			default:
				weak++
			}
		}
		// A reviewer at least as strong as the writer when one is free.
		c.wantReviewer(spot, ws, scores, writer)
		if w := pickReviewer(ws, c.inTurn(spot, c.freeScores(scores, writer))); w != "" && c.takeSlot(spot, w) {
			reviewer = w
			break
		}
		if others == 0 && weak > 0 {
			note("skipped: the other nodes' models are much smaller than the writer's")
			return
		}
		if others == 0 {
			note("skipped: no second node with a model")
			return
		}
		if time.Now().After(deadline) {
			note("skipped: no second node was free for 2 minutes")
			t.logf("warn", "%s: review skipped, no second node was free.", spec.ID)
			return
		}
		c.awaitTurn(ctx, spot, woke, time.Second)
		if ctx.Err() != nil {
			return
		}
	}
	defer c.releaseNode(reviewer)

	t.mu.Lock()
	st := t.subtask(spec.ID)
	st.Status, st.Reviewer = "reviewing", c.nodeLabel(reviewer)
	t.saveLocked()
	t.mu.Unlock()
	t.logf("info", "%s: reviewing on %s", spec.ID, c.nodeLabel(reviewer))

	ctxTokens := c.nodeCtx(reviewer)
	maxOut := 4096
	if maxOut > ctxTokens/2 {
		maxOut = ctxTokens / 2
	}
	budget := (ctxTokens-maxOut)*3 - len(reviewSystem) - 1500
	written, shown := reviewFiles(t, spec, budget*2/3)
	prompt := c.subtaskPromptWith(t, spec, budget-len(written), false)
	prompt = strings.Replace(prompt, "Write these files:", "Files in this subtask:", 1)
	t.mu.Lock()
	plan := t.Plan
	t.mu.Unlock()
	prompt += restOfProject(t.repoDir(), plan, spec, budget-len(written)-len(prompt))
	prompt += deletedText(t, budget-len(written)-len(prompt))
	user := prompt + "\nYour teammate wrote:\n" + written
	resp, err := c.nodeCall(ctx, t, reviewer, llmRequest{System: reviewSystem, User: user, MaxTokens: maxOut, Temperature: 0.1,
		Label: fmt.Sprintf("%s · review %s", t.Title, spec.ID), Sub: spec.ID}, false)
	if err != nil {
		if !errors.Is(err, errCancelled) {
			note("skipped: " + err.Error())
			t.logf("warn", "%s: review on %s failed (%v); keeping the original.", spec.ID, c.nodeLabel(reviewer), err)
		}
		return
	}
	if len(resp.FileBlocks())+len(resp.EditBlocks()) == 0 {
		if strings.Contains(resp.Text, "<<<OK>>>") {
			t.logf("info", "%s: approved by %s.", spec.ID, c.nodeLabel(reviewer))
		} else {
			note("reviewer gave no usable answer")
			t.logf("warn", "%s: %s gave no usable review; keeping the original.", spec.ID, c.nodeLabel(reviewer))
		}
		return
	}
	fixed := map[string]string{}
	short := map[string]bool{} // a reviewer is not asked again: how short its version may be is looked at below
	for _, f := range spec.Files {
		short[f] = true
	}
	refused := slices.Sorted(maps.Keys(shown.take(resp, spec.Files, nil, short, fixed)))
	for _, p := range refused {
		t.logf("warn", "%s: ignored %s's change of %s: it did not fit the file.", spec.ID, c.nodeLabel(reviewer), p)
	}
	var changed []string
	for _, p := range slices.Sorted(maps.Keys(fixed)) {
		orig, ok := shown[p]
		if !ok || fixed[p] == orig.text {
			continue
		}
		// Guard against a truncated rewrite from a small model.
		if strings.TrimSpace(fixed[p]) == "" || (len(orig.text) > 400 && len(fixed[p]) < len(orig.text)*2/5) {
			t.logf("warn", "%s: ignored %s's rewrite of %s (much shorter than the original, probably cut off).", spec.ID, c.nodeLabel(reviewer), p)
			refused = append(refused, p)
			continue
		}
		if err := t.writeFile(p, fixed[p]); err != nil {
			t.logf("warn", "%s: could not write %s's rewrite of %s: %v", spec.ID, c.nodeLabel(reviewer), p, explainErr(err))
			refused = append(refused, p)
			continue
		}
		changed = append(changed, p)
	}
	if len(changed) == 0 {
		if len(refused) > 0 { // it did not approve: it wanted changes that were not made
			t.logf("warn", "%s: %s's changes were not used; keeping the original.", spec.ID, c.nodeLabel(reviewer))
			return
		}
		t.logf("info", "%s: approved by %s.", spec.ID, c.nodeLabel(reviewer))
		return
	}
	t.mu.Lock()
	t.subtask(spec.ID).ReviewFix = true
	t.saveLocked()
	t.mu.Unlock()
	t.logf("info", "%s: %s fixed %s.", spec.ID, c.nodeLabel(reviewer), strings.Join(changed, ", "))
}

// reviewFiles shows a reviewer the files of a subtask within about room bytes: each file whole where they fit, and what
// changed in the ones that existed before. A file that does not fit is shown by its changes alone.
func reviewFiles(t *Task, spec PlanSubtask, room int) (string, shownFiles) {
	text, shown := showFiles(t.repoDir(), spec.Files, room*2/3, wholeFileMax, nil, spec.Title+"\n"+spec.Instructions, "")
	left := room - len(text)
	var b strings.Builder
	var only []string // files shown by their changes alone
	for _, f := range spec.Files {
		sf, ok := shown[f]
		was, had := t.before(f)
		if !ok || !had || was == sf.text || bytesLookBinary([]byte(was)) {
			continue
		}
		diff := unifiedDiff(f, was, sf.text, true, true)
		if gone, total := linesGone(was, sf.text); gone*2 > total {
			fmt.Fprintf(&b, "\nWARNING: %d of the %d lines that %s had are gone. If the instructions do not ask for that, say so by putting them back.\n", gone, total, f)
		}
		if sf.part {
			only = append(only, f)
		}
		fmt.Fprintf(&b, "\nWhat changed in %s:\n%s\n", f, clipText(diff, max(1500, left/2)))
		left -= min(len(diff), max(1500, left/2))
	}
	if len(only) > 0 {
		fmt.Fprintf(&b, "\nThe lines of %s that are not shown were not changed.\n", strings.Join(only, ", "))
	}
	return text + b.String(), shown
}

// roundHasFiles reports whether the task repo holds any files yet.
func (t *Task) roundHasFiles() bool { return len(listRepo(t.repoDir())) > 0 }
