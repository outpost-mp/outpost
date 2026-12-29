package main

// Context warnings: a worker's prompt is cut to fit the model's context window
// (tasks_dispatch.go), which used to happen without a word. These helpers say so
// in the task's log, once per subtask, so a strange result can be traced to a
// small context and fixed (load the model with a bigger context, or Redo the
// subtask on a bigger node).

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// promptWasCut says whether subtaskPromptWith had to cut or leave out file content.
func promptWasCut(prompt string) bool {
	return strings.Contains(prompt, partMark) || strings.Contains(prompt, "…(truncated)") || strings.Contains(prompt, "(omitted to fit the context window)")
}

// existingFilesWarning is the plan-time version: it sums the files the subtask
// changes that already exist and compares them with the share of the prompt
// budget they may use (half). Files that other subtasks have yet to write are
// not counted. Returns "" when they fit.
func existingFilesWarning(repo string, spec PlanSubtask, budget int) string {
	total := 0
	for _, f := range spec.Files {
		if st, err := os.Stat(filepath.Join(repo, filepath.FromSlash(f))); err == nil {
			total += int(st.Size())
		}
	}
	if total > budget/2 {
		return fmt.Sprintf("%s: the existing files it changes are %d KB but only about %d KB fit in the model's context window", spec.ID, total/1024, budget/2/1024)
	}
	return ""
}

// workerRoom is how many bytes of project files a worker with this context can be shown.
func workerRoom(ctxTokens int) int {
	budget, _ := workerBudget(ctxTokens)
	return budget / 2
}

// fileNeed is what a subtask's files take up in a prompt.
type fileNeed struct {
	own, whole int          // the files it changes, and the files it builds on
	cut        map[int]bool // by context size: whether the worker's prompt has to cut file content
}

// fileNeeds remembers fileNeed per subtask. The dispatch loop looks at every waiting subtask each time any node frees a
// slot, and measuring the files on disk each time kept the controller fully busy with a few hundred tasks waiting.
type fileNeeds map[string]fileNeed

func (m fileNeeds) of(t *Task, spec PlanSubtask) fileNeed {
	if n, ok := m[spec.ID]; ok {
		return n
	}
	repo := t.repoDir()
	size := func(files []string) (n int) {
		for _, f := range files {
			if p, err := safeJoin(repo, f); err == nil {
				if st, err := os.Stat(p); err == nil && !st.IsDir() {
					n += int(st.Size())
				}
			}
		}
		return n
	}
	n := fileNeed{size(spec.Files), size(depFiles(t, spec)), map[int]bool{}}
	if m != nil {
		m[spec.ID] = n
	}
	return n
}

// depFiles lists the files of the subtasks that spec builds on.
func depFiles(t *Task, spec PlanSubtask) []string {
	var deps []string
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Plan != nil {
		for _, s := range t.Plan.Subtasks {
			if slices.Contains(spec.DependsOn, s.ID) {
				deps = append(deps, s.Files...)
			}
		}
	}
	return deps
}

// workerBudget is how many bytes a worker's prompt may take with this context, and the answer's token limit.
func workerBudget(ctxTokens int) (budget, maxOut int) {
	maxOut = min(4096, ctxTokens/2)
	return (ctxTokens-maxOut)*3 - len(workerSystem) - 1500, maxOut
}

// roomyNodes leaves out the free nodes whose context is too small for the files the subtask changes and builds on, when a
// ready node with room for them and a model at least as strong exists. A model that sees half a file writes the other half from imagination. After
// weakWait any free node will do. The caller empties needs when the task's files may have changed.
func (c *Controller) roomyNodes(t *Task, spec PlanSubtask, free, all []nodeScore, waited time.Duration, needs fileNeeds) []nodeScore {
	if waited >= weakWait || len(free) == 0 {
		return free
	}
	repo, need := t.repoDir(), needs.of(t, spec)
	own, whole := need.own, need.whole
	decls := -1 // the size of the dependencies' declarations, worked out when needed
	// The estimate from the file sizes alone: the prompt holds more than the files (the request, the list of subtasks).
	estimate := func(ctxTokens int) bool {
		room := workerRoom(ctxTokens)
		if own+whole <= room {
			return true
		}
		if own > room || !repoNeedsIndex(repo, room*4) { // as subtaskPromptWith: in a large project it shows only declarations
			return false
		}
		if decls < 0 {
			decls = 0
			for _, f := range depFiles(t, spec) {
				decls += len(declsText(repo, f))
			}
		}
		return own+decls <= room
	}
	// So the prompt itself is built too, once for each context size.
	whollyShown := func(ctxTokens int) bool {
		if !estimate(ctxTokens) {
			return false
		}
		if own+whole == 0 {
			return true
		}
		cut, ok := need.cut[ctxTokens]
		if !ok {
			budget, _ := workerBudget(ctxTokens)
			cut = promptWasCut(c.subtaskPromptWith(t, spec, budget, true))
			need.cut[ctxTokens] = cut
		}
		return !cut
	}
	strongest := func(fits func(int) bool) int { // the strongest tier among the nodes with room
		best := -1
		for _, n := range all {
			if fits(c.nodeCtx(n.ID)) {
				best = max(best, n.Tier)
			}
		}
		return best
	}
	room := whollyShown
	best := strongest(room)
	if best < 0 { // every node's prompt is cut somewhere: go by the sizes
		room = estimate
		best = strongest(room)
	}
	fits := func(n nodeScore) bool { return room(c.nodeCtx(n.ID)) }
	return slices.DeleteFunc(slices.Clone(free), func(n nodeScore) bool { return n.Tier <= best && !fits(n) })
}

// warnContextCut says once per subtask in this run that the node was not shown everything.
func (c *Controller) warnContextCut(t *Task, seen map[string]bool, spec PlanSubtask, shown shownFiles, node string, ctxTokens int) {
	if seen[spec.ID] {
		return
	}
	seen[spec.ID] = true
	var parts []string
	for _, f := range spec.Files {
		if shown[f].part {
			parts = append(parts, fmt.Sprintf("%s (%d KB)", f, len(shown[f].text)/1024+1))
		}
	}
	if len(parts) > 0 {
		t.logf("info", "%s: %s is too big for %s's context window (%d tokens), so it sees the places that matter and changes only those. The rest of the file stays as it is.", spec.ID, someOf(parts), c.nodeLabel(node), ctxTokens)
		return
	}
	t.logf("warn", "%s: some file content was cut to fit %s's context window (%d tokens), so the result may be incomplete. Load the model with a bigger context on the Nodes page, or Redo this subtask on a bigger node.", spec.ID, c.nodeLabel(node), ctxTokens)
}

// warnPlanFit checks each subtask against the biggest context among the nodes that can work now, and logs those that
// fit on none of them, before any model call. A smaller node beside it is no reason: roomyNodes keeps such a subtask off it.
func (c *Controller) warnPlanFit(t *Task, plan *Plan) {
	workers := c.taskWorkers(t)
	if len(workers) == 0 {
		return
	}
	biggest := 0
	for _, w := range withoutTiny(c.scoreNodesLang(workers, "")) {
		biggest = max(biggest, c.nodeCtx(w.ID))
	}
	if biggest == 0 {
		return
	}
	budget, _ := workerBudget(biggest)
	for _, s := range plan.Subtasks {
		if w := existingFilesWarning(t.repoDir(), s, budget); w != "" {
			t.logf("info", "%s. The worker is shown the places that matter and changes only those; with a bigger context (Nodes page) it would see all of them.", w)
		}
	}
}
