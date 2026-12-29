package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func saidIn(where string, texts ...string) (out []saidLine) {
	for _, t := range texts {
		for _, s := range saidSentences(t) {
			out = append(out, saidLine{text: s, where: where})
		}
	}
	return out
}

func TestKnownCandidates(t *testing.T) {
	store := Question{Question: "Which store should the notes use?", Options: []string{"SQLite: one file", "Postgres: a server"}}
	open := Question{Question: "Which folder should the exported pictures go into?"}
	for _, x := range []struct {
		name string
		q    Question
		said []string
		want string // the choice, or the sentence for a question without choices
	}{
		{"said plainly", store, []string{"Hello there. Use SQLite for this. Thanks!"}, "SQLite: one file"},
		{"the request to compare is no choice", store, []string{"Compare SQLite and Postgres for the notes", "Go with SQLite."}, "SQLite: one file"},
		{"never said", store, []string{"Make it nice."}, ""},
		{"a question is no answer", store, []string{"Should we use SQLite?"}, ""},
		{"not", store, []string{"Don't use SQLite."}, ""},
		{"not, and then so", store, []string{"Do not use SQLite here.", "Use SQLite."}, ""},
		{"maybe", store, []string{"Maybe SQLite"}, ""},
		{"both ways", store, []string{"Use SQLite.", "Use Postgres."}, ""},
		{"in code or quoted", store, []string{"```\nuse sqlite\n```\n> Use SQLite."}, ""},
		{"no words of its own", Question{Question: "Is it fine?", Options: []string{"Yes", "No"}}, []string{"Yes. No."}, ""},
		{"open", open, []string{"All exported pictures belong in docs/out."}, "All exported pictures belong in docs/out."},
		{"open, one word in common", open, []string{"The pictures are nice."}, ""},
		{"open, unsure", open, []string{"Exported pictures might go into docs."}, ""},
	} {
		lines, option := knownCandidates(x.q, saidIn(knownInChat, x.said...))
		got := ""
		if option >= 0 {
			got = x.q.Options[option]
		} else if len(lines) > 0 {
			got = lines[0].text
		}
		if got != x.want || (len(lines) > 0) != (x.want != "") {
			t.Errorf("%s: %q (%d lines), want %q", x.name, got, len(lines), x.want)
		}
	}
	d := []saidLine{{text: "Decision: Which store should the notes use? SQLite.", whole: true, where: knownInMemory}}
	for _, a := range []string{"Not SQLite.", "SQLite if it is fast."} {
		n := []saidLine{{text: "Decision: Which store should the notes use? " + a, whole: true}}
		if l, _ := knownCandidates(store, n); len(l) > 0 {
			t.Errorf("%q is no choice of it", a)
		}
	}
	if _, o := knownCandidates(store, d); o != 0 {
		t.Error("an earlier decision on the same matter counts")
	}
	if l, _ := knownCandidates(Question{Question: "Which index does search need?", Options: store.Options}, d); len(l) > 0 {
		t.Error("a decision on another matter does not")
	}
}

// Nothing that costs, deletes, merges or starts a workflow is answered for the owner, and no plan.
func TestKnownAskable(t *testing.T) {
	for _, s := range []string{"Should I merge the pull request?", "Which old files should I delete?", "Which paid model should it use?", "Should I start the release workflow?",
		"Should I push the branch?", "Which store should it buy?", "Should the old table be overwritten?", "Should I go ahead?", "Do you want me to use SQLite?", "Which tests should run the job?", "Welche Datenbank nehmen wir?", "¿Qué base de datos uso?"} {
		if knownAskable(Question{Question: s, Options: []string{"This", "That"}}, "") {
			t.Errorf("%q would be answered for the owner", s)
		}
	}
	q := Question{Question: "Which store should the notes use?", Options: []string{"SQLite", "Postgres"}}
	if !knownAskable(q, "The component is important.") {
		t.Error("a plain question")
	}
	if q.Options[0] = "SQLite: one file, no server to run"; !knownAskable(q, "") {
		t.Error("what a choice leads to")
	}
	q.Options[1] = "Delete the old store first"
	if knownAskable(q, "") {
		t.Error("a choice that deletes")
	}
	if knownAskable(Question{Question: "Which store should the notes use?"}, "This will drop the old table.") {
		t.Error("the sentence before it says what is at stake")
	}
}

