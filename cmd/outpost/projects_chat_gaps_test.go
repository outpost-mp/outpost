package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests for a project's chat, threads and pull requests that mutation testing (testing/mutate) showed were missing.

func rule(text string) projectCall {
	return projectCall{Spend: "sp_1", SpendLabel: "Shed", Job: "A job", Label: "Label", System: "Be short.", Budget: 60000, MaxOut: 2500, Temperature: 0.2,
		User: func(budget int) string { return strings.ReplaceAll(text, "BUDGET", fmt.Sprint(budget)) }}
}

func TestProjectModelCallOnANode(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.Planner = "node:n"
	c.nodes["n"].LoadPrefs = &ModelLoad{Ctx: 9000}
	for i := 0; i < 2; i++ { // the second call needs the node to be free again
		resp, err := c.projectComplete(context.Background(), p, adminID, rule("size BUDGET"))
		if err != nil || resp.Text != "echo: size 17991" { // (9000-2500)*3 - 9 for the system text - 1500
			t.Fatalf("call %d: %+v, %v", i, resp, err)
		}
	}
	specs := g.asked()
	if s := specs[0]; len(s.Messages) != 2 || s.Messages[0].Role != "system" || s.Messages[0].Content != "Be short." || s.Messages[1].Role != "user" || s.Params.MaxTokens != 2500 {
		t.Errorf("the node was asked %+v", s)
	}
	c.nodes["n"].LoadPrefs.Ctx = 3000 // a small context keeps a third for the answer
	if resp, err := c.projectComplete(context.Background(), p, adminID, rule("size BUDGET")); err != nil || resp.Text != "echo: size 4491" {
		t.Errorf("with a small context: %+v, %v", resp, err)
	}
	if s := g.asked(); s[0].Params.MaxTokens != 1000 {
		t.Errorf("a small context gave %d tokens for the answer", s[0].Params.MaxTokens)
	}
	if _, err := c.projectComplete(context.Background(), p, adminID, rule("")); !errors.Is(err, errNoPromptText) || len(g.asked()) != 0 {
		t.Errorf("an empty request gave %v", err)
	}
	p.Planner = "node:gone"
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.projectComplete(ctx, p, adminID, rule("x")); err == nil {
		t.Error("a planner that is gone answered")
	}
}

func TestProjectModelCallOnClaude(t *testing.T) {
	c, p, _, bodies := projectWebRig(t, false, `{"content":[{"type":"text","text":"Hi."}],"usage":{"input_tokens":1000000,"output_tokens":0}}`, "!no credit")
	c.settings.DefaultCapUSD, c.settings.MonthlyCapUSD = 0.0001, 0
	if _, err := c.projectComplete(context.Background(), p, "", rule("hello")); err == nil || !strings.Contains(err.Error(), "more than the default task cap") {
		t.Fatalf("over the task cap: %v", err)
	}
	c.settings.DefaultCapUSD, c.settings.MonthlyCapUSD = 2, 0.0001
	if _, err := c.projectComplete(context.Background(), p, "", rule("hello")); err == nil || !strings.Contains(err.Error(), "monthly spending cap") {
		t.Fatalf("over the monthly cap: %v", err)
	}
	if len(bodies()) != 0 {
		t.Fatal("a call over a cap was sent")
	}
	c.settings.MonthlyCapUSD = 50
	resp, err := c.projectComplete(context.Background(), p, "", rule("size BUDGET"))
	if err != nil || resp.Text != "Hi." || resp.CostUSD <= 0 {
		t.Fatalf("%+v, %v", resp, err)
	}
	b := bodies()[0]
	if !strings.Contains(fmt.Sprint(b["messages"]), "size 60000") || !strings.Contains(systemText(b), "Be short.") || fmt.Sprint(b["max_tokens"]) != fmt.Sprint(cloudShortOut) {
		t.Errorf("Claude was asked %v", b)
	}
	if _, spent := c.monthlyCap(); spent != resp.CostUSD {
		t.Errorf("the ledger has %v, want %v", spent, resp.CostUSD)
	}
	// What was spent this month counts toward the cap of the next call.
	c.settings.MonthlyCapUSD = resp.CostUSD
	if _, err := c.projectComplete(context.Background(), p, "", rule("x")); err == nil || !strings.Contains(err.Error(), "monthly spending cap") {
		t.Errorf("at the monthly cap: %v", err)
	}
	c.settings.MonthlyCapUSD = 0
	if _, err := c.projectComplete(context.Background(), p, "", rule("x")); err == nil || !strings.Contains(err.Error(), "no credit") {
		t.Errorf("a refused call: %v", err)
	}
	// A person who may not use paid models is told so, in a chat too.
	c.users = []*User{{ID: adminID, Role: roleAdmin}, {ID: "uB", Role: roleUser}}
	if _, err := c.projectComplete(context.Background(), p, "uB", rule("x")); err == nil || !strings.Contains(err.Error(), "do not have permission") {
		t.Errorf("without the permission: %v", err)
	}
	// With no key and no node, the message names where the planner is set.
	c.settings.AnthropicKeyEnc = ""
	if _, err := c.projectComplete(context.Background(), p, "", rule("x")); err == nil || !strings.Contains(err.Error(), "no node is online") || !strings.Contains(err.Error(), "The planner is set in the project's Settings") {
		t.Errorf("without a key: %v", err)
	}
}

// With Claude as the planner but no key, a ready node takes over; the planner of the project comes before the person's.
func TestProjectPlannerChoice(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	p := testProjectIn(t, c, "proj_a", "Shed")
	c.settings.DefaultPlanner, c.settings.ClaudeModel, c.settings.DefaultCapUSD = "claude", "no-such-model", 3
	pl, model, _, maxUSD, err := c.projectPlanner(p, adminID)
	if err != nil || pl != "node:n" || model != "claude-sonnet-5-5" || maxUSD != 3 {
		t.Errorf("claude without a key: %q %q %v, %v", pl, model, maxUSD, err)
	}
	c.settings.DefaultPlanner, c.settings.ClaudeModel = "auto", "claude-sonnet-5-5"
	if pl, _, _, _, err := c.projectPlanner(p, adminID); err != nil || pl != "node:n" {
		t.Errorf("auto: %q, %v", pl, err)
	}
	p.Planner = "node:m"
	if pl, _, _, _, _ := c.projectPlanner(p, adminID); pl != "node:m" {
		t.Errorf("the project's own planner is ignored: %q", pl)
	}
	c.peekLiveLocked("n").hb = nil
	p.Planner = "auto"
	if _, _, _, _, err := c.projectPlanner(p, adminID); err == nil || !strings.Contains(err.Error(), "found no node") {
		t.Errorf("auto with no node: %v", err)
	}
}

