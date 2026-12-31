package main

// A task is a conversation. Each request the user makes starts a round:
//
//   user request → (planner questions → user answers) → plan card
//   → user approves or replies with changes → work → result
//
// Later messages depend on where the task is: they answer questions, revise
// the plan, steer the running work (notes every later subtask, review and fix
// follows), or, once the task has finished, start a new round that builds on
// the same project files.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
)

type TaskMessage struct {
	ID        string      `json:"id"`
	Time      time.Time   `json:"time"`
	Role      string      `json:"role"` // user | assistant | event
	Kind      string      `json:"kind"` // text | answers | steer | questions | plan | result | error | event | agent_question | agent_answer
	Text      string      `json:"text,omitempty"`
	Questions []Question  `json:"questions,omitempty"`
	Plan      *Plan       `json:"plan,omitempty"`
	Files     []string    `json:"files,omitempty"`  // result: files added or changed in this round
	Images    []string    `json:"images,omitempty"` // user: attached image file names (see handleTaskImage)
	Shots     []Shot      `json:"shots,omitempty"`  // shots, mockup: rendered pages (see visual.go)
	Round     int         `json:"round"`
	Pending   bool        `json:"pending,omitempty"`   // agent_question: waiting for the user's answer
	Told      bool        `json:"told,omitempty"`      // agent_question: the project chat has heard of it (agent_keep.go)
	For       string      `json:"for,omitempty"`       // agent_answer: the question it answers
	Subtask   string      `json:"subtask,omitempty"`   // agent messages: which subtask they belong to
	Stats     *roundStats `json:"stats,omitempty"`     // result: the one-line summary (stats.go)
	CIMore    string      `json:"ci_more,omitempty"`   // event: CI fixing stopped on this commit (projects_ci.go)
	Finish    string      `json:"finish,omitempty"`    // event: about merging by itself, finishOnMsg or finishStoppedMsg (projects_finish.go)
	FinishPR  string      `json:"finish_pr,omitempty"` // finishOnMsg: which pull request
	GitRetry  bool        `json:"git_retry,omitempty"` // its push or pull request failed: a button tries it again
	Remarks   []prRemark  `json:"remarks,omitempty"`   // what Outpost found in its own pull request
	// Editing a message (see tasks_edit.go) keeps the old branch: everything from the
	// edited message on is marked Superseded and left in the thread, dimmed, and the
	// edited text is appended as a new message with Edited set.
	Edited     bool `json:"edited,omitempty"`
	Superseded bool `json:"superseded,omitempty"`
	// LimitURLs: a model wrote this request (the project conversation, a chat's start_task). Planning reads
	// only AskURLs, the addresses in it that the person gave, set when the task was made (roundURLs).
	LimitURLs bool     `json:"limit_urls,omitempty"`
	AskURLs   []string `json:"ask_urls,omitempty"`
	// Own: of a message with LimitURLs or Mixed, the part that the person chose or wrote (ownWordsLocked).
	// Mixed: not all of the text is the person's, though its links may be read.
	Mixed bool   `json:"mixed,omitempty"`
	Own   string `json:"own,omitempty"`
	// Known: the project chat gave this answer for the owner, from what they had said (project_known.go).
	Known *KnownAnswer `json:"known,omitempty"`
	// ByHand: answers given at the web UI by the signed-in person, not by a program or through a link.
	ByHand bool `json:"by_hand,omitempty"`
	// Remade: a plan that Outpost had made again with the owner's answer, before they said anything about it. It does not
	// count as one that they saw (planShownLocked).
	Remade bool `json:"remade,omitempty"`
	// Quotes: review comments by other people that this request quotes (review_fix.go); Own is the app's line above them.
	Quotes []reviewQuote `json:"quotes,omitempty"`
}

type Question struct {
	ID       string   `json:"id"`
	Question string   `json:"question"`
	Options  []string `json:"options"`
	Multi    bool     `json:"multi,omitempty"`
	// Recommended is the option(s) the planner would pick itself; the UI pre-selects them so one click continues.
	Recommended []string `json:"recommended,omitempty"`
}

