package main

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// How much room notes and passages get, to the character where they begin.
func TestRoomForNotes(t *testing.T) {
	for _, c := range [][3]int{{1000, 1800, 0}, {5999, 1800, 0}, {6000, 1800, 1000}, {9000, 1800, 1500}, {20000, 4000, 3333}, {100000, 6000, 4000}} {
		if n, e := notesRoom(c[0]); n != c[1] || e != c[2] {
			t.Errorf("budget %d: %d and %d, want %d and %d", c[0], n, e, c[1], c[2])
		}
	}
}

func TestCutMiddleKeepsBothEnds(t *testing.T) {
	text := strings.Repeat("a", 60) + strings.Repeat("b", 60)
	const gap = "\n[…]\n"
	if got := cutMiddle(text, 120); got != text {
		t.Errorf("what fits was cut: %q", got)
	}
	got := cutMiddle(text, 37)
	if want := strings.Repeat("a", (37-len(gap))*2/3) + gap + strings.Repeat("b", 37-len(gap)-(37-len(gap))*2/3); got != want {
		t.Errorf("%q, want %q", got, want)
	}
	if got := cutMiddle(text, 3); got != text {
		t.Errorf("no room for the mark: %q", got)
	}
}

func TestNotesOnlyGrowByWhatIsNew(t *testing.T) {
	if got := addNotes("- Nib is an otter\n  - she is 4", "- she is 4\n\n- Nib is an otter\n- likes fish\n- likes fish"); got != "- Nib is an otter\n  - she is 4\n- likes fish" {
		t.Errorf("%q", got)
	}
	if got := addNotes("", "- a\n- b"); got != "- a\n- b" {
		t.Errorf("%q", got)
	}
	if got := strings.Join(noteLines("  * a \nand so on\n• b\n- \n```", false), "|"); got != "* a|• b" {
		t.Errorf("%q", got)
	}
	if got := noteLines("- the only line, cut", true); len(got) != 1 {
		t.Errorf("one cut line is better than none: %q", got)
	}
	if got := noteLines("- a\n- b", true); len(got) != 1 || got[0] != "- a" {
		t.Errorf("%q", got)
	}
}

// Without a model to shorten them, notes lose lines from the middle: never the first ones and never the last.
func TestTrimmedNotesKeepStartAndEnd(t *testing.T) {
	var lines []string
	for i := range 30 {
		lines = append(lines, fmt.Sprintf("- fact %02d", i)) // 9 characters, 10 with the line end
	}
	notes := strings.Join(lines, "\n")
	if trimNotes(notes, len(notes)) != notes {
		t.Error("notes that fit were changed")
	}
	for _, n := range []int{298, 200, 100, 50} {
		got := trimNotes(notes, n)
		if len(got) > n || len(got) < n-10 || !strings.HasPrefix(got, "- fact 00\n") || !strings.HasSuffix(got, "- fact 29") || strings.Contains(got, "[…]") {
			t.Errorf("%d: %d bytes %q", n, len(got), got)
		}
	}
	if got := trimNotes(strings.Repeat("x", 80)+"\n"+strings.Repeat("y", 80), 60); len(got) != 60 || !strings.HasPrefix(got, "xx") || !strings.HasSuffix(got, "yy") {
		t.Errorf("two long lines: %q", got)
	}
}

// What the person wrote is cut last, all of it is there when it fits, and the room is used rather than wasted.
func TestNotesRequestUsesItsRoom(t *testing.T) {
	msgs := []ChatMessage{{Role: "user", Content: strings.Repeat("u", 3000)}, {Role: "assistant", Content: strings.Repeat("a", 3000)}, {Role: "user", Content: "ping", auto: true}}
	r := summaryRequest("", msgs, 100_000)
	if strings.Count(r, "u") < 3000 || strings.Count(r, "aa") > summaryMsgClip/2 || strings.Count(r, "aa") < summaryMsgClip/2-10 || !strings.Contains(r, "\n\nReport: ping\n\n") {
		t.Errorf("%d characters", len(r))
	}
	if !strings.HasPrefix(r, "Messages to take notes of:\nUser: uuu") || !strings.HasSuffix(r, notesAsk) {
		t.Errorf("%.60q", r)
	}
	for _, room := range []int{4000, 3000, 2000, 1000} {
		r := summaryRequest("", msgs, room)
		if len(r) > room+len(notesAsk) || !strings.Contains(r, "User: u") || !strings.Contains(r, "Assistant: a") || !strings.Contains(r, "Report: ping") {
			t.Errorf("room %d: %d characters", room, len(r))
		}
		if len(r) < room/2 {
			t.Errorf("room %d: only %d characters used", room, len(r))
		}
	}
	r = summaryRequest("", msgs, 300) // not even the least of each: the oldest go, the newest stays
	if strings.Contains(r, "User: u") || !strings.Contains(r, "Report: ping") {
		t.Errorf("%q", r)
	}
	if r = summaryRequest("", msgs, -5); !strings.Contains(r, "Report: ping") {
		t.Errorf("nothing left to take notes of: %q", r)
	}
}

