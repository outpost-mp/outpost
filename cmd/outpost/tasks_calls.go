package main

// Model calls (planner and node inference, cost metering) and node selection.
// Split out of tasks.go; see that file for the task model and overview.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"outpost/internal/llm"
)

// errCancelled marks work stopped by the user.
var errCancelled = errors.New("cancelled")

// errPlannerSwitched: a planning call waited at a cap and the person picked another planner, so the plan's prompt has to
// be made again for that one.
var errPlannerSwitched = errors.New("another planner was picked while the task was paused")

// switchedWhilePlanning reports whether a task that is being planned has another planner than was.
func (t *Task) switchedWhilePlanning(was string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Status == "planning" && t.Planner != was
}

// plannerCall runs one request on the task's planner. For Claude and
// OpenRouter it enforces the soft cap: the task pauses before a call that would exceed it and waits
// for the user to raise the cap or switch to a local planner.
func (c *Controller) plannerCall(ctx context.Context, t *Task, req llmRequest) (*llmResponse, error) {
	waited, said := false, false
	for {
		woke := c.nodeWake.wait() // before the look, so a heartbeat in between still wakes us
		t.mu.Lock()
		planner, model, orModel, cap, owner := t.Planner, t.ClaudeModel, t.ORModel, t.CapUSD, t.Owner
		t.mu.Unlock()
		if !isCloudPlanner(planner) {
			node, err := c.plannerNode(t, planner)
			if err == errPlannerMoved {
				continue // another call of this task chose the new planner meanwhile: use that one
			}
			if err == errPlannerByHand {
				if !said {
					said = true
					t.logf("warn", "Waiting: %s now runs a model that is only used when it is picked by name. Load another model on a node, or pick this node as the task's planner.", c.nodeLabel(strings.TrimPrefix(planner, "node:")))
				}
				select {
				case <-ctx.Done():
					return nil, errCancelled
				case <-woke:
				case <-time.After(5 * time.Second):
				}
				continue
			}
			if err != nil {
				return nil, err
			}
			return c.nodeCall(ctx, t, node, req, true)
		}
		// The last check before money is spent: whatever route set the planner, the task's owner must
		// hold the permission now (it may have been taken away since the task was made).
		if !c.userMayPay(owner) {
			return nil, errors.New("this task's owner does not have permission to use paid cloud models; switch it to a planner on your nodes, or ask an admin")
		}
		if err := c.canSave("what a paid model writes"); err != nil {
			return nil, err // money spent on an answer that would be lost
		}
		if planner == "openrouter" {
			_ = openRouterCatalog().Refresh(ctx, c.openRouterKey(), false) // for prices; cached for an hour
		}
		estFor := func(maxOut int) float64 {
			if planner == "openrouter" {
				est := openRouterEstimate(orModel, req.Size(), maxOut)
				if req.WebSearch {
					est += webSearchUses * 0.004 // OpenRouter's web plugin, about $4 per 1,000 results
				}
				return est
			}
			est := estimateCost(model, req.Size(), maxOut)
			if req.WebSearch {
				est += webSearchUses * webSearchUSD
			}
			return est
		}
		need := req.MinTokens
		if need <= 0 {
			need = cloudDefaultNeed
		}
		maxOut, release, wait, est, kind := c.capFit(t, cap, estFor, req.MaxTokens, need)
		if wait != nil {
			if !waited {
				waited = true
				t.logf("info", "%s: waiting for another paid call to end: the spending cap has no room for both.", req.Label)
			}
			if err := waitForHold(ctx, wait); err != nil {
				return nil, err
			}
			t.mu.Lock()
			t.runStarted = time.Now() // as at the cap, the wait does not count towards the unattended limit
			t.mu.Unlock()
			if t.switchedWhilePlanning(planner) {
				return nil, errPlannerSwitched
			}
			continue
		}
		if release == nil {
			t.mu.Lock()
			raised := kind == "" && t.CapUSD != cap // changed from the top bar since it was read (handleTaskCap)
			t.mu.Unlock()
			if raised {
				continue // not asleep under a cap it now passes
			}
			if err := c.pauseForCap(ctx, t, est, kind); err != nil {
				return nil, err
			}
			if t.switchedWhilePlanning(planner) {
				return nil, errPlannerSwitched
			}
			continue
		}
		defer release() // the loop ends with this call: every path below returns
		send := req
		send.MaxTokens = maxOut
		if maxOut < req.MaxTokens {
			t.logf("info", "%s: the answer is limited to %s tokens to stay under the spending cap.", req.Label, fmtInt(maxOut))
		}
		var resp *llmResponse
		var err error
		who := "Claude"
		if planner == "openrouter" {
			who = "OpenRouter"
		}
		live := taskLive.begin(t.ID, req.Sub, req.Label, who, true)
		send.Live = live
		if planner == "openrouter" {
			resp, err = callOpenRouter(ctx, c.openRouterKey(), orModel, send)
		} else {
			resp, err = callClaude(ctx, c.anthropicKey(), model, send)
		}
		live.End()
		if err != nil {
			if resp != nil { // the try broke off after it had used tokens
				total := c.meterCall(t, planner, resp)
				t.logf("cost", "%s: the answer broke off; about $%.4f is counted for what it had used (task total $%.4f)", req.Label, resp.CostUSD, total)
			}
			if ctx.Err() != nil {
				// A call that is cancelled (Stop, Send now) has no final usage: only what the stream had reported
				// is counted, and the provider may bill more.
				t.logf("info", "%s: call cancelled; its partial answer is discarded.", req.Label)
				return nil, errCancelled
			}
			// Claude is down or the account cannot pay: the task waits and sends this call again. Nothing that is done
			// is asked for again.
			if why := llm.Away(err); why != "" {
				release() // a call that waits holds nothing under the caps
				if err := c.pauseForAway(ctx, t, who, why, err, resp == nil); err != nil {
					return nil, err
				}
				if t.switchedWhilePlanning(planner) {
					return nil, errPlannerSwitched
				}
				continue
			}
			return nil, err
		}
		t.mu.Lock()
		t.awaySaid, t.awayTries = "", 0
		t.mu.Unlock()
		resp.Limit = send.MaxTokens
		if resp.ModelMax > 0 {
			resp.Limit = resp.ModelMax
		}
		total := c.meterCall(t, planner, resp)
		fromCache := ""
		if resp.CacheRead > 0 {
			fromCache = fmt.Sprintf(" (%s from the cache)", fmtInt(resp.CacheRead))
		}
		t.logf("cost", "%s: %s in%s / %s out tokens, $%.4f (task total $%.4f)", req.Label, fmtInt(resp.InTokens+resp.CacheRead+resp.CacheWrite), fromCache, fmtInt(resp.OutTokens), resp.CostUSD, total)
		if resp.WebSearches > 0 {
			t.logf("cost", "%s: %d web search(es), %s of that call", req.Label, resp.WebSearches, fmtUSD(float64(resp.WebSearches)*webSearchUSD))
		}
		return resp, nil
	}
}

