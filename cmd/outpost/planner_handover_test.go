package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func withClaudeKey(t *testing.T, c *Controller) {
	t.Helper()
	enc, err := c.encrypt("sk-test")
	if err != nil {
		t.Fatal(err)
	}
	c.settings.AnthropicKeyEnc = enc
}

// Once the plan is approved a node takes over from the paid planner, before anything is written.
func TestHandOver(t *testing.T) {
	for _, x := range []struct{ after, planner, by string }{
		{"auto", "node:n1", "Claude"},
		{"node:n1", "node:n1", "Claude"},
		{"node:gone", "node:n1", "Claude"}, // removed since: Auto steps in
		{"", "claude", ""},
	} {
		r := lifeRig(t, "queued")
		r.task.Planner, r.task.AfterPlan, r.task.ClaudeModel, r.task.EstimateUSD = "claude", x.after, "claude-opus-5-6", 2
		if !r.c.handOver(shortCtx(t), r.task) {
			t.Fatalf("%q: not handed over", x.after)
		}
		tk := r.task
		if tk.Planner != x.planner || tk.AfterPlan != "" || !strings.Contains(tk.PlannedBy, x.by) || (tk.PlannedBy == "") != (x.by == "") || (tk.EstimateUSD == 0) != (x.by != "") {
			t.Errorf("%q: planner %s, then %q, planned by %q, estimate %v", x.after, tk.Planner, tk.AfterPlan, tk.PlannedBy, tk.EstimateUSD)
		}
	}
}

// With no model ready the task waits, keeps the choice (a restart reads it from the file) and can be stopped.
func TestHandOverWaitsForANode(t *testing.T) {
	r := lifeRig(t, "queued")
	r.task.Planner, r.task.AfterPlan = "claude", "auto"
	r.c.mu.Lock()
	hb := r.c.peekLiveLocked("n1").hb
	r.c.liveLocked("n1").hb = nil
	r.c.mu.Unlock()
	waiting := func() bool {
		r.task.mu.Lock()
		defer r.task.mu.Unlock()
		return strings.Contains(r.logs(), "Waiting for a node")
	}
	run := func(ctx context.Context) chan bool {
		done := make(chan bool, 1)
		go func() { done <- r.c.handOver(ctx, r.task) }()
		for deadline := time.Now().Add(10 * time.Second); !waiting(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("it did not wait")
			}
		}
		return done
	}
	ctx, stop := context.WithCancel(context.Background())
	done := run(ctx)
	stop()
	if <-done || r.task.Planner != "claude" || r.task.AfterPlan != "auto" {
		t.Fatalf("stopped: planner %s, then %q", r.task.Planner, r.task.AfterPlan)
	}
	var saved Task
	r.task.mu.Lock()
	raw, _ := json.Marshal(r.task)
	r.task.mu.Unlock()
	if json.Unmarshal(raw, &saved); saved.AfterPlan != "auto" {
		t.Errorf("not saved: %q", saved.AfterPlan)
	}
	done = run(shortCtx(t))
	r.c.mu.Lock()
	r.c.liveLocked("n1").hb = hb
	r.c.mu.Unlock()
	r.c.nodeWake.fire()
	if !<-done || r.task.Planner != "node:n1" {
		t.Errorf("a node came back: planner %s", r.task.Planner)
	}
}

func TestApprovingWhoTakesOver(t *testing.T) {
	for _, x := range []struct {
		had, body, want string
		code            int
	}{
		{"auto", `{}`, "auto", 200}, {"auto", `{"after_plan":"same"}`, "", 200}, {"", `{"after_plan":"node:n1"}`, "node:n1", 200},
		{"auto", `{"after_plan":"claude"}`, "auto", 400}, {"auto", `{"after_plan":"node:gone"}`, "auto", 400},
	} {
		r := lifeRig(t, "awaiting_approval")
		withClaudeKey(t, r.c)
		r.task.Approved, r.task.Planner, r.task.AfterPlan = nil, "claude", x.had
		w := post(r.c, r.c.handleApproveTask, "t1", x.body)
		if w.Code != x.code {
			t.Errorf("%+v: %d %s", x, w.Code, w.Body)
		}
		if w.Code == 200 {
			r.waitFor(t, "queued")
		}
		r.task.mu.Lock()
		if r.task.AfterPlan != x.want {
			t.Errorf("%+v: then %q", x, r.task.AfterPlan)
		}
		if paid := strings.Contains(fmt.Sprint(r.task.Events), " cap."); w.Code == 200 && paid != (x.want == "") {
			t.Errorf("%+v: the cap is named: %v", x, paid)
		}
		r.task.mu.Unlock()
	}
}