func TestProjectChatHandlers(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	retireTasksAtCleanup(t, c)
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.Owner = "uB"
	c.nodes["n"].LoadPrefs = &ModelLoad{Ctx: 32768}
	writeAt(t, filepath.Join(p.repoDir(), "a.txt"), "text of a")
	long := strings.Repeat("x", maxProjectChatChars)

	// Tasks started from a chat: in the project's chat, in a new chat, and without a project.
	var out struct{ Task, Chat string }
	send := func(code int, path, body string) string {
		t.Helper()
		out.Task, out.Chat = "", ""
		s := g.want(t, code, "POST", path, body, "sB")
		json.Unmarshal([]byte(s), &out)
		return s
	}
	// The planner is not wanted here: a task that waits for its project's turn does nothing.
	p.slot <- struct{}{}
	send(200, "/api/chats/task", `{"text":"  Paint it red  ","project_id":"proj_a"}`)
	tk, ch := c.getTask(out.Task), c.getChat(out.Chat)
	if tk == nil || ch == nil {
		t.Fatalf("no task or chat: %+v", out)
	}
	if tk.Prompt != "Paint it red" || tk.ProjectID != "proj_a" || c.getChat(tk.ChatID).ParentID != ch.ID || tk.Owner != "uB" {
		t.Errorf("the task is %q in %q of %q for %q", tk.Prompt, tk.ProjectID, tk.ChatID, tk.Owner)
	}
	if ch.ProjectID != "proj_a" || ch.Node != chatPlanner || ch.Owner != "uB" || p.ConvChatID != ch.ID {
		t.Errorf("the chat is %+v, the project's chat %q", ch, p.ConvChatID)
	}
	msgs := onDisk(t, c, ch.ID).Messages
	if len(msgs) != 1 || msgs[0].Role != "user" || msgs[0].Text != "Paint it red" || !slices.Equal(msgs[0].Threads, []string{tk.ChatID}) || msgs[0].At.IsZero() {
		t.Errorf("the chat has on disk %+v", msgs)
	}
	send(200, "/api/chats/"+ch.ID+"/task", `{"prompt":"And blue"}`)
	if t2 := c.getTask(out.Task); t2 == nil || t2.ChatID == ch.ID || t2.ProjectID != "proj_a" || len(ch.Messages) != 2 {
		t.Errorf("the second task is %+v", t2)
	}
	send(200, "/api/projects/proj_a/chat", `{"text":"And green","mode":"task"}`)
	if t3 := c.getTask(out.Task); t3 == nil || t3.ChatID == ch.ID || t3.Prompt != "And green" {
		t.Errorf("the third task is %+v", t3)
	}
	for _, pid := range []string{"", "inbox"} {
		send(200, "/api/chats/task", `{"text":"no project","project_id":"`+pid+`"}`)
		if t4, ch4 := c.getTask(out.Task), c.getChat(out.Chat); t4 == nil || t4.ProjectID != "" || ch4.ProjectID != "" || ch4.Node != "auto" {
			t.Errorf("without a project: %+v", out)
		}
	}
	stopTaskAndWait(c.getTask(out.Task))

	for _, bad := range []struct {
		code       int
		path, body string
		want       string
	}{
		{404, "/api/chats/task", `{"text":"x","project_id":"proj_none"}`, "project"},
		{400, "/api/chats/task", `{"text":"  "}`, "write a message"},
		{400, "/api/chats/task", `{`, "bad request"},
		{400, "/api/chats/task", `{"text":"` + long + `y"}`, "too long"},
		{400, "/api/chats/" + ch.ID + "/task", `{"text":" "}`, "write a message"},
		{400, "/api/chats/" + ch.ID + "/task", `{`, "bad request"},
		{400, "/api/chats/" + ch.ID + "/task", `{"text":"` + long + `y"}`, "too long"},
		{404, "/api/chats/chat_none/task", `{"text":"x"}`, "not found"}, // the gate's answer, the same as for somebody else's chat
		{400, "/api/projects/proj_a/chat", `{"text":" "}`, "write a message"},
		{400, "/api/projects/proj_a/chat", `{`, ""},
		{400, "/api/projects/proj_a/chat", `{"text":"` + long + `y"}`, "too long"},
		{404, "/api/projects/proj_none/chat", `{"text":"x"}`, ""},
	} {
		if s := send(bad.code, bad.path, bad.body); !strings.Contains(s, bad.want) {
			t.Errorf("%s %.60s says %s", bad.path, bad.body, s)
		}
	}
	n, tasks := len(c.chats), len(c.tasks)
	p.Planner = "openrouter" // not allowed: the task is refused, and the new chat goes with it
	send(403, "/api/chats/task", `{"text":"x","project_id":"proj_a"}`)
	if len(c.chats) != n || len(c.tasks) != tasks {
		t.Error("a refused task left a chat or a task behind")
	}
	send(403, "/api/chats/"+ch.ID+"/task", `{"text":"x"}`)
	send(403, "/api/projects/proj_a/chat", `{"text":"x","mode":"task"}`)
	p.Planner = ""

	// Another person gets nothing of it.
	g.want(t, 404, "POST", "/api/chats/"+ch.ID+"/task", `{"text":"x"}`, "sC")
	g.want(t, 404, "POST", "/api/chats/task", `{"text":"x","project_id":"proj_a"}`, "sC")
	// Nor when the project is gone from the chat's owner.
	orphan := g.start(t, `{"text":"hello"}`, "sB")
	orphan.mu.Lock()
	orphan.ProjectID = "proj_gone"
	orphan.mu.Unlock()
	if s := g.want(t, 400, "POST", "/api/chats/"+orphan.ID+"/task", `{"text":"x"}`, "sB"); !strings.Contains(s, "project") {
		t.Errorf("a chat of a deleted project says %s", s)
	}

	if s := g.want(t, 200, "GET", "/api/projects/proj_a/file?path=a.txt", "", "sB"); !strings.Contains(s, "text of a") {
		t.Errorf("the file reads %s", s)
	}
	if s := g.want(t, 400, "GET", "/api/projects/proj_a/file?path=../project.json", "", "sB"); !strings.Contains(s, "without .. parts") {
		t.Errorf("a path outside says %s", s)
	}

	// Clear empties the conversation on disk too; not while it answers.
	ch.mu.Lock()
	ch.Busy = "answering"
	ch.mu.Unlock()
	g.want(t, 409, "DELETE", "/api/projects/proj_a/chat", "", "sB")
	ch.mu.Lock()
	ch.Busy = ""
	before := ch.Updated
	ch.mu.Unlock()
	g.want(t, 200, "DELETE", "/api/projects/proj_a/chat", "", "sB")
	if d := onDisk(t, c, ch.ID); len(d.Messages) != 0 || !d.Updated.After(before) {
		t.Errorf("a cleared chat still has %d messages on disk", len(d.Messages))
	}
	<-p.slot
}

func TestProjectStateForTheModel(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	p := testProjectIn(t, c, "proj_a", "Shed")
	if s := c.projectState(p, adminID); !strings.Contains(s, "Tasks in this project (oldest first):\n(none yet)\n") || !strings.Contains(s, "Project files (0):") || strings.Contains(s, "Threads in this project") {
		t.Errorf("an empty project reads\n%s", s)
	}
	now := time.Now()
	var tks []*Task
	for i := 0; i < 27; i++ {
		tk := gapTask(t, c, p, fmt.Sprintf("task_%02d", i), adminID, "done")
		tk.Created = now.Add(time.Duration(i) * time.Minute)
		tks = append(tks, tk)
	}
	tks[26].Status, tks[25].TestStatus = "awaiting_approval", "failing"
	tks[25].Messages = []TaskMessage{{Role: "assistant", Kind: "result", Text: "It is red now."}}
	gapTask(t, c, p, "task_other", "uC", "done").Title = "Cal's task"
	for i := 0; i < 302; i++ {
		writeAt(t, filepath.Join(p.repoDir(), fmt.Sprintf("f%03d.txt", i)), "x")
	}
	s := c.projectState(p, adminID)
	for _, want := range []string{"- Title of task_02 (task_02) [done]: Prompt of task_02\n", "- Title of task_25 (task_25) [done, tests failing]: Prompt of task_25\n  result: It is red now.\n",
		"- Title of task_26 (task_26) [awaiting_approval, waiting on the owner, the plan that waits is NOT approved and not built]", "Project files (302):\n", "f299.txt\n… and 2 more\n"} {
		if !strings.Contains(s, want) {
			t.Errorf("the state lacks %q", want)
		}
	}
	for _, not := range []string{"(none yet)", "task_01", "Cal's task", "f300.txt", "  result: \n"} {
		if strings.Contains(s, not) {
			t.Errorf("the state has %q", not)
		}
	}
	if strings.Index(s, "task_02") > strings.Index(s, "task_26") {
		t.Error("the tasks are not oldest first")
	}

	p.Instructions, p.TestCommand, p.GitURL, p.GitBranch = "Use tabs.", "make test", "https://git.example.com/x.git", "work"
	full := projectGuidance(p, true)
	for _, want := range []string{"Test command: make test\n", "committed to branch work.", "Use tabs."} {
		if !strings.Contains(full, want) {
			t.Errorf("the guidance lacks %q", want)
		}
	}
	p.Instructions, p.TestCommand, p.GitURL = " ", "", ""
	if bare := projectGuidance(p, true); strings.Contains(bare, "Test command:") || strings.Contains(bare, "Git: each") || strings.Contains(bare, "Project instructions (") {
		t.Error("a project without them still names a test command, git or instructions")
	}
}

func TestProjectTranscriptBudget(t *testing.T) {
	msgs := []ProjectChatMsg{{Role: "user", Text: "one"}, {Role: "assistant", Error: "broke"}, {Role: "assistant", Tasks: []string{"task_1", "task_2"}},
		{Role: "assistant", Text: "report", Question: "why?", Research: &ResearchRun{}, Saved: "R.md"}, {Role: "user", Text: "last"}}
	all := projectChatTranscript(msgs, 100000)
	want := "Owner: one\n\nYou: \n(started task task_1, task_2)\n\nResearch report: (question: why?)\nreport\n(the full report is in the project's Artifacts as R.md)\n\nOwner: last"
	if _, got, _ := strings.Cut(all, "\n\n"); got != want {
		t.Errorf("the transcript reads\n%s\nwant\n%s", got, want)
	}
	// "Owner: last" is 11, "Owner: two" 10, with 2 between: exactly 23 fits.
	two := []ProjectChatMsg{{Role: "user", Text: "zero"}, {Role: "user", Text: "two"}, {Role: "user", Text: "last"}}
	if s := projectChatTranscript(two, 23); strings.Contains(s, "zero") || !strings.Contains(s, "two") {
		t.Errorf("at the limit: %s", s)
	}
	if s := projectChatTranscript(two, 22); strings.Contains(s, "two") {
		t.Errorf("over the limit: %s", s)
	}
	if s := projectChatTranscript(two, 1); !strings.Contains(s, "Owner: last") {
		t.Error("the last message must always be there")
	}
}