// addMsgLocked appends a message to the conversation; t.mu must be held.
func (t *Task) addMsgLocked(m TaskMessage) {
	m.ID = fmt.Sprintf("m%d", len(t.Messages)+1)
	m.Time = time.Now()
	if m.Round == 0 {
		m.Round = t.Round
	}
	t.Messages = append(t.Messages, m)
	t.saveLocked()
}

func (t *Task) addMsg(m TaskMessage) {
	t.mu.Lock()
	t.addMsgLocked(m)
	t.mu.Unlock()
}

// touch records a file written in this round, for the result message.
func (t *Task) touch(paths ...string) {
	t.mu.Lock()
	for _, p := range paths {
		p = shortRel(p)
		found := false
		for _, x := range t.Touched {
			if x == p {
				found = true
				break
			}
		}
		if !found {
			t.Touched = append(t.Touched, p)
		}
	}
	t.mu.Unlock()
}

// migrateMessages gives tasks made before 0.6 a conversation.
func (t *Task) migrateMessages() {
	if len(t.Messages) > 0 {
		return
	}
	if t.Round == 0 {
		t.Round = 1
	}
	t.addMsgLocked(TaskMessage{Role: "user", Kind: "text", Text: t.Prompt})
	if t.Plan != nil {
		p := *t.Plan
		t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "plan", Plan: &p})
	}
	if t.Status == "done" {
		t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "result", Text: resultText(t)})
	}
}

// steeringText is the user's notes for the running round, for worker, review
// and fix prompts.
func (t *Task) steeringText() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.Steering) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nNotes from the user, added while the work was running. Where they conflict with the plan, follow the notes:\n")
	for _, s := range t.Steering {
		fmt.Fprintf(&b, "- %s\n", s)
	}
	return b.String()
}

// QueuedNote is a note sent while the planner is answering. It waits above the
// composer (and can be removed) until the planner takes it, at which point it
// becomes a normal message in the thread.
type QueuedNote struct {
	ID     string   `json:"id"`
	Text   string   `json:"text"`
	Images []string `json:"images,omitempty"`
}

// flushQueuedLocked moves queued notes into the thread as user messages and
// returns their text; t.mu must be held.
func (t *Task) flushQueuedLocked() []string {
	var texts []string
	for _, q := range t.Queued {
		t.addMsgLocked(TaskMessage{Role: "user", Kind: "text", Text: q.Text, Images: q.Images})
		texts = append(texts, q.Text)
	}
	t.Queued = nil
	return texts
}

// takeQueued returns and clears the notes sent while the planner was answering.
func (t *Task) takeQueued() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.flushQueuedLocked()
}

// handleSendNow interrupts the planner's running call (its partial answer is
// discarded) and starts a new planning pass that includes the queued notes.
func (c *Controller) handleSendNow(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	t.mu.Lock()
	status, from, queued := t.Status, t.PausedFrom, len(t.Queued)
	t.mu.Unlock()
	if status == "paused_cap" && from == "planning" {
		status = "planning"
	}
	if status != "planning" || queued == 0 {
		writeJSON(w, 409, map[string]string{"error": "nothing is waiting to be sent"})
		return
	}
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "Sent now. The planner's unfinished answer was dropped and it is planning again with your note."})
	c.replan(t, "Planning again with your note (sent now).")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleRemoveQueued drops one queued note before the planner has seen it.
