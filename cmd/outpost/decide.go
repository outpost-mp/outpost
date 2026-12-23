package main

// Decision model for routing in the project chat (survey idea 13, docs/roadmap/decision-model-routing.md).
//
// A decision model (catalog: Nemotron 3.5 Decision 8B) does not write text: given the owner's message and
// a short list of answers it returns a probability for each, through llama-server's /v1/systemone, on a
// node's CPU (node_decide.go). When one is in the library, each new owner message in a project chat is
// put to it while the chat model writes its answer: does the message belong in one of the project's
// threads, in a new thread, in a new task, or is it a plain question? When the chat model is done, the
// pick corrects its blocks only when the decision model is at least decideSure sure:
//
//   - it names an existing thread and the chat model wrote no [to thread] block: the owner's message
//     goes to that thread, and the task or thread the chat model started for it is not started;
//   - it names an existing thread and the chat model sent the message to another one: at decideOverrule
//     sure it goes to the named thread instead, unless the owner's message names the other thread;
//   - it says "new thread" and the chat model started tasks only: they become threads (a review is not a
//     task, as routeBlocks does by keywords).
//
// Below that, and whenever the decision model is missing, slow or failing, the chat model's blocks stand
// exactly as written. The answer never waits for a model download, and at most routeDecideWait after
// the owner's message for the decision itself. There is no setting: it is used when present.
// Lab probe and its numbers: testing/decision_probe.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	decideJobTimeout = 2 * time.Minute  // node-side limit of one job
	decideSure       = 0.8              // below this the chat model's choice stands (probe: 32 of 40 hard cases at or above it, all right; on a real node with real project chats 9 of 12, its thread picks 4 of 4)
	decideOverrule   = 0.9              // to replace the thread the chat model itself chose
	routeDecideWait  = 20 * time.Second // longest an answer waits, counted from the owner's message, for the pick
	routeRunMaxAge   = 15 * time.Minute // a pick older than this is never applied
	routeStateChars  = 1500             // characters of the owner's message the model reads
	routeNewsChars   = 500              // characters of the previous answer it reads
	routeThreadChars = 160              // characters of a thread's latest answer in its option
	decideCooldown   = 10 * time.Minute // after a failure, skip the decision model this long
)

// The three answers that are not an existing thread. The descriptions are the ones measured in the probe.
const (
	routeNewTask    = "new_task"
	routeNewThread  = "new_thread"
	routeAnswerHere = "answer_here"
	routeQuestion   = "The owner wrote this message in a project chat that has several threads of work. Where does the message belong: in one of the existing threads, or somewhere new?"
)

// routeFixedOptions follow the threads, in this order, as in the probe.
var routeFixedOptions = []DecideOption{
	{Key: routeNewTask, Text: "New work that changes or adds files and fits none of the threads above"},
	{Key: routeNewThread, Text: "New review, investigation, research, comparison or design that fits none of the threads above (no file changes)"},
	{Key: routeAnswerHere, Text: "A short question, a status question or small talk to answer directly, with no new work"},
}

var decideCoolUntil atomic.Int64 // unix nanoseconds

func decideCooling() bool { return time.Now().UnixNano() < decideCoolUntil.Load() }
func decideCoolDown()     { decideCoolUntil.Store(time.Now().Add(decideCooldown).UnixNano()) }

// decideSlowLimit is how many picks in a row may arrive too late before the decision model is skipped for
// decideCooldown. One late pick is a cold start or another chat deciding; several in a row is a node that
// cannot make the pick in time, and every such try holds the answer back and leaves a job running there.
const decideSlowLimit = 3

var decideSlowRuns atomic.Int32

// decideTooSlow notes a pick that did not arrive in time; decideInTime notes one that did.
func decideTooSlow() {
	if decideSlowRuns.Add(1) >= decideSlowLimit {
		decideSlowRuns.Store(0)
		log.Printf("routing model: %d picks in a row were too slow; not asking it for %s", decideSlowLimit, decideCooldown)
		decideCoolDown()
	}
}
func decideInTime() { decideSlowRuns.Store(0) }

var (
	decideNodeLocks sync.Map // node id -> chan struct{} (size 1)
	decideWarming   sync.Map // node id -> struct{}: one background copy of the model per node
)