// What an answer says when it holds nothing but actions, and that an example in a code fence comes back whole.
func TestProjectActionsWithoutWords(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	dropThreadReportsAtCleanup(t, c)
	retireTasksAtCleanup(t, c)
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.slot <- struct{}{} // the tasks wait
	ch := g.start(t, `{"text":"hello","project_id":"proj_a"}`, "sA")
	scope := offerScope{project: p}
	block := func(kind, text string) string { return "[start " + kind + "]\n" + text + "\n[/start " + kind + "]\n" }
	m := c.projectBlocks(p, ch.ID, block("task", "Paint:\n```\nred\n```\nnow"), scope, false)
	if m.Text != "Started a thread for this:" || len(m.Threads) != 1 || m.Error != "" {
		t.Fatalf("one task: %+v", m)
	}
	if tk := threadTask(t, c, m.Threads[0]); tk.Prompt != "Paint:\n```\nred\n```\nnow" || !tk.FromChat || c.getChat(tk.ChatID).ParentID != ch.ID || tk.HoldReason != "" {
		t.Errorf("the task is %+v", tk)
	}
	m = c.projectBlocks(p, ch.ID, block("task", "one")+block("task", "two"), scope, true)
	if m.Text != "Started 2 threads:" || threadTask(t, c, m.Threads[0]).HoldReason != taintedHold {
		t.Errorf("two tasks: %+v", m)
	}
	for _, x := range c.projectThreads(p, ch.Owner) { // their planning may have ended by now: one of them is being worked on
		tk := threadTask(t, c, x.ID)
		waitTaskPlanned(t, tk)
		tk.mu.Lock()
		tk.Status = "running"
		tk.mu.Unlock()
	}
	m = c.projectBlocks(p, ch.ID, block("thread", "Title: Look\nBrief: at\n> this\nplease"), scope, false)
	if m.Text != "Started a thread for this:" || len(m.Threads) != 1 || len(m.SentTo) != 0 {
		t.Fatalf("a thread: %+v", m)
	}
	th := c.getChat(m.Threads[0])
	waitChatIdle(t, th, 2)
	if th.Title != "Look" || th.Messages[0].Coord != "at\n> this\nplease" || !strings.HasPrefix(th.Messages[0].Also, "(Also being worked on") || len(th.Messages[0].Fwd) != 1 || th.Messages[0].Fwd[0].Text != "hello" || th.Owner != ch.Owner || th.ProjectID != p.ID || th.ParentID != ch.ID {
		t.Errorf("the thread is %q %+v", th.Title, th.Messages[0])
	}
	m = c.projectBlocks(p, ch.ID, "[to thread]\nThread: Look\nMessage: and\n> that\ntoo\n[/to thread]", scope, false)
	if m.Text != "Sent your message to the thread:" || !slices.Equal(m.SentTo, []string{th.ID}) || !slices.Equal(m.Threads, m.SentTo) {
		t.Errorf("a message to a thread: %+v", m)
	}
	waitChatIdle(t, th, 4)
	if th.Messages[2].Coord != "and\n> that\ntoo" {
		t.Errorf("the thread got %q", th.Messages[2].Text)
	}
	// Nothing came of the answer: the reason is shown, not "the model sent an empty answer".
	m = c.projectBlocks(p, ch.ID, "[to thread]\nThread: Ghost\nMessage: hi\n[/to thread]", scope, false)
	if m.Error != `Not sent: no thread called "Ghost"` || m.Note != "" || m.Text != "" {
		t.Fatalf("lost message: %+v", m)
	}
	m = c.projectBlocks(p, ch.ID, "Here you go.\n\n\n\nMore.\n"+block("task", "x"), scope, false)
	if m.Text != "Here you go.\n\nMore." {
		t.Errorf("the words became %q", m.Text)
	}
	quoted := "Write it like this:\n```\n[start task]\nx\n[/start task]\n```"
	if m = c.projectBlocks(p, ch.ID, quoted, scope, false); m.Text != quoted || len(m.Tasks)+len(m.Threads) != 0 {
		t.Errorf("a quoted block: %+v", m)
	}
	// A task that cannot start is said, and the others still start.
	p.Planner = "openrouter"
	ch.mu.Lock()
	ch.Node, ch.answerNode = chatPlanner, chatPlanner // the project's planner, not Auto among the nodes
	ch.mu.Unlock()
	if m = c.projectBlocks(p, ch.ID, block("task", "x"), scope, false); !strings.Contains(m.Error, "could not start a task: add an OpenRouter API key") || len(m.Tasks) != 0 {
		t.Errorf("a refused task: %+v", m)
	}
	c.settings.ChatWebSearch = true
	if m = c.projectBlocks(p, ch.ID, "[start research]\nHow?\n[/start research]", scope, false); m.Text != "Started a thread for this:" || len(m.Threads) != 1 || m.research != "" {
		t.Errorf("research: %+v", m)
	}
}

func TestThreadTranscriptAndState(t *testing.T) {
	c, p, main, ths, _ := projectWithThreads(t, "Look at the roof", "Second")
	th := ths[0]
	th.mu.Lock()
	th.Messages = nil
	for i := 0; i < threadReadMsgs; i++ {
		th.Messages = append(th.Messages, ChatMsg{Role: "user", Text: fmt.Sprintf("old %02d", i), From: threadFrom})
	}
	th.Messages = append(th.Messages, ChatMsg{Role: "assistant"}, ChatMsg{Role: "user", Text: "typed"}, ChatMsg{Role: "user", Text: "report", Auto: "1 task"},
		ChatMsg{Role: "assistant", Text: "half", Error: "node lost"}, ChatMsg{Role: "assistant", Text: "It leaks.", Outside: true})
	th.mu.Unlock()
	tk := gapTask(t, c, p, "task_1", "", "awaiting_approval")
	tk.ChatID = th.ID
	tk.Messages = []TaskMessage{{Role: "assistant", Kind: "result", Text: "Fixed."}}
	tk2 := gapTask(t, c, p, "task_2", "", "done")
	tk2.ChatID, tk2.Created = th.ID, time.Now().Add(-time.Hour)
	gapTask(t, c, p, "task_3", "", "done").ChatID = main.ID
	got := c.threadTranscript(p, "", "roof")
	for _, want := range []string{fmt.Sprintf("Thread \"Look at the roof\" (%s) [waiting on the owner], %d messages.\n(showing the last %d)\n", th.ID, threadReadMsgs+5, threadReadMsgs),
		"\nProject chat: old 05\n", "\nOwner: typed\n", "\nOutpost: report\n", "\nThread: (could not answer: node lost)\n", "\nThread: It leaks.\n", threadOutsideNote,
		"\nTasks this thread started:\n- Title of task_2 (task_2) [done]\n- Title of task_1 (task_1) [awaiting_approval, waiting on the owner, the plan that waits is NOT approved and not built]\n  result: Fixed.\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("the transcript lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "old 04") || strings.Contains(got, "task_3") || strings.Contains(got, "Thread: \n") {
		t.Errorf("the transcript has too much:\n%s", got)
	}
	if s := c.threadTranscript(p, "", ths[1].ID); strings.Contains(s, threadOutsideNote) || strings.Contains(s, "Tasks this thread started") || strings.Contains(s, "showing the last") || !strings.Contains(s, "[answered], 2 messages") {
		t.Errorf("the plain thread reads\n%s", s)
	}
	if s := c.threadTranscript(p, "", "none"); !strings.HasPrefix(s, "error: ") {
		t.Errorf("no such thread reads %q", s)
	}

	// The list of threads: newest first, with the last real answer.
	ths[0].mu.Lock()
	ths[0].Updated = time.Now().Add(time.Hour)
	ths[0].Messages = append(ths[0].Messages, ChatMsg{Role: "assistant", Text: "not this", Error: "broke"}, ChatMsg{Role: "user", Text: "nor this"})
	ths[0].mu.Unlock()
	list := c.projectThreadsState(p, "")
	a, b := strings.Index(list, "- Look at the roof ("+th.ID+") [waiting on the owner]\n  now: The plan is waiting for your approval.\n  the owner wrote there: nor this\n  latest answer: "+threadLastOutside+"\n"), strings.Index(list, "- Second ("+ths[1].ID+") [answered]\n  latest answer: echo: ")
	if a < 0 || b < a || !strings.Contains(list, "Threads in this project (newest first):\n") {
		t.Errorf("the list of threads reads\n%s", list)
	}
	for in, want := range map[string]string{"Done.": "answered", "Shall I?": "waiting on the owner", "**Shall I?**": "waiting on the owner"} {
		if got := threadStateLocked(&Chat{Messages: []ChatMsg{{Role: "assistant", Text: "Older?"}, {Role: "assistant", Text: in}, {Role: "assistant", Text: "x?", Error: "e"}, {Role: "user", Text: "y?"}}}, threadWork{}); got != want {
			t.Errorf("after %q the state is %q", in, got)
		}
	}
	if threadStateLocked(&Chat{Busy: "answering"}, threadWork{needs: true}) != "working" {
		t.Error("a busy thread is working")
	}
	// A thread the owner's message names is read along, two at most.
	if s := c.namedThreads(p, "", "what about Look at the Roof and second?"); !strings.HasPrefix(s, "Threads the owner's last message names:\n") || !strings.Contains(s, th.ID) || !strings.Contains(s, ths[1].ID) {
		t.Errorf("named threads read %q", s)
	}
	if s := c.namedThreads(p, "", "nothing"); s != "" {
		t.Errorf("no thread was named: %q", s)
	}
}

