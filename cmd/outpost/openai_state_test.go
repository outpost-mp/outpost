package main

import (
	"strconv"
	"strings"
	"testing"
)

// API-2: stored /v1 conversations were limited by number and age only, so 200 answers with pictures could hold
// gigabytes for a day. They now share a byte budget, and the oldest go first.
func TestV1StateByteBudget(t *testing.T) {
	var s v1StateStore
	// One 30 MiB picture, as a vision client sends it (the same string in every entry here, so the test itself
	// stays small; the store counts it once per entry, as it would for separate uploads).
	pic := "data:image/png;base64," + strings.Repeat("A", 30<<20)
	conv := func(i int) []ChatMessage {
		return []ChatMessage{{Role: "user", Content: "what is in picture " + strconv.Itoa(i) + "?", Images: []string{pic}},
			{Role: "assistant", Content: "a cat", ToolCalls: make([]WireToolCall, 1)}}
	}
	if got := v1MessagesSize(conv(0)); got < len(pic) || got > len(pic)+1024 {
		t.Fatalf("a %d byte conversation is counted as %d", len(pic), got)
	}
	for i := 0; i < 40; i++ {
		s.save("resp-"+strconv.Itoa(i), "owner", conv(i))
		sum := 0
		for _, e := range s.m {
			sum += v1MessagesSize(e.messages)
		}
		if sum != s.total || sum > v1StateBytes {
			t.Fatalf("after %d answers the store holds %d bytes (counted %d), over the budget of %d", i+1, sum, s.total, v1StateBytes)
		}
	}
	keep := v1StateBytes / v1MessagesSize(conv(0)) // 8 of 30 MiB fit in 256 MiB
	if len(s.m) != keep {
		t.Fatalf("%d answers kept, want %d", len(s.m), keep)
	}
	// The newest are the ones kept; the oldest answer the same way as an unknown id.
	for i := 0; i < 40; i++ {
		_, err := s.history("resp-"+strconv.Itoa(i), "owner")
		if (err == nil) != (i >= 40-keep) {
			t.Errorf("answer %d of 40: %v", i, err)
		}
	}
	// Saving under an id again replaces it without counting it twice; a conversation larger than the whole
	// budget is not kept and pushes nothing out.
	before := s.total
	s.save("resp-39", "owner", conv(39))
	if s.total != before || len(s.m) != keep {
		t.Errorf("saved again: %d bytes and %d answers, want %d and %d", s.total, len(s.m), before, keep)
	}
	var pics []string
	for i := 0; i <= v1StateBytes/len(pic); i++ {
		pics = append(pics, pic)
	}
	s.save("too-big", "owner", []ChatMessage{{Role: "user", Images: pics}})
	if _, err := s.history("too-big", "owner"); err == nil || len(s.m) != keep || s.total != before {
		t.Errorf("a conversation over the whole budget: %v, %d answers, %d bytes", err, len(s.m), s.total)
	}

	// Small conversations are limited by number as before, and every one of the newest 200 can be continued.
	var small v1StateStore
	for i := 0; i < v1StateMax+20; i++ {
		small.save("id"+strconv.Itoa(i), "o", []ChatMessage{{Role: "user", Content: "hello " + strconv.Itoa(i)}})
	}
	if len(small.m) != v1StateMax {
		t.Fatalf("%d small answers kept, want %d", len(small.m), v1StateMax)
	}
	for i := 0; i < v1StateMax+20; i++ {
		h, err := small.history("id"+strconv.Itoa(i), "o")
		if (err == nil) != (i >= 20) || (err == nil && h[0].Content != "hello "+strconv.Itoa(i)) {
			t.Errorf("small answer %d: %v %+v", i, err, h)
		}
	}
}
