package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Which files a sentence of the owner's is about. "!" in front: what the plan does is deleting it; "+": it is new.
func TestOwnerLimits(t *testing.T) {
	for _, x := range []struct {
		said string
		hit  string
		miss string
	}{
		{"Don't change the README.", "README.md !README.md", "stats.py"},
		{"Please add median. Do not touch README.md or stats.py", "README.md stats.py", "main.py"},
		{"don’t edit README.md, just check it against stats.py", "README.md", "stats.py"},
		{"Don't change README.md and fix stats.py", "README.md", "stats.py"},
		{"Add a test without changing stats.py", "stats.py", "test_stats.py"},
		{"Leave the README as it is", "README.md docs/README.md", "stats.py"},
		{"leave stats.py alone, please", "stats.py", "README.md"},
		{"Keep config.json unchanged and fix stats.py", "config.json", "stats.py"},
		{"README.md must stay as it is", "README.md", "stats.py"},
		{"The README should not be changed", "README.md", "stats.py"},
		{"stats.py is off limits", "stats.py", "README.md"},
		{"No changes to stats.py please", "stats.py", "README.md"},
		{"Never change anything in the docs folder", "docs/a.md", "README.md"},
		{"Don't touch src/", "src/a.py", "README.md"},
		{"Don't change the tests", "tests/x.py test_stats.py", "stats.py"},
		{"Don't write to data/out.txt", "data/out.txt", "README.md"},
		{"Don't make any changes to the README", "README.md", "stats.py"},
		{"Don't delete old_notes.txt yet", "!old_notes.txt", "old_notes.txt !README.md"},
		{"Don't delete or change old_notes.txt", "!old_notes.txt old_notes.txt", ""},
		{"Don't add a README", "+README.md", "README.md"},
		// about a part of the file, or not about a file
		{"Don't change the function names in stats.py", "", "stats.py"},
		{"Don't change the README title", "", "README.md"},
		{"Don't change the README's title", "", "README.md"},
		{"Don't change the behaviour of stats.py", "", "stats.py"},
		{"Don't change anything except the README", "", "README.md"},
		{"Don't forget to update the README", "", "README.md"},
		{"The README is not updated", "", "README.md"},
		{"Change the README", "", "README.md"},
		{"> Don't change the README", "", "README.md"},
		{"```\n# don't change README.md\n```", "", "README.md"},
	} {
		op := func(s string) fileOp {
			switch s[0] {
			case '!':
				return fileOp{s[1:], limitDelete}
			case '+':
				return fileOp{s[1:], limitCreate}
			}
			return fileOp{s, limitChange}
		}
		on := func(o fileOp) bool {
			return slices.ContainsFunc(ownerLimits(x.said, true), func(l ownerLimit) bool { return l.covers(o) })
		}
		for _, f := range strings.Fields(x.hit) {
			if !on(op(f)) {
				t.Errorf("%q does not protect %s", x.said, f)
			}
		}
		for _, f := range strings.Fields(x.miss) {
			if on(op(f)) {
				t.Errorf("%q protects %s", x.said, f)
			}
		}
	}
}

// Only the owner's own later order takes a limit back.
func TestOwnerLimitIsTakenBack(t *testing.T) {
	for later, stands := range map[string]bool{
		"Now update the README too":                                     false,
		"Can you fix the README now?":                                   false,
		"Check every claim in the README":                               true,
		"Did you update the README?":                                    true,
		"I still would not update the README":                           true,
		"Now update stats.py":                                           true,
		"Add an example to the README":                                  false,
		"Fix stats.py and the README":                                   false,
		"Fix stats.py and keep the README.":                             true,
		"Please create notes.md; README stays.":                         true,
		"Restore the README from git, and this time fix only stats.py.": true,
		"Update stats.py so it matches what the README says.":           true,
		"Thanks. Add a median function":                                 true,
		"Remove README.md":                                              true, // that is about deleting it
		"Update it.\n> the README says otherwise":                       true,
	} {
		told := ownerSays{all: []ownerLine{newOwnerLine("1", "Fix mean. Don't change the README.", true, time.Time{}), newOwnerLine("2", later, true, time.Time{})}}
		if got := told.limitOn(fileOp{"README.md", limitChange}) != nil; got != stands {
			t.Errorf("%q: stands %v", later, got)
		}
		told.all[1].typed = false
		if told.limitOn(fileOp{"README.md", limitChange}) == nil {
			t.Errorf("%q: a program took it back", later)
		}
	}
}

