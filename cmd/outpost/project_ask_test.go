package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSplitAsk(t *testing.T) {
	for _, x := range []struct {
		name, text, rest, question string
		opts                       []string
		rec                        string
	}{
		{"choices last", "I read both.\n\nWhich store should it use?\nA. SQLite (recommended): one file\nB. Postgres: a server\n", "I read both.", "Which store should it use?", []string{"SQLite: one file", "Postgres: a server"}, "SQLite: one file"},
		{"bold and brackets", "It works. Which one?\n\n**A)** Blue\n\n**B)** Green", "It works.", "Which one?", []string{"Blue", "Green"}, ""},
		{"list marks", "Which one?\n- A: Blue\n- B: Green\n- C: Something else", "", "Which one?", []string{"Blue", "Green", "Something else"}, ""},
		{"question last", "Two ways:\nA. Fast\nB. Safe (recommended)\n\nWhich do you want?", "Two ways:", "Which do you want?", []string{"Fast", "Safe"}, "Safe"},
		{"closing question", "Two ways:\nA. Fast\nB. Safe\n\nWhat's your call?", "Two ways:", "What's your call?", []string{"Fast", "Safe"}, ""},
		{"one choice", "The file is old.\n\nShall I delete it?\nA. Delete it", "The file is old.", "Shall I delete it?", []string{"Delete it"}, ""},
		{"a closing paragraph", "Two formats work.\n\nWhich one?\nA. JSON\nB. CSV\n\nI read \"the results\" as what the command prints. I'll start once you've picked.", "Two formats work.\n\nI read \"the results\" as what the command prints. I'll start once you've picked.", "Which one?", []string{"JSON", "CSV"}, ""},
	} {
		rest, q, ok := splitAsk(x.text)
		if !ok || rest != x.rest || q.Question != x.question || strings.Join(q.Options, "|") != strings.Join(x.opts, "|") || strings.Join(q.Recommended, "") != x.rec {
			t.Errorf("%s: %v rest=%q q=%+v", x.name, ok, rest, q)
		}
		if !asksBack(x.text) {
			t.Errorf("%s: not seen as a question", x.name)
		}
	}
	for _, s := range []string{
		"What changed?\n- the parser\n- the tests",      // a heading and what follows it
		"Should I go on?",                               // no choices
		"Which one?\nA. This\nC. That",                  // not in order
		"I did it:\nA. First\nB. Second",                // no question
		"Which one?\nA. This\nB. That\n\nI took A now.", // it answered itself
		"Which one?\nA. This\nB. That\n\n- let me know", // a list goes on
		"Which one?\nA. This\nB. That\n\nI took A for now and finished it. Let me know if you want B instead.",
		"", "?",
	} {
		if _, _, ok := splitAsk(s); ok {
			t.Errorf("%q was read as choices", s)
		}
	}
}

func cardOf(t *testing.T, c *Controller, ch *Chat, i int) *AskCard {
	t.Helper()
	var got struct{ Messages []ChatMsg }
	if err := json.Unmarshal(c.chatForPage(ch), &got); err != nil {
		t.Fatal(err)
	}
	m := got.Messages[i]
	if m.Status != nil {
		return m.Status.Items[0].Ask
	}
	return m.Ask
}

func TestAskCardsFollowTheTask(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "A")
	tk := gapTask(t, c, p, "k1", "", "awaiting_answers")
	tk.ChatID, tk.FromChat = ths[0].ID, true
	tk.Messages = []TaskMessage{{ID: "m1", Role: "assistant", Kind: "questions", Questions: []Question{{ID: "q1", Question: "Which store?", Options: []string{"SQLite", "Postgres"}}}}}
	post := c.statusPostFor(main.ID, []threadReport{{id: ths[0].ID, title: "A", needs: true}})
	if post.Items[0].Ask == nil || post.Items[0].Ask.Kind != "questions" {
		t.Fatalf("%+v", post.Items[0])
	}
	main.Messages = append(main.Messages, ChatMsg{ID: "s1", Role: "assistant", Status: post})
	i := len(main.Messages) - 1
	if a := cardOf(t, c, main, i); a == nil || a.Closed {
		t.Fatalf("open: %+v", a)
	}
	tk.Status = "awaiting_approval"
	tk.Messages = append(tk.Messages, TaskMessage{ID: "m2", Role: "user", Kind: "answers", Text: "Which store? → SQLite", Own: "SQLite"},
		TaskMessage{ID: "m3", Role: "assistant", Kind: "plan", Plan: &Plan{Summary: "Adds a store.", Subtasks: []PlanSubtask{{Title: "Write it"}}}})
	if a := cardOf(t, c, main, i); !a.Closed || a.Answer != "SQLite" {
		t.Fatalf("answered: %+v", a)
	}
	if main.Messages[i].Status.Items[0].Ask.Closed {
		t.Fatal("the saved message changed")
	}
	plan := c.statusPostFor(main.ID, []threadReport{{id: ths[0].ID, title: "A", needs: true}}).Items[0].Ask
	if plan == nil || plan.Kind != "plan" || len(plan.Steps) != 1 {
		t.Fatalf("%+v", plan)
	}
	now := time.Now()
	tk.Status, tk.Approved = "running", &now
	if plan.answeredTask(tk); plan.Answer != "Approved" {
		t.Fatalf("%+v", plan)
	}
	// two workers asked: answering one leaves the other open
	tk.Messages = append(tk.Messages, TaskMessage{ID: "a1", Kind: "agent_question", Pending: true, Questions: []Question{{ID: "aq", Question: "x?"}}},
		TaskMessage{ID: "a2", Kind: "agent_question", Questions: []Question{{ID: "aq", Question: "y?"}}}, TaskMessage{ID: "a3", Role: "user", Kind: "agent_answer", Text: "yes", For: "a2"})
	one, two := &AskCard{Kind: "agent", Msg: "a1"}, &AskCard{Kind: "agent", Msg: "a2"}
	one.answeredTask(tk)
	two.answeredTask(tk)
	if one.Closed || !two.Closed || two.Answer != "yes" {
		t.Fatalf("%+v %+v", one, two)
	}
}

