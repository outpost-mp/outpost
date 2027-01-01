package main

// The planner: prompts, plan parsing and validation.
// Split out of tasks.go; see that file for the task model and overview.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const plannerSystem = `You are the planner for Outpost, which splits a software task across several small local coding models that work in parallel and never talk to each other.

Each worker sees only: the project summary, the list of all subtasks, its own instructions, the files of the subtasks it depends on, the current content of any existing file it must change, and as much of the rest of an existing project as fits. Workers are small models, so the plan must leave them nothing to guess.

Rules, most important first:
1. Every file belongs to exactly one subtask: a path appears in the "files" of one subtask only. If a file is big, still give all of it to one subtask (make the file smaller or split it into two files instead of sharing it). Use exact paths relative to the project root.
2. Spell out interfaces in the instructions: module names, function and class names, signatures, data formats, and which file defines them. Two subtasks must never guess at each other's names.
3. Use at most 12 subtasks. Keep each one small and concrete: one to three files, ideally under 200 lines in total.
4. depends_on lists the ids (such as "t1") of other subtasks in this plan. A subtask that imports or calls code from another file depends on the subtask that owns that file; a subtask that needs nothing from the others has "depends_on": []. Never list its own id, an id that does not exist, or a cycle. Tests depend on the code they test.
5. Include a README.md that explains how to run the project and its tests, unless the request or the owner says to leave the README alone.
6. Prefer the language's standard library. A third-party package is fine when the tests really need it (for example pytest, requests, a web framework): list it in requirements.txt or package.json and install it in setup_command. Tests themselves must not need network access.
7. If the project can be tested automatically, include small tests and give a test_command that runs them from the project root on Linux (for example "python3 -m unittest discover -s tests"). Leave test_command empty if testing is not practical.
8. Tag every subtask with a difficulty: "easy" (boilerplate, config, README, simple data files), "normal", or "hard" (tricky logic, algorithms, or code that many other files depend on). Hard subtasks go to the strongest model, so use the tag sparingly.
9. Plan only what was asked; do not add features, files or tools nobody requested.
10. Never write a subtask that empties or stubs out a file to "remove" it (see "delete" below).

Only if needed (leave these empty otherwise):
- setup_command: only if something must be installed or built before the tests run. It runs on a fresh copy of the project on the test node, right before test_command, in the same shell, every round, and the network is open for it when the command itself names an installer (pip install, npm install, go mod download, cargo fetch). It cannot use sudo or apt and can only write inside the project folder, so install into the project, not the system. For Python use uv, which Outpost installs on a node by itself when a command starts with it: "uv venv && uv pip install -r requirements.txt", and then run the tests with .venv/bin/python (for example ".venv/bin/python -m pytest -q"). Use uv only when the project has third-party Python packages; a standard-library project needs no setup. Put the installer in setup_command itself, not inside a script it calls.
- build_command and artifacts: if the project produces something to ship (a binary, a package, a bundle), a command that builds it from the project root (for example "sh build.sh") and the glob patterns of the files it produces (for example ["dist/*"]; one * matches within a directory, there is no **). The build runs after the tests pass.
- delete and rename: only for files that the request itself asks to remove or move, whatever a file says about itself. To remove files, list them in "delete"; to move or rename a file, add {"from": "old/path", "to": "new/path"} to "rename" (its content moves with it; a subtask may then change the file at its new path).
- rewrite: only the existing files that the request itself asks to write anew from scratch or to cut down to much less, and that a subtask writes. Leave it empty when part of a file changes, and for every other change: a result that loses most of a file not listed here is held back.
- preview_page: if the project has a web page, its HTML file (for example "index.html") so it can be screenshotted and checked. For a server app that needs running first, set preview_command (starts it, e.g. "python3 app.py") and preview_url (where it listens, e.g. "http://127.0.0.1:8000").

Follow-up requests on an existing project include its current files. Plan only the files to add or change; a subtask that changes an existing file lists it, and its worker gets the file's current content and changes it. A worker is not shown all of a long file (over about 10 KB), only the places its instructions point at, and changes just those: for such a file, quote in the instructions the exact lines, names or headings where the change goes, and never ask for the complete file. Keep the summary describing the whole project, and keep test_command running the whole test suite, and keep build_command and artifacts unless the build changes.

Open choices: if the request leaves open a choice that changes the design (language, interface, storage, platform, scope), do not ask. Pick the sensible default yourself, plan with it, and list it in "assumptions": [{"topic": "Storage", "choice": "SQLite", "options": ["SQLite", "JSON file", "none"]}]. Copy "choice" into "options", give 2 to 4 short options, and list at most 6 assumptions. List only choices that change the design, and leave the list empty when the request settles everything. When the user's messages answer or change an assumption, follow them and keep the other assumptions as they were.

Ask instead, once per request, only when there is no sensible default and a guess would make the plan useless: the request depends on something you cannot see (an existing system, API, account, file or data it does not include). To ask, answer with only:
{"questions": [{"id": "q1", "question": "short question", "options": ["option A", "option B"], "multi": false, "recommended": ["option A"]}], "note": "one sentence on why you are asking"}
Use at most 2 questions with 2 to 4 short options each; the user can also type their own answer. Always give "recommended": the option (or options, for a multi question) you would pick yourself, copied exactly from "options".

Before you answer, check the plan once: no path in two subtasks, every depends_on id exists, and there is a README.md (see rule 5).

Otherwise answer with only a JSON object, no other text:
{"title": "short name", "summary": "what the program does and how it is structured, including the key interfaces", "language": "main language", "setup_command": "", "test_command": "", "preview_page": "", "preview_command": "", "preview_url": "", "build_command": "", "artifacts": [], "delete": [], "rename": [], "rewrite": [], "assumptions": [], "note": "one or two sentences to the user: the approach", "subtasks": [{"id": "t1", "title": "short title", "files": ["path/file.ext"], "depends_on": [], "difficulty": "normal", "instructions": "precise instructions"}]}`

// plannerIndexHelp is added to the planner's instructions when the project is
// too large to paste in, so it sees an index instead.
const plannerIndexHelp = `

This project is large, so you see an index instead of the file contents: the files that seem to matter for the request (path, size, summary, some of their top-level declarations) and the project's folders with their files. If you need to read some files before planning, answer with only {"need_files": ["path/one", "path/two"]} and they will be added: ask for all you need at once, at most 12 paths. A path that ends in "/" gives the index of that folder. Otherwise plan from the index; a worker is given the current content of every file its subtask changes and the declarations of the files it depends on.`