// meterCall adds what a cloud call used to the task and the spending ledger, and returns the task's total.
func (c *Controller) meterCall(t *Task, planner string, resp *llmResponse) float64 {
	t.mu.Lock()
	t.CostUSD += resp.CostUSD
	t.ClaudeCalls++
	t.ClaudeIn += resp.InTokens
	t.ClaudeOut += resp.OutTokens
	t.ClaudeCacheR += resp.CacheRead
	t.ClaudeCacheW += resp.CacheWrite
	total := t.CostUSD
	t.saveLocked()
	t.mu.Unlock()
	c.recordSpend(t, planner, resp)
	return total
}

// fmtUSD shows enough digits that small amounts do not round to $0.00.
func fmtUSD(v float64) string {
	if v >= 0.1 || v == 0 {
		return fmt.Sprintf("$%.2f", v)
	}
	return fmt.Sprintf("$%.3f", v)
}

func fmtInt(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// pauseForCap waits until the cap is raised or the planner switched. kind is ""
// for the task's own cap, "monthly" for the monthly cap of all cloud calls
// (spend.go) and "project" for the project's (project_cap.go); the monthly ones
// also lift on their own when the next month starts.
func (c *Controller) pauseForCap(ctx context.Context, t *Task, est float64, kind string) error {
	t.mu.Lock()
	if from := t.Status; from == "done" || from == "failed" || from == "cancelled" {
		// A call made after the run ended (a project rule suggestion): nothing
		// is running that a Resume could continue, so the call is refused
		// instead of turning a finished task into a paused one for good.
		t.mu.Unlock()
		if ctx.Err() != nil {
			return errCancelled // Stop landed between two calls: the task stays stopped, not failed
		}
		if kind == "monthly" {
			return errors.New("the monthly spending cap is reached: raise it on the Usage page, or use a planner on your nodes")
		}
		if kind == "project" {
			return errors.New("the project's monthly spending cap is reached: raise it in the project's settings, or use a planner on your nodes")
		}
		return errors.New("this task's spending cap is reached: raise it on the task, or use a planner on your nodes")
	}
	cost, cap := t.CostUSD, t.CapUSD
	t.mu.Unlock()
	return c.pauseAndWait(ctx, t, kind, 0, awayNote{}, func() { c.sayCapPause(t, est, kind, cost, cap) })
}

// sayCapPause tells the person which cap a task has paused at.
func (c *Controller) sayCapPause(t *Task, est float64, kind string, cost, cap float64) {
	var short, said string
	switch kind {
	case "monthly":
		limit, spent := c.monthlyCap()
		short = fmt.Sprintf("Paused at the monthly cap: %s of %s spent this month. Raise it on the Usage page or switch to a local planner.", fmtUSD(spent), fmtUSD(limit))
		said = fmt.Sprintf("Paused: the next cloud model call (about %s) would pass the %s monthly cap (spent %s this month). Raise it on the Usage page, switch to a local planner, or wait for next month.", fmtUSD(est), fmtUSD(limit), fmtUSD(spent))
	case "project":
		// No amounts: the task may belong to a member of a shared project, and the cap is the owner's to see.
		short = "Paused at the project's monthly cap. The project's owner can raise it in the project's settings; or switch to a local planner."
		said = fmt.Sprintf("Paused: the next cloud model call (about %s) would pass the project's monthly cap. The project's owner can raise it in the project's settings; or switch to a local planner, or wait for next month.", fmtUSD(est))
	default:
		short = fmt.Sprintf("Paused at %s of the %s cap. Raise the cap or switch planner to continue.", fmtUSD(cost), fmtUSD(cap))
		said = fmt.Sprintf("Paused: the next cloud model call (about %s) would pass the %s cap (spent %s). Raise the cap or switch to a local planner to continue.", fmtUSD(est), fmtUSD(cap), fmtUSD(cost))
	}
	t.mu.Lock()
	t.PausedSaid = said // before the notification, which puts it in the project chat
	t.mu.Unlock()
	c.notifyTask(t, "cap", short)
	t.logf("warn", "%s", said)
}

// pauseAndWait holds one call of a task shown as paused until a Resume wakes it. A monthly cap also lifts when the next
// month starts, and again (when it is not 0) ends the wait after that long. note is why, for a call that does not wait
// at a cap; announce says so once the task shows as paused.
func (c *Controller) pauseAndWait(ctx context.Context, t *Task, kind string, again time.Duration, note awayNote, announce func()) error {
	defer countCapWait(ctx, time.Now())
	t.mu.Lock()
	from := t.Status
	if from == "paused_cap" { // already paused (woken but still over a cap): keep where it came from
		from = t.PausedFrom
	}
	// Looked at again under this lock: a Stop that ended the run meanwhile must not be written over with "paused".
	if ctx.Err() != nil || from == "done" || from == "failed" || from == "cancelled" {
		t.mu.Unlock()
		return errCancelled
	}
	ch, pid := t.resume, t.ProjectID
	t.capSeq++
	mine := t.capSeq
	if t.capWaiting == nil {
		t.capWaiting = map[int]string{}
	}
	t.capWaiting[mine] = kind
	if note.why != "" {
		if t.awayNotes == nil {
			t.awayNotes = map[int]awayNote{}
		}
		t.awayNotes[mine] = note
	}
	t.PausedFrom, t.Status = from, "paused_cap"
	t.showPauseLocked()
	t.saveLocked()
	t.mu.Unlock()
	announce()
	var nextMonth, tryAgain <-chan time.Time
	var tryTimer *time.Timer
	if kind == "monthly" || kind == "project" {
		tm := time.NewTicker(time.Minute) // by the clock on the wall: one long timer stands still while the machine sleeps
		defer tm.Stop()
		nextMonth = tm.C
	}
	if again > 0 {
		tryTimer = time.NewTimer(again)
		defer tryTimer.Stop()
		tryAgain = tryTimer.C
	}
	for month, waiting := monthKey(time.Now()), true; waiting; {
		select {
		case <-ctx.Done():
			t.mu.Lock()
			delete(t.capWaiting, mine)
			delete(t.awayNotes, mine)
			t.mu.Unlock()
			return errCancelled
		case <-ch:
			if t.passResume(mine, ch) {
				// A raised cap in a paused project starts nothing: the task goes on when the project is resumed.
				if c.holdForProject(t) {
					return errCancelled
				}
				waiting = false
			} else {
				time.Sleep(5 * time.Millisecond) // the wake-up was for a call that waited before this one: it takes it now
			}
		case <-nextMonth:
			waiting = monthKey(time.Now()) == month || c.projectPaused(pid)
		case <-tryAgain:
			if c.projectPaused(pid) {
				tryTimer.Reset(again)
			} else {
				waiting = false
			}
		}
	}
	t.mu.Lock()
	delete(t.capWaiting, mine)
	delete(t.awayNotes, mine)
	if len(t.capWaiting) == 0 {
		t.Status, t.PausedFrom, t.CapKind, t.PausedWhy = from, "", "", ""
	} else {
		// Another call of this task still waits (it paused again, or waits at the other cap): the task stays paused, so
		// that Resume is not refused as "not paused" and that call is not left asleep behind a task shown as running.
		t.showPauseLocked()
	}
	t.runStarted = time.Now() // the wait at the cap does not count towards the unattended limit
	cap := t.CapUSD
	t.saveLocked()
	t.mu.Unlock()
	if kind != llm.AwayCredit && kind != llm.AwayDown {
		t.logf("info", "Continuing with a %s cap.", fmtUSD(cap))
	}
	return nil
}

// awayWait is how long a task waits before it asks a service that was down again by itself: longer each time, and half
// an hour at most. A variable, so that tests need not wait.
var awayWait = func(tries int) time.Duration { return min(2*time.Minute<<min(tries, 4), 30*time.Minute) }

// pauseForAway holds a paid call that failed because the service is down or the account cannot pay (llm.Away), as
// pauseForCap holds one that would pass a cap. It returns nil when the call is to be sent again: on Resume or a change of
// planner, and for a service that was down also after a while by itself, but only when the failed try used nothing
// (free), so that nothing is paid for over and over with nobody looking. A task whose run has ended does not wait:
// failed comes back.
func (c *Controller) pauseForAway(ctx context.Context, t *Task, who, why string, failed error, free bool) error {
	t.mu.Lock()
	status := t.Status
	if status == "done" || status == "failed" || status == "cancelled" {
		t.mu.Unlock()
		return failed
	}
	said := withoutErrCode(failed.Error())
	var again time.Duration
	if why == llm.AwayDown && free {
		again = awayWait(t.awayTries)
		t.awayTries++
	}
	var note awayNote
	switch {
	case why == llm.AwayCredit:
		note.why = fmt.Sprintf("The %s account has no credit left or has reached its spending limit. Add credit or raise the limit in your %s account and press Resume, or finish with a local planner.", who, who)
	case again > 0:
		note = awayNote{why: fmt.Sprintf("%s is not answering. The task tries again by itself; Resume tries now, or finish with a local planner.", who), self: true}
	default:
		note.why = fmt.Sprintf("%s broke off in the middle of an answer. Press Resume to ask again, which is paid again, or finish with a local planner.", who)
	}
	first := t.awaySaid != note.why // trying again by itself says nothing new
	t.awaySaid = note.why
	t.mu.Unlock()
	return c.pauseAndWait(ctx, t, why, again, note, func() {
		if first {
			c.notifyTask(t, "cap", "Paused. "+note.why)
			t.logf("warn", "Paused: %s (%s)", note.why, said)
		}
	})
}

// awayNote is why one call waits for a service that cannot be used. self: it tries again by itself.
type awayNote struct {
	why  string
	self bool
}

// showPauseLocked sets what a paused task shows from the calls that wait: the kind, and for a service that cannot be
// used the reason that goes with it, one that needs the person before one that does not. t.mu must be held.
func (t *Task) showPauseLocked() {
	t.CapKind, t.PausedWhy = t.capKindLocked(), ""
	best := awayNote{}
	for k, n := range t.awayNotes {
		if t.capWaiting[k] == t.CapKind && (best.why == "" || best.self && !n.self) {
			best = n
		}
	}
	t.PausedWhy = best.why
}

// capKindLocked is the cap a paused task shows: the monthly one while any of its calls waits there, then the
// project's, because raising one of those only wakes tasks that show it (wakeCapPaused), then no credit, then a
// service that is down. t.mu must be held.
func (t *Task) capKindLocked() string {
	for _, want := range []string{"monthly", "project", llm.AwayCredit, llm.AwayDown} {
		for _, k := range t.capWaiting {
			if k == want {
				return k
			}
		}
	}
	return ""
}

// waitsAtLocked: one of the task's calls waits at a cap of this kind, also when another one is what it shows. t.mu
// must be held.
func (t *Task) waitsAtLocked(kind string) bool {
	for _, k := range t.capWaiting {
		if k == kind {
			return true
		}
	}
	return false
}

// passResume hands a Resume on to the task's other calls that wait at a cap. Two can wait at once (a subtask being
// done again by the planner beside the task's own run), and a Resume has room for one wake-up: the other call waited on,
// with the task shown as running, until Stop. Only calls that waited when the Resume came are woken: one that pauses
// again because the cap is still too low gets a new number and waits for the next Resume.
//
// It returns false when the wake-up this call took from ch was not meant for it: the call began to wait after the
// Resume, and one that waited before it has not been woken yet. Both listen on the same channel, so the newer one can
// get there first. It puts the wake-up back and waits on; taking it would let a call go on that no Resume was for,
// and the call it was for would be woken by that one's leave instead.
func (t *Task) passResume(mine int, ch chan struct{}) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	wake := func() {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	if mine > t.capWokenTo {
		for k := range t.capWaiting {
			if k <= t.capWokenTo {
				wake()
				return false
			}
		}
		t.capWokenTo = t.capSeq // the Resume itself woke this call, not a call before it
	}
	delete(t.capWaiting, mine)
	for k := range t.capWaiting {
		if k <= t.capWokenTo {
			wake()
			break
		}
	}
	return true
}

// nodeCall runs one request on a node's local model, waiting for the node to be free.
func (c *Controller) nodeCall(ctx context.Context, t *Task, nodeID string, req llmRequest, reserve bool) (*llmResponse, error) {
	if reserve {
		if err := c.reserveNode(ctx, t.Owner, nodeID); err != nil {
			return nil, err
		}
		defer c.releaseNode(nodeID)
	} else if err := c.takenByHand(t, nodeID); err != nil {
		return nil, err
	}
	temp := req.Temperature
	user := ChatMessage{Role: "user", Content: req.User}
	if len(req.Images) > 0 {
		if !c.nodeVision(nodeID) {
			return nil, errNoVisionLocal
		}
		for _, img := range req.Images {
			user.Images = append(user.Images, img.DataURI())
		}
	}
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "system", Content: req.System}, user},
		Params: InferenceParams{Temperature: &temp, MaxTokens: req.MaxTokens, JSONSchema: req.JSONSchema}}
	if len(req.Msgs) > 0 {
		spec.Messages = append([]ChatMessage{{Role: "system", Content: req.System}}, openAIMessages(req.Msgs)...)
		spec.Tools = toolDefs(req.Tools)
	}
	start := time.Now()
	live := taskLive.begin(t.ID, req.Sub, req.Label, c.nodeLabel(nodeID), false)
	defer live.End()
	infer := func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		if c.inferStub != nil {
			return c.inferStub(ctx, nodeID, spec)
		}
		return c.runInferenceJobLive(ctx, nodeID, spec, req.Label, inferTimeout, live)
	}
	infer = withRepeatStop(infer, live)
	spec.Params.NoThink = len(req.JSONSchema) > 0 // the form holds only the answer: a model that thinks first spent all of its limit on it
	if len(req.JSONSchema) == 0 {
		// As in chats: a thinking model that spends its share of the limit on thinking is asked again to
		// answer directly, or a plan, review or file comes back empty and the whole attempt is lost.
		// After maxThinkCuts such calls in one task it answers directly from the start: on the lab, a 35b planner spent
		// half of all its time on thinking that was then thrown away.
		t.mu.Lock()
		spec.Params.NoThink = t.thinkCuts[nodeID] >= maxThinkCuts
		t.mu.Unlock()
		if !spec.Params.NoThink {
			var note string
			var used bool
			infer = withThinkBudget(thinkingAsNotes(withRoomForAnswer(infer, &note), c.nodeCtx(nodeID), &used), req.MaxTokens, thinkBudgetOf(req.MaxTokens), &note)
			defer func() {
				if p := recover(); p != nil { // running after a fault (crash.go)
					defer crashAfterCleanup("nodeCall", p)()
				}

				if note != "" && !used {
					t.mu.Lock()
					if t.thinkCuts == nil {
						t.thinkCuts = map[string]int{}
					}
					t.thinkCuts[nodeID]++
					t.mu.Unlock()
				}
			}()
		}
	}
	out, err := infer(ctx, spec)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errCancelled
		}
		return nil, err
	}
	if out.FinishReason == repeatFinish {
		t.logf("warn", "%s: stopped %s, it kept writing the same lines.", firstNonEmpty(req.Sub, req.Label), c.nodeLabel(nodeID))
	}
	return &llmResponse{Text: out.Text, Cut: out.FinishReason == "length" || out.FinishReason == repeatFinish, Looped: out.FinishReason == repeatFinish, Calls: fromWireCalls(out.ToolCalls), InTokens: out.PromptTokens, OutTokens: out.OutputTokens, Model: out.Model,
		TokensPerSec: out.TokensPerSec, ElapsedSecond: time.Since(start).Seconds()}, nil
}

