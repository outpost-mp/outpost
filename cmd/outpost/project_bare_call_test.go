package main

import (
	"encoding/json"
	"strings"
	"testing"
)

const bareRead = "<tool_call>\n<function=read_file>\n<parameter=path>\ncmd/outpost/diskroom.go\n</parameter>\n</function>\n</tool_call>"

// What the owner wrote on the real cluster, three times without a task.
const realAsk = "The test TestDownloadPiecesStopBeforeTheDiskIsFull failed once on GitHub's Windows check: the download ended before the disk check saw it. Find the cause and fix it. Don't just raise a time limit."

// Qwen3.6 35B on the real cluster, asked to fix a flaky test: whatever it was told, it answered with one more read.
func TestProjectChatModelThatOnlyEverReads(t *testing.T) {
	const ( // what comes of a message: a task that starts, one whose plan waits, or none
		starts = iota
		waits
		nothing
	)
	for name, tc := range map[string]struct {
		owner  string
		answer string
		want   int
		plan   bool
	}{
		"the real one":    {realAsk, bareRead, starts, false},
		"said before":     {realAsk, "Let me look at where roomFor is called.\n\n" + bareRead, starts, false},
		"no call at all":  {realAsk, "Let me look at where `roomFor` / `diskCheck` is called in the download loop.", starts, false},
		"empty":           {realAsk, "<tool_call>\n<function=read_file>", starts, false},
		"a request":       {"Please fix the flaky download test. It fails now and then, and it is annoying.", bareRead, starts, false},
		"named first":     {"The download test is not stable, please fix it", bareRead, waits, false},
		"asked politely":  {"The test is flaky. Could you fix it, please?", bareRead, starts, false},
		"a statement":     {"The download test is flaky on Windows.", bareRead, waits, false},
		"show me first":   {"Fix the flaky download test, but show me the approach first and wait.", bareRead, starts, true},
		"not yet":         {"Fix the download test but do not build yet.", bareRead, starts, true},
		"a question":      {"Why does the download test fail now and then?", bareRead, nothing, false},
		"how to":          {"How do I find the cause and fix it?", bareRead, nothing, false},
		"ask first":       {"Fix the download test, but ask me first.", bareRead, nothing, false},
		"not a change":    {"Check the download test and tell me what you see.", bareRead, nothing, false},
		"an opinion":      {"Would you split this into two files?", bareRead, nothing, false},
		"how, politely":   {"Can you tell me how to find the cause and fix it?", bareRead, nothing, false},
		"explain":         {"Could you explain how roomFor works?", bareRead, nothing, false},
		"forbidden":       {"Please don't change the download code.", bareRead, nothing, false},
		"kept from":       {"Don't rename, move and delete files.", bareRead, nothing, false},
		"a crash":         {"The app crashes when I open a chat and delete a message.", bareRead, waits, false},
		"own job":         {"I'll look at it myself and fix it tomorrow.", bareRead, waits, false},
		"a problem asked": {"Build fails on Windows since yesterday. Any idea why?", bareRead, nothing, false},
	} {
		t.Run(name, func(t *testing.T) {
			g, p := bareReadRig(t, tc.answer)
			c := g.c
			ch := g.start(t, `{"text":`+jsonString(tc.owner)+`,"project_id":"`+p+`"}`, "sA")
			ch.mu.Lock()
			m := ch.Messages[1]
			ch.mu.Unlock()
			if strings.Contains(m.Text, "<") || strings.Contains(m.Text, unreadBlockNote) || m.Error != "" {
				t.Errorf("the call is shown: %+v", m)
			}
			if tc.want == nothing {
				if len(m.Threads)+len(m.Tasks) != 0 {
					t.Fatalf("%+v", m)
				}
				return
			}
			if len(m.Threads) != 1 || m.Note != bareCallNote || strings.Contains(m.Text, noLookupsNote) {
				t.Fatalf("%+v", m)
			}
			tk := threadTask(t, c, m.Threads[0])
			tk.mu.Lock()
			defer tk.mu.Unlock()
			if tk.Prompt != tc.owner || tk.PlanOnly != tc.plan || (tk.HoldReason == unsureHold) != (tc.want == waits) {
				t.Errorf("request %q, plan only %v, held %q", tk.Prompt, tk.PlanOnly, tk.HoldReason)
			}
		})
	}
}

// "Please try again" holds no request: the one before it is meant.
func TestProjectChatTryAgainStartsTheEarlierRequest(t *testing.T) {
	g, _ := bareReadRig(t, bareRead)
	c := g.c
	ch := putChat(c, &Chat{ID: "chat_again", ProjectID: "proj_a", Messages: []ChatMsg{
		{Role: "user", Text: realAsk}, {Role: "assistant", Text: noLookupsNote},
		{Role: "user", Text: "That didn't start anything. Please try again."},
	}})
	next := c.askForCall(ch.ID, "That didn't start anything. Please try again.", bareRead)
	if next == nil || next.hold != "" {
		t.Fatalf("%+v", next)
	}
	text, _ := next.own(bareRead, bareRead)
	if !strings.Contains(text, realAsk+"\n\nThen they wrote: That didn't start anything.") {
		t.Errorf("%q", text)
	}
	for _, no := range []string{"Thanks!", "No, don't do it.", "Explain how the retry works."} {
		if n := c.askForCall(ch.ID, no, bareRead); n != nil {
			t.Errorf("%q asks for no change", no)
		}
	}
	if saysNothing("The race is in roomFor: the download ends before the check. I'll move the check before the last piece.") {
		t.Error("that is an answer")
	}
}

// bareReadRig is a project chat whose node model answers every request with answer and calls no tool.
func bareReadRig(t *testing.T, answer string) (*chatRig, string) {
	g := newChatRig(t)
	c := g.c
	retireTasksAtCleanup(t, c)
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.slot <- struct{}{} // the task waits
	t.Cleanup(func() { waitThreadsIdle(t, c) })
	hold := func(InferenceSpec) string { return answer }
	fakeInferHold.Store(&hold)
	noTools := func(InferenceSpec) []WireToolCall { return nil }
	fakeInferTools.Store(&noTools)
	t.Cleanup(func() { fakeInferHold.Store(nil); fakeInferTools.Store(nil) })
	return g, p.ID
}

func TestStripCalls(t *testing.T) {
	for text, want := range map[string]string{
		bareRead:                      "",
		"Let me look.\n\n" + bareRead: "Let me look.",
		"<tool_call>\n<function=read_file>\n<param":                              "",
		`[read_file][path:a.go][/read_file]`:                                     "",
		"<tool_call>\n<function=read_file>\n</function>\n\nThe size is rounded.": "The size is rounded.",
		"Write `<tool_call>` to call a tool.":                                    "Write `<tool_call>` to call a tool.",
		"It writes:\n```\n" + bareRead + "\n```":                                 "It writes:\n```\n" + bareRead + "\n```",
		"It is this.\n[read_file][path:a.go]\nSo so.":                            "It is this.\n[read_file][path:a.go]\nSo so.",
	} {
		if got, _ := stripCalls(text); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
	if onlyCall(strings.Repeat("A long answer. ", 40) + "\n" + bareRead) {
		t.Error("a real answer beside a call is no bare call")
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