func TestKnownVerdict(t *testing.T) {
	for in, want := range map[string]int{
		"LINE: 2\nRISK: NO": 2, "**LINE:** 1\n**RISK:** no.": 1, "LINE: NONE\nRISK: NO": 0, "LINE: 1\nRISK: YES": 0, "LINE: 1": 0, "": 0,
		"LINE: 1\nLINE: 2\nRISK: NO": 0, "I think line 1": 0,
	} {
		if got := knownVerdict(in); got != want {
			t.Errorf("%q: %d, want %d", in, got, want)
		}
	}
}

// knownRig is a thread that asks which store to use, with a model that answers verdict when it is asked to confirm.
func knownRig(t *testing.T, verdict string) (*Controller, *Project, *Chat, *Chat, ChatMsg) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "Pick a store")
	t.Cleanup(func() { // a save that an answer left behind would keep the test's folder from being removed
		for i := 0; i < 5; i++ {
			_ = os.RemoveAll(c.dataDir)
			time.Sleep(10 * time.Millisecond)
		}
	})
	freshReports(t, main)
	setThreadReportTimes(t, time.Hour, 0)
	f := func(spec InferenceSpec) string {
		if spec.Messages[0].Content == knownSystem {
			return verdict
		}
		return ""
	}
	fakeInferHold.Store(&f)
	t.Cleanup(func() { fakeInferHold.Store(nil) })
	th := ths[0]
	main.mu.Lock()
	main.Messages = append(main.Messages, ChatMsg{ID: "own1", Role: "user", ByHand: true, Text: "Use SQLite wherever a store is needed. Also look at the legacy branch."}, ChatMsg{ID: "a1", Role: "assistant", Text: "Noted."})
	main.mu.Unlock()
	msg := ChatMsg{ID: "ask1", Role: "assistant", Text: "I read both.\n\nWhich store should the notes use?\nA. SQLite: one file\nB. Postgres: a server to run"}
	th.mu.Lock()
	th.Messages = append(th.Messages, msg)
	th.mu.Unlock()
	return c, p, main, th, msg
}

func reported(main *Chat) int {
	threadReports.Lock()
	defer threadReports.Unlock()
	if b := threadReports.m[main.ID]; b != nil {
		return len(b.items)
	}
	return 0
}

func TestThreadQuestionIsAnsweredFromWhatWasSaid(t *testing.T) {
	c, _, main, th, msg := knownRig(t, "LINE: 1\nRISK: NO")
	n := len(main.Messages)
	c.threadAnswered(th, msg)
	waitChatIdle(t, th, 5)
	waitChatIdle(t, main, n+1)
	th.mu.Lock()
	got := th.Messages[3]
	th.mu.Unlock()
	if got.Known == nil || got.Known.Answer != "SQLite: one file" || got.Known.Msg != "own1" || got.ByHand || got.From != threadFrom ||
		len(got.Fwd) != 0 || !strings.Contains(got.Text, "“Use SQLite wherever a store is needed.”") || strings.Contains(got.Text, "legacy") || !strings.Contains(got.Coord, "not an approval") {
		t.Fatalf("%+v", got)
	}
	if a := cardOf(t, c, main, n); a == nil || !a.Closed || a.Known == nil || a.Answer != "SQLite: one file" || a.Keep != "" {
		t.Fatalf("the project chat shows %+v", a)
	}
	main.mu.Lock()
	if m := main.Messages[n]; m.Role != "assistant" || !strings.Contains(m.Text, "Use SQLite wherever a store is needed.") {
		t.Errorf("%+v", m)
	}
	main.mu.Unlock()
	// what the owner types in the thread is no change of it; the card's own choice is
	th.mu.Lock()
	th.Messages = append(th.Messages, ChatMsg{ID: "own3", Role: "user", Text: "Look at the tests too", ByHand: true})
	asksMore := append(append([]ChatMsg(nil), th.Messages...), ChatMsg{Role: "assistant", Text: "Which colour?\nA. Red\nB. Blue"}, ChatMsg{Role: "user", Text: "Blue", Card: true})
	late := AskCard{Kind: "reply", Msg: msg.ID}
	late.answeredIn(asksMore)
	if late.Known == nil || !late.Known.Fixed || late.Answer != "SQLite: one file" || got.Known.Fixed {
		t.Errorf("the answer to the next question: %+v", late)
	}
	th.Messages = append(th.Messages, ChatMsg{ID: "own2", Role: "user", Text: "Postgres", Card: true})
	th.mu.Unlock()
	if a := cardOf(t, c, main, n); a.Known != nil || a.Answer != "Postgres" || a.Keep != "Decision: Which store should the notes use? Postgres." {
		t.Errorf("changed: %+v", a)
	}
}