func TestPlanningAgainWithAnotherPlanner(t *testing.T) {
	for _, x := range []struct {
		body, planner, after string
		code                 int
	}{
		{`{"planner":"claude","claude_model":"claude-opus-5-6","after_plan":"auto"}`, "claude", "auto", 200},
		{`{"planner":"claude"}`, "claude", "", 200},
		{`{"planner":"auto","after_plan":"auto"}`, "node:n1", "", 200},
		{`{"planner":"claude","claude_model":"claude-nothing"}`, "node:n1", "", 400},
		{`{"planner":"claude","after_plan":"claude"}`, "node:n1", "", 400},
		{`{"planner":"openrouter"}`, "node:n1", "", 409},
		{`{"planner":"claude","seen":"an older plan"}`, "node:n1", "", 409},
	} {
		r := lifeRig(t, "awaiting_approval")
		r.task.Approved = nil
		withClaudeKey(t, r.c)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { w.WriteHeader(400) }))
		t.Cleanup(srv.Close)
		t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
		w := post(r.c, r.c.handleReplanTask, "t1", x.body)
		r.task.mu.Lock()
		if w.Code != x.code || r.task.Planner != x.planner || r.task.AfterPlan != x.after {
			t.Errorf("%s: %d %s, planner %s, then %q", x.body, w.Code, w.Body, r.task.Planner, r.task.AfterPlan)
		}
		r.task.mu.Unlock()
	}
	// Someone who may not use paid models cannot plan again with one, on their own task either.
	r := lifeRig(t, "awaiting_approval")
	withClaudeKey(t, r.c)
	r.c.users = []*User{{ID: adminID, Role: roleAdmin}, {ID: "uB", Role: roleUser}}
	r.task.Owner = "uB"
	if w := post(r.c, r.c.handleReplanTask, "t1", `{"planner":"claude","after_plan":"auto"}`); w.Code != 403 || r.task.Planner != "node:n1" {
		t.Errorf("without the permission: %d %s", w.Code, w.Body)
	}
}

func TestNewTaskAfterPlan(t *testing.T) {
	c, _, _, _ := projectWebRig(t, false, "!no credit")
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "one"}}
	for _, x := range []struct{ planner, after, want string }{{"claude", "auto", "auto"}, {"", "auto", "auto"}, {"claude", "", ""}, {"node:n1", "auto", ""}} {
		tk, code, err := c.createTask(createReq{Prompt: "a dice game", Planner: x.planner, AfterPlan: x.after}, nil, createOpts{})
		if err != nil {
			t.Fatalf("%+v: %d %v", x, code, err)
		}
		tk.mu.Lock()
		if tk.AfterPlan != x.want {
			t.Errorf("%+v: %q", x, tk.AfterPlan)
		}
		tk.mu.Unlock()
	}
	if _, code, err := c.createTask(createReq{Prompt: "a dice game", Planner: "claude", AfterPlan: "openrouter"}, nil, createOpts{}); code != 400 || err == nil {
		t.Errorf("a paid model after the plan: %d %v", code, err)
	}
	retireTasksAtCleanup(t, c)
}