// maxThinkCuts is how often one task lets a node's model think up to the limit for nothing.
const maxThinkCuts = 2

// ---------- node selection ----------

// restartingLocked reports whether the node was asked to restart, or is
// restarting into an update or rollback, and has not connected again since.
// Both end at the next hello (handleNodeWS); the window only matters for a
// node that never comes back, which must not be left out for good.
// restartNeverCame: a node still on the connection it had when asked to
// restart this long after is taken to have not restarted.
const restartNeverCame = 2 * time.Minute

func (c *Controller) restartingLocked(id string, now time.Time) bool {
	asked := func(t time.Time) bool {
		if now.Sub(t) >= plannedRestartWindow {
			return false
		}
		nc := c.peekLiveLocked(id).conn
		if nc == nil {
			return true // away: restarting
		}
		// Back on a newer connection: done (an update that failed and went back
		// included). Still on the old one after a while: the restart never
		// happened (the node ignored it mid-update), so it may work again.
		return !nc.since.After(t) && now.Sub(t) < restartNeverCame
	}
	if t := c.peekLiveLocked(id).restarts; !t.IsZero() && asked(t) {
		return true
	}
	u := c.peekLiveLocked(id).update
	return u != nil && u.State == "restarting" && asked(u.Updated)
}

// workerNodes lists nodes that can run inference now (online, model ready).
func (c *Controller) workerNodes() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	now := time.Now()
	for id, lv := range c.lives {
		if lv.conn == nil {
			continue
		}
		hb := c.peekLiveLocked(id).hb
		if hb == nil || hb.Paused || !hb.InferenceRdy || hb.LoadedModel == "" || c.setupTakesModelLocked(id) {
			continue
		}
		if n := c.nodes[id]; n != nil && !n.Hours.open(now) {
			continue
		}
		if until := c.peekLiveLocked(id).cooldown; !until.IsZero() && time.Now().Before(until) {
			continue
		}
		if c.restartingLocked(id, now) {
			continue // it would only answer "node is restarting"; a chat waits for it instead (nodeMayBecomeReady)
		}
		if c.nodeMakingPicture(id) {
			continue // a picture or clip is rendering there (gen_priority.go)
		}
		out = append(out, id)
	}
	// Strongest first: the node with the biggest loaded model gets work (and
	// reviews) before a small test model that happens to sort first by ID.
	size := map[string]int64{}
	for _, id := range out {
		size[id] = c.loadedModelBytesLocked(id)
	}
	slow := c.slowCopiesLocked(out)
	red := map[string]bool{}
	for _, id := range out {
		if sc, col, _ := c.healthOf(id); sc > 0 && col == "red" {
			red[id] = true // unreliable this week: after the others (node_health.go)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if red[out[i]] != red[out[j]] {
			return !red[out[i]]
		}
		if size[out[i]] != size[out[j]] {
			return size[out[i]] > size[out[j]]
		}
		if slow[out[i]] != slow[out[j]] {
			return !slow[out[i]]
		}
		return out[i] < out[j]
	})
	return out
}