// Whatever is not sure goes to the owner, as before.
func TestThreadQuestionGoesToTheOwner(t *testing.T) {
	for _, x := range []struct {
		name, verdict string
		change        func(main, th *Chat, msg *ChatMsg)
	}{
		{"the model does not confirm", "LINE: NONE\nRISK: NO", func(_, _ *Chat, _ *ChatMsg) {}},
		{"the model sees a risk", "LINE: 1\nRISK: YES", func(_, _ *Chat, _ *ChatMsg) {}},
		{"text from outside", "LINE: 1\nRISK: NO", func(_, th *Chat, _ *ChatMsg) { th.Messages[len(th.Messages)-1].Outside = true }},
		{"not typed by a person", "LINE: 1\nRISK: NO", func(main, _ *Chat, _ *ChatMsg) { main.Messages[2].ByHand = false }},
		{"answered twice already", "LINE: 1\nRISK: NO", func(_, th *Chat, _ *ChatMsg) {
			th.Messages[0].Known, th.Messages[1].Known = &KnownAnswer{}, &KnownAnswer{}
		}},
		{"a risk further up in the answer", "LINE: 1\nRISK: NO", func(_, _ *Chat, msg *ChatMsg) {
			msg.Text = "Switching will erase notes.db. I can do it now.\n\n" + msg.Text
		}},
		{"a merge", "LINE: 1\nRISK: NO", func(_, th *Chat, msg *ChatMsg) {
			msg.Text = strings.Replace(msg.Text, "I read both.", "I merge it with the store you name.", 1)
		}},
	} {
		c, _, main, th, msg := knownRig(t, x.verdict)
		main.mu.Lock()
		th.mu.Lock()
		x.change(main, th, &msg)
		n := len(th.Messages)
		th.mu.Unlock()
		main.mu.Unlock()
		c.threadAnswered(th, msg)
		th.mu.Lock()
		same := len(th.Messages) == n
		th.mu.Unlock()
		if !same || reported(main) != 1 {
			t.Errorf("%s: thread untouched %v, reports %d", x.name, same, reported(main))
		}
	}
}