// A paid model for one message leaves the chat's own choice alone; for the whole chat it stays.
func TestPaidModelInAProjectChat(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	var models []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Model string }
		json.NewDecoder(r.Body).Decode(&b)
		g.mu.Lock()
		models = append(models, b.Model)
		g.mu.Unlock()
		fmt.Fprint(w, `{"content":[{"type":"text","text":"Hi from Claude."}],"usage":{"input_tokens":10,"output_tokens":2}}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	withClaudeKey(t, c)
	c.settings.DefaultPlanner, c.settings.DefaultCapUSD = "auto", 5
	testProjectIn(t, c, "proj_a", "Shed")
	last := func(ch *Chat) ChatMsg { ch.mu.Lock(); defer ch.mu.Unlock(); return ch.Messages[len(ch.Messages)-1] }
	node := func(ch *Chat) string { ch.mu.Lock(); defer ch.mu.Unlock(); return ch.Node }

	ch := g.start(t, `{"text":"hi","project_id":"proj_a","node":"cloud:claude:claude-opus-5-6","once":true}`, "sA")
	if m := last(ch); m.Text != "Hi from Claude." || node(ch) != chatPlanner || len(models) == 0 || models[0] != "claude-opus-5-6" {
		t.Fatalf("one message: %+v, the chat keeps %q, asked %v", m, node(ch), models)
	}
	path := "/api/chats/" + ch.ID + "/messages"
	g.want(t, 200, "POST", path, `{"text":"and now"}`, "sA")
	waitChatIdle(t, ch, 4)
	if m := last(ch); m.Text == "Hi from Claude." || m.Error != "" {
		t.Errorf("the next message went to Claude too: %+v", m)
	}
	g.want(t, 200, "POST", path, `{"text":"stay","node":"cloud:claude:claude-opus-5-6"}`, "sA")
	waitChatIdle(t, ch, 6)
	g.want(t, 200, "POST", path, `{"text":"again"}`, "sA")
	waitChatIdle(t, ch, 8)
	if m := last(ch); m.Text != "Hi from Claude." || !isCloudNode(node(ch)) {
		t.Errorf("the whole chat: %+v, node %q", m, node(ch))
	}
	g.want(t, 200, "POST", path, `{"text":"x","node":"cloud:claude:claude-nothing","once":true}`, "sA")
	waitChatIdle(t, ch, 10)
	if m := last(ch); !strings.Contains(m.Error, "not in the list any more") {
		t.Errorf("a model that is gone: %+v", m)
	}
	// Outside a project no paid model answers, and nobody without the permission gets one.
	plain := g.start(t, `{"text":"hi"}`, "sA")
	g.want(t, 400, "POST", "/api/chats/"+plain.ID+"/messages", `{"text":"x","node":"cloud:openrouter","once":true}`, "sA")
	if _, _, _, _, err := c.pickedPlanner(cloudPick{"claude", "claude-opus-5-6"}, "uB"); err == nil || err.Error() != msgNoPaid {
		t.Errorf("without the permission: %v", err)
	}
}

// A task that the answer of a picked paid model starts is planned by that model and built by the nodes.
func TestTaskFromAPickedModel(t *testing.T) {
	c, p, pc, _ := projectWebRig(t, false, `{"content":[{"type":"text","text":"On it.\n[start task]\nWrite a dice game in Python with tests.\n[/start task]"}],"usage":{"input_tokens":10,"output_tokens":2}}`, "!no credit")
	c.settings.DefaultPlanner = "auto"
	pc.pick = &cloudPick{"claude", "claude-opus-5-6"}
	msg := c.answerProjectChat(context.Background(), p, pc)
	if len(c.tasks) != 1 {
		t.Fatalf("%d tasks after %+v", len(c.tasks), msg)
	}
	for _, tk := range c.tasks {
		tk.mu.Lock()
		if tk.Planner != "claude" || tk.ClaudeModel != "claude-opus-5-6" || tk.AfterPlan != "auto" {
			t.Errorf("planned by %s %s, then %q", tk.Planner, tk.ClaudeModel, tk.AfterPlan)
		}
		tk.mu.Unlock()
	}
	retireTasksAtCleanup(t, c)
}

// A node that went to sleep while the plan waited for approval is woken, and a controller restarted meanwhile goes on by itself.
func TestHandOverWakesAndResumes(t *testing.T) {
	r := lifeRig(t, "queued")
	r.task.Planner, r.task.AfterPlan = "claude", "auto"
	if !autoResumeEligible(r.task) {
		t.Error("an approved plan that a node takes over is not resumed after a restart")
	}
	r.task.Approved = nil
	if autoResumeEligible(r.task) {
		t.Error("a task that a paid model is still planning is resumed")
	}
	slept := time.Now()
	r.c.mu.Lock()
	n := r.c.nodes["n1"]
	n.AsleepSince, n.Hello = &slept, &Hello{MACs: []string{"02:00:00:00:00:01"}}
	r.c.liveLocked("n1").hb, r.c.liveLocked("n1").conn = nil, nil
	r.c.mu.Unlock()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { done <- r.c.handOver(ctx, r.task) }()
	woken := func() bool { r.c.mu.Lock(); defer r.c.mu.Unlock(); return !r.c.peekLiveLocked("n1").woken.IsZero() }
	for deadline := time.Now().Add(10 * time.Second); !woken(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the sleeping node was not woken")
		}
	}
	stop()
	<-done
}

// Stopped after the approval but before the hand-over: the follow-up is planned by the node.
func TestFollowUpBeforeTheHandOver(t *testing.T) {
	r := lifeRig(t, "cancelled")
	r.task.Planner, r.task.AfterPlan = "claude", "auto"
	r.c.startFollowUp(r.task, "add a CLI", nil, false)
	r.task.mu.Lock()
	defer r.task.mu.Unlock()
	if r.task.Planner != "node:n1" || r.task.AfterPlan != "" {
		t.Errorf("planner %s, then %q", r.task.Planner, r.task.AfterPlan)
	}
}

func TestThisMessageEndsWholeChat(t *testing.T) {
	ch := &Chat{ProjectID: "p", Node: "cloud:claude:x"}
	ch.pickNodeLocked("cloud:claude:x", true)
	if ch.Node != chatPlanner || ch.onceNode != "cloud:claude:x" {
		t.Errorf("the chat keeps %q, this message %q", ch.Node, ch.onceNode)
	}
}