// maxPlanTries is how often the planner is asked for one plan when its answers cannot be used.
const maxPlanTries = 3

// maxPlannerCrashes is how often planning waits for a planner's node that crashed or dropped out, as fix rounds do.
const maxPlannerCrashes = 2

// plannerMayReturn reports whether a planner's node that failed a call can be ready again by itself. A model server that
// crashed keeps its model's name and starts again; with no model loaded, somebody has to load one first.
func (c *Controller) plannerMayReturn(node string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	hb := c.peekLiveLocked(node).hb
	return c.peekLiveLocked(node).conn == nil || hb == nil || hb.LoadedModel != "" || c.restartingLocked(node, time.Now())
}

func (c *Controller) planTask(ctx context.Context, t *Task) {
	if !c.prepareTree(ctx, t) || !c.placeStart(ctx, t) || c.holdForProject(t) {
		return
	}
	t.mu.Lock()
	mayAsk := !t.Asked && !t.Unattended
	t.flushQueuedLocked() // notes still waiting (Send now, a re-plan) join the round's messages, so they are in this prompt
	t.mu.Unlock()
	budget := c.plannerBudget(t)
	extra := "" // belongs to every prompt of this pass, also the one with the files the planner asks for
	if web := c.webContext(ctx, c.roundURLs(t), t.Owner); strings.TrimSpace(web) != "" {
		extra += web
		t.mu.Lock() // pages an outsider wrote went into the planner's prompt: the owner approves the plan first
		if t.HoldReason == "" {
			t.HoldReason = plannerWebHold
		}
		t.mu.Unlock()
	}
	extra += c.stashContext(ctx, t)
	extra += c.taskMemory(t)
	told := c.ownerToldFor(t, time.Now())
	extra += told.plannerText(t.repoDir(), roundRequestText(t), budget)
	user := c.plannerPrompt(t, budget) + extra
	c.mu.Lock()
	webSearch := c.settings.WebSearch
	c.mu.Unlock()
	t.mu.Lock()
	webSearch = webSearch && (t.Planner == "claude" || t.Planner == "openrouter") // cloud planners only; local models cannot search
	t.mu.Unlock()
	indexed := t.roundHasFiles() && repoNeedsIndex(t.repoDir(), budget)
	t.mu.Lock()
	mockup := t.Mockup
	testFirst := t.TestFirst && t.firstRequestLocked() && !t.Seeded
	t.mu.Unlock()
	// What later calls of this pass send again, a paid model reads from its cache. Writing it there costs a quarter more,
	// so only what is likely to be sent again is marked: a large project's index, and files after which it may ask for others.
	var cacheAt []int
	if indexed {
		cacheAt = append(cacheAt, len(user))
	}
	reads, noMore, temp := 0, false, 0.2 // files it asked for, and whether it may no longer ask
	crashes := 0
	var crash error // the first call lost to a crash or a dropped node
	var plan *Plan
	var against *Plan // usable, but it goes against the owner's words: kept in case the planner has no better one
	var lastErr error
	planOut, planMin, raised := t.plannerOut(8000, cloudPlanOut), planNeed, false
	var said error     // the reason that is in the log already
	readSince := false // it was given files since its last answer that could not be used
	for attempt := 0; attempt < maxPlanTries && plan == nil; attempt++ {
		req := llmRequest{System: plannerSystem + c.toolsPrompt(), User: user, CacheAt: cacheAt, MaxTokens: planOut, MinTokens: planMin, Temperature: temp, Label: "Planning", WebSearch: webSearch, Images: t.roundImages()}
		if indexed {
			req.System += plannerIndexHelp
		}
		if mockup {
			req.System += mockupHelp
		}
		if c.agentEnabled() {
			req.System += plannerInvestigateHelp
		}
		if t.Unattended {
			req.User += "\n\nNobody is watching this task (it was started by a schedule), so do not ask questions; produce the plan, using sensible defaults for anything still open."
		} else if !mayAsk {
			req.User += "\n\nYou have already asked your questions for this request. Do not ask again; produce the plan, using sensible defaults for anything still open."
		}
		if attempt > 0 {
			if lastErr != said {
				t.logf("warn", "Asking the planner again (try %d of %d): its answer could not be used: %v.", attempt+1, maxPlanTries, lastErr)
				said, readSince = lastErr, false
			}
			which := "Your previous answer"
			if readSince {
				which = "Before you asked for files, an answer of yours"
			}
			req.User += "\n\n" + which + " could not be used: " + lastErr.Error() + ". Answer again with only the JSON object."
			if !t.cloudPlanner() {
				// A local model's first answer failed (not JSON, asked again, a bad plan): this time
				// llama-server holds it to the plan's shape, and only to the answers still allowed
				// (no questions once it may not ask; files only while the index is in use).
				req.JSONSchema = planSchemaFor(mayAsk, indexed && !noMore)
				t.logf("info", "This time the answer is held to the plan's JSON shape.")
			}
		}
		resp, err := c.plannerCall(ctx, t, req)
		if errors.Is(err, errPlannerSwitched) && ctx.Err() == nil {
			c.planTask(ctx, t) // from the start: the prompt was made for the other planner's size and tools
			return
		}
		if err != nil && ctx.Err() == nil && !t.cloudPlanner() && isNodeProblem(err) {
			// The task is pinned to this planner, so it has no other node to go to, as a chat has.
			if crash == nil {
				crash = err
			}
			t.mu.Lock()
			node := strings.TrimPrefix(t.Planner, "node:")
			t.mu.Unlock()
			if crashes < maxPlannerCrashes && !c.nodeKnown(node) {
				crashes++
				attempt-- // removed from the cluster in the middle of the call: the next call finds another planner
				continue
			}
			if crashes < maxPlannerCrashes && c.plannerMayReturn(node) {
				crashes++
				t.logf("warn", "%s stopped while planning (%s). Waiting for it to come back, then asking it again.", c.nodeLabel(node), withoutErrCode(err.Error()))
				if c.waitNodeBack(ctx, node) {
					attempt-- // not the model's fault
					continue
				}
			}
			err = crash // what went wrong, not "no model is loaded" while it still starts
			if c.nodeKnown(node) && c.nothingComing(node) {
				err = fmt.Errorf("%s, the node that plans this task, has no model loaded: load one on the Nodes page, then try again", c.nodeLabel(node))
			}
		}
		if err != nil {
			if ctx.Err() == nil && against != nil && !errors.Is(err, errCancelled) {
				t.logf("warn", "The planner could not be asked again (%v); its first plan is kept.", err)
				break
			}
			if ctx.Err() == nil {
				c.failTask(t, err)
			}
			return
		}
		if ctx.Err() != nil { // sent now, stopped or steered: a newer pass owns the task
			return
		}
		if notes := t.takeQueued(); len(notes) > 0 {
			// The user added to the request while this answer was being written.
			// Keep the answer and give the planner the note in the same conversation.
			user += foldNotesPrompt(resp.Text, notes)
			t.logf("info", "Giving the planner your note (%d) with its answer so far.", len(notes))
			attempt-- // not a failed attempt
			continue
		}
		raw := []byte(extractJSON(resp.Text))
		var need struct {
			NeedFiles []string          `json:"need_files"`
			Subtasks  []json.RawMessage `json:"subtasks"`
		}
		_ = json.Unmarshal(raw, &need) // what is not JSON at all is dealt with below
		if asked := cleanWanted(need.NeedFiles); len(asked) > 0 && len(need.Subtasks) == 0 {
			if !indexed {
				lastErr = errors.New("you asked for files, but all files of the project are shown already; produce the plan")
				continue
			}
			if noMore {
				lastErr = fmt.Errorf("you asked for files again after %s; produce the plan with what you have seen", countOf(reads, "time"))
				continue
			}
			reads++
			// Never so much that the prompt outgrows what the planner can read. Without room for more it has to plan.
			more, again := moreFiles(t.repoDir(), user, roundRequestText(t), asked, budget/3, budget*11/12-len(user), maxPlannerReads-reads)
			user += more
			noMore = !again
			readSince = true
			if again {
				cacheAt = append(cacheAt, len(user))
			}
			t.logf("info", "The planner asked for %s from the project index: %s.", countOf(len(asked), "file"), someOf(asked))
			attempt-- // the file exchange is not a failed attempt
			continue
		}
		var ask struct {
			Questions []Question `json:"questions"`
			Note      string     `json:"note"`
		}
		if json.Unmarshal(raw, &ask) == nil && len(ask.Questions) > 0 {
			if !mayAsk {
				lastErr = errors.New("you asked questions again; produce the plan instead")
				continue
			}
			qs := cleanQuestions(ask.Questions)
			if len(qs) == 0 {
				lastErr = errors.New("the questions had no usable options")
				continue
			}
			t.mu.Lock()
			if ctx.Err() != nil { // the user steered meanwhile; a newer planning run owns the task
				t.mu.Unlock()
				return
			}
			if len(t.Queued) > 0 { // a note arrived after the last check: plan again with it
				t.mu.Unlock()
				c.replan(t, "Planning again with your note.")
				return
			}
			t.Asked = true
			t.Status = "awaiting_answers"
			t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "questions", Questions: qs, Text: strings.TrimSpace(ask.Note)})
			t.mu.Unlock()
			c.notifyTask(t, "question", fmt.Sprintf("The planner has %s for you.", countOf(len(qs), "question")))
			t.logf("info", "The planner has %s before planning.", countOf(len(qs), "question"))
			return
		}
		p := &Plan{}
		if err := json.Unmarshal(raw, p); err != nil {
			if resp.Looped {
				temp = 0.6 // at the same temperature it tends to run into the same loop
				lastErr = &parseError{errors.New("it kept repeating the same lines; keep the instructions short and write nothing twice")}
				continue
			}
			if t.cloudPlanner() && refused(resp) {
				lastErr = &parseError{fmt.Errorf("the model refused to answer (%s); put the request differently or pick another planner", resp.StopReason)}
				break // the same request would be refused again, and be paid for again
			}
			if resp.Cut && t.cloudPlanner() {
				lastErr = &parseError{fmt.Errorf("the plan was cut off before its end: %s; ask for less at a time", cutReason(resp))}
				// Only a spending cap can have held this call under what the model writes: then one more try is worth
				// paying for, with clearly more room, and the task pauses if the cap has none.
				capped := resp.ModelMax == 0 && resp.Afford == 0 && resp.Limit < planOut && resp.StopReason != "model_context_window_exceeded"
				if raised || !capped {
					break // another paid try would end the same way
				}
				raised = true
				planMin = min(planOut, max(planNeed, resp.Limit*3/2))
				continue
			}
			if resp.Cut {
				lastErr = &parseError{errors.New("it reached the length limit before the end; use fewer subtasks and shorter instructions")}
				continue
			}
			if strings.TrimSpace(resp.Text) == "" {
				lastErr = &parseError{errors.New("the answer was empty")}
				continue
			}
			lastErr = &parseError{fmt.Errorf("not valid JSON (%v)", err)}
			continue
		}
		if where := planInCommand(p); where != "" {
			if attempt < 2 {
				lastErr = fmt.Errorf("%s has other fields of the plan in it; it must be one shell command, and each field belongs in the JSON object itself", where)
				continue
			}
			t.logf("warn", "The planner wrote other parts of the plan into %s; they were cut off, so check what the plan deletes and tests.", where)
		}
		p.Assumptions = cleanAssumptions(p.Assumptions)
		dropWrapUps(p)
		mergeSharedFiles(p)
		foldInvestigations(p)
		if !mockup { // a mockup plan may only have its mockup files
			for _, s := range addForgottenFiles(p, t.repoDir()) {
				t.logf("info", "The plan's instructions change a file no subtask had: %s.", s)
			}
			if id := addGoMod(p, t.repoDir()); id != "" {
				t.logf("info", "The plan had Go files but no go.mod; %s writes it too.", id)
			}
		}
		if gone := repairDeps(p); len(gone) > 0 {
			t.logf("info", "Took impossible waits out of the plan: %s.", strings.Join(gone, ", "))
		}
		if err := validatePlan(p); err != nil {
			lastErr = err
			continue
		}
		if _, _, err := expandFileOps(t.repoDir(), p); err != nil {
			lastErr = err
			continue
		}
		if !mockup {
			c.useOwnSetupCommand(t, p)
			c.useOwnTestCommand(t, p)
			t.keepTestCommand(p)
		}
		if testFirst && !mockup {
			if err := enforceTestFirst(p); err != nil {
				lastErr = err
				continue
			}
			if err := validatePlan(p); err != nil { // the new dependencies must still make a valid plan
				lastErr = err
				continue
			}
		}
		if mockup {
			p.Mockup, p.SetupCommand, p.TestCommand = true, "", ""
			if err := validateMockupPlan(p); err != nil {
				lastErr = err
				continue
			}
		}
		if again := told.planAgain(t.repoDir(), p); again != "" && against == nil && attempt < 2 {
			against, lastErr = p, errors.New(again)
			said = lastErr
			t.logf("info", "Asking the planner again: %s.", again)
			continue
		}
		plan = p
	}
	if plan == nil {
		plan = against
	}
	if plan == nil && !mockup && lastErr != nil && c.agentEnabled() {
		// No usable plan after the retries: offer to run the request as one agent
		// task instead of ending it. The plan card waits for the person's yes.
		plan = singleAgentPlan(t, lastErr)
		c.useOwnSetupCommand(t, plan)
		c.useOwnTestCommand(t, plan)
		t.keepTestCommand(plan)
		t.logf("warn", "The planner did not produce a usable plan (%v); offering to run it as a single agent task.", lastErr)
	}
	if plan == nil {
		c.failTask(t, fmt.Errorf("the planner did not produce a usable plan: %v. Try again, describe the task in smaller steps, or pick a bigger planner", lastErr))
		return
	}
	c.checkPlan(ctx, t, plan)
	shared := t.sharedNames(plan)
	told = c.ownerToldFor(t, time.Now()) // with what they wrote while this was planned
	ownerHold := told.holdText(t.repoDir(), plan)
	look, looked := c.lookAgain(t) // the plan it waits for may be approved by now
	t.mu.Lock()
	if ctx.Err() != nil { // the user steered meanwhile; a newer planning run owns the task
		t.mu.Unlock()
		return
	}
	if len(t.Queued) > 0 { // a note arrived after the last check: plan again with it
		t.mu.Unlock()
		c.replan(t, "Planning again with your note.")
		return
	}
	plan.Rewrite = t.askedRewritesLocked(plan.Rewrite, shared) // so the plan card says what will happen
	t.Plan, t.shared, t.sharedOf = plan, shared, plan
	renamed := "" // for the Usage page: saved once t.mu is free, and before this run counts as ended or the next one starts
	if t.Title == "" && plan.Title != "" {
		t.Title = plan.Title
		renamed = plan.Title
	}
	t.Subtasks = make([]*SubtaskState, len(plan.Subtasks))
	for i, s := range plan.Subtasks {
		t.Subtasks[i] = &SubtaskState{ID: s.ID, Status: "pending"}
	}
	t.EstimateUSD = 0
	if isCloudPlanner(t.Planner) && t.AfterPlan == "" { // nothing more is paid for when a node takes over
		files := 0
		for _, s := range plan.Subtasks {
			files += len(s.Files)
		}
		repoTok := files * 1200
		var fix float64
		if t.Planner == "openrouter" {
			fix = openRouterEstimate(t.ORModel, (repoTok+3000)*charsPerToken, (repoTok/2+500)*3)
		} else {
			fix = usageCost(t.ClaudeModel, repoTok+3000, repoTok/2+500, 0, 0)
		}
		t.EstimateUSD = t.CostUSD + 1.5*fix
	}
	t.Status = "awaiting_approval"
	if looked {
		look.applyLocked(t)
	}
	cp := *plan
	shownBefore := t.planShownLocked() // checked before this plan joins the messages
	t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "plan", Plan: &cp, Text: strings.TrimSpace(plan.Note)})
	var unasked []string
	if t.approvesItselfLocked() {
		unasked = t.unaskedDeletesLocked(plan)
	}
	if len(unasked) > 0 {
		t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Waiting for you: this plan deletes " + someOf(unasked) + ", and the request does not ask to delete anything."})
	} else if t.approvesItselfLocked() {
		now := time.Now()
		t.Approved = &now
		t.Status = "running"
		t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Approved on its own: this task was started by a schedule."})
		t.mu.Unlock()
		t.logf("info", "Plan ready: %d subtasks; approved on its own (scheduled).", len(plan.Subtasks))
		c.spendRename(t.ID, renamed) // does nothing without a new name
		c.startTask(t, c.execTask)
		return
	}
	if t.FromChat && t.Round == 1 && !shownBefore {
		if hold := joinHolds(autoApproveHold(t, plan), ownerHold, plan); hold == "" {
			now := time.Now()
			t.Approved, t.SelfStarted = &now, t.Round
			t.Status = "running"
			t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Started on its own: the project conversation asked for this work. Stop it any time."})
			t.mu.Unlock()
			t.logf("info", "Plan ready: %d subtasks; started on its own (from the project conversation).", len(plan.Subtasks))
			c.stopReplacedPlans(t)
			c.spendRename(t.ID, renamed) // does nothing without a new name
			c.startTask(t, c.execTask)
			return
		} else {
			t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Waiting for you: " + hold + "."})
		}
	} else if ownerHold != "" {
		t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Before you approve: " + ownerHold + "."})
	}
	t.mu.Unlock()
	c.stopReplacedPlans(t)
	c.spendRename(t.ID, renamed)
	c.notifyTask(t, "plan", fmt.Sprintf("Plan ready with %d subtasks. Review it and approve to start.", len(plan.Subtasks)))
	t.logf("info", "Plan ready: %d subtasks. Review it and approve to start.", len(plan.Subtasks))
}