// loadedModelBytesLocked is the size of the model a node has loaded, a rough
// measure of how capable it is. 0 if unknown. c.mu must be held.
func (c *Controller) loadedModelBytesLocked(id string) int64 {
	hb := c.peekLiveLocked(id).hb
	if hb == nil || hb.LoadedModel == "" {
		return 0
	}
	if m := c.models[hb.LoadedModel]; m != nil {
		if b := totalBytes(m.Files); b > 0 {
			return b
		}
		if m.BytesTotal > 0 {
			return m.BytesTotal
		}
	}
	if n := c.nodes[id]; n != nil && n.Hello != nil {
		for _, m := range n.Hello.Models {
			if m.Name == hb.LoadedModel {
				return m.Bytes
			}
		}
	}
	return 0
}

// errPlannerByHand: somebody loaded a model on the planner's node that Auto does not use, and no other node is ready.
var errPlannerByHand = errors.New("no node has a model ready that Auto may use")

// errPlannerMoved: the task's planner changed while plannerNode looked for a new one.
var errPlannerMoved = errors.New("the task's planner changed meanwhile")

// nodeKnown reports whether the node is still part of the cluster (connected or not).
func (c *Controller) nodeKnown(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.nodes[id]
	return ok
}

// plannerNode is the node that plans for the task. A task keeps its planner, and that node can be removed from the
// cluster while the task rests: a follow-up message then waited ten minutes for a node that could not come back and
// failed with "node is offline". Now the node Auto would pick takes over, and with none ready the task says so at once.
func (c *Controller) plannerNode(t *Task, planner string) (string, error) {
	id := strings.TrimPrefix(planner, "node:")
	known := c.nodeKnown(id)
	t.mu.Lock()
	byAuto := t.AutoPlanner && t.Planner == planner
	t.mu.Unlock()
	if known && !(byAuto && c.nodeByHand(id)) {
		return id, nil
	}
	next, err := c.autoPlanner()
	if err != nil {
		if known {
			return "", errPlannerByHand
		}
		return "", errors.New("the node that planned this task was removed from the cluster, and no other node has a model ready: load a model on a node, then send your message again")
	}
	t.mu.Lock()
	if t.Planner != planner {
		t.mu.Unlock()
		return "", errPlannerMoved
	}
	t.Planner, t.AutoPlanner = next, true
	t.saveLocked()
	t.mu.Unlock()
	next = strings.TrimPrefix(next, "node:")
	if known {
		t.logf("info", "%s now runs a model that is only used when it is picked by name, so %s plans from now on.", c.nodeLabel(id), c.nodeLabel(next))
		return next, nil
	}
	t.logf("info", "The node that planned this task was removed from the cluster, so %s plans from now on.", c.nodeLabel(next))
	return next, nil
}