func (c *Controller) handleRemoveQueued(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	id := r.PathValue("note")
	t.mu.Lock()
	found := false
	for i, q := range t.Queued {
		if q.ID == id {
			t.Queued = append(t.Queued[:i:i], t.Queued[i+1:]...)
			found = true
			break
		}
	}
	if found {
		t.saveLocked()
	}
	t.mu.Unlock()
	if !found {
		writeJSON(w, 409, map[string]string{"error": "the planner already has that note"})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// foldNotesPrompt continues a planner conversation: its own answer so far, then
// what the user added while it was writing. It is one user turn so that every
// planner (Claude, OpenRouter, a node's model) takes it the same way.
func foldNotesPrompt(answer string, notes []string) string {
	var b strings.Builder
	b.WriteString("\n\n---\nYour answer to the request above, written before the user's new note arrived:\n")
	b.WriteString(answer)
	b.WriteString("\n\nThe user then added:\n")
	for _, n := range notes {
		fmt.Fprintf(&b, "User: %s\n", n)
	}
	b.WriteString("\nAnswer again with only the JSON object (a plan, or questions if you must), keeping what still fits and changing what the note affects. Where the note conflicts with your answer, follow the note.")
	return b.String()
}

// plannerFiles shows the planner an existing project: all of it when it fits, else the index that
// plannerIndexHelp tells it about, with the files that the request names. Of a file that is too big it sees the places
// that have to do with the request.
func plannerFiles(repo string, budget int, request string) string {
	if !repoNeedsIndex(repo, budget) {
		return "Current project files:\n" + repoSnapshotFirst(repo, budget/2, request)
	}
	s := plannerIndex(repo, "Project", request, buildIndex(repo), budget/4) // it, the named files and the attachments leave room for files the planner asks for
	if _, named := namedFiles(repo, request, 0); len(named) > 0 {
		s += "\nFiles that the request names:\n" + wantedFiles(repo, named[:min(len(named), 3)], budget/4, request)
	}
	return s
}

// firstRequestLocked reports whether the round being planned opens the task: nothing the person wrote in an earlier
// round still counts. That is round 1, and also the later round that an edited opening request starts (tasks_edit.go).
// t.mu must be held.
func (t *Task) firstRequestLocked() bool {
	dimmed := false
	for _, m := range t.Messages {
		if m.Role == "user" && m.Round < t.Round {
			if !m.Superseded {
				return false
			}
			dimmed = true
		}
	}
	return t.Round <= 1 || dimmed
}

// plannerPrompt is the user turn for planning the current round: the project
// so far (for follow-ups), earlier requests, and this round's conversation.
func (c *Controller) plannerPrompt(t *Task, budget int) string {
	t.mu.Lock()
	round, seeded, first := t.Round, t.Seeded, t.firstRequestLocked()
	fixNote := t.FixNote
	msgs := append([]TaskMessage(nil), t.Messages...)
	t.mu.Unlock()
	var b strings.Builder
	b.WriteString(t.instructionsBlock())
	var prevPlan, roundPlan *Plan
	var earlier []string
	for _, m := range msgs {
		if m.Superseded {
			continue
		}
		if m.Kind == "plan" && m.Plan != nil {
			if m.Round < round {
				prevPlan = m.Plan
			} else {
				roundPlan = m.Plan
			}
		}
		if m.Round < round && m.Role == "user" && m.Kind != "steer" && m.Kind != "agent_answer" {
			earlier = append(earlier, m.Text)
		}
	}
	files := listRepo(t.repoDir())
	if first && len(files) > 0 && (seeded || round > 1) {
		b.WriteString("This request starts from existing files (a project or an attached archive). Plan only the files to add or change.\n\n")
		if tc := c.projectTestCommand(t); tc != "" {
			fmt.Fprintf(&b, "The project's test command is: %s\nIt always runs after the work, whatever test_command says, so give it as test_command and plan for it to pass.\n\n", tc)
		}
		b.WriteString(plannerFiles(t.repoDir(), budget, roundRequestText(t)) + "\n")
	} else if !first && len(files) > 0 {
		b.WriteString("This is a follow-up request on an existing project. Plan only the files to add or change.\n\n")
		if prevPlan != nil {
			fmt.Fprintf(&b, "Project: %s\n%s\nLanguage: %s\nTest command so far: %s\nBuild command so far: %s (artifacts: %s)\n\n", prevPlan.Title, prevPlan.Summary, prevPlan.Language, prevPlan.TestCommand, prevPlan.BuildCommand, strings.Join(prevPlan.Artifacts, ", "))
		}
		if len(earlier) > 0 {
			b.WriteString("Earlier requests and answers, oldest first:\n")
			for _, e := range earlier {
				fmt.Fprintf(&b, "- %s\n", strings.ReplaceAll(firstLine(e, 600), "\n", " "))
			}
			b.WriteString("\n")
		}
		if fixNote != "" {
			fmt.Fprintf(&b, "The tests still failed when the last fix round ended. It reported (check it against the files, it may be wrong):\n%s\n\n", clip(oneLine(fixNote), maxFixSaid))
		}
		b.WriteString(plannerFiles(t.repoDir(), budget, roundRequestText(t)) + "\n")
	}
	b.WriteString(attachmentContext(t, budget/4))
	b.WriteString("Conversation about this request:\n")
	for _, m := range msgs {
		if m.Round != round || m.Superseded {
			continue
		}
		switch {
		case m.Role == "user":
			fmt.Fprintf(&b, "User: %s\n", m.quotesLeftOut())
			if len(m.Quotes) > 0 {
				fmt.Fprintf(&b, "%s\n%s\n", quotedHead, m.quotedText())
			}
			if len(m.Images) > 0 {
				fmt.Fprintf(&b, "(The user attached %d image(s) to this message; they are shown with this request. Use what they show, e.g. a screenshot of a bug or a design to match.)\n", len(m.Images))
			}
		case m.Kind == "questions":
			b.WriteString("You asked:\n")
			for _, q := range m.Questions {
				fmt.Fprintf(&b, "  - %s (options: %s)\n", q.Question, strings.Join(q.Options, " / "))
			}
		case m.Kind == "plan":
			b.WriteString("You proposed a plan (below).\n")
		}
	}
	if roundPlan != nil {
		prev, _ := json.MarshalIndent(roundPlan, "", "  ")
		b.WriteString("\nYour latest plan:\n" + string(prev) + "\n\nRevise it to follow the user's messages after it.\n")
	}
	t.mu.Lock()
	testFirst := t.TestFirst && first && !seeded
	t.mu.Unlock()
	if testFirst {
		b.WriteString(testFirstRules)
	}
	return b.String()
}

// handleTaskMessage takes a message from the task's composer. What it does
// depends on where the task is.
func (c *Controller) handleTaskMessage(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	var req struct {
		Text   string        `json:"text"`
		Images []imageUpload `json:"images"`
	}
	if err := readJSONBody(w, r, &req); err != nil || strings.TrimSpace(req.Text) == "" {
		writeJSON(w, 400, map[string]string{"error": "write a message"})
		return
	}
	text := strings.TrimSpace(req.Text)
	t.mu.Lock()
	status, planner, orModel := t.msgStatusLocked(), t.Planner, t.ORModel
	t.mu.Unlock()
	var imgNames []string
	if len(req.Images) > 0 {
		switch status {
		case "planning", "awaiting_answers", "awaiting_approval", "done", "failed", "cancelled", "interrupted":
		default: // refused before anything is written to the task's folder
			writeJSON(w, 409, map[string]string{"error": "images can be added while the plan is being made, or in a follow-up request once this one is done"})
			return
		}
		imgs, err := decodeImages(req.Images)
		if err == nil {
			err = c.checkPlannerVision(planner, orModel)
		}
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if imgNames, err = t.saveImages(imgs); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
	}
	for ok := false; !ok; { // again when the run moved on by itself meanwhile (addIfStill)
		if status, ok = c.takeTaskMessage(t, status, text, imgNames, viaMCP(r.Context())); status == "" {
			writeJSON(w, 409, map[string]string{"error": "this task cannot take messages right now"})
			return
		}
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// takeTaskMessage gives a message to a task that is at status. ok is false when the task has moved on meanwhile, to the
// status returned; "" means that it cannot take messages.
func (c *Controller) takeTaskMessage(t *Task, status, text string, imgNames []string, mcp ...bool) (now string, ok bool) {
	// steered: the message came over the MCP server, so the plan it shapes waits for a click (Task.MCPSteered).
	// Set with the message itself: a call that is refused leaves no mark, and none can take another's away.
	steered := func() {
		if len(mcp) > 0 && mcp[0] {
			t.MCPSteered = true
		}
	}
	marked := func() {
		t.mu.Lock()
		steered()
		t.mu.Unlock()
	}
	if status == "interrupted" && t.noteWhileHeld(text, imgNames, steered) {
		return status, true
	}
	switch status {
	case "awaiting_answers":
		marked()
		t.addMsg(TaskMessage{Role: "user", Kind: "answers", Text: text, Images: imgNames})
		c.replan(t, "Planning with your answers.")
	case "planning":
		// The planner is mid-request. The note is queued (shown above the composer);
		// when the answer is in, planTask gives it the note in the same conversation,
		// or "Send now" interrupts the call (handleSendNow).
		if now, ok = t.addIfStill(status, func() {
			steered()
			t.Queued = append(t.Queued, QueuedNote{ID: fmt.Sprintf("q%d", time.Now().UnixNano()), Text: text, Images: imgNames})
			t.saveLocked()
		}); !ok {
			return now, false
		}
		t.logf("info", "Note for the planner: %s", firstLine(text, 200))
	case "awaiting_approval":
		marked()
		t.addMsg(TaskMessage{Role: "user", Kind: "text", Text: text, Images: imgNames})
		c.replan(t, "Revising the plan.")
	case "running", "testing", "building", "fixing", "paused_cap":
		if now, ok = t.addIfStill(status, func() {
			steered()
			t.Steering = append(t.Steering, text)
			t.addMsgLocked(TaskMessage{Role: "user", Kind: "steer", Text: text, Images: imgNames})
			t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Noted. Subtasks that start from now on, reviews and test fixes follow this."})
		}); !ok {
			return now, false
		}
		t.logf("info", "Note from you: %s", firstLine(text, 200))
	case "done", "failed", "cancelled", "interrupted":
		marked()
		c.startFollowUp(t, text, imgNames, false)
	default:
		return "", false
	}
	return status, true
}

// noteWhileHeld keeps a message for a task that waits for its project's Resume, as for one that runs: without this it
// would count as a follow-up to an ended request and drop the plan.
func (t *Task) noteWhileHeld(text string, imgNames []string, steered func()) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Status != "interrupted" || !t.ProjectPaused {
		return false
	}
	steered()
	if t.Approved != nil && t.PausedFrom != "planning" {
		t.Steering = append(t.Steering, text)
		t.addMsgLocked(TaskMessage{Role: "user", Kind: "steer", Text: text, Images: imgNames})
	} else {
		t.Queued = append(t.Queued, QueuedNote{ID: fmt.Sprintf("q%d", time.Now().UnixNano()), Text: text, Images: imgNames})
	}
	t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Noted. It is used when the project is resumed."})
	t.saveLocked()
	return true
}

// startFollowUp begins a new round on a finished task's files.
func (c *Controller) startFollowUp(t *Task, text string, imgNames []string, mixed bool) {
	c.startFollowUpMsg(t, TaskMessage{Role: "user", Kind: "text", Text: text, Images: imgNames, Mixed: mixed}, "")
}

// startFollowUpMsg is startFollowUp for a message that is already made; note, when set, is a line under it.
func (c *Controller) startFollowUpMsg(t *Task, m TaskMessage, note string) {
	t.endTry()
	next, byAuto, local := c.localAfter(t) // stopped before its node took over: the follow-up is not paid for either
	t.mu.Lock()
	if local {
		t.Planner, t.AutoPlanner, t.AfterPlan, t.EstimateUSD = next, byAuto, "", 0
	}
	t.Round++
	t.Asked, t.Steering, t.Touched = false, nil, nil
	t.Plan, t.Approved, t.Ended = nil, nil, nil
	t.Subtasks = []*SubtaskState{}
	t.TestStatus, t.TestOutput, t.FixRounds, t.Error, t.PausedFrom = "", "", 0, "", ""
	t.Looked = false
	t.BuildStatus, t.BuildOutput = "", ""
	t.Declined = false
	t.FixFor, t.BaseWatch, t.CIBack = "", nil, nil
	t.addMsgLocked(m)
	if note != "" {
		t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: note})
	}
	t.mu.Unlock()
	c.replan(t, "Planning the follow-up on the existing project.")
}

// replan (re)starts planning for the current round.
func (c *Controller) replan(t *Task, note string) {
	t.mu.Lock()
	t.Status, t.Error, t.PlannedBy = "planning", "", ""
	t.saveLocked()
	t.mu.Unlock()
	t.logf("info", "%s", note)
	c.startTask(t, c.planTask)
}

// handleTaskAnswers takes answers to the planner's questions:
// {"answers": {"q1": ["Python"], "q2": ["SQLite", "JSON"]}, "note": "…"}
func (c *Controller) handleTaskAnswers(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	var req struct {
		Answers map[string][]string `json:"answers"`
		Note    string              `json:"note"`
		Seen    string              `json:"seen"` // the message id of the questions on the person's screen
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "the answers could not be read: reload the page and answer again"})
		return
	}
	if t.staleCard("questions", req.Seen) {
		writeJSON(w, 409, map[string]string{"error": msgAskChanged})
		return
	}
	mcp := viaMCP(r.Context())
	code, msg := c.answerQuestions(t, req.Answers, req.Note, "", mcp, !mcp && !c.viaTokenOnly(r))
	if code != 200 {
		writeJSON(w, code, map[string]string{"error": msg})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// answerQuestions records the answers to the planner's waiting questions and plans again. onlyAsk, when set,
// refuses unless the waiting questions still have that fingerprint (notify_actions.go). The answers are
// recorded and the status moves on under one hold of the lock, so two answers cannot both be taken.
func (c *Controller) answerQuestions(t *Task, answers map[string][]string, note, onlyAsk string, by ...bool) (int, string) {
	return c.answerQuestionsFor(t, answers, note, onlyAsk, nil, by...)
}

// answerQuestionsFor is answerQuestions; known are the answers the project chat gave for the owner, in the order of the
// questions (project_known.go). by: the answers came over MCP; the signed-in person gave them at the web UI.
func (c *Controller) answerQuestionsFor(t *Task, answers map[string][]string, note, onlyAsk string, known []*KnownAnswer, by ...bool) (int, string) {
	t.mu.Lock()
	if t.Status != "awaiting_answers" {
		t.mu.Unlock()
		return 409, "the planner is not waiting for answers"
	}
	qs, fp := waitingQuestionsLocked(t)
	if onlyAsk != "" && fp != onlyAsk {
		t.mu.Unlock()
		return 409, "the questions changed since this link was made"
	}
	var lines, own []string // own: the person's part, without the questions the planner wrote
	for _, q := range qs {
		a := answers[q.ID]
		if len(a) == 0 {
			lines = append(lines, q.Question+" → (no preference; you decide)")
			continue
		}
		lines = append(lines, q.Question+" → "+strings.Join(a, ", "))
		own = append(own, a...)
	}
	if n := strings.TrimSpace(note); n != "" {
		lines = append(lines, n)
		own = append(own, n)
	}
	if len(lines) == 0 {
		t.mu.Unlock()
		return 400, "answer at least one question"
	}
	if onlyAsk != "" {
		t.LinkAnswered = true // the plan that follows waits for approval (autoApproveHold)
	}
	if len(by) > 0 && by[0] {
		t.MCPSteered = true
	}
	var first *KnownAnswer
	t.KnownAnswered = t.KnownAnswered || len(known) > 0
	for i, k := range known {
		if first == nil {
			first = k
			lines = append(lines, "", "The project chat gave these answers for the owner, from what the owner had said:")
		}
		if i < len(qs) {
			lines = append(lines, "- "+qs[i].Question+" “"+k.Quote+"” ("+k.Where+")")
		}
	}
	// The questions are the planner's words: only links in what the person chose or wrote are read (roundURLs).
	t.addMsgLocked(TaskMessage{Role: "user", Kind: "answers", Text: strings.Join(lines, "\n"), LimitURLs: true, AskURLs: extractURLs(strings.Join(own, "\n")), Own: strings.Join(own, "\n"), Known: first, ByHand: len(by) > 1 && by[1]})
	t.Status = "planning" // replan sets it again; set here so a second answer is refused
	t.mu.Unlock()
	c.replan(t, "Planning with your answers.")
	return 200, ""
}

// handleAgentAnswer takes the user's answer to a question an agent asked:
// {"id": "m12", "answer": "use SQLite"}
func (c *Controller) handleAgentAnswer(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	var req struct {
		ID     string `json:"id"`
		Answer string `json:"answer"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil || strings.TrimSpace(req.Answer) == "" {
		writeJSON(w, 400, map[string]string{"error": "write an answer"})
		return
	}
	if err := t.deliverAnswer(req.ID, strings.TrimSpace(req.Answer)); err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	t.logf("info", "Answer to the agent: %s", firstLine(req.Answer, 200))
	c.goOnAnswered(t)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// resultText summarises a finished round for the conversation.
func resultText(t *Task) string {
	n := len(t.Subtasks)
	var s string
	if t.Mockup && t.Plan != nil && t.Plan.Mockup {
		return fmt.Sprintf("%d mockup variants are ready above. Pick one to build the real code from it, or reply to ask for changes.", n)
	}
	switch t.TestStatus {
	case "passed":
		s = "Done, and the tests pass." + t.triesTextLocked()
	case "failing":
		s = fmt.Sprintf("Done, but the tests still fail after %s. The last test output is below.", countOf(t.FixRounds, "fix round")) + t.triesTextLocked()
	case "skipped":
		if t.TestsNotRun || t.Plan != nil && t.Plan.TestCommand != "" {
			s = "Done. The tests were not run because no node could run commands. Turn on Allow commands for a node on the Nodes page, then press Run the tests here."
		} else if t.CompileOnly {
			s = "Done. The code compiles, but there are no tests, so none were run." + t.triesTextLocked()
		} else if len(t.Touched) == 0 {
			s = "Done." // an investigation: nothing was written, so there is nothing to test
		} else {
			s = "Done. This project has no automated tests."
		}
	default:
		s = "Done."
	}
	if t.BeforeNote != "" && (t.TestStatus == "passed" || t.TestStatus == "failing") {
		if t.TestStatus == "passed" {
			s = "Done." + t.triesTextLocked()
		}
		s += " " + t.BeforeNote
	}
	extra := []string{countOf(n, "subtask")}
	if t.FixRounds > 0 && t.TestStatus == "passed" {
		extra = append(extra, countOf(t.FixRounds, "fix round"))
	}
	if t.CostUSD > 0 {
		extra = append(extra, "Cloud model cost so far "+fmtUSD(t.CostUSD))
	}
	s += " " + strings.Join(extra, " · ") + "."
	if len(t.TestsRewritten) > 0 && (t.TestStatus == "passed" || t.TestStatus == "failing") {
		s += " A fix round changed what the tests expect (" + someOf(t.TestsRewritten) + "): check that they still expect what you asked for."
	}
	if len(t.Cuts) > 0 {
		s += " Written anew, as you asked: " + lossText(t.Cuts) + "."
	}
	if len(t.Losses) > 0 {
		s += " Look at this first: " + lossText(t.Losses) + ", and your request did not ask for that."
	}
	return s
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// roundURLs lists the links in the user's messages for the current round (not steering notes), at most webMaxURLs. When
// there are more, those of the newest messages stay: a link sent while the plan waits is read however many came before it.
func (c *Controller) roundURLs(t *Task) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var urls [][]string
	for _, m := range t.Messages {
		if m.Round != t.Round || m.Role != "user" || m.Kind == "steer" || m.Superseded {
			continue
		}
		if m.LimitURLs {
			urls = append(urls, extractURLs(strings.Join(m.AskURLs, "\n")))
		} else {
			urls = append(urls, extractURLs(m.Text))
		}
	}
	return newestURLs(urls)
}

// newestURLs joins the links of several messages, oldest first, without repeats. Of more than webMaxURLs those of the
// newest messages stay.
func newestURLs(byMessage [][]string) []string {
	var out []string
	for i := len(byMessage) - 1; i >= 0; i-- {
		var older []string
		for _, u := range byMessage[i] {
			if len(older)+len(out) < webMaxURLs && !slices.Contains(out, u) {
				older = append(older, u)
			}
		}
		out = append(older, out...)
	}
	return out
}
