package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func onceCall(h http.HandlerFunc, path, id string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader("{}"))
	if id != "" {
		r.Header.Set(onceHeader, id)
	}
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

// The same message sent again, side by side or later, is done once and gets the first answer.
func TestOnceDoesAMessageOnce(t *testing.T) {
	c := &Controller{}
	var n atomic.Int32
	h := c.once(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		writeJSON(w, 200, map[string]int32{"n": n.Add(1)})
	})
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := onceCall(h, "/a", "k1"); w.Code != 200 || !strings.Contains(w.Body.String(), `"n":1`) || w.Header().Get("Content-Type") == "" {
				t.Errorf("got %d %s", w.Code, w.Body)
			}
		}()
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Fatalf("done %d times", n.Load())
	}
	onceCall(h, "/a", "k2") // another message
	onceCall(h, "/b", "k1") // another chat
	onceCall(h, "/a", "")   // no id: as before
	onceCall(h, "/a", "")
	if n.Load() != 5 {
		t.Fatalf("done %d times, want 5", n.Load())
	}
	if w := onceCall(h, "/a", strings.Repeat("x", onceKeyLen+1)); w.Code != 400 {
		t.Fatalf("a huge id: %d", w.Code)
	}
}

// A refused message can be sent again, a crash in the handler leaves nobody waiting, and people do not share ids.
func TestOnceForgetsFailures(t *testing.T) {
	c := &Controller{}
	n, code := 0, 409
	h := c.once(func(w http.ResponseWriter, r *http.Request) {
		n++
		if code == 0 {
			panic("boom")
		}
		writeJSON(w, code, map[string]int{"n": n})
	})
	onceCall(h, "/a", "k")
	code = 0
	func() {
		defer func() { _ = recover() }()
		onceCall(h, "/a", "k")
	}()
	code = 200
	if w := onceCall(h, "/a", "k"); w.Code != 200 || n != 3 {
		t.Fatalf("%d after %d calls", w.Code, n)
	}
	r := httptest.NewRequest("POST", "/a", nil)
	r.Header.Set(onceHeader, "k")
	c.withUser(r, &User{ID: "u_other"})
	h(httptest.NewRecorder(), r)
	if n != 4 {
		t.Fatal("another person's message with the same id was not done")
	}
}

func TestOnceStoreStaysSmall(t *testing.T) {
	s := &onceStore{}
	now := time.Now()
	for i := range onceMax + 50 {
		e, _ := s.claim(fmt.Sprint(i), now)
		s.finish(fmt.Sprint(i), e, &onceRecorder{ResponseWriter: httptest.NewRecorder(), code: 200})
	}
	if len(s.m) > onceMax+1 || len(s.order) > 4*onceMax+1 {
		t.Fatalf("%d ids kept", len(s.m))
	}
	s.claim("late", now.Add(onceKeep+time.Minute))
	if len(s.m) != 1 || len(s.order) != 1 {
		t.Fatalf("%d old ids kept", len(s.m))
	}
}

func tabsTask(t *testing.T, c *Controller, status string) *Task {
	t.Helper()
	tk := &Task{ID: "t1", dir: t.TempDir(), Status: status, Round: 1, Planner: "node:none", Plan: &Plan{Title: "P", Subtasks: []PlanSubtask{{ID: "s1", Title: "a", Instructions: "b", Files: []string{"a.txt"}}}},
		Messages: []TaskMessage{{ID: "m1", Role: "user", Kind: "text", Text: "x", Round: 1}, {ID: "m2", Role: "assistant", Kind: "plan", Plan: &Plan{Title: "old"}, Superseded: true, Round: 1}, {ID: "m3", Role: "assistant", Kind: "plan", Plan: &Plan{Title: "P"}, Round: 1}}}
	c.mu.Lock() // a task started earlier in a test may be reading the tasks
	c.tasks[tk.ID] = tk
	c.mu.Unlock()
	return tk
}