func TestAskCardOfAThreadsAnswer(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, _, main, ths, _ := projectWithThreads(t, "A")
	th := ths[0]
	th.Messages = []ChatMsg{{ID: "u", Role: "user", Text: "look"}, {ID: "q", Role: "assistant", Text: "Done.\nWhich one?\nA. Blue\nB. Green"}}
	post := c.statusPostFor(main.ID, []threadReport{{id: th.ID, title: "A", text: th.Messages[1].Text}})
	if post.Items[0].State != "needs" || post.Items[0].Ask == nil || post.Items[0].Line != "Which one?" {
		t.Fatalf("%+v", post.Items[0])
	}
	if a := cardOf(t, c, th, 1); a == nil || a.Closed || a.Text != "Done." {
		t.Fatalf("%+v", a)
	}
	main.Messages = append(main.Messages, ChatMsg{ID: "s", Role: "user", Auto: "1 thread", Status: post})
	th.Messages = append(th.Messages, ChatMsg{ID: "u2", Role: "user", Text: "Blue"})
	if a := cardOf(t, c, main, len(main.Messages)-1); !a.Closed || a.Answer != "Blue" {
		t.Fatalf("%+v", a)
	}
}

func TestFoldReport(t *testing.T) {
	st := &StatusPost{Summary: "Nothing needs you right now.", Items: []StatusItem{{Kind: "thread", ID: "1", Title: "Review the README", State: "done", Line: "old"}, {Kind: "thread", ID: "2", Title: "Fix login", State: "failed"}, {Kind: "thread", ID: "3", Title: "Docs", State: "working", Line: "Answering."}}}
	msgs := []ChatMsg{{Role: "user", Auto: "3 threads", Status: st}}
	m := ChatMsg{Role: "assistant", Text: "Both are in.\n\n## Done\n- **Review the README**: it lacks an install section.\n- [Fix login](x) - the node went away.\n  Try it again."}
	foldReport(msgs, &m)
	if m.Status == nil || m.Status.Summary != "Both are in." || m.Status.Items[0].Line != "it lacks an install section." || m.Status.Items[1].Line != "the node went away. Try it again." || m.Status.Items[2].Line != "Answering." {
		t.Fatalf("%+v", m.Status)
	}
	if st.Items[0].Line != "old" {
		t.Fatal("the report itself changed")
	}
	for _, text := range []string{"All good.", ""} {
		if m := (ChatMsg{Role: "assistant", Text: text}); true {
			if foldReport(msgs, &m); m.Status != nil {
				t.Errorf("%q became a list", text)
			}
		}
	}
	one := ChatMsg{Role: "assistant", Text: "- Review the README: fine"}
	if foldReport([]ChatMsg{{Role: "user", Status: &StatusPost{Items: st.Items[:1]}}}, &one); one.Status != nil {
		t.Error("one thread reads as an answer")
	}
}

// Choices under a line that ends in a colon are a card when the line asks to choose.
func TestSplitAskColon(t *testing.T) {
	_, q, ok := splitAsk("Three formats would work. Tell me which you want:\nA. JSON\nB. CSV\nC. Plain text")
	if !ok || len(q.Options) != 3 || q.Question != "Tell me which you want:" {
		t.Errorf("%v %+v", ok, q)
	}
	for _, s := range []string{"I did it:\nA. First\nB. Second", "I found two faults:\nA. One\nB. Two", "Which I took:\nA. One\nB. Two", "Your options:\nA. Only"} {
		if _, _, ok := splitAsk(s); ok {
			t.Errorf("%q was read as choices", s)
		}
	}
}

// Words the owner types in the project chat about other work are not the answer to its question.
func TestAnswersQuestion(t *testing.T) {
	q := Question{Question: "Should I add that usage section?", Options: []string{"Yes, add a short usage section (recommended): people can see the command", "No, leave README.md as it is for now"}}
	for text, want := range map[string]bool{
		"yes": true, "B": true, "b) please": true, "Leave the README.": true,
		"Please write the usage section into the README after all, near the top of the file.":              true,
		"The results should also be saved to a file. Before you start, ask me whether I want JSON or CSV.": false,
		"A new task: make mean() raise ValueError for an empty list, with a test for it please.":           false,
	} {
		if got := answersQuestion(q, text, true); got != want {
			t.Errorf("answersQuestion(%q) = %v", text, got)
		}
	}
}