// asksDelete: the request is about taking files away or moving their text.
var asksDelete = regexp.MustCompile(`(?i)\b(delet(e|es|ing)|remov(e|es|ing)|clean(ing)? (up|out)|clean-?up|tidy(ing)? up|prun(e|ing)|purg(e|ing)|merg(e|ing)|mov(e|ing)|renam(e|ing)|split(ting)?|consolidat(e|ing)|archiv(e|ing)|get rid|throw (away|out))\b`)

// unaskedDeletesLocked names the bigger files that a plan deletes though the person's request says nothing like it. t.mu is held.
func (t *Task) unaskedDeletesLocked(p *Plan) (out []string) {
	if len(p.Delete) == 0 || asksDelete.MatchString(t.ownWordsLocked()) {
		return nil
	}
	_, files, err := expandFileOps(t.repoDir(), p) // a folder counts as the files in it
	if err != nil {
		return nil // such a plan is refused before it runs
	}
	for _, f := range files {
		p, err := safeJoin(t.repoDir(), f)
		if err != nil {
			continue
		}
		if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
			continue
		}
		if text, ok := t.contentNow(f); !ok || !isSmall(text) {
			out = append(out, f)
		}
	}
	return out
}

// approvesItselfLocked says whether the first plan of a task a schedule started is approved without anyone:
// not once somebody answered or steered it from outside the web UI. HoldReason does not stop it: nobody is there to
// click, and the pages are ones the saved request names (docs/access.md, Known choices). t.mu is held.
func (t *Task) approvesItselfLocked() bool {
	return t.Unattended && t.Round == 1 && !t.LinkAnswered && !t.KnownAnswered && !t.MCPSteered
}