func tabsPost(h http.HandlerFunc, id, body string) (int, map[string]any) {
	r := httptest.NewRequest("POST", "/x", strings.NewReader(body))
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	h(w, r)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestApproveOnlyThePlanOnTheScreen(t *testing.T) {
	c := testController(t)
	tk := tabsTask(t, c, "awaiting_approval")
	if code, out := tabsPost(c.handleApproveTask, "t1", `{"seen":"m2"}`); code != 409 || out["error"] != msgPlanChanged || tk.statusNow() != "awaiting_approval" {
		t.Fatalf("an old plan was approved: %d %v", code, out)
	}
	if code, _ := tabsPost(c.handleEditPlan, "t1", `{"seen":"m2","plan":{"title":"N","subtasks":[{"id":"s1","title":"a","instructions":"b","files":["a.txt"]}]}}`); code != 409 || tk.Plan.Title != "P" {
		t.Fatalf("an edit of an old plan replaced the new one: %d", code)
	}
	if tk.staleCard("plan", "m3") || tk.staleCard("plan", "") || !tk.staleCard("questions", "m3") {
		t.Fatal("staleCard")
	}
}

// Two people act on a finished task in the same moment: one follow-up starts, the other is a note to its planner.
func TestTaskActionsOneAtATime(t *testing.T) {
	c := testController(t)
	tk := tabsTask(t, c, "done")
	h := c.taskAct(func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 100)
		n, _ := r.Body.Read(b) // still readable
		tk.mu.Lock()
		st := tk.Status
		tk.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		if st != "done" || n == 0 {
			writeJSON(w, 409, nil)
			return
		}
		tk.mu.Lock()
		tk.Status = "planning"
		tk.mu.Unlock()
		writeJSON(w, 200, nil)
	})
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, _ := tabsPost(h, "t1", `{"a":1}`); code == 200 {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("%d actions saw the task as finished", ok.Load())
	}
	if code, _ := tabsPost(c.taskAct(c.handleCancelTask), "gone", ``); code != 404 {
		t.Fatalf("no such task: %d", code)
	}
}

// The planner finishes between reading the status and adding the note: the note goes where the task is now.
func TestMessageFollowsTheTask(t *testing.T) {
	c := testController(t)
	tk := tabsTask(t, c, "awaiting_answers")
	if now, ok := c.takeTaskMessage(tk, "planning", "note", nil); ok || now != "awaiting_answers" || len(tk.Queued) != 0 {
		t.Fatalf("queued for a planner that has finished: %q %v", now, ok)
	}
	if now, ok := c.takeTaskMessage(tk, "running", "note", nil); ok || now != "awaiting_answers" || len(tk.Steering) != 0 {
		t.Fatalf("steering a run that has ended: %q %v", now, ok)
	}
	if now, _ := c.takeTaskMessage(tk, "odd", "note", nil); now != "" {
		t.Fatalf("%q", now)
	}
}

func TestTextChangedElsewhereIsNotOverwritten(t *testing.T) {
	c := testController(t)
	c.chats = map[string]*Chat{"chat_1": {ID: "chat_1", Instructions: "new"}}
	code, out := tabsPost(c.handleChatInstructions, "chat_1", `{"instructions":"mine","was":"old"}`)
	if code != 409 || out["text_changed"] != true || out["now"] != "new" || c.chats["chat_1"].Instructions != "new" {
		t.Fatalf("%d %v", code, out)
	}
	if code, _ = tabsPost(c.handleChatInstructions, "chat_1", `{"instructions":"mine","was":"new"}`); code != 200 || c.chats["chat_1"].Instructions != "mine" {
		t.Fatalf("%d", code)
	}
	if code, _ = tabsPost(c.handleChatInstructions, "chat_1", `{"instructions":"api"}`); code != 200 {
		t.Fatalf("without was: %d", code)
	}

	p := &Project{ID: "p1", Name: "P", Instructions: "new", dir: t.TempDir()}
	c.projects["p1"] = p
	if code, out = tabsPost(c.handleUpdateProject, "p1", `{"instructions":"mine","was_instructions":"old","fix_rounds":4}`); code != 409 || out["now"] != "new" || p.FixRounds == 4 {
		t.Fatalf("%d %v", code, out)
	}
	if code, _ = tabsPost(c.handleUpdateProject, "p1", `{"instructions":"mine","was_instructions":"new"}`); code != 200 || p.Instructions != "mine" {
		t.Fatalf("%d", code)
	}
}

func TestSecondAnswerToAPromptIsRefused(t *testing.T) {
	c := testController(t)
	c.chats = map[string]*Chat{"chat_1": {ID: "chat_1"}}
	c.chatSw.prompts = map[string]openCard{"chat_1": {"card1", make(chan string, 1)}}
	if code, _ := tabsPost(c.handleChatPrompt, "chat_1", `{"action":"go","id":"card1"}`); code != 200 {
		t.Fatal(code)
	}
	if code, _ := tabsPost(c.handleChatPrompt, "chat_1", `{"action":"cancel"}`); code != 409 {
		t.Fatalf("the second answer was taken: %d", code)
	}
}