func TestExcerptsPickThePassageThatHelps(t *testing.T) {
	filler := func(n int) (out []ChatMessage) {
		for i := range n {
			out = append(out, ChatMessage{Role: "user", Content: fmt.Sprintf("Something about topic%d and more", i)}, ChatMessage{Role: "assistant", Content: fmt.Sprintf("Reply%d without news", i)})
		}
		return out
	}
	// Five notes about the walnut would fill the room; the one line that also names the port comes first.
	msgs := filler(40)
	for i := range 5 {
		msgs[10+i*2].Content = fmt.Sprintf("walnut is discussed here, part %d", i)
	}
	msgs[31].Content = "The port is 8443."
	x := excerpts(msgs, "Which port does walnut use?", 110)
	if !strings.Contains(x, "[Assistant] The port is 8443.") || !strings.Contains(x, "walnut") || len(x) > 110 {
		t.Errorf("%q", x)
	}
	if strings.Index(x, "walnut") > strings.Index(x, "port is") {
		t.Errorf("not in the order of the chat: %q", x)
	}

	// The same sentence said twice comes back once, the later one.
	msgs = filler(20)
	msgs[4].Content, msgs[8].Content = "The zebra is Zoe.", "The zebra is Zoe."
	if x := excerpts(msgs, "Who is the zebra?", 1000); strings.Count(x, "Zoe") != 1 {
		t.Errorf("%q", x)
	}
	// The rest of a long message is found by how it began.
	msgs[6].Content = "Here is the giraffe list:\n\n" + strings.Repeat("Item number one of many others here.\n\n", 30) + "Gerda is the oldest."
	if x := excerpts(msgs, "Gerda giraffe", 700); !strings.Contains(x, "Gerda is the oldest") || strings.Count(x, "Here is the giraffe list") > 1 {
		t.Errorf("%q", x)
	}
	if x := excerpts(msgs, "Who is the zebra?", 0); x != "" {
		t.Errorf("no room, but %q", x)
	}
	// A passage that does not fit gives way to a shorter one.
	msgs = filler(20)
	msgs[3].Content, msgs[5].Content = "okapi okapi okapi "+strings.Repeat("long words here ", 12), "okapi short"
	if x := excerpts(msgs, "okapi", 40); x != "[Assistant] okapi short\n" {
		t.Errorf("%q", x)
	}
	// Chinese: three bytes a letter, and passages are still about as long as the room counts them.
	msgs = []ChatMessage{{Role: "user", Content: strings.Repeat("天气很好。", 200) + "密码是黄瓜。"}}
	if x := excerpts(msgs, "密码", 700); !strings.Contains(x, "密码是黄瓜") || len(x) > 700 {
		t.Errorf("%d bytes %q", len(x), x)
	}
}