// autoApproveHold says why a plan the project conversation asked for still
// waits for the owner, or "" when it may start on its own. Writing files into
// the project is the work the owner asked for, also when a paid model plans it: the task's
// spending cap and the monthly caps limit what that costs. Removing files is
// not, so that keeps the approval step.
func autoApproveHold(t *Task, p *Plan) string {
	switch {
	case p.Fallback && !t.Unattended:
		return "the planner could not make a plan, so you choose whether to run it as one agent task"
	case t.HoldReason != "":
		return t.HoldReason
	case t.OpenAsk != "":
		return t.OpenAsk
	case t.PlanOnly:
		return t.planOnlyWhy()
	case t.LinkAnswered:
		return "the planner's questions were answered from a notification link, so you approve the plan yourself"
	case t.MCPSteered:
		return "a program connected over MCP answered or changed this task, so you approve the plan yourself"
	case len(p.Delete) > 0 || len(p.Rename) > 0:
		var does []string
		if len(p.Delete) > 0 {
			does = append(does, "deletes "+fewOf(p.Delete))
		}
		if len(p.Rename) > 0 {
			var moved []string
			for _, r := range p.Rename {
				moved = append(moved, r.From+" to "+r.To)
			}
			does = append(does, "renames "+fewOf(moved))
		}
		return fileOpsHold + strings.Join(does, " and ")
	}
	return ""
}