// errRequeue means the node, not the subtask, was the problem: the subtask goes
// back in the queue without using up an attempt.
var errRequeue = errors.New("the node is not ready: check it on the Nodes page")

func isNodeProblem(err error) bool {
	var ei *ErrInfo
	if errors.As(err, &ei) {
		switch ei.Code {
		case "inference_unavailable", "model_missing", "busy", "send_failed", "lost", "model_hung":
			return true
		}
	}
	msg := err.Error()
	return strings.Contains(msg, "node is offline") || strings.Contains(msg, "inference lost")
}

func (c *Controller) coolDown(node string, d time.Duration) {
	c.recordHealth(node, "problem")
	c.mu.Lock()
	c.liveLocked(node).cooldown = time.Now().Add(d)
	c.mu.Unlock()
}

// execNodes lists the online nodes that may run commands now. A node that
// lends memory to a pool, or runs a pooled model, is left out unless its sandbox
// is strict (network off): llama.cpp's RPC server trusts whoever can reach it,
// and in the default sandbox a command can reach 127.0.0.1.
func (c *Controller) execNodes() []string {
	out, _ := c.execNodesSplit()
	return out
}

// execNodesSplit is execNodes plus the exec nodes left out because they pool memory or run the picture server
// (it has no API key, so a command on the node could queue or cancel picture jobs).
func (c *Controller) execNodesSplit() (out, pooled []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	lenders := c.lendersLocked()
	for id, lv := range c.lives {
		if lv.conn == nil {
			continue
		}
		hb := c.peekLiveLocked(id).hb
		if hb != nil && hb.Paused {
			continue
		}
		n := c.nodes[id]
		if n == nil || !n.ExecEnabled || !n.Hours.open(time.Now()) {
			continue
		}
		if n.Local && !c.nodeConfinesLocked(n) {
			continue // the built-in node refuses commands it cannot keep out of the controller's files (node.go)
		}
		if (len(n.Pool) > 0 || (hb != nil && (hb.RPCEndpoint != "" || hb.ImageServer)) || lenders[id] != "") && effectiveSandbox(c.settings.Sandbox, n.Sandbox) != "strict" {
			pooled = append(pooled, id)
			continue
		}
		out = append(out, id)
	}
	sort.Strings(out)
	sort.Strings(pooled)
	return out, pooled
}

