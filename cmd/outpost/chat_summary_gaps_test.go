package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// How much room notes and passages get, to the character where they begin.
func TestRoomForNotes(t *testing.T) {
	for _, c := range [][3]int{{1000, 1800, 0}, {5999, 1800, 0}, {6000, 1800, 1000}, {9000, 1800, 1500}, {20000, 4000, 3333}, {100000, 6000, 4000}} {
		if n, e := notesRoom(c[0]); n != c[1] || e != c[2] {
			t.Errorf("budget %d: %d and %d, want %d and %d", c[0], n, e, c[1], c[2])
		}
	}
}

func TestCutMiddleAndTrimNotes(t *testing.T) {
	text := strings.Repeat("a", 50) + strings.Repeat("z", 50)
	if got := cutMiddle(text, 100); got != text {
		t.Error("a text that fits was cut")
	}
	got := cutMiddle(text, 99)
	head, tail, ok := strings.Cut(got, "\n[…]\n")
	if !ok || len(got) != 99 || strings.Trim(head, "az") != "" || len(head) <= len(tail) || !strings.HasSuffix(tail, "z") {
		t.Errorf("cut to %d bytes, head %d, tail %d", len(got), len(head), len(tail))
	}
	if got := cutMiddle(text, 3); got != text { // no room for the mark either
		t.Errorf("cut to %q", got)
	}

	var lines []string
	for i := range 30 {
		lines = append(lines, fmt.Sprintf("- fact number %02d", i))
	}
	notes := strings.Join(lines, "\n")
	if trimNotes(notes, len(notes)) != notes {
		t.Error("notes that fit were cut")
	}
	kept := strings.Split(trimNotes(notes, 200), "\n")
	size := len(strings.Join(kept, "\n"))
	if size > 200 || size < 200-len(lines[0])-1 {
		t.Errorf("%d bytes kept of 200", size)
	}
	if kept[0] != lines[0] || kept[len(kept)-1] != lines[29] {
		t.Errorf("the first or the last note went: %q", kept)
	}
	for _, l := range kept {
		if !slices.Contains(lines, l) {
			t.Errorf("a note was cut in two: %q", l)
		}
	}
	if got := trimNotes("- "+strings.Repeat("x", 300)+"\n- "+strings.Repeat("y", 300), 200); len(got) > 200 || !strings.HasPrefix(got, "- x") || !strings.HasSuffix(got, "y") {
		t.Errorf("two long notes: %q", got)
	}
}

func TestWhichNotesAreAdded(t *testing.T) {
	for _, c := range []struct {
		text string
		cut  bool
		want string
	}{
		{"- one\n- two", false, "- one|- two"},
		{"- one\n- tw", true, "- one"},
		{"- one", true, "- one"},
		{"Here are the notes:\n- one\n* two\n• three", false, "- one|* two|• three"},
		{"one\ntwo", false, "one|two"},
		{"```\n  - one  \n```\n\n-\n- None.", false, "- one"},
		{"none", false, ""},
	} {
		if got := strings.Join(noteLines(c.text, c.cut), "|"); got != c.want {
			t.Errorf("%q: %q, want %q", c.text, got, c.want)
		}
	}
	if got := addNotes("- a\n - b", "- a\n- c\n\n- b\n- c"); got != "- a\n - b\n- c" {
		t.Errorf("added: %q", got)
	}
	if got := addNotes("", "- a\n- b"); got != "- a\n- b" {
		t.Errorf("the first notes: %q", got)
	}
}

