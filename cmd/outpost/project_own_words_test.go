package main

import (
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const twoTasks = "Two separate tasks please: 1. mean() in stats.py must raise ValueError with the text \"no values\" for an empty list, with a test. 2. Add mode(xs) to stats.py, the most common value, and the smallest one when several are equally common, with a test."

func TestPlainOrder(t *testing.T) {
	for s, want := range map[string]bool{
		"Delete old_notes.txt, I don't need it any more.":                  true,
		"Add mode(xs) to stats.py, with a test.":                           true,
		"Can you add mode(xs) to stats.py?":                                true,
		"Fix it.":                                                          false,
		"Add that too.":                                                    false,
		"Tell the thread to add a test":                                    false,
		"Add a test. How is the parser doing?":                             false,
		"Every morning at 7, update the changelog":                         false,
		"Add saving. Before you start, ask me whether I want JSON or CSV.": false,
		"What is done, and did all tests pass?":                            false,
		"Go ahead":                                                         false,
		"The README must not be changed.":                                  false,
		"Never mind the parser: delete nothing.":                           false,
		"I think the parser should be faster.":                             false,
		"":                                                                 false,
	} {
		if got := plainOrder(s, orderVerbRe); got != want {
			t.Errorf("%q: %v", s, got)
		}
	}
}

func TestTasksApart(t *testing.T) {
	one := "In stats.py make mean() raise ValueError for an empty list, and add mode(xs), the most common value. Test both."
	got, note := tasksApart(twoTasks, []string{one})
	if len(got) != 2 || !strings.HasPrefix(got[0], "mean() in stats.py must") || !strings.HasPrefix(got[1], "Add mode(xs)") || strings.Contains(got[0], "2.") || note == "" {
		t.Fatalf("%q %q", got, note)
	}
	if got, _ := tasksApart(twoTasks, []string{"Plan only\n" + one}); len(got) != 2 || !strings.HasPrefix(got[1], "Plan only\n") {
		t.Errorf("plan only: %q", got)
	}
	for name, x := range map[string][2]string{
		"not asked for apart":      {strings.Replace(twoTasks, "Two separate tasks please", "Please", 1), one},
		"one task, they say":       {strings.Replace(twoTasks, "Two separate tasks please", "Not two tasks, one", 1), one},
		"only the first for now":   {twoTasks, "mean() raises ValueError for an empty list"},
		"a point leans on another": {"Two separate tasks: 1. Add mode(xs) to stats.py. 2. Document it.", "Add mode(xs) to stats.py and document it"},
		"no numbers":               {"Two separate tasks: add mode and fix mean", one},
	} {
		if got, note := tasksApart(x[0], []string{x[1]}); len(got) != 1 || note != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
	if p, _ := numberedParts("Print `mean 1 2 3`. Use version 2. It works"); p != nil {
		t.Errorf("%q", p)
	}
}

// The newer plan of a thread replaces the older one that still waits.
func TestNewerPlanReplacesTheOlder(t *testing.T) {
	c, p, _, ths, _ := projectWithThreads(t, "Command line", "Other")
	plan := func(id, title, chat string, age time.Duration) *Task {
		tk := gapTask(t, c, p, id, "", "awaiting_approval")
		tk.Title, tk.ChatID, tk.FromChat, tk.Round, tk.Created = title, chat, true, 1, time.Now().Add(-age)
		return tk
	}
	status := func(tk *Task) string { tk.mu.Lock(); defer tk.mu.Unlock(); return tk.Status }
	old := plan("k_old", "Command line for stats.py", ths[0].ID, time.Hour)
	named := plan("k_named", "Something else", ths[0].ID, time.Hour)
	other := plan("k_other", "Add colors to the parser", ths[0].ID, time.Hour)
	elsewhere := plan("k_else", "Command line for stats.py", ths[1].ID, time.Hour)
	approved := plan("k_ok", "Command line for stats.py", ths[0].ID, time.Hour)
	now := time.Now()
	approved.Approved = &now
	byHand := plan("k_hand", "Command line for stats.py", ths[0].ID, time.Hour)
	byHand.FromChat = false
	talked := plan("k_talk", "Command line for stats.py", ths[0].ID, time.Hour)
	talked.Messages = append(talked.Messages, TaskMessage{Kind: "plan", Role: "assistant"}, TaskMessage{Role: "user", Text: "Use argparse"})
	needs := plan("k_needs", "Save results", ths[0].ID, time.Hour)
	next := plan("k_new", "Command line for stats.py with saved results", ths[0].ID, 0)
	next.Prompt = "Add a command line. This replaces the earlier waiting plan (" + named.ID + ").\nBuild on the plan of " + needs.ID + "."
	c.stopReplacedPlans(next)
	for tk, want := range map[*Task]string{old: "cancelled", named: "cancelled", byHand: "awaiting_approval", talked: "awaiting_approval", needs: "awaiting_approval", other: "awaiting_approval", elsewhere: "awaiting_approval", approved: "awaiting_approval", next: "awaiting_approval"} {
		if got := status(tk); got != want {
			t.Errorf("%s: %s, want %s", tk.ID, got, want)
		}
	}
	c.stopReplacedPlans(old) // an older plan never replaces a newer one
	if status(next) != "awaiting_approval" {
		t.Error("the newer plan was stopped")
	}
}

// Work whose every part was started needs no model when a part is done.
func TestAllPartsStarted(t *testing.T) {
	user := func(s string) ChatMsg {
		return ChatMsg{ID: "u", Role: "user", Text: s, At: time.Now().Add(-time.Minute)}
	}
	started := func(s string, n int) ChatMsg {
		return ChatMsg{ID: "a", Role: "assistant", Text: s, Threads: make([]string, n), At: time.Now()}
	}
	report := ChatMsg{ID: "r", Role: "user", Auto: "1 thread", Text: "A thread answered.", At: time.Now()}
	for name, x := range map[string]struct {
		msgs []ChatMsg
		done bool
	}{
		"both started":         {[]ChatMsg{user(twoTasks), started("I started two tasks, which run one after the other.", 2)}, true},
		"after another report": {[]ChatMsg{user(twoTasks), started("I started two tasks.", 2), report, {ID: "b", Role: "assistant", Text: "mean() raises ValueError. The tests passed."}}, true},
		"first and second":     {[]ChatMsg{user("Two things. First, add a function median(xs) to stats.py. Second, and separately: compare README.md with the code."), started("I've started both.", 2)}, true},
		"what stays wrong": {[]ChatMsg{user(twoTasks), started("I started two tasks, which run one after the other.\n\nAfter the first task, README.md:4 will still be wrong. I've left the README unchanged.", 2), report,
			{ID: "b", Role: "assistant", Text: "mean() raises ValueError. The README also needs a line once mode lands."}}, true},
		"only one started":     {[]ChatMsg{user(twoTasks), started("I started the first.", 1)}, false},
		"a part has a step":    {[]ChatMsg{user("1. Add mode to stats.py, then document it. 2. Fix the parser"), started("I started two tasks.", 2)}, false},
		"a step before them":   {[]ChatMsg{user("Once these are in, bump the version to 1.2: 1. Add mode(xs). 2. Make mean() raise ValueError."), started("I started two tasks.", 2)}, false},
		"work before them":     {[]ChatMsg{user("Bump the version to 1.2. 1. Add mode(xs). 2. Make mean() raise ValueError."), started("I started two tasks.", 2)}, false},
		"a step before first":  {[]ChatMsg{user("When both are finished, merge the branches. First, add mode(xs). Second, fix mean()."), started("I started two tasks.", 2)}, false},
		"the chat plans more":  {[]ChatMsg{user(twoTasks), started("I started two tasks. Once both are done I'll update the README.", 2)}, false},
		"a report started one": {[]ChatMsg{user(twoTasks), started("I started two tasks.", 2), report, started("I started the README.", 1)}, false},
	} {
		if got := askedForNoMore(x.msgs, time.Now()) && onlyReported(x.msgs); got != x.done {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestTaskRequestFields(t *testing.T) {
	read := func(body string) (createReq, error) {
		req, _, err := readCreateRequest(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/tasks", strings.NewReader(body)))
		return req, err
	}
	if r, err := read(`{"prompt":"x","project_id":"proj_1"}`); err != nil || r.Project != "proj_1" {
		t.Errorf("%+v %v", r, err)
	}
	for body, want := range map[string]string{`{"prompt":"x","projct":"p"}`: `"projct"`, `{"prompt":"x","cap_usd":"2"}`: `"cap_usd"`, `{"prompt":"x","project":"a","project_id":"b"}`: "two projects", `{`: "write what"} {
		if _, err := read(body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", body, err)
		}
	}
	for _, in := range []string{`"--a 1"`, `["--a","1"]`} {
		var a argList
		if err := a.UnmarshalJSON([]byte(in)); err != nil || !slices.Equal(a, argList{"--a", "1"}) {
			t.Error(fmt.Sprint(in, a, err))
		}
	}
}