const fileOpsHold = "this plan deletes or renames files in the project: it "

// clickHoldLocked is why only a person's click may start the plan, "" when there is no such reason: outside text was read
// (HoldReason), or the owner owes an answer to the work (OpenAsk, for the first request). t.mu is held.
func (t *Task) clickHoldLocked() string {
	if t.HoldReason == "" && t.Round <= 1 {
		return t.OpenAsk
	}
	return t.HoldReason
}

// joinHolds puts the reason that names the owner's words first. The general one about deleting files goes when that one
// names every file already.
func joinHolds(hold, owner string, p *Plan) string {
	named := len(p.Rename) == 0 && !slices.ContainsFunc(p.Delete, func(f string) bool { return !strings.Contains(owner, shortRel(f)) })
	switch {
	case owner == "":
		return hold
	case hold == "" || strings.HasPrefix(hold, fileOpsHold) && named:
		return owner
	}
	return owner + ". Also, " + hold
}

// planShownLocked reports whether a plan was already shown in the current
// round (also one an edit superseded): the owner has seen one and changed
// something, so the next plan waits for them again. t.mu must be held.
func (t *Task) planShownLocked() bool {
	for _, m := range t.Messages {
		if m.Round == t.Round && m.Kind == "plan" && !m.Remade {
			return true
		}
	}
	return false
}

// cleanAssumptions trims the planner's assumptions to what the plan card can show: at most 6, blanks dropped,
// the chosen value always among the options and first, at most 5 options each, no duplicates.
func cleanAssumptions(in []Assumption) []Assumption {
	var out []Assumption
	for _, a := range in {
		if len(out) == 6 {
			break
		}
		a.Topic, a.Choice = strings.TrimSpace(a.Topic), strings.TrimSpace(a.Choice)
		if a.Topic == "" || a.Choice == "" {
			continue
		}
		opts := []string{a.Choice}
		for _, o := range a.Options {
			o = strings.TrimSpace(o)
			dup := false
			for _, x := range opts {
				if strings.EqualFold(x, o) {
					dup = true
				}
			}
			if o != "" && !dup && len(opts) < 5 {
				opts = append(opts, o)
			}
		}
		a.Options = opts
		out = append(out, a)
	}
	return out
}

// cleanQuestions trims the planner's questions to what the UI can show.
func cleanQuestions(in []Question) []Question {
	var out []Question
	for i, q := range in {
		if len(out) == 4 {
			break
		}
		q.Question = strings.TrimSpace(q.Question)
		var opts []string
		for _, o := range q.Options {
			if o = strings.TrimSpace(o); o != "" && len(opts) < 5 {
				opts = append(opts, o)
			}
		}
		if q.Question == "" {
			continue
		}
		q.Options = opts
		var rec []string // keep only recommendations that are real options, once each, and one for a single-choice question
		for _, r := range q.Recommended {
			r = strings.TrimSpace(r)
			for _, o := range opts {
				if strings.EqualFold(o, r) && !slices.Contains(rec, o) && (q.Multi || len(rec) == 0) {
					rec = append(rec, o)
				}
			}
		}
		q.Recommended = rec
		q.ID = fmt.Sprintf("q%d", i+1)
		out = append(out, q)
	}
	return out
}