// The request for notes fits its room: what the person wrote is shortened last, and the oldest messages go when all are short.
func TestRequestForNotesFits(t *testing.T) {
	msg := func(role, mark string, n int) ChatMessage {
		return ChatMessage{Role: role, Content: mark + strings.Repeat("w", n) + mark}
	}
	msgs := []ChatMessage{msg("user", "A", 1000), msg("assistant", "B", 1000), msg("user", "C", 1000), msg("assistant", "D", 700)}
	msgs[2].auto = true
	all := summaryRequest("", msgs, 100000)
	if !strings.Contains(all, "User: A"+strings.Repeat("w", 1000)+"A") || !strings.Contains(all, "Report: C") || !strings.Contains(all, "Assistant: D"+strings.Repeat("w", 700)+"D") {
		t.Error("with room for all, a message was cut or nobody's")
	}
	if strings.Contains(all, strings.Repeat("w", 900)+"B") || !strings.HasSuffix(all, notesAsk) || !strings.HasPrefix(all, "Messages to take notes of:") {
		t.Error("a long answer went along whole, or the request lost its frame")
	}
	for _, room := range []int{700, 1200, 2000, 3000} {
		for _, prev := range []string{"", "- " + strings.Repeat("n", 300)} {
			got := summaryRequest(prev, msgs, room)
			if n := len(got) - len(notesAsk); n > room {
				t.Errorf("room %d: %d bytes", room, n)
			} else if room >= 2000 && n < room/2 {
				t.Errorf("room %d: only %d bytes used", room, n)
			}
			if !strings.Contains(got, "D") || prev != "" && !strings.HasPrefix(got, "Notes so far:\n"+prev) {
				t.Errorf("room %d: the newest message or the notes so far went", room)
			}
			if n := strings.Count(got, "[…]"); room == 2000 && prev == "" && (n < 3 || !strings.Contains(got, "User: A")) {
				t.Errorf("room %d: %d messages shortened, and the oldest one is gone too early", room, n)
			}
		}
	}
	if got := summaryRequest("", msgs[:1], 10); !strings.Contains(got, "User: A") {
		t.Error("the only message was left out")
	}
}

// The passages that go with a new question: those that share its telling words, each only once, in order and within the room.
func TestWhichPassagesComeBack(t *testing.T) {
	user := func(s string) ChatMessage { return ChatMessage{Role: "user", Content: s} }
	msgs := []ChatMessage{
		user("The boat is called Marigold and lies at pier seven."),
		{Role: "assistant", Content: "Noted, a fine name for a vessel."},
		user("Our plumber Ottavio charges eighty an hour."),
		{Role: "user", auto: true, Content: "The nightly backup of the greenhouse finished."},
		user("My sister prefers tulips."),
		user("The weather was grey for a week."),
		user("We ate soup on Tuesday."),
	}
	if got := excerpts(msgs, "Where does Marigold lie?", 2000); !strings.Contains(got, "[User] The boat is called Marigold") || strings.Contains(got, "plumber") || strings.Contains(got, "soup") {
		t.Errorf("the boat: %q", got)
	}
	if got := excerpts(msgs, "What did the greenhouse backup say?", 2000); !strings.HasPrefix(got, "[Report] ") {
		t.Errorf("a report: %q", got)
	}
	if got := excerpts(msgs, "Was that a fine vessel?", 2000); !strings.HasPrefix(got, "[Assistant] ") {
		t.Errorf("an answer: %q", got)
	}
	both := excerpts(msgs, "Does Ottavio know Marigold?", 2000)
	if i, j := strings.Index(both, "Marigold"), strings.Index(both, "Ottavio"); i < 0 || j < i {
		t.Errorf("both, in their order: %q", both)
	}
	for _, room := range []int{-1, 0, 10} {
		if got := excerpts(msgs, "Marigold", room); got != "" {
			t.Errorf("room %d: %q", room, got)
		}
	}
	one := "[User] " + msgs[0].Content + "\n"
	if got := excerpts(msgs, "Marigold", len(one)); got != one {
		t.Errorf("a passage that just fits: %q", got)
	}
	if got := excerpts(msgs, "Marigold", len(one)-1); got != "" {
		t.Errorf("a passage one byte too long: %q", got)
	}
	if excerpts(msgs, " ", 2000) != "" || excerpts(msgs, "zeppelin", 2000) != "" {
		t.Error("passages for no question, or for a word nobody said")
	}
	twice := append([]ChatMessage{msgs[0]}, msgs...)
	if got := excerpts(twice, "Marigold", 2000); strings.Count(got, "Marigold") != 1 {
		t.Errorf("said twice, given twice: %q", got)
	}
	// Room for one: a passage with a new word is worth more than a second one with the same word.
	msgs = append(msgs, user("Marigold needs paint."), user("Marigold was built in Genoa."))
	if got := excerpts(msgs, "Marigold plumber", 230); !strings.Contains(got, "plumber") {
		t.Errorf("the passages about the boat kept the plumber out: %q", got)
	}
}