var errDecideNotReady = errors.New("the decision model is not on a node yet: it is copied there first, so try again in a few minutes")

// decideMinBuild is the first llama.cpp build whose server runs Nemotron 3.5 Decision (2026-12-12).
const decideMinBuild = 13209

// errDecideNoRoom: a node could run the decision model, but not with what else is in its memory now.
var errDecideNoRoom = errors.New("no node has enough free memory for the decision model now: the chat model decides alone")

// decideSpare is what must stay free beside the decision model's own file.
const decideSpare = 1 << 30

// decideHasRoom says whether the decision server fits in the memory a node has free now. It starts
// beside the chat model, often while that one writes the answer to the same message, so on a full node it
// would push the answer into swap. keep is the RAM the owner keeps free there. lastRan is how long ago the
// node was last asked for a pick: while its server is still up, its memory is counted as used already.
func decideHasRoom(h *Hello, hb *Heartbeat, m *ModelRec, keep int64, lastRan time.Duration) bool {
	if h == nil || hb == nil || hb.RAMUsedBytes == 0 || lastRan < embedIdle {
		return true // nothing known, or running there now
	}
	total := hb.RAMTotalBytes // the machine's, as the used figure is: Hello may offer only a share of it
	if total == 0 {
		total = h.RAMBytes
	}
	need := max(keep, decideSpare)
	for _, f := range m.Files {
		need += f.Bytes
	}
	return hb.RAMUsedBytes+uint64(need) <= total
}

// decideNodeOK says whether a node can run the decision model: a llama.cpp build new enough for it and
// the RAM the catalog asks for (a CPU server beside whatever else the node runs).
func decideNodeOK(h *Hello, model string) bool {
	if h == nil || h.Runtime == nil {
		return false
	}
	b, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(h.Runtime.Build), "b"))
	if err != nil || b < decideMinBuild {
		return false
	}
	need := uint64(10)
	if ce := catalogEntry(model); ce != nil && ce.MinRAMGB > 0 {
		need = uint64(ce.MinRAMGB)
	}
	return h.RAMBytes >= need<<30
}

// decideModelLocked is the decision model to use: the first ready catalog one, else any ready model whose
// name says so. c.mu must be held.
func (c *Controller) decideModelLocked() *ModelRec {
	for _, e := range catalogNow() {
		if m := c.models[e.ID]; e.Decision && m != nil && m.Status == "ready" {
			return m
		}
	}
	var names []string
	for _, m := range c.models {
		if m.Status == "ready" && m.Format == "" && isDecisionName(m.Name) {
			names = append(names, m.Name)
		}
	}
	if len(names) > 0 {
		sort.Strings(names)
		return c.models[names[0]]
	}
	return nil
}

// decideAvailable says whether a decision model is in the library and the last attempt did not fail lately.
func (c *Controller) decideAvailable() bool {
	if decideCooling() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.decideModelLocked() != nil
}