func TestStatusPostKindsAndCounts(t *testing.T) {
	c, p, main, ths, _ := projectWithThreads(t, "Asks", "Broke", "Works")
	items := []threadReport{{id: ths[0].ID, title: "old title", text: "I looked. Shall I fix it?"}, {id: ths[1].ID, title: "Broke", errText: "no node"}}
	ths[0].mu.Lock()
	ths[0].Messages = append(ths[0].Messages, ChatMsg{Role: "assistant", Text: "I looked. Shall I fix it?"})
	ths[0].mu.Unlock()
	ths[2].mu.Lock()
	ths[2].Busy = "answering"
	ths[2].mu.Unlock()
	mk := func(id, status string, f func(*Task)) *Task {
		tk := gapTask(t, c, p, id, "", status)
		tk.ChatID, tk.FromChat = main.ID, true
		if f != nil {
			f(tk)
		}
		return tk
	}
	sub := func(tk *Task) { tk.Subtasks = []*SubtaskState{{Status: "done"}, {Status: "pending"}} }
	run := mk("task_run", "running", sub)
	run.Created = time.Now().Add(-time.Hour)
	mk("task_plan", "planning", nil)
	mk("task_done", "done", nil) // finished earlier: not news
	mk("task_hand", "running", func(tk *Task) { tk.FromChat = false })
	post := c.statusPostFor(main.ID, items)
	var got []string
	for _, it := range post.Items {
		got = append(got, it.Kind+"/"+it.Title+"/"+it.State+"/"+it.Line)
	}
	want := []string{"thread/Asks/needs/Shall I fix it?", "thread/Broke/failed/Could not answer: no node", "thread/Works/working/Answering.",
		"task/Title of task_run/working/Working, 1 of 2 subtasks done.", "task/Title of task_plan/working/Working."}
	if !slices.Equal(got, want) {
		t.Errorf("the list is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if post.Needs != 1 || post.Failed != 1 || post.Working != 3 || post.Summary != "One thing needs you." || post.Label != "3 threads, 2 tasks" {
		t.Errorf("the counts are %+v", post)
	}
	note := post.modelNote()
	if !strings.Contains(note, "\nStill working: task \"Title of task_run\" (task_run).") || strings.Contains(note, "Still working: thread \"Asks\"") || !strings.Contains(note, "\n- Broke: ") || strings.Contains(note, "- Works: ") || !strings.Contains(note, "do not ask it again") {
		t.Errorf("the note to the model reads %s", note)
	}
	for _, tc := range []struct{ status, state, line string }{{"awaiting_approval", "needs", "The plan is waiting for your approval."}, {"awaiting_answers", "needs", "It has questions for you."},
		{"paused_cap", "needs", "It is waiting on you."}, {"failed", "failed", "Failed: no disk"}, {"cancelled", "failed", "Stopped."}} {
		si := taskStatusItem(&Task{ID: "x", Status: tc.status, Error: "no disk"})
		if si.State != tc.state || si.Line != tc.line {
			t.Errorf("a task that is %s shows as %s: %s", tc.status, si.State, si.Line)
		}
	}
	two := c.statusPostFor(main.ID, []threadReport{{id: "t1", task: &Task{ID: "t1", Status: "awaiting_answers"}}, {id: "t2", task: &Task{ID: "t2", Status: "awaiting_approval"}}})
	if two.Summary != `2 things need you. Still waiting for you from before: "Asks".` {
		t.Errorf("two questions: %q", two.Summary)
	}
	if c.statusPostFor(ths[0].ID, items) != nil || c.statusPostFor("chat_gone", items) != nil {
		t.Error("only a project chat gets a status list")
	}
	many := make([]threadReport, statusMaxItems+1)
	for i := range many {
		many[i] = threadReport{id: fmt.Sprint(i), title: "T", text: "ok"}
	}
	if n := len(c.statusPostFor(main.ID, many).Items); n != statusMaxItems {
		t.Errorf("a long list has %d items", n)
	}
	if got := addPRs(nil, "a", " a ", "", "b", "c", "d", "e"); !slices.Equal(got, []string{"a", "b", "c", "d"}) {
		t.Errorf("the links are %v", got)
	}
}

func TestReportsToTheProjectChat(t *testing.T) {
	task := &Task{ID: "task_1"}
	if l, s := threadReportText([]threadReport{{id: "task_1", title: "Task finished: x", text: "body", task: task}}); l != "Task finished: x" || s != "body" {
		t.Errorf("a lone task reads %q %q", l, s)
	}
	l, s := threadReportText([]threadReport{{id: "chat_1", title: "A", text: "found"}, {id: "chat_2", title: "B", errText: "no node"}, {id: "task_1", text: "[From Outpost, not the owner] Task \"x\" done.\n\n" + continueAsk, task: task}})
	if l != "3 threads and tasks finished" || !strings.HasPrefix(s, "[From Outpost, not the owner] 2 threads and 1 task finished.\n") || !strings.Contains(s, "\nThread \"A\" (chat_1) answered:\nfound\n") ||
		!strings.Contains(s, "\nThread \"B\" (chat_2) could not answer: no node\n") || !strings.Contains(s, "\nTask \"x\" done.\n") || strings.Count(s, continueAsk) != 1 || !strings.Contains(s, "Report what the threads found") {
		t.Errorf("a mixed report reads %q\n%s", l, s)
	}
	if _, s := threadReportText([]threadReport{{id: "chat_1", title: "A", text: "found"}}); strings.Contains(s, continueAsk) || !strings.Contains(s, "Tell the owner briefly") {
		t.Errorf("a thread's report reads %s", s)
	}

	tk := &Task{ID: "task_1", Status: "failed", Error: "no node", Touched: []string{"a.go", "b.go"}, Subtasks: []*SubtaskState{{ID: "s1", Report: " It is red. "}, {ID: "s2"}}}
	if got, want := taskDigest(tk, "task_1", "Paint", "failed"), "[From Outpost, not the owner] Task \"Paint\" (task_1) failed. no node\n\nFindings from s1:\nIt is red.\n\nFiles written: a.go, b.go\n\n"+continueAsk; got != want {
		t.Errorf("the digest reads\n%s\nwant\n%s", got, want)
	}
	if got, want := taskDigest(&Task{ID: "task_1", Status: "done"}, "task_1", "Paint", "done"), "[From Outpost, not the owner] Task \"Paint\" (task_1) done. Done."; !strings.HasPrefix(got, want) || strings.Contains(got, "Findings") || strings.Contains(got, "Files written") {
		t.Errorf("the short digest reads\n%s", got)
	}
}

// A task started by an answer reports back once, to the chat that started it; a later round or a task started by hand does not.
func TestTaskFinishedReportsToItsChat(t *testing.T) {
	setThreadReportTimes(t, 50*time.Millisecond, 0)
	c, p, main, ths, _ := projectWithThreads(t, "Look")
	waitChatIdle(t, main, 4) // the thread's own answer
	quiet := func(f func(*Task)) {
		tk := gapTask(t, c, p, "task_q", "", "done")
		tk.ChatID, tk.FromChat = main.ID, true
		f(tk)
		c.taskFinishedToChat(tk)
	}
	quiet(func(tk *Task) { tk.FromChat = false })
	quiet(func(tk *Task) { tk.Round = 2 })
	quiet(func(tk *Task) { tk.ChatID = "" })
	time.Sleep(200 * time.Millisecond)
	waitChatIdle(t, main, 4)
	// In a thread, the thread itself hears of it.
	tk := gapTask(t, c, p, "task_t", "", "failed")
	tk.ChatID, tk.FromChat, tk.Error = ths[0].ID, true, "no node"
	c.taskFinishedToChat(tk)
	waitChatIdle(t, ths[0], 4)
	m := ths[0].Messages[2]
	if m.Auto != "Task failed: Title of task_t" || m.Role != "user" || !strings.Contains(m.Text, "failed. no node") {
		t.Errorf("the thread was told %q %q", m.Auto, m.Text)
	}
	waitChatIdle(t, main, 6) // the thread's answer to it
	c.researchFinishedToChat(main.ID, "why?", "R.md")
	waitChatIdle(t, main, 8)
	if m := main.Messages[6]; m.Auto != "Research finished" || !m.Outside || !strings.Contains(m.Text, `The research on "why?" finished. Its report is in the conversation above and saved in the project's Artifacts as R.md.`) || !strings.HasSuffix(m.Text, continueAsk) {
		t.Errorf("after research: %+v", m)
	}
	// Three messages of Outpost in a row are the limit.
	n := len(main.Messages)
	main.mu.Lock()
	for i := autoSteps(main.Messages); i < maxAutoSteps; i++ {
		main.Messages = append(main.Messages, ChatMsg{Role: "user", Auto: "x", Text: "x"})
		n++
	}
	main.mu.Unlock()
	c.researchFinishedToChat(main.ID, "why?", "")
	waitChatIdle(t, main, n)
}

func TestSuggestedRules(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.Owner, p.Instructions = "uB", "Use tabs."
	for i, s := range []string{"Run gofmt.", "run GOFMT.", "use tabs.", "Two.", "Three.", "Four."} {
		added := p.addSuggestion(ProjectSuggestion{ID: fmt.Sprint("sg", i), Text: s})
		if want := i != 1 && i != 2; added != want {
			t.Errorf("suggesting %q: %v", s, added)
		}
	}
	for i := len(p.Suggestions); i <= maxSuggestions; i++ {
		p.addSuggestion(ProjectSuggestion{ID: fmt.Sprint("more", i), Text: fmt.Sprint("More ", i)})
	}
	if len(p.Suggestions) != maxSuggestions || p.Suggestions[0].Text == "Run gofmt." {
		t.Errorf("the oldest suggestion must make room: %+v", p.Suggestions)
	}
	p.Suggestions = []ProjectSuggestion{{ID: "a", Text: "Rule a."}, {ID: "b", Text: "Rule b."}, {ID: "c", Text: "Rule c."}}
	g.want(t, 200, "POST", "/api/projects/proj_a/suggestions/b/add", "", "sB")
	g.want(t, 404, "POST", "/api/projects/proj_a/suggestions/b/add", "", "sB")
	g.want(t, 404, "POST", "/api/projects/proj_a/suggestions/a/eat", "", "sB")
	g.want(t, 200, "POST", "/api/projects/proj_a/suggestions/a/dismiss", "", "sB")
	saved := func() *Project {
		again := &Controller{dataDir: c.dataDir}
		again.loadProjects()
		return again.projects["proj_a"]
	}
	if q := saved(); q.Instructions != "Use tabs.\nRule b." || len(q.Suggestions) != 1 || q.Suggestions[0].ID != "c" {
		t.Fatalf("saved: %q %+v", q.Instructions, q.Suggestions)
	}
	// Full instructions: the rule used to be cut away in silence.
	p.Instructions = strings.Repeat("x", maxInstructions)
	if s := g.want(t, 400, "POST", "/api/projects/proj_a/suggestions/c/add", "", "sB"); !strings.Contains(s, "the instructions are full") || len(p.Suggestions) != 1 {
		t.Errorf("full instructions say %s", s)
	}
	// A failed save leaves the card and the instructions as they were.
	p.Instructions = "Use tabs."
	repair := breakDisk(t, c)
	writeAt(t, filepath.Join(c.dataDir, "projects"), "in the way")
	g.want(t, 500, "POST", "/api/projects/proj_a/suggestions/c/add", "", "sB")
	if p.Instructions != "Use tabs." || len(p.Suggestions) != 1 {
		t.Errorf("a failed save changed %q, %d suggestions", p.Instructions, len(p.Suggestions))
	}
	// Sharing that could not be saved does not count either.
	g.want(t, 500, "POST", "/api/projects/proj_a/share", `{"user_id":"uC","role":"use"}`, "sB")
	if c.projectAccess("uC", p) != "" {
		t.Error("a person got in by a share that failed")
	}
	p.Members = []ProjectMember{{UserID: "uA", Role: "use"}, {UserID: "uC", Role: "use"}}
	g.want(t, 500, "POST", "/api/projects/proj_a/share", `{"user_id":"uC","role":"edit"}`, "sB")
	if len(p.Members) != 2 || p.Members[0].Role != "use" || p.Members[1].Role != "use" {
		t.Errorf("a failed change of a share left %+v", p.Members)
	}
	p.Members = nil
	os.RemoveAll(c.dataDir)
	repair()
	for in, want := range map[string]string{"\n - \"Run it.\" \nmore": "Run it.", "None.": "", "`none`": "", "": "", strings.Repeat("é", 151): strings.Repeat("é", 150), strings.Repeat("é", 200): strings.Repeat("é", 150)} {
		if got := cleanSuggestion(in); got != want {
			t.Errorf("cleanSuggestion(%q) = %q", in, got)
		}
	}
}

func TestShareListsAndNames(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.Owner = "uB"
	c.users = append(c.users, &User{ID: "uX", Name: "gone", Role: roleUser, Disabled: true, Pw: quickPw("x")}, &User{ID: "uN", Name: "never", Role: roleUser}, &User{ID: "uI", Name: "Abe", Role: roleUser, InviteHash: "h"})
	names := func(s string) string {
		var l []struct{ ID, Name, UserID, Role string }
		if err := json.Unmarshal([]byte(strings.ReplaceAll(s, "user_id", "UserID")), &l); err != nil {
			t.Fatal(err, s)
		}
		var out []string
		for _, u := range l {
			out = append(out, strings.TrimSuffix(u.Name+"/"+u.Role, "/"))
		}
		return strings.Join(out, " ")
	}
	if s := names(g.want(t, 200, "GET", "/api/users/names", "", "sB")); s != "Abe admin Cal" {
		t.Errorf("Bea can share with %q", s)
	}
	for _, bad := range []struct {
		code int
		body string
	}{{400, `{"user_id":"uC","role":"owner"}`}, {400, `{`}, {404, `{"user_id":"uX","role":"use"}`}, {404, `{"user_id":"uN","role":"use"}`}, {404, `{"user_id":"uZ","role":"use"}`}, {400, `{"user_id":"uB","role":"use"}`}} {
		g.want(t, bad.code, "POST", "/api/projects/proj_a/share", bad.body, "sB")
	}
	g.want(t, 200, "POST", "/api/projects/proj_a/share", `{"user_id":"uC","role":"use"}`, "sB")
	time.Sleep(2 * time.Millisecond)
	g.want(t, 200, "POST", "/api/projects/proj_a/share", `{"user_id":"uI","role":"use"}`, "sB")
	if s := names(g.want(t, 200, "POST", "/api/projects/proj_a/share", `{"user_id":"uC","role":"edit"}`, "sB")); s != "Cal/edit Abe/use" {
		t.Errorf("shared with %q", s)
	}
	if s := names(g.want(t, 200, "GET", "/api/projects/proj_a/share", "", "sB")); s != "Cal/edit Abe/use" {
		t.Errorf("the list says %q", s)
	}
	if s := g.want(t, 403, "DELETE", "/api/projects/proj_a", "", "sC"); !strings.Contains(s, "only the project's owner") {
		t.Errorf("deleting another's project says %s", s)
	}
	if s := names(g.want(t, 200, "DELETE", "/api/projects/proj_a/share/uC", "", "sB")); s != "Abe/use" {
		t.Errorf("after removing one: %q", s)
	}
	g.want(t, 404, "GET", "/api/projects/proj_a/overview", "", "sC")
	log := auditText(c)
	for _, want := range []string{"Shed: Cal can use", "Shed: Cal can edit", "Shed: uC"} {
		if !strings.Contains(log, want) {
			t.Errorf("the audit log lacks %q", want)
		}
	}
	p.Members[0].Role = shareUse
	c.users[len(c.users)-1].Pw = quickPw("x")
	g.signIn("sI", "uI")
	if s := g.want(t, 403, "POST", "/api/projects/proj_a", `{"test_command":"x"}`, "sI"); !strings.Contains(s, "ask its owner for edit access") {
		t.Errorf("changing a project one may only use says %s", s)
	}
}

func TestProjectOverviewArtifacts(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.Owner, p.LastPR = "uB", "https://github.com/o/r/pull/3"
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	old := func(rel string, d time.Duration) {
		f := filepath.Join(p.artifactsDir(), rel)
		writeAt(t, f, "12345")
		os.Chtimes(f, at.Add(d), at.Add(d))
	}
	old("up.txt", time.Minute)
	old("dir/a.txt", 2*time.Minute)
	old("dir/sub/b.txt", 3*time.Minute)
	tk := gapTask(t, c, p, "task_1", "uB", "done")
	ended := at.Add(4 * time.Minute)
	tk.Created, tk.Ended, tk.Title, tk.Prompt, tk.ResultBytes = at, &ended, "", "Paint it\nred", 77
	tk.Artifacts = []Artifact{{Path: "bin/app", Bytes: 9}}
	tk.Messages = []TaskMessage{{Kind: "shots", Time: at.Add(5 * time.Minute), Shots: []Shot{{Page: "web/index.html", Desktop: "i.png"}, {Desktop: "only.png"}, {Page: "none"}}},
		{Kind: "mockup", Time: at.Add(6 * time.Minute), Shots: []Shot{{Label: "a", Page: "x", Desktop: "a.png"}}}, {Kind: "shots", Superseded: true, Shots: []Shot{{Desktop: "gone.png"}}}, {Kind: "text", Shots: []Shot{{Desktop: "no.png"}}}}
	run := gapTask(t, c, p, "task_2", "uB", "failed")
	run.ResultBytes, run.Created = 5, at.Add(-time.Hour)
	var out struct {
		Artifacts []projectArtifact
		Feed      []feedTask
		Files     []struct{ Path string }
	}
	writeAt(t, filepath.Join(p.repoDir(), "z.txt"), "")
	writeAt(t, filepath.Join(p.repoDir(), "a.txt"), "")
	json.Unmarshal([]byte(g.want(t, 200, "GET", "/api/projects/proj_a/overview", "", "sB")), &out)
	var got []string
	for _, a := range out.Artifacts {
		got = append(got, fmt.Sprintf("%s|%s|%s|%d|%d|%s", a.Kind, a.Name, a.TaskTitle, a.Bytes, a.Files, a.URL))
	}
	want := []string{"shot|Variant A|Paint it|0|0|/api/tasks/task_1/shot?name=a.png", "shot|index.html|Paint it|0|0|/api/tasks/task_1/shot?name=i.png", "shot|only.png|Paint it|0|0|/api/tasks/task_1/shot?name=only.png",
		"build|app|Paint it|9|0|/api/tasks/task_1/artifact?path=bin%2Fapp", "result|Result files|Paint it|77|0|/api/tasks/task_1/download", "folder|dir/||10|2|#/projects/proj_a",
		"upload|up.txt||5|0|/api/projects/proj_a/artifacts/file?download=1&path=up.txt", "pr|Last pull request||0|0|https://github.com/o/r/pull/3"}
	if !slices.Equal(got, want) {
		t.Errorf("the overview lists\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(out.Feed) != 2 || out.Feed[0].ID != "task_2" {
		t.Errorf("the feed is not oldest first: %+v", out.Feed)
	}
	if len(out.Files) != 2 || out.Files[0].Path != "a.txt" {
		t.Errorf("the files are %+v", out.Files)
	}
}

func TestProjectUploadRules(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.Owner = "uB"
	root := p.artifactsDir()
	put := func(name, text string) error { return writeUpload(filepath.Join(root, name), strings.NewReader(text)) }
	if err := put("dir/a.txt", "one"); err != nil {
		t.Fatal(err)
	}
	if err := put("dir/a.txt", "two"); err != nil || textAt(filepath.Join(root, "dir/a.txt")) != "two" {
		t.Errorf("a second upload must replace the first: %v", err)
	}
	if err := put("dir", "x"); err == nil || !strings.Contains(err.Error(), "a folder of that name") {
		t.Errorf("over a folder: %v", err)
	}
	if err := put("dir/a.txt/b.txt", "x"); err == nil || !strings.Contains(err.Error(), "in the way") {
		t.Errorf("under a file: %v", err)
	}
	if err := writeUpload(filepath.Join(root, "dir/a.txt"), io.MultiReader(strings.NewReader("half"), cutOffReader{})); err == nil || textAt(filepath.Join(root, "dir/a.txt")) != "two" {
		t.Errorf("a cut-off upload replaced the file: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(root, "dir", ".upload-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	writeAt(t, filepath.Join(root, "dir", ".upload-1"), "being written")
	put("dir/deep/er/c.txt", "c")
	put("b.txt", "bbb")
	files, total, cut := listUploads(root)
	if len(files) != 3 || files[0].Path != "b.txt" || files[1].Path != "dir/a.txt" || total != 7 || cut {
		t.Errorf("the list is %+v, %d bytes, cut %v", files, total, cut)
	}
	if w := g.call("POST", "/api/projects/proj_a/artifacts", "not a form", "sB"); w.Code != 400 {
		t.Errorf("not a form: HTTP %d", w.Code)
	}
	g.want(t, 404, "GET", "/api/projects/proj_a/artifacts/file?path=none.txt", "", "sB")
	g.want(t, 404, "GET", "/api/projects/proj_a/artifacts/file?path=dir", "", "sB")
	g.want(t, 400, "GET", "/api/projects/proj_a/artifacts/file?path=../project.json", "", "sB")
	g.want(t, 400, "GET", "/api/projects/proj_a/artifacts/file?text=1&path=dir/.upload-1", "", "sB")
	put("t.csv", "bbb,c")
	w := g.call("GET", "/api/projects/proj_a/artifacts/file?text=1&path=t.csv", "", "sB")
	if !strings.Contains(w.Body.String(), "bbb") || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("as text: %q %v", w.Body, w.Header())
	}
	w = g.call("GET", "/api/projects/proj_a/artifacts/file?download=1&path=b.txt", "", "sB")
	if w.Body.String() != "bbb" || w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("Content-Disposition") != `attachment; filename="b.txt"` {
		t.Errorf("as a download: %q %v", w.Body, w.Header())
	}
	for _, bad := range []string{"", "/", "..", "../project.json", "none"} {
		g.want(t, 400, "DELETE", "/api/projects/proj_a/artifacts?path="+bad, "", "sB")
	}
	if s := g.want(t, 200, "DELETE", "/api/projects/proj_a/artifacts?path=dir/deep/er/c.txt", "", "sB"); !strings.Contains(s, `"removed":1`) {
		t.Errorf("deleting a file says %s", s)
	}
	if _, err := os.Stat(filepath.Join(root, "dir", "deep")); !os.IsNotExist(err) {
		t.Error("the emptied folders are still there")
	}
	if textAt(filepath.Join(root, "dir", "a.txt")) != "two" {
		t.Error("a folder with files in it was taken along")
	}
	if s := g.want(t, 200, "DELETE", "/api/projects/proj_a/artifacts?path=dir/", "", "sB"); !strings.Contains(s, `"removed":2`) {
		t.Errorf("deleting a folder says %s", s)
	}
	if _, err := os.Stat(root); err != nil {
		t.Error("the Artifacts folder itself is gone")
	}
}

type cutOffReader struct{}

func (cutOffReader) Read([]byte) (int, error) { return 0, errors.New("cut off") }

func TestProjectReadsItsArtifacts(t *testing.T) {
	root := t.TempDir()
	pr := newProjectReads(root)
	pr.withArtifacts(root)
	if _, ok := pr.runArtifactTool("list_artifacts", nil, nil, 0); ok || pr.artifactsHelp() != "" {
		t.Error("the tools are offered with no files in the Artifacts")
	}
	pr.arts = root
	if _, ok := pr.runArtifactTool("list_files", nil, nil, 0); ok {
		t.Error("another tool was taken")
	}
	run := func(tool string, args map[string]any) string {
		s, ok := pr.runArtifactTool(tool, func(k string) string { v, _ := args[k].(string); return v }, func(k string) int { v, _ := args[k].(int); return v }, 10000)
		if !ok {
			t.Fatalf("%s is not known", tool)
		}
		return s
	}
	writeAt(t, filepath.Join(root, "docs", "a.txt"), "l1\nl2\nl3")
	writeAt(t, filepath.Join(root, "docs2", "b.txt"), "b")
	writeAt(t, filepath.Join(root, "page.html"), "<html><body><p>one</p><p>two</p><p>three</p></body></html>")
	if s := run("list_artifacts", nil); !strings.Contains(s, "docs/a.txt (8 B)\ndocs2/b.txt (1 B)\n") {
		t.Errorf("all of it: %q", s)
	}
	if s := run("list_artifacts", map[string]any{"dir": "docs"}); s != "docs/a.txt (8 B)\n" {
		t.Errorf("one folder: %q", s)
	}
	if s := run("list_artifacts", map[string]any{"dir": "none"}); s != "no files in the Artifacts folder none" {
		t.Errorf("no such folder: %q", s)
	}
	if s := run("read_artifact", map[string]any{"path": "Artifacts/docs/a.txt", "start_line": 2, "end_line": 2}); !strings.Contains(s, "l2") || strings.Contains(s, "l1") || strings.Contains(s, "l3") {
		t.Errorf("line 2 reads %q", s)
	}
	for path, want := range map[string]string{"": "error: path is required", "none.pdf": "error: no such file none.pdf (use list_artifacts)", "../x.pdf": "error: "} {
		if s := run("read_artifact", map[string]any{"path": path}); !strings.HasPrefix(s, want) {
			t.Errorf("reading %q: %q", path, s)
		}
	}
	writeAt(t, filepath.Join(root, "bad.pdf"), "no pdf")
	if s := run("read_artifact", map[string]any{"path": "bad.pdf"}); !strings.HasPrefix(s, "error: ") {
		t.Errorf("a damaged document: %q", s)
	}
	os.WriteFile(filepath.Join(root, "t.docx"), zipPairs(t, "word/document.xml", `<w:document xmlns:w="x"><w:body><w:p><w:r><w:t>one</w:t></w:r></w:p><w:p><w:r><w:t>two</w:t></w:r></w:p><w:p><w:r><w:t>three</w:t></w:r></w:p></w:body></w:document>`), 0o644)
	whole := run("read_artifact", map[string]any{"path": "t.docx"})
	lines := strings.Split(whole, "\n")
	if !strings.Contains(whole, "one") || !strings.Contains(whole, "three") {
		t.Fatalf("the document reads %q", whole)
	}
	for _, tc := range []struct{ from, to int }{{2, 2}, {0, 1}, {2, 0}, {2, 99}} {
		from, to := max(tc.from, 1), tc.to
		if to < from || to > len(lines) {
			to = len(lines)
		}
		if s, want := run("read_artifact", map[string]any{"path": "t.docx", "start_line": tc.from, "end_line": tc.to}), strings.Join(lines[from-1:to], "\n"); s != want {
			t.Errorf("lines %d to %d: %q, want %q", tc.from, tc.to, s, want)
		}
	}
	if s := run("read_artifact", map[string]any{"path": "t.docx", "start_line": 500}); s != fmt.Sprintf("error: the text has %d lines", len(lines)) {
		t.Errorf("past the end: %q", s)
	}
	if notes := strings.Join(pr.Notes, "|"); !strings.Contains(notes, "Listed Artifacts/docs") || !strings.Contains(notes, "Read Artifacts/docs/a.txt") {
		t.Errorf("the chips say %s", notes)
	}
}

// Ways small models write a call as text.
func TestTextCallsInTheWild(t *testing.T) {
	tools := []agentTool{{Name: "read_file", Params: map[string]any{"required": []string{"path"}}}, {Name: "grep", Params: map[string]any{"required": []string{"a", "b"}}}}
	for in, want := range map[string]string{
		`{"name":"read_file","arguments":{"path":"a"}}`:                         `read_file{"path":"a"}| `,
		"```json\n{\"name\":\"read_file\",\"arguments\":{\"path\":\"a\"}}\n```": `read_file{"path":"a"}| `,
		"```{\"name\":\"read_file\",\"parameters\":{\"path\":\"a\"}}```":        `read_file{"path":"a"}| `,
		`{"name":"read_file","arguments":"{\"path\":\"a\"}"}`:                   `read_file{"path":"a"}| `,
		`{"name":"read_file","arguments":null}`:                                 `read_file{}| `,
		`{"name":"read_file","arguments":[1]}`:                                  `| {"name":"read_file","arguments":[1]}`,
		`{"name":"rm","arguments":{}}`:                                          `| {"name":"rm","arguments":{}}`,
		`{"name":""}`:                                                           `| {"name":""}`,
		"> read_file(\"a\")\nx":                                                 "| > read_file(\"a\")\nx",
	} {
		calls, rest := textToolCalls(in, tools)
		got := ""
		for _, c := range calls {
			got += c.Name + c.Args + "|"
		}
		if got == "" {
			got = "|"
		}
		if got+" "+rest != want {
			t.Errorf("%s\n gave %s %s\n want %s", in, got, rest, want)
		}
	}
	for in, want := range map[string]any{`"a\nb"`: "a\nb", `"a\q"`: `a\q`, "'x'": "x", "true": true, "True": true, "False": false, "false": false, "12": 12.0, "plain": "plain", `"`: `"`, `"x'`: `"x'`} {
		if got := pyArgValue(in); got != want {
			t.Errorf("pyArgValue(%s) = %v (%T), want %v", in, got, got, want)
		}
	}
	all := []agentTool{{Name: toolSaveSkill}, {Name: "read_file"}}
	for _, k := range actionKinds {
		all = append(all, agentTool{Name: k})
	}
	if left := withoutAskingTools(all); len(left) != 1 || left[0].Name != "read_file" {
		t.Errorf("tools that ask first are offered: %+v", left)
	}
}

func TestConnectGitRefusals(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	allowLocalGit = true
	t.Cleanup(func() { allowLocalGit = false })
	other, bare := gitProject(t, c, "proj_o", "work")
	other.Owner = "uC"
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.Owner = "uB"
	writeAt(t, filepath.Join(p.repoDir(), "run.sh"), "mine")
	os.Chmod(filepath.Join(p.repoDir(), "run.sh"), 0o755)
	body := jsonBody(t, map[string]any{"git_url": bare, "git_user": "bot", "git_token": "tok-sekret", "git_pr": true, "name": "renamed"})
	g.want(t, 404, "POST", "/api/projects/proj_x/git", body, "sB")
	g.want(t, 400, "POST", "/api/projects/proj_a/git", "{", "sB")
	if s := g.want(t, 400, "POST", "/api/projects/inbox/git", body, "sB"); !strings.Contains(s, "Inbox") {
		t.Errorf("the Inbox says %s", s)
	}
	p.slot <- struct{}{}
	if s := g.want(t, 409, "POST", "/api/projects/proj_a/git", body, "sB"); !strings.Contains(s, "a task is working") {
		t.Errorf("a busy project says %s", s)
	}
	<-p.slot
	g.want(t, 200, "POST", "/api/projects/proj_a/git", body, "sB")
	if tok, _ := c.decrypt(p.GitTokenEnc); tok != "tok-sekret\n" || p.GitUser != "bot" || !p.GitPR || p.GitPush || p.Name != "Shed" || p.GitBranch != defaultGitBranch {
		t.Errorf("connected as %+v", p)
	}
	if st, err := os.Stat(filepath.Join(p.repoDir(), "run.sh")); err != nil || unixModes() && st.Mode().Perm() != 0o755 {
		t.Errorf("the project's own file changed: %v", err)
	}
	if s := g.want(t, 409, "POST", "/api/projects/proj_a/git", body, "sB"); !strings.Contains(s, "already connected") {
		t.Errorf("a second time says %s", s)
	}
	if e := p.Events; len(e) == 0 || e[len(e)-1].Text != "Connected to a git repository" {
		t.Errorf("the notices are %+v", e)
	}
}

func TestCIFailuresFromEverywhere(t *testing.T) {
	var hdr atomic.Value
	code := 200
	long := strings.Repeat("noise\n", 900_000) + "the real error tok-sekret" // over 5 MB: the end is what counts
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr.Store(r.Header.Get("Authorization") + " " + r.Header.Get("User-Agent"))
		w.WriteHeader(code)
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			io.WriteString(w, `{"check_runs":[{"id":1,"name":"running","status":"in_progress","conclusion":"failure"},{"id":7,"name":"tests","status":"completed","conclusion":"timed_out","app":{"slug":"github-actions"}},
				{"id":8,"name":"bot","status":"completed","conclusion":"failure","app":{"slug":"other"},"output":{"title":"T","summary":"S","text":"X"}},{"id":9,"name":"skip","status":"completed","conclusion":"skipped"}]}`)
		case strings.HasSuffix(r.URL.Path, "/status"):
			io.WriteString(w, `{"statuses":[{"context":"ci/a","state":"error","description":"broke"},{"context":"ci/b","state":"pending"},{"context":"ci/c","state":"success"}]}`)
		case strings.HasSuffix(r.URL.Path, "/actions/jobs/7/logs"):
			io.WriteString(w, long)
		}
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_GITHUB_API", srv.URL+"/")
	res, err := ciChecks(context.Background(), "o/r", "tok-sekret", "abc")
	if err != nil || !res.Pending || res.None || len(res.Failed) != 3 {
		t.Fatalf("%v pending %v none %v failed %d", err, res.Pending, res.None, len(res.Failed))
	}
	if f := res.Failed[0]; f.Name != "tests" || !strings.HasSuffix(f.Text, "the real error ***") || len(f.Text) > ciLogTail {
		t.Errorf("the log of %s ends in %q", f.Name, f.Text[max(0, len(f.Text)-40):])
	}
	if res.Failed[1] != (ciFailure{Name: "bot", Text: "T\nS\nX"}) || res.Failed[2] != (ciFailure{Name: "ci/a", Text: "broke"}) {
		t.Errorf("the others are %+v", res.Failed[1:])
	}
	if h := hdr.Load(); h != "Bearer tok-sekret outpost/"+Version {
		t.Errorf("GitHub got %q", h)
	}
	for _, tc := range []struct {
		code int
		unr  bool
	}{{401, true}, {404, true}, {500, false}} {
		code = tc.code
		if _, err := ciChecks(context.Background(), "o/r", "t", "abc"); err == nil || errors.Is(err, errCIUnreadable) != tc.unr {
			t.Errorf("HTTP %d gave %v", tc.code, err)
		}
	}
	names, text := ciOutput([]ciFailure{{Name: "a", Text: strings.Repeat("x", 6000)}, {Name: "b", Text: "y" + strings.Repeat("z", 6000)}, {Name: "c", Text: "short"}})
	if names != "a, b, c" || !strings.HasPrefix(text, "…") || !strings.HasSuffix(text, "=== Failing check: c ===\nshort\n\n") || len(text) != 12000+len("…") || strings.Contains(text, "y") {
		t.Errorf("the output is %d bytes for %s", len(text), names)
	}
	for n, in := range map[int]string{0: "", 3: "abc", 5: "abcde"} {
		if got := string(tailOf(strings.NewReader("12"+in), n)); got != in {
			t.Errorf("the last %d bytes are %q", n, got)
		}
	}
	c := testController(t)
	enc, _ := c.encrypt(" tok \n")
	if r, tok, ok := c.ciCredentials(&Project{GitURL: "https://github.com/o/r", GitTokenEnc: enc}); r != "o/r" || tok != "tok" || !ok {
		t.Errorf("credentials %q %q %v", r, tok, ok)
	}
	for _, p := range []*Project{{GitURL: "https://github.com/o/r"}, {GitURL: "https://git.example.com/o/r", GitTokenEnc: enc}} {
		if _, _, ok := c.ciCredentials(p); ok {
			t.Errorf("%+v can be watched", p)
		}
	}
}

func TestPRReviewDraft(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.Owner, p.Planner, p.GitURL, p.Instructions = "uB", "node:n", "https://github.com/o/r.git", "Be kind."
	p.GitTokenEnc, _ = c.encrypt("tok-sekret")
	c.nodes["n"].LoadPrefs = &ModelLoad{Ctx: 32768}
	infoCode, diffCode, postCode, diff := 200, 200, 201, "diff --git a/x b/x\n+red\n"
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-sekret" {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.Method == "POST":
			w.WriteHeader(postCode)
		case r.Header.Get("Accept") == "application/vnd.github.v3.diff":
			w.WriteHeader(diffCode)
			io.WriteString(w, diff)
		default:
			w.WriteHeader(infoCode)
			io.WriteString(w, `{"title":"Paint","body":"Because","html_url":"https://github.com/o/r/pull/5","user":{"login":"ann"},"head":{"ref":"red"},"base":{"ref":"main"},"changed_files":2,"additions":1,"deletions":0}`)
		}
	}))
	defer gh.Close()
	t.Setenv("OUTPOST_GITHUB_API", gh.URL)
	var reply atomic.Value
	reply.Store("```markdown\nLooks fine.\n```")
	hold := func(InferenceSpec) string { return reply.Load().(string) }
	fakeInferHold.Store(&hold)
	defer fakeInferHold.Store(nil)
	const url = `{"url":"https://github.com/o/r/pull/5"}`
	ask := func(code int) string {
		t.Helper()
		return g.want(t, code, "POST", "/api/projects/proj_a/pr-review", url, "sB")
	}
	var out struct {
		Draft, Title, URL string
		Files             int
		Cut               bool
	}
	json.Unmarshal([]byte(ask(200)), &out)
	if out.Draft != "Looks fine." || out.Title != "Paint" || out.URL != "https://github.com/o/r/pull/5" || out.Files != 2 || out.Cut {
		t.Errorf("the draft is %+v", out)
	}
	user := g.asked()[0].Messages[1].Content
	for _, want := range []string{"Project rules:\nBe kind.\n", "Title: Paint\nAuthor: ann\nBranch: red into main\nSize: 2 files, +1 -0\n\nDescription:\nBecause\n\nDiff:\n" + diff + "=== END OF PULL REQUEST ===\n"} {
		if !strings.Contains(user, want) {
			t.Errorf("the model was not told %q:\n%s", want, user)
		}
	}
	diff = strings.Repeat("é", prDiffMax/2+10)
	json.Unmarshal([]byte(ask(200)), &out)
	if !out.Cut {
		t.Error("a cut diff must be said")
	}
	if u := g.asked()[0].Messages[1].Content; !strings.Contains(u, "(the diff was cut here") || strings.ContainsRune(u, '\uFFFD') {
		t.Error("the model was not told of the cut, or a letter was cut in half")
	}
	for _, tc := range []struct {
		set  func()
		want string
	}{
		{func() { diff = " \n" }, "no changes to review"},
		{func() { diffCode = 500 }, "for the diff"},
		{func() { infoCode = 404 }, "GitHub would not show that pull request"},
		{func() { infoCode = 500 }, "GitHub answered"},
		{func() { infoCode, diffCode, diff = 200, 200, "+x"; reply.Store("```\n```") }, "the model gave no text"},
	} {
		tc.set()
		if s := ask(400); !strings.Contains(s, tc.want) {
			t.Errorf("want %q, got %s", tc.want, s)
		}
	}
	prReviewBusy.Store("proj_a", true)
	ask(409)
	prReviewBusy.Delete("proj_a")
	g.want(t, 400, "POST", "/api/projects/proj_a/pr-review", "{", "sB")
	g.want(t, 400, "POST", "/api/projects/proj_a/pr-review", `{"url":"https://github.com/o/r/issues/5"}`, "sB")

	post := func(code int, body string) string {
		return g.want(t, code, "POST", "/api/projects/proj_a/pr-review/post", jsonBody(t, map[string]any{"url": "https://github.com/o/r/pull/5", "body": body}), "sB")
	}
	post(200, strings.Repeat("x", prCommentMax))
	post(400, strings.Repeat("x", prCommentMax+1))
	if !strings.Contains(auditText(c), "o/r#5") {
		t.Error("the audit log does not name the comment")
	}
	postCode = 403
	if s := post(502, "x"); !strings.Contains(s, "may not be allowed to comment") {
		t.Errorf("a refused comment says %s", s)
	}
	postCode = 500
	if s := post(502, "x"); strings.Contains(s, "may not be allowed") {
		t.Errorf("a GitHub fault says %s", s)
	}
	p.GitURL = ""
	g.want(t, 400, "POST", "/api/projects/proj_a/pr-review", url, "sB")
	for in, want := range map[string]string{"plain": "plain", "```go\nx\n```": "x", " ```\na\nb\n``` ": "a\nb", "```": "```", "```x": "```x"} {
		if got := cleanFence(in); got != want {
			t.Errorf("cleanFence(%q) = %q", in, got)
		}
	}
}