// dropWrapUps takes back the files a subtask claims on top of others that already write them. Small models like to end a
// plan with "put the package together", listing every file again; merging by shared files would then make one giant
// subtask of the whole plan. Such a subtask keeps the files only it has, or goes when it has none.
func dropWrapUps(p *Plan) {
	norm := func(f string) string { return strings.TrimPrefix(strings.TrimSpace(f), "./") }
	for i := 0; i < len(p.Subtasks); i++ {
		s := &p.Subtasks[i]
		mine := map[string]bool{}
		for _, f := range s.Files {
			mine[norm(f)] = true
		}
		var covered []string       // ids of smaller subtasks all of whose files s claims too
		taken := map[string]bool{} // their files
		for _, o := range p.Subtasks {
			inside, fresh := len(o.Files) > 0 && len(o.Files) < len(mine), false
			for _, f := range o.Files {
				inside, fresh = inside && mine[norm(f)], fresh || !taken[norm(f)]
			}
			if o.ID == s.ID || !inside || !fresh {
				continue
			}
			covered = append(covered, o.ID)
			for _, f := range o.Files {
				taken[norm(f)] = true
			}
		}
		if len(covered) < 2 {
			continue
		}
		s.Files = slices.DeleteFunc(s.Files, func(f string) bool { return taken[norm(f)] })
		if len(s.Files) > 0 {
			continue
		}
		gone := s.ID
		p.Subtasks = slices.Delete(p.Subtasks, i, i+1)
		i--
		// Whoever waited for it waits for the parts instead, except parts that wait for them.
		for j := range p.Subtasks {
			d := &p.Subtasks[j]
			if !slices.Contains(d.DependsOn, gone) {
				continue
			}
			d.DependsOn = slices.DeleteFunc(d.DependsOn, func(x string) bool { return x == gone })
			for _, c := range covered {
				if c != d.ID && !slices.Contains(d.DependsOn, c) && !dependsOn(p, c, d.ID) {
					d.DependsOn = append(d.DependsOn, c)
				}
			}
		}
	}
}

// changesFile finds "add the command to main.go", "update README.md" and the like in a subtask's instructions.
// The file follows the verb at once, or after "in", "to" or "into": "add tests that use main.go" does not change it.
var changesFile = regexp.MustCompile("(?i)\\b(?:(?:update|change|modify|edit|extend)|(?:update|change|modify|edit|extend|add|register|wire|insert)\\b([^.\\n]{0,60}?) (?:in|to|into))(?: the| existing| file)* [`'\"(]*([\\w./-]*\\w\\.\\w+)")

// inFileChange is the other order, which planners write as often: "In main.go's run function, add a case". It counts only
// where a sentence starts that way (or after "and", "then"), and only when the order to change follows the place at once:
// "In store.go there is a helper, call it" changes nothing there.
var inFileChange = regexp.MustCompile("(?i)(?:^\\W*(?:\\d+[.)]\\s*)?(?:(?:also|next|finally|now|then|and)\\b,?\\s*)*|\\b(?:and|then),? )(?:in|inside) (?:the )?(?:existing )?(?:file )?[`'\"(]*([\\w./-]*\\w\\.\\w+)[`'\")]*" +
	"(?:(?:'s|,? (?:in|inside|within|at|after|before|below|near))\\b[^,:]{0,50}?)?[,:]?\\s+(?:(?:also|then)\\s+)?" +
	"(?:add|register|wire|insert|change|update|modify|edit|extend|replace|remove|call|handle|dispatch|hook|import)\\b")

// otherFile finds words after which "in store.go" says where something is, not what to change: "add a list that uses the
// helper in store.go".
var otherFile = regexp.MustCompile(`(?i)\b(that|which|with|using|uses?|like|similar|from|writes?|reads?)\b`)

// notAChange finds words before a file's name that turn an order around or make it an example: "do not change main.go".
var notAChange = regexp.MustCompile(`(?i)\b(?:not\s|never\b|without\b|no need\b|nothing\b|unchanged\b|already\b|for example\b|for instance\b)|n't\b`)

var egWords = regexp.MustCompile(`(?i)\be\.g\.`) // its dots would end a sentence

var instructionEnd = regexp.MustCompile(`[.!?;]\s+|\n`)

// filesToChange names the files that a subtask's instructions order to be changed.
func filesToChange(instructions string) (names []string) {
	instructions = egWords.ReplaceAllString(instructions, "for example")
	for _, line := range instructionEnd.Split(instructions, -1) {
		for _, m := range changesFile.FindAllStringSubmatchIndex(line, -1) {
			between := ""
			if m[2] >= 0 {
				between = line[m[2]:m[3]]
			}
			if !otherFile.MatchString(between) && !notAChange.MatchString(line[:m[5]]) {
				names = append(names, line[m[4]:m[5]])
			}
		}
		for _, m := range inFileChange.FindAllStringSubmatchIndex(line, -1) {
			if !notAChange.MatchString(line[:m[1]]) {
				names = append(names, line[m[2]:m[3]])
			}
		}
	}
	return names
}

// addForgottenFiles gives a subtask the existing files its own instructions change but no subtask lists: a worker may
// only write the files on its list, so a new command was written and never connected. A file of any size can be added:
// one too long to show whole is changed with edit blocks (partfiles.go). It returns what it added.
func addForgottenFiles(p *Plan, repo string) []string {
	norm := func(f string) string { return strings.TrimPrefix(strings.TrimSpace(f), "./") }
	owned, ownedBase, exists := map[string]bool{}, map[string]bool{}, map[string]bool{}
	take := func(f string) {
		owned[norm(f)], ownedBase[path.Base(norm(f))] = true, true
	}
	for _, s := range p.Subtasks {
		for _, f := range s.Files {
			take(f)
		}
	}
	byBase := map[string][]string{}
	for _, f := range listRepo(repo) {
		switch path.Ext(f.Path) {
		case ".json", ".jsonl", ".csv", ".tsv", ".txt", ".log", ".lock", ".sum": // data a program writes, not a file to write anew
		default:
			exists[f.Path] = true
			byBase[path.Base(f.Path)] = append(byBase[path.Base(f.Path)], f.Path)
		}
	}
	for _, f := range p.Delete {
		take(f)
	}
	for _, r := range p.Rename {
		take(r.From)
		take(r.To)
	}
	var added []string
	for i := range p.Subtasks {
		s := &p.Subtasks[i]
		if !slices.ContainsFunc(s.Files, func(f string) bool { return !isTestFilePath(f) }) {
			continue
		}
		for _, name := range filesToChange(s.Instructions) {
			f := norm(name)
			// "main.go" for cmd/app/main.go: only where one file has that name and the plan lists none like it.
			if !exists[f] && !strings.Contains(f, "/") && !ownedBase[f] && len(byBase[f]) == 1 {
				f = byBase[f][0]
			}
			if exists[f] && !owned[f] {
				take(f)
				s.Files = append(s.Files, f)
				added = append(added, fmt.Sprintf("%s now writes %s", s.ID, f))
			}
		}
	}
	return added
}