// Decide asks the decision model one multiple-choice question on a node that already has it. When no node
// has it yet, the model is copied to one in the background and errDecideNotReady returns at once.
func (c *Controller) Decide(ctx context.Context, state, instructions string, options []DecideOption) (*DecideOutput, error) {
	c.mu.Lock()
	m := c.decideModelLocked()
	c.mu.Unlock()
	if m == nil {
		return nil, errors.New("no decision model in the library: add one on the Models page first")
	}
	spec := DecideSpec{Model: m.Name, State: state, Instructions: instructions, Options: options}
	if bad := checkDecideSpec(spec); bad != "" {
		return nil, errf("bad_request", false, "%s", bad)
	}
	id, err := c.auxNode(m, "job.decide")
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	nc := c.conns[id]
	c.mu.Unlock()
	if nc == nil {
		return nil, errors.New("node went offline")
	}
	if !c.nodeHasModel(id, m.Name) {
		if !c.nodeOpBusy(id) {
			if _, busy := decideWarming.LoadOrStore(id, struct{}{}); !busy {
				go func() {
					defer decideWarming.Delete(id)
					wctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
					defer cancel()
					if err := c.ensureModelOnNode(wctx, id, nc, m); err != nil {
						decideCoolDown()
					}
				}()
			}
		}
		return nil, errDecideNotReady
	}
	lk, _ := decideNodeLocks.LoadOrStore(id, make(chan struct{}, 1))
	slot := lk.(chan struct{})
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	raw, _ := json.Marshal(spec)
	job := &JobDispatch{Kind: "decide", TimeoutS: int(decideJobTimeout.Seconds()), Spec: raw}
	ch, err := c.dispatchJob(id, job, "decide "+m.Name)
	if err != nil {
		return nil, err
	}
	c.mu.Lock() // now, not on success: a slow start leaves the server running too
	if c.decideRan == nil {
		c.decideRan = map[string]time.Time{}
	}
	c.decideRan[id] = time.Now()
	c.mu.Unlock()
	select {
	case res := <-ch:
		if res.Status != "succeeded" {
			if res.Error != nil {
				return nil, res.Error
			}
			return nil, errors.New("decision " + res.Status)
		}
		var out DecideOutput
		if err := json.Unmarshal(res.Output, &out); err != nil {
			return nil, err
		}
		if !spec.keys()[out.Choice] {
			return nil, errors.New("the decision model chose an answer that was not offered")
		}
		c.useStore().note(id, m.Name, time.Now())
		return &out, nil
	case <-ctx.Done():
		// Stop waiting, but let the job finish on the node (it has its own limit): a cold server then
		// finishes loading and the next message finds it ready.
		return nil, ctx.Err()
	}
}

// routePick is the decision model's answer for one owner message.
type routePick struct {
	choice   string // routeNewTask, routeNewThread, routeAnswerHere or "thread"
	threadID string // for "thread"
	title    string // the thread's title, for the note
	conf     float64
}

// routeRun is one decision in progress for a project chat.
type routeRun struct {
	started time.Time
	done    chan struct{}
	owner   string     // the owner's message it is about; set before done closes
	pick    *routePick // set before done closes; nil when there is no pick
}

var routeRuns sync.Map // chat id -> *routeRun

// routeQuestionFor builds the question for the owner's newest message in project chat ch: the state the
// model reads and the options, with keys thread_1... mapped back to thread ids. ok is false when there is
// nothing to decide (no owner message, or the newest message is Outpost's own).
func (c *Controller) routeQuestionFor(p *Project, ch *Chat) (state, owner string, options []DecideOption, keys map[string]*Chat, ok bool) {
	text, auto := c.ownerAsk(ch.ID)
	if auto != "" || strings.TrimSpace(text) == "" {
		return "", "", nil, nil, false
	}
	ch.mu.Lock()
	uid, news := ch.Owner, ""
	for i := len(ch.Messages) - 1; i >= 0; i-- {
		m := ch.Messages[i]
		if m.Role == "user" && m.Auto == "" && m.From == "" && m.Text == text {
			// the answer before the owner's message, so "yes go ahead" can be read
			for j := i - 1; j >= 0; j-- {
				if ch.Messages[j].Role == "assistant" && ch.Messages[j].Text != "" {
					news = ch.Messages[j].Text
					break
				}
			}
			break
		}
	}
	ch.mu.Unlock()
	type row struct {
		ch           *Chat
		title, state string
		last         string
		at           time.Time
	}
	needs := c.threadsNeedingOwner(p, uid)
	var rows []row
	for _, th := range c.projectThreads(p, uid) {
		th.mu.Lock()
		r := row{ch: th, title: th.Title, state: threadStateLocked(th, needs[th.ID]), at: th.Updated}
		for i := len(th.Messages) - 1; i >= 0; i-- {
			if m := th.Messages[i]; m.Role == "assistant" && m.Error == "" && m.Text != "" {
				r.last = m.Text
				break
			}
		}
		th.mu.Unlock()
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].at.After(rows[j].at) })
	if len(rows) > maxThreadListed {
		rows = rows[:maxThreadListed]
	}
	if news != "" {
		state = "Latest news in the project: " + clip(oneLine(news), routeNewsChars) + "\n"
	}
	state += "Owner's message in the project chat: " + clipRunes(strings.TrimSpace(text), routeStateChars)
	// The node counts bytes, and these limits count characters, of up to three or four bytes each: when the whole is
	// too long, the threads' latest answers give way.
	for lim := routeThreadChars; ; lim /= 2 {
		options, keys = nil, map[string]*Chat{}
		for i, r := range rows {
			k := fmt.Sprintf("thread_%d", i+1)
			d := clip(r.title, 120) + " [" + r.state + "]"
			if r.last != "" && lim > 0 {
				d += ": " + clip(oneLine(r.last), lim)
			}
			options, keys[k] = append(options, DecideOption{Key: k, Text: d}), r.ch
		}
		options = append(options, routeFixedOptions...)
		if lim == 0 || checkDecideSpec(DecideSpec{Model: "m", State: state, Instructions: routeQuestion, Options: options}) == "" {
			break
		}
	}
	return state, text, options, keys, true
}