func (c *Controller) workerCounts() (int, int) { return len(c.workerNodes()), len(c.execNodes()) }

// tryReserve claims a node for one inference call (llama-server runs one slot).
func (c *Controller) tryReserve(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peekLiveLocked(id).reserved >= c.slotsLocked(id) {
		return false
	}
	// Not while a load that nobody pressed sets a model up there (loadWithPrefs). A call looks for ready nodes first
	// and takes its slot afterwards, and such a load, which had waited until no slot was held and claimed the node in
	// between, stopped the model under the call. Other setups are as before: a person's Load may stop a model that
	// answers, and a task's planner is not kept waiting for a download that leaves the model alone.
	if p := c.pipelines[id]; p != nil && p.gives {
		return false
	}
	c.liveLocked(id).reserved++
	c.liveLocked(id).lastCall = time.Now()
	return true
}

// reserveNode waits in line, as long as it takes, for one node.
func (c *Controller) reserveNode(ctx context.Context, uid, id string) error {
	spot := c.line.join(uid)
	defer c.leaveLine(spot)
	c.line.want(spot, []string{id})
	for {
		woke := c.nodeWake.wait()
		if c.takeSlot(spot, id) {
			return nil
		}
		c.awaitTurn(ctx, spot, woke, 500*time.Millisecond)
		if ctx.Err() != nil {
			return errCancelled
		}
	}
}