// addGoMod gives a new Go project the go.mod its plan forgot: without one nothing compiles, and no worker writes a file that
// is not its own. The first subtask with a Go file that is not a test gets it. It returns that subtask's id, "" when nothing was missing.
func addGoMod(p *Plan, repo string) string {
	first := -1
	for i, s := range p.Subtasks {
		for _, f := range s.Files {
			f = strings.TrimPrefix(strings.TrimSpace(f), "./")
			if path.Base(f) == "go.mod" {
				return ""
			}
			if path.Ext(f) == ".go" && !isTestFilePath(f) && first < 0 { // not a tests-only subtask: "tests first" needs one
				first = i
			}
		}
	}
	if first < 0 {
		return ""
	}
	for _, f := range listRepo(repo) {
		if path.Base(f.Path) == "go.mod" || path.Ext(f.Path) == ".go" { // an existing project, or files that need none
			return ""
		}
	}
	s := &p.Subtasks[first]
	s.Files = append(s.Files, "go.mod")
	s.Instructions = strings.TrimSpace(s.Instructions) + "\n\nAlso write go.mod in the project's top folder: the module name the request gives, else a short name for the project, and `go 1.21`."
	return s.ID
}

// repairDeps takes out what makes a plan's order impossible, instead of asking for the whole plan again (minutes on a
// local model): a subtask waiting for itself or for one that does not exist, and in a cycle the wait for a subtask that
// comes later in the plan. Merging subtasks can close a cycle too. It returns what it took out.
func repairDeps(p *Plan) (gone []string) {
	at := map[string]int{}
	for i := range p.Subtasks {
		s := &p.Subtasks[i]
		s.ID = strings.TrimSpace(s.ID)
		at[s.ID] = i
		for j := range s.DependsOn {
			s.DependsOn[j] = strings.TrimSpace(s.DependsOn[j])
		}
	}
	drop := func(s *PlanSubtask, d string, yes bool) bool {
		if yes {
			gone = append(gone, fmt.Sprintf("%s for %q", s.ID, d))
		}
		return yes
	}
	for i := range p.Subtasks {
		s := &p.Subtasks[i]
		s.DependsOn = slices.DeleteFunc(s.DependsOn, func(d string) bool {
			_, ok := at[d]
			return drop(s, d, !ok || d == s.ID)
		})
	}
	for i := range p.Subtasks {
		s := &p.Subtasks[i]
		s.DependsOn = slices.DeleteFunc(slices.Clone(s.DependsOn), func(d string) bool { return drop(s, d, at[d] > i && dependsOn(p, d, s.ID)) })
	}
	return gone
}

// dependsOn says whether subtask a waits for b, directly or through others.
func dependsOn(p *Plan, a, b string) bool {
	seen := map[string]bool{}
	var walk func(id string) bool
	walk = func(id string) bool {
		if id == b {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
		for _, s := range p.Subtasks {
			if s.ID == id {
				return slices.ContainsFunc(s.DependsOn, walk)
			}
		}
		return false
	}
	return walk(a)
}

// mergeSharedFiles folds subtasks that claim the same file into the first one
// that claims it, so two workers never write one file at once. Small models do
// this often (for example an index.html split into "markup" and "script").
// The merged subtask keeps every file and instruction, and anything that
// depended on a removed subtask now depends on the survivor.
func mergeSharedFiles(p *Plan) {
	norm := func(f string) string { return strings.TrimPrefix(strings.TrimSpace(f), "./") }
	for {
		owner := map[string]int{}
		from, into := -1, -1
		for i, s := range p.Subtasks {
			for _, f := range s.Files {
				f = norm(f)
				if o, ok := owner[f]; ok && o != i {
					from, into = i, o
					break
				}
				owner[f] = i
			}
			if from >= 0 {
				break
			}
		}
		if from < 0 {
			return
		}
		mergeSubtask(p, into, from)
	}
}

// foldInvestigations makes one investigation of those that could run side by side. Small models plan one per symptom
// ("find out why the total is wrong", "find out why shipping is wrong"), and each then reads the same files from the start.
func foldInvestigations(p *Plan) {
	key := func(s PlanSubtask) string {
		deps := slices.Clone(s.DependsOn)
		sort.Strings(deps)
		return strings.Join(slices.Compact(deps), "\x00")
	}
	digs := func(s PlanSubtask) bool {
		return strings.EqualFold(strings.TrimSpace(s.Kind), "investigate") && len(s.Files) == 0 && !s.Edits
	}
	for i := 0; i < len(p.Subtasks); i++ {
		for j := len(p.Subtasks) - 1; j > i; j-- {
			if a, b := p.Subtasks[i], p.Subtasks[j]; a.ID != b.ID && digs(a) && digs(b) && key(a) == key(b) {
				mergeSubtask(p, i, j)
			}
		}
	}
}

// mergeSubtask folds subtask from into subtask into (indexes in p.Subtasks).
func mergeSubtask(p *Plan, into, from int) {
	norm := func(f string) string { return strings.TrimPrefix(strings.TrimSpace(f), "./") }
	dst, src := &p.Subtasks[into], p.Subtasks[from]
	have := map[string]bool{}
	for _, f := range dst.Files {
		have[norm(f)] = true
	}
	for _, f := range src.Files {
		if !have[norm(f)] {
			dst.Files = append(dst.Files, f)
			have[norm(f)] = true
		}
	}
	if dst.Title != "" && src.Title != "" {
		dst.Title += " + " + src.Title
	}
	if si := strings.TrimSpace(src.Instructions); si != "" {
		dst.Instructions = strings.TrimSpace(dst.Instructions + "\n\n" + si)
	}
	if src.Kind == "" {
		dst.Kind = ""
	}
	if dst.Difficulty != src.Difficulty && src.Difficulty == "hard" {
		dst.Difficulty = "hard"
	}
	dst.DependsOn = append(dst.DependsOn, src.DependsOn...)
	p.Subtasks = append(p.Subtasks[:from], p.Subtasks[from+1:]...)
	for i := range p.Subtasks {
		s := &p.Subtasks[i]
		seen := map[string]bool{}
		var deps []string
		for _, d := range s.DependsOn {
			if d == src.ID {
				d = p.Subtasks[into].ID
			}
			if d != s.ID && !seen[d] {
				seen[d] = true
				deps = append(deps, d)
			}
		}
		s.DependsOn = deps
	}
}

func validatePlan(p *Plan) error {
	if len(p.Subtasks) == 0 && len(p.Delete) == 0 && len(p.Rename) == 0 {
		return errors.New("the plan has no subtasks")
	}
	if len(p.Subtasks) > maxSubtasks {
		return fmt.Errorf("the plan has %d subtasks; use at most 12", len(p.Subtasks))
	}
	ids := map[string]bool{}
	owner := map[string]string{}
	for i := range p.Subtasks {
		s := &p.Subtasks[i]
		s.ID = strings.TrimSpace(s.ID)
		if s.ID == "" || ids[s.ID] {
			return fmt.Errorf("subtask ids must be unique and non-empty (%q)", s.ID)
		}
		ids[s.ID] = true
		s.Difficulty = normDifficulty(s.Difficulty)
		if k := strings.ToLower(strings.TrimSpace(s.Kind)); k == "investigate" {
			s.Kind = k
		} else {
			s.Kind = ""
		}
		if len(s.Files) == 0 && s.Kind != "investigate" {
			return fmt.Errorf("subtask %s lists no files", s.ID)
		}
		for j, f := range s.Files {
			f = strings.TrimPrefix(strings.TrimSpace(f), "./")
			s.Files[j] = f
			if _, err := safeJoin("/repo", f); err != nil || f == "" {
				return fmt.Errorf("subtask %s has a bad file path %q", s.ID, f)
			}
			if o, ok := owner[f]; ok {
				if o == s.ID {
					continue // listed twice by the same subtask
				}
				return fmt.Errorf("file %s is assigned to both %s and %s", f, o, s.ID)
			}
			owner[f] = s.ID
		}
	}
	if err := validateFileOps(p, owner); err != nil {
		return err
	}
	p.cleanRewrites(owner)
	var pats []string
	for _, a := range p.Artifacts {
		a = strings.TrimPrefix(strings.TrimSpace(a), "./")
		if _, err := safeJoinLexical("/repo", a); err != nil || a == "" {
			return fmt.Errorf("the artifact pattern %q is not a path inside the project", a)
		}
		pats = append(pats, a)
	}
	if len(pats) > 20 {
		return errors.New("the plan lists more than 20 artifact patterns")
	}
	p.Artifacts = pats
	for _, s := range p.Subtasks {
		for _, d := range s.DependsOn {
			if !ids[d] {
				return fmt.Errorf("subtask %s depends on unknown subtask %s", s.ID, d)
			}
		}
	}
	// Reject dependency cycles.
	state := map[string]int{}
	deps := map[string][]string{}
	for _, s := range p.Subtasks {
		deps[s.ID] = s.DependsOn
	}
	var visit func(string) bool
	visit = func(id string) bool {
		switch state[id] {
		case 1:
			return false
		case 2:
			return true
		}
		state[id] = 1
		for _, d := range deps[id] {
			if !visit(d) {
				return false
			}
		}
		state[id] = 2
		return true
	}
	for _, s := range p.Subtasks {
		if !visit(s.ID) {
			return errors.New("subtask dependencies form a cycle")
		}
	}
	return nil
}

func (c *Controller) failTask(t *Task, err error) {
	if errors.Is(err, errCancelled) {
		return
	}
	said := withoutErrCode(err.Error())
	t.mu.Lock()
	t.Error = advised(said)
	t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "error", Text: said})
	t.mu.Unlock()
	t.setStatus("failed")
	c.notifyTask(t, "failed", said)
	if t.firstEnd() {
		go c.taskFinishedToChat(t)
		go c.chainNext(t)
	}
	t.logf("error", "%v", err)
}

