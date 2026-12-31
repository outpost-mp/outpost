package main

import (
	"strings"
	"sync/atomic"
	"testing"
)

const bareRead = "<tool_call>\n<function=read_file>\n<parameter=path>\ncmd/outpost/diskroom.go\n</parameter>\n</function>\n</tool_call>"

// Qwen3.6 35B on the real cluster, asked to fix a flaky test: whatever it was told, it answered with one more read.
func TestProjectChatModelThatOnlyEverReads(t *testing.T) {
	const fix = "Please fix the flaky TestDownloadPiecesStopBeforeTheDiskIsFull. It fails now and then on CI, and it is annoying."
	for name, tc := range map[string]struct {
		owner string
		start bool
		plan  bool
	}{
		"a request":      {fix, true, false},
		"asked politely": {"Hi, can you fix the flaky download test?", true, false},
		"show me first":  {"Fix the flaky download test, but show me the approach first and wait.", true, true},
		"a question":     {"Why does the download test fail now and then?", false, false},
		"how to":         {"How do I fix the download test?", false, false},
		"ask first":      {"Fix the download test, but ask me first.", false, false},
		"not a change":   {"Check the download test and tell me what you see.", false, false},
		"not yet":        {"Fix the download test but do not build yet.", true, true},
		"hold off":       {"Fix the download test, hold off for now.", true, true},
		"a pasted log":   {"What does this mean?\\nerror: write failed: no space left on device", false, false},
		"a problem":      {"Build fails on Windows since yesterday. Any idea why?", false, false},
		"an opinion":     {"Would you split this into two files?", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			g := newChatRig(t)
			c := g.c
			retireTasksAtCleanup(t, c)
			p := testProjectIn(t, c, "proj_a", "Shed")
			p.slot <- struct{}{} // the task waits
			t.Cleanup(func() { waitThreadsIdle(t, c) })
			var asked atomic.Int32
			hold := func(spec InferenceSpec) string {
				if spec.Messages[len(spec.Messages)-1].Content == bareCallAgain {
					asked.Add(1)
				}
				return bareRead
			}
			fakeInferHold.Store(&hold)
			noTools := func(InferenceSpec) []WireToolCall { return nil }
			fakeInferTools.Store(&noTools)
			t.Cleanup(func() { fakeInferHold.Store(nil); fakeInferTools.Store(nil) })

			ch := g.start(t, `{"text":"`+tc.owner+`","project_id":"proj_a"}`, "sA")
			ch.mu.Lock()
			m := ch.Messages[1]
			ch.mu.Unlock()
			if strings.Contains(m.Text, "<") || strings.Contains(m.Text, unreadBlockNote) || m.Error != "" {
				t.Errorf("the call is shown: %+v", m)
			}
			if !tc.start {
				if len(m.Threads)+len(m.Tasks) != 0 || !strings.Contains(m.Text, noLookupsNote) || asked.Load() != 0 {
					t.Fatalf("asked %d, %+v", asked.Load(), m)
				}
				return
			}
			if len(m.Threads) != 1 || asked.Load() != 1 || m.Note != bareCallNote || strings.Contains(m.Text, noLookupsNote) {
				t.Fatalf("asked %d, %+v", asked.Load(), m)
			}
			tk := threadTask(t, c, m.Threads[0])
			tk.mu.Lock()
			defer tk.mu.Unlock()
			if tk.Prompt != tc.owner || tk.PlanOnly != tc.plan {
				t.Errorf("request %q, plan only %v", tk.Prompt, tk.PlanOnly)
			}
		})
	}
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
