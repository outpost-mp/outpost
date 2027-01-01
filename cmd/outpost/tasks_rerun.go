package main

// Re-running an approved plan. Two modes, both on a task that has stopped:
//
//   - "all" (default): the files this round wrote are put back (the same per-round
//     copy Undo a round uses, see tasks_rounds.go) and the same plan runs again from
//     the start in a new round. The earlier run stays in the thread.
//   - "failed": subtasks that failed go back to pending and the run continues from
//     there, keeping finished subtasks and their files (and re-running the tests).
//
// The planner is not called again. Cloud spend keeps counting against the cap.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// handleRerunPlan takes {"mode": "all"|"failed", "cap_usd": 0}.
func (c *Controller) handleRerunPlan(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	var req struct {
		Mode   string  `json:"mode"`
		CapUSD float64 `json:"cap_usd"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req)
	if req.Mode == "" {
		req.Mode = "all"
	}
	if req.Mode != "all" && req.Mode != "failed" {
		writeJSON(w, 400, map[string]string{"error": "mode must be all or failed"})
		return
	}
	t.mu.Lock()
	status, planner, orModel, owner := t.Status, t.Planner, t.ORModel, t.Owner
	hasPlan := t.Plan != nil && t.Approved != nil
	t.mu.Unlock()
	switch status {
	case "done", "failed", "cancelled":
	case "interrupted":
		writeJSON(w, 409, map[string]string{"error": "this task was interrupted; use Resume instead"})
		return
	default:
		writeJSON(w, 409, map[string]string{"error": "stop the task or wait for it to finish first"})
		return
	}
	if !hasPlan {
		writeJSON(w, 409, map[string]string{"error": "there is no approved plan to re-run"})
		return
	}
	if isCloudPlanner(planner) && !(c.userMayPay(c.me(r).ID) && c.userMayPay(owner)) { // permission first, as for a new task
		writeJSON(w, 403, map[string]string{"error": msgNoPaid})
		return
	}
	if err := c.checkPlanner(planner, orModel); err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}

	if req.Mode == "failed" {
		t.mu.Lock()
		reset := t.resetFailedSubtasksLocked()
		t.CIFixRun = 0 // a person's Retry ends as a run of its own, also after a CI fix that was stopped
		t.applyRerunCap(req.CapUSD)
		t.Ended, t.Error, t.PausedFrom = nil, "", ""
		t.TestStatus, t.TestOutput, t.FixRounds = "", "", 0
		t.Looked = false
		t.BuildStatus, t.BuildOutput = "", ""
		t.Status = "running"
		note := "Retrying the plan: " + countOf(reset, "failed subtask") + " run again; finished ones are kept."
		if reset == 0 {
			note = "Retrying the plan: no subtask failed, so the tests and fixes run again."
		}
		t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: note})
		t.mu.Unlock()
		t.logf("info", "%s", note)
		c.startTask(t, c.execTask)
		writeJSON(w, 200, map[string]any{"ok": true, "mode": "failed", "reset": reset})
		return
	}

	restored, round, err := c.rerunWhole(t, req.CapUSD, false)
	if err != nil {
		writeFilesErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "mode": "all", "round": round, "files": restored})
}

// planRound is the task's newest round, and the one its plan ran in.
func (t *Task) planRound() (newest, plan int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// The round the plan ran in. Saving a file by hand starts a round of its
	// own on top of it (tasks_handedit.go), so the newest round is not always
	// the plan's: undo from the newest down over the hand-edit rounds only, or
	// the hand edits would be put back while the files the plan wrote stay.
	// It never steps over a request's round: after a Rewind the newest plan
	// message can belong to an earlier request, whose work must stay.
	hand := map[int]bool{}
	for _, m := range t.Messages {
		if m.Kind == "hand_edit" {
			hand[m.Round] = true
		}
	}
	plan = t.Round
	for plan > 1 && hand[plan] {
		plan--
	}
	return t.Round, plan
}

// rerunWhole puts the current round's files back and runs the plan again from
// the start as a new round. edited marks the plan copy shown in the thread.
func (c *Controller) rerunWhole(t *Task, capUSD float64, edited bool) (restored, round int, err error) {
	old, planRound := t.planRound()
	if restored, err = c.putBack(t, planRound-1); err != nil {
		return 0, 0, err
	}
	t.mu.Lock()
	t.Round = old + 1
	t.Touched, t.ResultBytes, t.Steering = nil, 0, nil
	t.Subtasks = make([]*SubtaskState, len(t.Plan.Subtasks))
	for i, s := range t.Plan.Subtasks {
		t.Subtasks[i] = &SubtaskState{ID: s.ID, Status: "pending"}
	}
	t.TestStatus, t.TestOutput, t.FixRounds, t.Error, t.PausedFrom = "", "", 0, "", ""
	t.Looked = false
	t.BuildStatus, t.BuildOutput = "", ""
	t.Artifacts, t.Declined = nil, false
	t.applyRerunCap(capUSD)
	now := time.Now()
	t.Approved, t.Ended = &now, nil
	t.Status = "running"
	p := *t.Plan
	t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "plan", Plan: &p, Edited: edited})
	note := "You approved the plan again; it runs from the start as request " + strconv.Itoa(old+1) + ". The earlier run stays above."
	handNote := ""
	if planRound < old {
		handNote = " (your edits by hand since then are undone too)"
	}
	if restored > 0 {
		note = "You approved the plan again; " + countOf(restored, "file") + " put back to the state before request " + strconv.Itoa(planRound) + handNote + ", and it runs from the start as request " + strconv.Itoa(old+1) + ". The earlier run stays above."
	}
	t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: note})
	t.mu.Unlock()
	t.logf("info", "Re-running the approved plan (round %d, %d files put back).", old+1, restored)
	c.startTask(t, c.execTask)
	return restored, old + 1, nil
}

// settleSubtasksLocked is called when no run of the task is writing any more: at start-up, when a
// run has ended, and before a new run looks for work. A subtask still marked as being written goes
// back to pending, and one that was written and waited for its review counts as done (its files are
// on disk; the review is skipped). Left as they were, such rows showed a spinner on a stopped task
// for ever, and a later run passed them over: it only takes pending subtasks, so the task could
// end "done" with a subtask never written. It returns whether anything changed; t.mu must be held.
func (t *Task) settleSubtasksLocked() bool {
	changed := false
	for _, s := range t.Subtasks {
		switch s.Status {
		case "running":
			s.Status, changed = "pending", true
		case "written", "reviewing":
			s.Status, changed = "done", true
		}
	}
	return changed
}

// resetFailedSubtasksLocked puts failed subtasks back to pending and returns how
// many there were; t.mu must be held.
func (t *Task) resetFailedSubtasksLocked() int {
	n := 0
	for _, s := range t.Subtasks {
		if s.Status == "failed" {
			s.Status, s.Node, s.NodeName, s.Started, s.Ended = "pending", "", "", nil, nil
			s.Attempts, s.Error, s.ReviewNote = 0, "", ""
			n++
		}
	}
	return n
}

// applyRerunCap raises the spend cap when the request asks for a higher one;
// t.mu must be held.
func (t *Task) applyRerunCap(capUSD float64) {
	if capUSD > 0 {
		t.CapUSD = capUSD
	}
}

// cleanEditedPlan takes the plan the user edited, keeps the fields the editor
// does not show from the current plan, and checks the result like a planner's plan.
func cleanEditedPlan(cur, in *Plan) (*Plan, error) {
	p := *in
	p.Note, p.PreviewPage, p.PreviewCommand, p.PreviewURL, p.Mockup = cur.Note, cur.PreviewPage, cur.PreviewCommand, cur.PreviewURL, cur.Mockup
	for _, f := range []*string{&p.Title, &p.Summary, &p.Language, &p.SetupCommand, &p.TestCommand, &p.BuildCommand} {
		*f = strings.TrimSpace(*f)
	}
	p.TestEdited = cur.TestEdited || p.TestCommand != strings.TrimSpace(cur.TestCommand)
	p.SetupEdited = cur.SetupEdited || p.SetupCommand != strings.TrimSpace(cur.SetupCommand)
	if p.Title == "" {
		return nil, errors.New("give the plan a title")
	}
	p.Subtasks = append([]PlanSubtask(nil), in.Subtasks...)
	for i := range p.Subtasks {
		s := &p.Subtasks[i]
		s.Title, s.Instructions = strings.TrimSpace(s.Title), strings.TrimSpace(s.Instructions)
		if s.Title == "" || s.Instructions == "" {
			return nil, fmt.Errorf("subtask %d needs a title and instructions", i+1)
		}
		var files []string
		for _, f := range s.Files {
			if f = strings.TrimSpace(f); f != "" {
				files = append(files, f)
			}
		}
		s.Files = files
	}
	if err := validatePlan(&p); err != nil {
		return nil, err
	}
	p.Differs = nil
	if oneLine(planCheckText(&p)) == oneLine(planCheckText(cur)) { // after a change by hand the person's plan is what counts
		p.Differs = cur.Differs
	}
	return &p, nil
}

// handleEditPlan takes {"plan": {...}, "run": bool, "cap_usd": 0}. Before approval
// the edited plan replaces the one on the card (approve it next, or "run" does
// that); on a stopped task it is saved, and "run" re-runs it from a clean start.
// The replaced plan stays in the thread, dimmed. A running task is refused.
func (c *Controller) handleEditPlan(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	var req struct {
		Plan   *Plan   `json:"plan"`
		Run    bool    `json:"run"`
		CapUSD float64 `json:"cap_usd"`
		Seen   string  `json:"seen"`       // the message id of the plan that was edited
		After  string  `json:"after_plan"` // with run, before approval: as in the approval
	}
	if err := readJSONBody(w, r, &req); err != nil || req.Plan == nil {
		writeJSON(w, 400, map[string]string{"error": "the plan is missing from the request: reload the page and save it again"})
		return
	}
	if req.After != afterSame {
		if err := c.checkAfterPlan(req.After); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	t.mu.Lock()
	status, cur, approved, planner, orModel := t.Status, t.Plan, t.Approved != nil, t.Planner, t.ORModel
	owner, pid := t.Owner, t.ProjectID
	t.mu.Unlock()
	pending := status == "awaiting_approval"
	switch {
	case pending, status == "done" || status == "failed" || status == "cancelled":
	default:
		writeJSON(w, 409, map[string]string{"error": "stop the task or wait for it to finish before editing the plan"})
		return
	}
	if cur == nil || (!pending && !approved) {
		writeJSON(w, 409, map[string]string{"error": "there is no plan to edit"})
		return
	}
	if cur.Mockup {
		writeJSON(w, 409, map[string]string{"error": "design-variant plans cannot be edited"})
		return
	}
	if req.Run && isCloudPlanner(planner) && !(c.userMayPay(c.me(r).ID) && c.userMayPay(owner)) { // permission first, as for a new task
		writeJSON(w, 403, map[string]string{"error": msgNoPaid})
		return
	}
	np, err := cleanEditedPlan(cur, req.Plan)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	// Deleting and moving chosen files is a change by hand, like a hand edit: in a shared project it takes "Can edit".
	if !slices.Equal(np.Delete, cur.Delete) || !slices.Equal(np.Rename, cur.Rename) {
		if p := c.getProject(pid); p != nil && !c.me(r).isAdmin() && accessRank[c.projectAccess(c.me(r).ID, p)] < accessRank[shareEdit] {
			writeJSON(w, 403, map[string]string{"error": msgNeedEdit})
			return
		}
	}
	if req.Run {
		if err := c.checkPlanner(planner, orModel); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
	}

	if t.staleCard("plan", req.Seen) {
		writeJSON(w, 409, map[string]string{"error": "the plan has changed since you opened it, so your edit was not saved: compare it with the new plan"})
		return
	}
	if req.Run && !pending { // the run puts files back first: when it may not, the plan stays as it was too
		_, planRound := t.planRound()
		release, err := c.holdForPutBack(t, planRound-1)
		if err != nil {
			writeFilesErr(w, err)
			return
		}
		release()
	}
	shared := t.sharedNames(np)         // reads the project's folder
	heldBlocked := c.heldPlanBlocked(r) // takes c.mu, so read it before t.mu
	t.mu.Lock()
	if t.Status != status {
		t.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "the task changed; try again"})
		return
	}
	if pending && req.Run && t.clickHoldLocked() != "" && heldBlocked {
		// "Edit plan and run" approves the plan, so the hold counts here as it does in approvePlan.
		// Refused before anything changes.
		why := t.heldRefusalLocked()
		t.mu.Unlock()
		writeJSON(w, 403, map[string]string{"error": why})
		return
	}
	// The plan being replaced: the latest live plan message of this round.
	replaced := -1
	for i, m := range t.Messages {
		if m.Kind == "plan" && !m.Superseded && m.Round == t.Round {
			replaced = i
		}
	}
	old := map[string]*SubtaskState{}
	for _, s := range t.Subtasks {
		old[s.ID] = s
	}
	if !slices.Equal(np.Delete, cur.Delete) || !slices.Equal(np.Rename, cur.Rename) {
		t.FileOpsFor = nil // the edited lists have not run yet
	}
	np.Rewrite = t.askedRewritesLocked(np.Rewrite, shared) // the card shows what counts
	t.Plan, t.shared, t.sharedOf = np, shared, np
	t.Subtasks = make([]*SubtaskState, len(np.Subtasks))
	for i, s := range np.Subtasks {
		if o := old[s.ID]; o != nil && !pending {
			t.Subtasks[i] = o
		} else {
			t.Subtasks[i] = &SubtaskState{ID: s.ID, Status: "pending"}
		}
	}
	if pending || !req.Run {
		if replaced >= 0 {
			t.Messages[replaced].Superseded = true
		}
		cp := *np
		t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "plan", Plan: &cp, Text: strings.TrimSpace(np.Note), Edited: true})
	}
	t.mu.Unlock()
	t.logf("info", "You edited the plan (%d subtasks).", len(np.Subtasks))

	switch {
	case !req.Run:
	case pending:
		t.mu.Lock()
		t.applyRerunCap(req.CapUSD)
		t.setAfterPlanLocked(req.After)
		now := time.Now()
		t.Approved, t.Status = &now, "running"
		t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: editedPlanEvent})
		t.mu.Unlock()
		c.startTask(t, c.execTask)
	default:
		if _, _, err := c.rerunWhole(t, req.CapUSD, true); err != nil {
			writeFilesErr(w, err)
			return
		}
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