// wordsRig is a project chat with a thread whose task is planned by a stub: each call takes the next plan.
func wordsRig(t *testing.T, msgs []ChatMsg, plans ...string) (*Controller, *Task, *[]string) {
	t.Helper()
	r := newBonRig(t, map[string]string{"n1": "big-32b"})
	c, tk := r.c, r.task
	c.settings = Settings{}
	for f, s := range map[string]string{"README.md": "# Stats\n", "stats.py": "def mean(): pass\n", "old_notes.txt": "Nothing here is needed any more\n"} {
		writeAt(t, filepath.Join(tk.repoDir(), f), s)
	}
	now := time.Now().Add(-time.Hour)
	for i := range msgs {
		if msgs[i].ID == "" {
			msgs[i].ID = newID("m")
		}
		msgs[i].At = now.Add(time.Duration(i) * time.Minute)
	}
	main := &Chat{ID: "chat_main", ProjectID: "p", Messages: msgs, dir: t.TempDir()}
	first := ChatMsg{ID: "f", Role: "user", From: threadFrom, At: now.Add(30 * time.Minute)}
	first.handOver(forwarded(msgs), "Fix mean() in stats.py.", false)
	th := &Chat{ID: "chat_th", ProjectID: "p", ParentID: "chat_main", Messages: []ChatMsg{first}, dir: t.TempDir()}
	c.chats = map[string]*Chat{main.ID: main, th.ID: th}
	tk.Planner, tk.Status, tk.Round, tk.Plan, tk.FromChat, tk.ChatID, tk.Seeded = "node:n1", "planning", 1, nil, true, th.ID, true
	tk.Created, tk.Subtasks = now.Add(31*time.Minute), nil
	tk.Messages = []TaskMessage{{ID: "m1", Round: 1, Role: "user", Kind: "text", Text: "Fix mean() in stats.py.", LimitURLs: true}}
	c.tasks = map[string]*Task{tk.ID: tk}
	prompts := &[]string{}
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if !strings.HasPrefix(spec.Messages[0].Content, plannerSystem[:60]) {
			return &InferenceOutput{Text: "```python\ndef mean():\n    return 4\n```"}, nil
		}
		*prompts = append(*prompts, spec.Messages[len(spec.Messages)-1].Content)
		return &InferenceOutput{Text: plans[min(len(*prompts), len(plans))-1]}, nil
	}
	c.startTask(tk, c.planTask)
	untilTrue(t, func() bool {
		tk.mu.Lock()
		defer tk.mu.Unlock()
		return tk.Approved != nil || tk.Status == "awaiting_approval"
	})
	t.Cleanup(func() { stopTaskAndWait(tk) })
	return c, tk, prompts
}

func untilTrue(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(testPatience); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it never happened")
		}
	}
}

func fixPlan(files, more string) string {
	return `{"title":"Fix","summary":"s","language":"python",` + more + `"subtasks":[{"id":"t1","title":"fix","files":[` + files + `],"instructions":"fix mean","difficulty":"easy"}]}`
}

func started(tk *Task) bool {
	tk.mu.Lock()
	defer tk.mu.Unlock()
	return tk.Approved != nil
}

func typedMsg(s string) ChatMsg { return ChatMsg{Role: "user", Text: s, ByHand: true} }

const dontReadme = "Fix mean() in stats.py. Don't change the README."

// The owner's sentence that the chat's model left out reaches the planner, and a plan that goes against it is asked for again.
func TestPlannerSeesTheOwnersWords(t *testing.T) {
	_, tk, prompts := wordsRig(t, []ChatMsg{typedMsg(dontReadme)}, fixPlan(`"stats.py","README.md"`, ""), fixPlan(`"stats.py"`, ""))
	if len(*prompts) != 2 {
		t.Fatalf("%d planner calls", len(*prompts))
	}
	if p := (*prompts)[0]; !strings.Contains(p, "The owner wrote:\n"+dontReadme) || !strings.Contains(p, "Limits the owner set, word for word") {
		t.Errorf("the planner did not get the words:\n%s", p)
	}
	if p := (*prompts)[1]; !strings.Contains(p, "changes README.md, but the owner wrote") {
		t.Errorf("the planner was not told what is wrong:\n%s", p)
	}
	if !started(tk) {
		t.Error("the better plan waits")
	}
}