// startRouteDecision asks the decision model, in the background, where the owner's newest message in the
// project chat ch belongs. projectBlocks takes the pick. Nothing is asked for a thread, when no decision
// model is in the library, or when it failed lately. All the work, the locks included, happens in the
// background, so a caller may hold any lock.
func (c *Controller) startRouteDecision(p *Project, ch *Chat) {
	run := &routeRun{started: time.Now(), done: make(chan struct{})}
	routeRuns.Store(ch.ID, run)
	go func() {
		defer close(run.done)
		if p == nil || ch.parentID() != "" || !c.decideAvailable() {
			return
		}
		state, owner, options, keys, ok := c.routeQuestionFor(p, ch)
		if !ok {
			return
		}
		run.owner = owner
		ctx, cancel := context.WithDeadline(context.Background(), run.started.Add(routeDecideWait))
		defer cancel()
		out, err := c.Decide(ctx, state, routeQuestion, options)
		if err != nil {
			var ei *ErrInfo
			switch {
			case errors.Is(err, errDecideNotReady), errors.Is(err, errDecideNoRoom): // no pick; the next message asks again
			case errors.Is(err, context.DeadlineExceeded):
				// too slow this time (a cold start, another chat deciding): no pick, and a pause after several in a row
				log.Printf("routing model: no pick for chat %s: %v", ch.ID, explainErr(err))
				decideTooSlow()
			case errors.As(err, &ei) && ei.Code == "bad_request":
				// this message was too long: no pick
				log.Printf("routing model: no pick for chat %s: %v", ch.ID, explainErr(err))
			default:
				log.Printf("routing model: no pick for chat %s: %v", ch.ID, explainErr(err))
				decideCoolDown()
			}
			return
		}
		pk := &routePick{choice: out.Choice, conf: out.Confidence}
		if th := keys[out.Choice]; th != nil {
			th.mu.Lock()
			pk.choice, pk.threadID, pk.title = "thread", th.ID, th.Title
			th.mu.Unlock()
		}
		log.Printf("routing model: chat %s -> %s %s (%.0f%% sure, %s)", ch.ID, pk.choice, pk.threadID, 100*pk.conf, time.Since(run.started).Round(time.Millisecond))
		run.pick = pk
		decideInTime()
	}()
}

// takeRouteDecision waits for the pick for chat id until routeDecideWait after it started, and forgets it.
// owner is the owner's message being answered: a pick about another message is never returned.
func (c *Controller) takeRouteDecision(id, owner string) *routePick {
	v, ok := routeRuns.LoadAndDelete(id)
	if !ok {
		return nil
	}
	run := v.(*routeRun)
	if time.Since(run.started) > routeRunMaxAge {
		return nil
	}
	got := func() *routePick {
		if run.pick == nil || run.owner != owner {
			return nil
		}
		return run.pick
	}
	select {
	case <-run.done: // a pick that is already there is always taken, however late the answer is
		return got()
	default:
	}
	wait := time.Until(run.started.Add(routeDecideWait))
	if wait <= 0 {
		return nil
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-run.done:
		return got()
	case <-t.C:
		return nil
	}
}

// routeThreadOK says whether thread id is still one of the project's threads for the person of chat chatID.
func (c *Controller) routeThreadOK(p *Project, chatID, id string) bool {
	ch := c.getChat(chatID)
	if ch == nil {
		return false
	}
	ch.mu.Lock()
	uid := ch.Owner
	ch.mu.Unlock()
	th, err := c.findThread(p, uid, id)
	return err == nil && th.ID == id
}