// Notes are written anew only when they must be, from what is not covered yet, and those of a stopped answer are not kept.
func TestNotesAreMadeOnlyOnce(t *testing.T) {
	c := chatController(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	reply := "- Nib is an otter"
	f := func(InferenceSpec) string { return reply }
	fakeInferHold.Store(&f)
	t.Cleanup(func() { fakeInferHold.Store(nil) })
	var msgs []ChatMessage
	for i := range 6 {
		msgs = append(msgs, ChatMessage{Role: "user", Content: fmt.Sprintf("message %d.", i)})
	}
	calls := func() (int, string) {
		mu.Lock()
		defer mu.Unlock()
		return len(specs), specs[len(specs)-1].Messages[1].Content
	}
	ch := putChat(c, &Chat{ID: "s", Created: time.Now()})
	if got, ok := c.chatNotes(t.Context(), ch, "n", msgs, msgs[:2], 1800); !ok || got != reply || ch.SumCount != 2 {
		t.Fatalf("%v %q", ok, got)
	}
	if got, ok := c.chatNotes(t.Context(), ch, "gone", msgs, msgs[:2], 1800); !ok || got != reply {
		t.Errorf("the same messages again: %v %q", ok, got)
	}
	reply = "- She is 4"
	got, ok := c.chatNotes(t.Context(), ch, "n", msgs, msgs[:4], 1800)
	n, asked := calls()
	if !ok || got != "- Nib is an otter\n- She is 4" || n != 2 || !strings.Contains(asked, "Notes so far:\n- Nib is an otter") || strings.Contains(asked, "message 1.") || !strings.Contains(asked, "message 2.") || !strings.Contains(asked, "message 3.") {
		t.Errorf("%v %q, %d calls, asked %q", ok, got, n, asked)
	}
	if left := onDisk(t, c, "s"); left.Summary != got || left.SumCount != 4 {
		t.Errorf("on disk: %q", left.Summary)
	}
	// An edited message: what was noted of the old one no longer counts.
	msgs[0].Content = "edited."
	if got, ok = c.chatNotes(t.Context(), ch, "n", msgs, msgs[:4], 1800); !ok || got != "- She is 4" {
		t.Errorf("%v %q", ok, got)
	}
	if _, asked = calls(); strings.Contains(asked, "Notes so far") || !strings.Contains(asked, "edited.") {
		t.Errorf("asked %q", asked)
	}
	// Notes of exactly the room stay as they are.
	reply = "- " + strings.Repeat("r", 98)
	before, _ := calls()
	if got, ok = c.chatNotes(t.Context(), putChat(c, &Chat{ID: "x"}), "n", msgs, msgs[:2], 100); !ok || got != reply {
		t.Errorf("%v %q", ok, got)
	}
	if n, _ = calls(); n != before+1 {
		t.Errorf("%d calls", n-before)
	}
}

func TestOpinionPromptParts(t *testing.T) {
	hist := []ChatMessage{{Role: "system", Content: "SYSTEM"}, {Role: "user", Content: "first"}, {Role: "assistant", Content: "reply"}, {Role: "user", Content: "question"}, {Role: "assistant", Content: "answer"}}
	if got, want := opinionPrompt(hist, "", 9000), "The chat:\n\nUser:\nfirst\n\nAssistant:\nreply\n\nUser:\nquestion\n\nThe answer to judge:\nanswer"; got != want {
		t.Errorf("%q", got)
	}
	if got := opinionPrompt(hist, "be short", 9000); !strings.HasPrefix(got, "The user's standing instructions for this chat:\nbe short\n\nThe chat:\n\n") {
		t.Errorf("%q", got)
	}
	// Long ones: the question and the answer lose their middle, never their place, and the room is kept.
	hist[3].Content, hist[4].Content = "Q1"+strings.Repeat("q", 20_000)+"Q2", "A1"+strings.Repeat("a", 20_000)+"A2"
	got := opinionPrompt(hist, "", 8000)
	for _, part := range []string{"Q1", "Q2", "A1", "A2", "(earlier messages left out)"} {
		if !strings.Contains(got, part) {
			t.Errorf("%s is missing", part)
		}
	}
	if len(got) > 8000 || len(got) < 7000 || strings.Contains(got, "first") {
		t.Errorf("%d characters", len(got))
	}
	// Just enough room for the earlier messages, and one character less.
	hist[3].Content, hist[4].Content = "question", "answer"
	hist[1].Content, hist[2].Content = strings.Repeat("f", 500), strings.Repeat("r", 500)
	fits := len("answer") + 400 + len("question") + 20 + 500 + 20 + 500
	if got := opinionPrompt(hist, "", fits); !strings.Contains(got, "ffff") || strings.Contains(got, "left out") {
		t.Errorf("%q", got)
	}
	if got := opinionPrompt(hist, "", fits-1); strings.Contains(got, "ffff") || !strings.Contains(got, "rrrr") || !strings.Contains(got, "left out") {
		t.Errorf("%q", got)
	}
}