func TestPlanAgainstTheOwnersWordsWaits(t *testing.T) {
	readme, del := fixPlan(`"stats.py","README.md"`, ""), fixPlan(`"stats.py"`, `"delete":["old_notes.txt"],`)
	picked, outside, token := typedMsg(dontReadme), typedMsg(dontReadme), typedMsg(dontReadme)
	picked.Picked, picked.ByHand, outside.Outside, token.ByHand = true, false, true, false
	answer := ChatMsg{Role: "assistant", Text: "Done."}
	for name, x := range map[string]struct {
		msgs  []ChatMsg
		plan  string
		says  string // "" when the plan starts by itself
		calls int
	}{
		"named":             {[]ChatMsg{typedMsg(dontReadme)}, readme, `changes README.md, but you wrote "Don't change the README."`, 2},
		"said earlier":      {[]ChatMsg{typedMsg("Look around. Don't change the README."), answer, typedMsg("Fix mean")}, readme, "changes README.md", 2},
		"taken back":        {[]ChatMsg{typedMsg("Don't change the README."), answer, typedMsg("Fix mean and update the README")}, readme, "", 1},
		"by a program":      {[]ChatMsg{token}, readme, "the message it was started with says", 2},
		"a clicked choice":  {[]ChatMsg{typedMsg("Fix mean"), {Role: "assistant", Text: "Which?"}, picked}, readme, "", 1},
		"outside text":      {[]ChatMsg{typedMsg("Fix mean"), answer, outside}, readme, "", 1},
		"unasked delete":    {[]ChatMsg{typedMsg("Fix mean")}, del, "deletes old_notes.txt, which you did not ask for by name", 2},
		"delete, not named": {[]ChatMsg{typedMsg("Fix mean and clean up what is not needed")}, del, "deletes old_notes.txt, which you did not ask for by name", 1},
		"asked delete":      {[]ChatMsg{typedMsg("Fix mean and delete the old notes")}, del, "it deletes old_notes.txt", 1},
		"program names it":  {[]ChatMsg{{Role: "user", Text: "Fix mean and delete old_notes.txt"}}, del, "deletes old_notes.txt, which a program with your access asked for, not a message typed in the web UI", 1},
		"named with a not":  {[]ChatMsg{typedMsg("Fix mean. Delete old_notes.txt, we don't need it.")}, del, "it deletes old_notes.txt", 1},
		"not yet":           {[]ChatMsg{typedMsg("Fix mean. Don't delete old_notes.txt yet.")}, del, `deletes or moves old_notes.txt, but you wrote`, 2},
	} {
		_, tk, prompts := wordsRig(t, x.msgs, x.plan)
		if started(tk) != (x.says == "") || x.says != "" && !msgsContain(tk, x.says) {
			t.Errorf("%s: started %v, messages %+v", name, started(tk), tk.Messages[1:])
		}
		if len(*prompts) != x.calls {
			t.Errorf("%s: %d planner calls", name, len(*prompts))
		}
		stopTaskAndWait(tk)
	}
}

// A thread that got only a part of the message is told so beside the owner's words, or a small model plans the rest too.
func TestPlannerIsToldItHasOnlyAPart(t *testing.T) {
	const words = "Two tasks: fix mean() in stats.py, and add mode(). Don't change the README."
	for _, part := range []bool{true, false} {
		now := time.Now()
		first := ChatMsg{ID: "f", Role: "user", From: threadFrom, At: now}
		first.handOver([]FwdMsg{{ID: "u", Text: words, At: now, Own: true, Typed: true}}, "Fix mean() in stats.py.", part)
		main := &Chat{ID: "chat_main", Messages: []ChatMsg{{ID: "u", Role: "user", Text: words, ByHand: true, At: now}}}
		th := &Chat{ID: "chat_th", ParentID: main.ID, Messages: []ChatMsg{first}}
		c := &Controller{chats: map[string]*Chat{main.ID: main, th.ID: th}}
		got := c.ownerSaysIn(th.ID, now.Add(time.Second), now.Add(time.Second)).plannerText(t.TempDir(), "Fix mean() in stats.py.", 30000)
		if strings.Contains(got, fwdPartNote) != part || !strings.Contains(got, words) || !strings.Contains(got, "Limits the owner set") {
			t.Errorf("part %v:\n%s", part, got)
		}
	}
}