func TestTaskQuestionsAreAnsweredTogetherOrNotAtAll(t *testing.T) {
	c, p, main, th, _ := knownRig(t, "LINE: 1\nRISK: NO")
	tk := gapTask(t, c, p, "k1", "", "awaiting_answers")
	tk.ChatID = th.ID
	q := Question{ID: "q1", Question: "Which store should the notes use?", Options: []string{"SQLite", "Postgres"}}
	tk.Messages = []TaskMessage{{ID: "m1", Role: "assistant", Kind: "questions", Questions: []Question{q, {ID: "q2", Question: "Which colour should the header have?", Options: []string{"Red", "Blue"}}}}}
	if c.answerTaskKnown(tk) || tk.Status != "awaiting_answers" {
		t.Fatal("one of the two was never said")
	}
	tk.Messages[0].Questions = tk.Messages[0].Questions[:1]
	n := len(main.Messages)
	if !c.answerTaskKnown(tk) {
		t.Fatal("not answered")
	}
	tk.mu.Lock()
	var got TaskMessage
	for _, m := range tk.Messages {
		if m.Kind == "answers" {
			got = m
		}
	}
	tk.mu.Unlock()
	if got.Known == nil || got.Own != "SQLite" || !strings.Contains(got.Text, "The project chat gave these answers") {
		t.Fatalf("%+v", got)
	}
	if autoApproveHold(tk, &Plan{}) == "" {
		t.Error("the plan that follows starts on its own")
	}
	waitChatIdle(t, main, n+1)
	if a := cardOf(t, c, main, n); a == nil || a.Kind != "questions" || a.Known == nil {
		t.Fatalf("%+v", a)
	}
	for i := 0; ; i++ { // the planning that the answer began ends first
		tk.mu.Lock()
		st := tk.Status
		tk.mu.Unlock()
		if st != "planning" {
			break
		}
		if i > 1000 {
			t.Fatal("still planning")
		}
		time.Sleep(10 * time.Millisecond)
	}
	tk.mu.Lock()
	tk.Status = "awaiting_answers"
	for _, id := range []string{"m8", "m9"} {
		tk.Messages = append(tk.Messages, TaskMessage{Role: "user", Kind: "answers", Known: &KnownAnswer{}}, TaskMessage{ID: id, Role: "assistant", Kind: "questions", Questions: []Question{q}})
	}
	tk.mu.Unlock()
	if c.answerTaskKnown(tk) {
		t.Error("a planner that keeps asking the same goes to the owner")
	}
	// a plan is never approved for the owner
	tk2 := gapTask(t, c, p, "k2", "", "awaiting_approval")
	tk2.ChatID, tk2.Messages = th.ID, []TaskMessage{{ID: "m1", Role: "assistant", Kind: "plan", Plan: &Plan{Summary: "Uses SQLite."}}}
	if c.answerTaskKnown(tk2) {
		t.Error("approved a plan")
	}
}

func TestDecisionIsOfferedAsMemory(t *testing.T) {
	for _, x := range [][3]string{
		{"Which store should the notes use?", "SQLite: one file", "Decision: Which store should the notes use? SQLite."},
		{"Which store should the notes use?", "You decide", ""},
		{"Should I merge it?", "Yes", ""},
		{"Which one?", strings.Repeat("long ", 100), ""},
	} {
		if got := decisionText(x[0], x[1]); got != x[2] {
			t.Errorf("%q %q: %q", x[0], x[1], got)
		}
	}
	c, p, main, th, _ := knownRig(t, "")
	main.Messages = append(main.Messages, ChatMsg{ID: "s1", Role: "assistant", Status: c.statusPostFor(main.ID, []threadReport{{id: th.ID, title: "x", text: th.Messages[2].Text}})})
	i := len(main.Messages) - 1
	if a := cardOf(t, c, main, i); a.Keep != "" {
		t.Fatal("nothing is decided yet")
	}
	th.Messages = append(th.Messages, ChatMsg{Role: "user", Text: "SQLite", Card: true})
	a := cardOf(t, c, main, i)
	if a.Keep == "" || a.Kept || len(c.mem().all()) != 0 {
		t.Fatalf("offered, not saved: %+v", a)
	}
	if _, _, err := c.addMemory("", a.Keep, p.ID, ""); err != nil {
		t.Fatal(err)
	}
	if a := cardOf(t, c, main, i); a.Keep != "" || !a.Kept {
		t.Fatalf("saved: %+v", a)
	}
}

// An answer on a card counts as the owner's only when a signed-in person gave it.
func TestCardAnswersCountOnlyFromThePage(t *testing.T) {
	c, p, main, th, _ := knownRig(t, "")
	main.Messages = main.Messages[:2]
	th.Messages = append(th.Messages, ChatMsg{Role: "user", Text: "Postgres", Card: true})
	if got := c.ownerSaid(p, main, th); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	th.Messages[len(th.Messages)-1].Typed = true
	if got := c.ownerSaid(p, main, th); len(got) != 1 || !got[0].whole {
		t.Fatalf("%+v", got)
	}
}