func TestTaskFilesBecomeAProject(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	tk := &Task{ID: "task_1", Owner: "uB", Status: "running", Prompt: "\n  " + strings.Repeat("é", 61) + "\nmore", dir: filepath.Join(c.dataDir, "tasks", "task_1")}
	c.tasks[tk.ID] = tk
	os.MkdirAll(tk.repoDir(), 0o755)
	const at = "/api/tasks/task_1/project"
	g.want(t, 404, "POST", at, "", "sC")
	g.want(t, 409, "POST", at, "", "sB")
	tk.Status = "done"
	if s := g.want(t, 400, "POST", at, "", "sB"); !strings.Contains(s, "no files yet") {
		t.Errorf("without files it says %s", s)
	}
	writeAt(t, filepath.Join(tk.repoDir(), "src", "a.txt"), "text")
	var out struct {
		ID, Name string
		Files    int
	}
	json.Unmarshal([]byte(g.want(t, 200, "POST", at, "", "sB")), &out)
	p := c.getProject(out.ID)
	if p == nil || out.Files != 1 || out.Name != strings.Repeat("é", 60)+"…" || p.Owner != "uB" || textAt(filepath.Join(c.projectsDir(), p.ID, "repo", "src", "a.txt")) != "text" {
		t.Errorf("the new project is %+v", out)
	}
	again := &Controller{dataDir: c.dataDir}
	again.loadProjects()
	if again.projects[out.ID] == nil {
		t.Error("the project is gone after a restart")
	}
	tk.Prompt = " "
	json.Unmarshal([]byte(g.want(t, 200, "POST", at, "", "sB")), &out)
	if out.Name != "From a task" {
		t.Errorf("a task without words gives %q", out.Name)
	}
	n := len(c.projects)
	repair := breakDisk(t, c)
	writeAt(t, filepath.Join(c.dataDir, "projects"), "in the way")
	if w := g.call("POST", at, "", "sB"); w.Code == 200 || len(c.projects) != n {
		t.Errorf("a failed copy: HTTP %d, %d projects", w.Code, len(c.projects))
	}
	os.RemoveAll(c.dataDir)
	repair()
}

// waitTaskPlanned waits until a task's planning has ended, whatever came of it.
func waitTaskPlanned(t *testing.T, tk *Task) {
	t.Helper()
	for i := 0; i < 1000; i++ {
		tk.mu.Lock()
		st := tk.Status
		tk.mu.Unlock()
		if st != "planning" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("still planning")
}