// The first plan is kept when the planner has no better one.
func TestPlanAgainstTheOwnersWordsIsKept(t *testing.T) {
	_, tk, _ := wordsRig(t, []ChatMsg{typedMsg(dontReadme)}, fixPlan(`"stats.py","README.md"`, ""), "no idea")
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if tk.Approved != nil || tk.Plan == nil || tk.Plan.Fallback || len(tk.Plan.Subtasks[0].Files) != 2 {
		t.Fatalf("plan %+v", tk.Plan)
	}
}

// The words do not become the task's own request: they allow no rewrite and no link, and are not saved with the task.
func TestOwnersWordsGiveNoLeave(t *testing.T) {
	c, tk, _ := wordsRig(t, []ChatMsg{typedMsg("Rewrite stats.py from scratch, see https://example.com/spec")}, fixPlan(`"stats.py"`, `"rewrite":["stats.py"],`))
	tk.mu.Lock()
	own, rewrite := tk.ownWordsLocked(), tk.Plan.Rewrite
	tk.saveLocked()
	tk.mu.Unlock()
	if own != "" || len(rewrite) != 0 || len(c.roundURLs(tk)) != 0 {
		t.Errorf("own %q, rewrite %v, links %v", own, rewrite, c.roundURLs(tk))
	}
	if b, _ := os.ReadFile(filepath.Join(tk.dir, "task.json")); len(b) == 0 || strings.Contains(string(b), "example.com") {
		t.Errorf("saved with the task (%d bytes)", len(b))
	}
}

// What was changed all the same is said to the owner, by Outpost and not only by a model.
func TestReportSaysAProtectedFileWasChanged(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "Check claims")
	main.mu.Lock()
	main.Messages = append(main.Messages, ChatMsg{ID: "o", Role: "user", Text: "Check the README's claims. Don't change the README.", ByHand: true, At: time.Now()})
	main.mu.Unlock()
	tk := gapTask(t, c, p, "k1", "", "done")
	end := time.Now().Add(time.Second)
	tk.ChatID, tk.Touched, tk.Ended, tk.TestStatus = ths[0].ID, []string{"README.md", "stats.py"}, &end, "passed"
	post := c.statusPostFor(main.ID, []threadReport{{id: ths[0].ID, title: "Check claims", text: "All claims match the code.", worked: true}})
	if si := post.Items[0]; !strings.Contains(si.Check, `README.md was changed, although the owner had said "Don't change the README."`) {
		t.Errorf("status: %+v", si)
	}
	if n := post.modelNote(); !strings.Contains(n, "README.md, stats.py") {
		t.Errorf("note: %s", n)
	}
	main.mu.Lock()
	main.Messages[len(main.Messages)-1].At = end.Add(time.Minute) // said after it was done
	main.mu.Unlock()
	if s := c.changedAgainst(tk); s != "" {
		t.Errorf("blamed for a later word: %s", s)
	}
}

func TestBlocksWrittenAsToolCalls(t *testing.T) {
	for text, want := range map[string]string{
		"On it.\n<tool_call> <function=start task]\nFix mean\n[/start task]\n</tool_call>":                                                         "Fix mean",
		"<tool_call>\n<function=start_task>\n<parameter=request>\nFix mean\n</parameter>\n</function>\n</tool_call>":                               "Fix mean",
		"<tool_call>\n<function=start_task>\n<parameter=title>\nMean\n</parameter>\n<parameter=request>\nFix mean\n</parameter>\n</function>\nBye": "Title: Mean\n\n\nFix mean",
		"[start task]\nFix mean\n</parameter>\n[/start task]":                                                                                      "Fix mean",
		"[start task]\nFix mean</parameter>\n</function>\n[/start task]":                                                                           "Fix mean",
		"[start task]\nFix mean\n[/start task]\n</tool_call>":                                                                                      "Fix mean",
	} {
		rest, asks := splitTaskBlocks(plainBlockTags(text))
		if len(asks) != 1 || strings.Join(strings.Fields(asks[0]), " ") != strings.Join(strings.Fields(want), " ") || strings.ContainsAny(rest, "<[") {
			t.Errorf("%q: %q, left %q", text, asks, rest)
		}
	}
	two := "<function=start_task>\nA\n</function>\n<function=start_task>\nB\n</function>"
	if _, asks := splitTaskBlocks(plainBlockTags(two)); !slices.Equal(asks, []string{"A", "B"}) {
		t.Errorf("two: %q", asks)
	}
	if !unreadBlock(plainBlockTags("<tool_call> <function=begin_work>\nFix mean")) || unreadBlock("A `<tool_call>` is a tag.") {
		t.Error("unread tool call")
	}
	plain := "Use a <tool_call> tag, then </parameter>.\n\nAnd List<function> too."
	if got := plainBlockTags(plain); got != plain {
		t.Errorf("changed: %q", got)
	}
}