func (c *Controller) releaseNode(id string) {
	if p := recover(); p != nil { // running after a fault (crash.go)
		defer crashAfterCleanup("releaseNode", p)()
	}

	c.mu.Lock()
	if c.peekLiveLocked(id).reserved <= 1 {
		c.peekLiveLocked(id).reserved = 0
	} else {
		c.liveLocked(id).reserved--
	}
	c.mu.Unlock()
	c.nodeWake.fire() // a waiting call may take the slot now, not at its next tick
}

func (c *Controller) nodeLabel(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.nodes[id]; n != nil {
		return displayName(n)
	}
	return id
}

// nodeCtx returns the context size a node's model was loaded with. The saved load settings are those of the last load
// asked for: when that one failed before it reached the node, the model before it still runs, with its own size.
func (c *Controller) nodeCtx(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nodeCtxLocked(id)
}

func (c *Controller) nodeCtxLocked(id string) int {
	n := c.nodes[id]
	if n == nil || n.LoadPrefs == nil {
		return 8192
	}
	ctx, runs := n.LoadPrefs.Ctx, ""
	if hb := c.peekLiveLocked(id).hb; hb != nil {
		runs = hb.LoadedModel
	}
	if runs != "" && n.LoadPrefs.Name != "" && runs != n.LoadPrefs.Name {
		ctx = 0
		if ln := n.LoadPrefs.Loan; ln != nil && ln.Prev != nil && ln.Prev.Name == runs {
			ctx = ln.Prev.Ctx
		}
		if m := c.models[runs]; ctx <= 0 && m != nil {
			ctx = m.Ctx
		}
	}
	if ctx > 0 {
		return ctx
	}
	return 8192
}