// routeSendStands resolves the one [to thread] block of an answer to its thread's id, so that a pick can be
// compared with it, and says whether it must stand whatever the pick is: the owner's message names that thread.
func (c *Controller) routeSendStands(p *Project, chatID, owner string, sends []toThreadBlock) bool {
	ch := c.getChat(chatID)
	if len(sends) != 1 || ch == nil {
		return false
	}
	ch.mu.Lock()
	uid := ch.Owner
	ch.mu.Unlock()
	th, err := c.findThread(p, uid, sends[0].ref)
	if err != nil {
		return false
	}
	th.mu.Lock()
	title := strings.TrimSpace(th.Title)
	th.mu.Unlock()
	sends[0].ref = th.ID
	return title != "" && strings.Contains(strings.ToLower(oneLine(owner)), strings.ToLower(oneLine(title)))
}

// routeMessage is what a thread is sent when the pick, not the chat model, chose it: the owner's own words.
// The chat model's brief was written for something else, often about another subject; it is only added when
// the owner's message is a bare go-ahead that says nothing by itself ("yes, do it").
func routeMessage(owner, brief string) string {
	owner, brief = strings.TrimSpace(owner), strings.TrimSpace(brief)
	if brief != "" && !strings.Contains(owner, brief) && len(strings.Fields(owner)) <= 3 {
		return strings.TrimSpace(owner + "\n\n" + brief)
	}
	return owner
}

// applyRoutePick corrects the chat model's blocks with a sure pick (see the top of this file). owner is the
// owner's message. It returns the blocks to act on and a note for the owner.
func applyRoutePick(pk *routePick, owner string, asks []string, threads []threadBlock, sends []toThreadBlock) ([]string, []threadBlock, []toThreadBlock, string) {
	if pk == nil || pk.conf < decideSure {
		return asks, threads, sends, ""
	}
	sure := fmt.Sprintf("%.0f%%", 100*pk.conf)
	switch pk.choice {
	case "thread":
		if len(sends)+len(asks)+len(threads) > 1 {
			return asks, threads, sends, "" // the chat model started several things: its choice stands
		}
		brief := ""
		switch {
		case len(sends) == 1:
			if sends[0].ref == pk.threadID || pk.conf < decideOverrule {
				return asks, threads, sends, ""
			}
			brief = sends[0].message
		case len(asks) == 1:
			brief = asks[0]
		case len(threads) == 1:
			brief = threads[0].brief
		}
		msg := routeMessage(owner, brief)
		if msg == "" {
			return asks, threads, sends, ""
		}
		send := toThreadBlock{ref: pk.threadID, message: clip(msg, maxChatMsgChars)}
		what := ""
		switch {
		case len(sends) > 0:
			what = "instead of another thread"
		case len(asks) > 0:
			what = "instead of starting a task"
		case len(threads) > 0:
			what = "instead of starting a new thread"
		}
		note := fmt.Sprintf("Sent your message to the thread %q %s: the routing model is %s sure it belongs there.", pk.title, what, sure)
		if what == "" {
			note = fmt.Sprintf("Also sent your message to the thread %q: the routing model is %s sure it belongs there.", pk.title, sure)
		}
		return nil, nil, []toThreadBlock{send}, note
	case routeNewThread:
		if len(asks) == 0 || len(threads) > 0 || len(sends) > 0 {
			return asks, threads, sends, ""
		}
		var out []threadBlock
		for _, a := range asks {
			if len(out) >= maxChatThreads {
				break
			}
			brief := strings.TrimSpace(owner)
			if a = strings.TrimSpace(a); a != "" && !strings.Contains(brief, a) {
				brief += "\n\n" + a
			}
			out = append(out, threadBlock{title: clip(oneLine(chatTitle(owner)), 80), brief: clip(brief, maxChatMsgChars)})
		}
		return nil, out, sends, fmt.Sprintf("Opened a thread instead of a task: the routing model is %s sure this asks for a review or investigation, not file changes.", sure)
	}
	return asks, threads, sends, ""
}