// The second block of a request for two things only said that the first had started, and both were done twice.
func TestBlockThatOnlyReportsAStart(t *testing.T) {
	const real = "Add median() to stats.py and fix the README."
	for text, dropped := range map[string]bool{
		"First task is already started. I've started one task that covers both changes.":                      true,
		"First task is already started. I've started one task that covers both changes, and you see it soon.": true,
		"add median() to stats.py, and fix the README":                                                        true,
		"Fix the README.": false,
		"The background task is not running: fix it.":                                               false,
		"It is already running in production but crashes on empty input, so make parse() return []": false,
		"The work is already in progress on branch feature-x: finish the parser in parse.py":        false,
		"The server is already running on 8080. Move it to 9090.":                                   false,
		"Add a log line that says: I started a task. Then run tests":                                false,
	} {
		out, _ := dropSaidStarts([]string{real, text})
		if (len(out) == 1) != dropped || out[0] != real {
			t.Errorf("%q: %q", text, out)
		}
	}
	if out, _ := dropSaidStarts([]string{"I've started one task that covers both changes."}); len(out) != 1 {
		t.Error("the only block was dropped")
	}
}

// A limit that was taken back is no longer told to anyone, and many files cost nothing.
func TestStandingLimits(t *testing.T) {
	repo := t.TempDir()
	for _, f := range []string{"README.md", "stats.py"} {
		writeAt(t, filepath.Join(repo, f), "x")
	}
	for i := range 3000 {
		writeAt(t, filepath.Join(repo, "lib", "m", "f"+strings.Repeat("a", i%50)+string(rune('a'+i%26))+".js"), "x")
	}
	line := func(id, s string) ownerLine { return newOwnerLine(id, s, true, time.Time{}) }
	first, second := line("1", "Fix mean. Don't change the README. Don't add a CHANGELOG."), line("2", "Ok, now update the README too.")
	told := ownerSays{asked: []ownerLine{first, second}, all: []ownerLine{first, second}}
	start := time.Now()
	if got := told.standing(repo); !slices.Equal(got, []string{"Don't add a CHANGELOG."}) {
		t.Errorf("%q", got)
	}
	newOwnerLine("3", strings.Repeat("don't change x without ", 40000), true, time.Time{})
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

// Which sentences count as naming a file to delete, for the words of a hold.
func TestNamedToDelete(t *testing.T) {
	for text, want := range map[string]bool{
		"Delete old_notes.txt, we don't need it.":                 true,
		"Can you remove old_notes.txt?":                           true,
		"There is no need to delete old_notes.txt.":               false,
		"I did not ask to remove old_notes.txt.":                  false,
		"Do not under any circumstances delete old_notes.txt.":    false,
		"Move the mean() notes from old_notes.txt into stats.py.": false,
		"Should we delete old_notes.txt?":                         false,
	} {
		told := ownerSays{all: []ownerLine{newOwnerLine("u", text, false, time.Now())}}
		if got := told.namedToDelete("old_notes.txt", false); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

// What the owner types in the thread itself is nobody else's part.
func TestOwnMessageInAThreadIsNoPart(t *testing.T) {
	now := time.Now()
	first := ChatMsg{ID: "f", Role: "user", From: threadFrom, At: now}
	first.handOver([]FwdMsg{{ID: "u", Text: "Two tasks: fix mean() and add mode()", At: now, Own: true, Typed: true}}, "Fix mean()", true)
	main := &Chat{ID: "chat_main"}
	typed := ChatMsg{ID: "t", Role: "user", Text: "now add median()", ByHand: true, At: now.Add(time.Minute)}
	th := &Chat{ID: "chat_th", ParentID: main.ID, Messages: []ChatMsg{first, typed}}
	c := &Controller{chats: map[string]*Chat{main.ID: main, th.ID: th}}
	for at, want := range map[time.Duration]bool{time.Second: true, time.Hour: false} {
		if got := c.ownerSaysIn(th.ID, now.Add(at), now.Add(time.Hour)).part; got != want {
			t.Errorf("after %v: part %v", at, got)
		}
	}
}