// singleAgentPlan is the plan offered when the planner could not make a usable
// one: one step that an agent with read, search, edit and run tools works
// through alone. It reuses the investigate path (agent.go) with Edits set.
func singleAgentPlan(t *Task, why error) *Plan {
	req := roundRequestText(t)
	quoted := quotedBlock(t, 6000)
	title := strings.TrimSpace(t.Title)
	if title == "" {
		title = firstLine(req, 60)
	}
	if title == "" {
		title = "Single agent task"
	}
	return &Plan{
		Title:    title,
		Summary:  "One agent works through the whole request with tools: it reads the project, changes files, and runs commands to check its work.",
		Fallback: true,
		Note:     "The planner could not make a usable plan (" + firstLine(why.Error(), 160) + "). Run the request as a single agent task instead?",
		Subtasks: []PlanSubtask{{ID: "t1", Title: "Do the whole request", Kind: "investigate", Edits: true, Difficulty: "hard", Files: []string{}, DependsOn: []string{}, Instructions: req + quoted}},
	}
}

// planFieldRe finds a line that starts with the name of a plan field, as in "preview_page: ”".
var planFieldRe = regexp.MustCompile(`(?m)^[ \t"'{,-]*(title|summary|language|setup_command|test_command|build_command|artifacts|preview_page|preview_command|preview_url|note|assumptions|delete|rename|subtasks|depends_on)["']?[ \t]*:([ \t]|$)`)

// planInCommand cuts off the rest of a plan that a model wrote into one of the plan's commands, which could then never
// pass, and names the last field it did that for ("" when there is none).
func planInCommand(p *Plan) string {
	where := ""
	for _, f := range []struct {
		name string
		cmd  *string
	}{{"setup_command", &p.SetupCommand}, {"test_command", &p.TestCommand}, {"build_command", &p.BuildCommand}, {"preview_command", &p.PreviewCommand}} {
		first, rest, more := strings.Cut(*f.cmd, "\n")
		if !more {
			continue
		}
		if at := planFieldRe.FindStringIndex(rest); at != nil {
			*f.cmd, where = strings.TrimSpace(first+"\n"+rest[:at[0]]), f.name
		}
	}
	return where
}

// roundRequestText is what the person asked in the current round, in their
// own words (the task's first prompt when the round has no messages of its own).
func roundRequestText(t *Task) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.roundRequestLocked()
}

func (t *Task) roundRequestLocked() string {
	var parts []string
	for _, m := range t.Messages {
		if m.Round == t.Round && !m.Superseded && m.Role == "user" && (m.Kind == "text" || m.Kind == "answers") && strings.TrimSpace(m.Text) != "" {
			parts = append(parts, strings.TrimSpace(m.quotesLeftOut()))
		}
	}
	if len(parts) == 0 {
		return strings.TrimSpace(t.Prompt)
	}
	return strings.Join(parts, "\n\n")
}
