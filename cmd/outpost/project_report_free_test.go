package main

import (
	"strings"
	"testing"
	"time"
)

// A thread whose task passed its tests is posted in the project chat as it answered, with no second model call; the
// outside mark stays with it.
func TestReportPostedWithoutModel(t *testing.T) {
	for name, tc := range map[string]struct {
		ask, answer, tests string
		outside, asIs      bool
	}{
		"passed":          {"Add a --json flag to the parser.", "Added the --json flag. The tests pass.", "passed", false, true},
		"outside text":    {"Add a --json flag to the parser.", "Added the flag as the page described.", "passed", true, true},
		"tests failing":   {"Add a --json flag to the parser.", "Added the --json flag.", "failing", false, false},
		"no tests":        {"Add a --json flag to the parser.", "Added the --json flag.", "", false, false},
		"a question":      {"Add a --json flag to the parser.", "Added it. Should the docs change too?", "passed", false, false},
		"left open":       {"Add a --json flag to the parser.", "Added it. Let me know if the name should differ.", "passed", false, false},
		"a promised step": {"Add a --json flag to the parser and write docs.", "Added the flag.", "passed", false, false},
		"a list":          {"1. Add a --json flag\n2. Write the docs", "Added the flag.", "passed", false, false},
		"a later step":    {"Add a --json flag to the parser, then write the docs.", "Added the flag.", "passed", false, false},
		"other language":  {"Ajoute une option JSON.", "Added the flag.", "passed", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			setThreadReportTimes(t, 50*time.Millisecond, 0)
			c, p, main, ths, specs := projectWithThreads(t, "JSON flag")
			waitChatIdle(t, main, 4) // the report of the thread's first answer
			th := ths[0]
			main.mu.Lock()
			main.Messages = []ChatMsg{{ID: "u", Role: "user", Text: tc.ask}, {ID: "a", Role: "assistant", Text: "I started a thread. I'll report back when it is done."}}
			if name == "a promised step" {
				main.Messages[1].Text = "I started a thread for the flag. Once it is done I'll start the docs."
			}
			main.mu.Unlock()
			ended := time.Now()
			tk := &Task{ID: "t_1", Title: "JSON flag", Status: "done", TestStatus: tc.tests, ProjectID: p.ID, ChatID: th.ID, Owner: p.Owner, Ended: &ended}
			c.mu.Lock()
			c.tasks[tk.ID] = tk
			c.mu.Unlock()
			th.mu.Lock()
			for i := range th.Messages {
				for j := range th.Messages[i].Fwd {
					th.Messages[i].Fwd[j].Text = tc.ask
				}
			}
			th.Messages = append(th.Messages, ChatMsg{ID: "x", Role: "assistant", Text: tc.answer, At: time.Now(), Outside: tc.outside})
			th.mu.Unlock()
			calls := len(*specs)
			c.addReport(main.ID, threadReport{id: th.ID, title: th.Title, text: tc.answer, outside: tc.outside, worked: true})
			n := 4
			if tc.asIs {
				n = 3
			}
			waitChatIdle(t, main, n)
			main.mu.Lock()
			rep := main.Messages[2]
			main.mu.Unlock()
			if !tc.asIs {
				if rep.Role != "user" || rep.Auto == "" {
					t.Fatalf("want the model asked: %+v", rep)
				}
				return
			}
			if rep.Role != "assistant" || rep.Status == nil || !strings.Contains(rep.Status.Summary, tc.answer) || !strings.Contains(rep.Text, tc.answer) || rep.Outside != tc.outside {
				t.Fatalf("post %+v %+v", rep, rep.Status)
			}
			if len(*specs) != calls {
				t.Fatalf("%d model calls", len(*specs)-calls)
			}
		})
	}
}

func TestPostedAnswerCut(t *testing.T) {
	long := "Done.\n\n```\n" + strings.Repeat("x\n", 1000) + "```"
	got := postedAnswer(long)
	if strings.Count(got, "```")%2 != 0 || !strings.HasPrefix(got, "Done.") || !strings.Contains(got, "in the thread") {
		t.Fatalf("%q", got)
	}
	if postedAnswer("Short.") != "Short." {
		t.Fatal("a short answer is kept")
	}
}
