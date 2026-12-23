package main

import (
	"errors"
	"sync"
	"time"
)

// Stateful chat on /v1/chat/completions: a client may send "previous_response_id" (the "id" of an earlier
// answer) and then only the new messages; the controller puts the earlier conversation in front. The
// conversations live in controller memory only (nothing on nodes, nothing on disk), expire after v1StateTTL
// and are kept for at most v1StateMax answers and v1StateBytes of text and pictures in all, so a restart or a
// long pause means the client resends its history ("store": false opts a request out). An answer can only be
// continued by the token owner who got it.
const (
	v1StateTTL   = 24 * time.Hour
	v1StateMax   = 200
	v1StateBytes = 256 << 20 // 200 conversations with pictures (one request may be 32 MiB) would be gigabytes
)

type v1Saved struct {
	owner    string
	messages []ChatMessage // the whole conversation including the answer
	at       time.Time
	size     int    // v1MessagesSize(messages)
	seq      uint64 // order of saving: the clock can give two saves the same time
}

type v1StateStore struct {
	mu    sync.Mutex
	m     map[string]*v1Saved
	total int    // the sizes of everything in m
	seq   uint64 // saves so far
}

// v1MessagesSize is the memory a conversation holds, near enough: its text, pictures (data URIs) and tool
// calls. Turns of one conversation share their strings, so the sum over saved answers counts an early picture
// once per answer; the budget is then reached sooner, never later.
func v1MessagesSize(msgs []ChatMessage) int {
	n := 0
	for _, m := range msgs {
		n += 64 + len(m.Role) + len(m.Content) + len(m.Reasoning) + len(m.ToolCallID)
		for _, im := range m.Images {
			n += len(im)
		}
		for _, tc := range m.ToolCalls {
			n += len(tc.ID) + len(tc.Function.Name) + len(tc.Function.Arguments)
		}
	}
	return n
}

var errV1StateGone = errors.New("previous_response_id is unknown or has expired; send the whole conversation again")

// history returns the saved conversation for id when owner may continue it.
func (s *v1StateStore) history(id, owner string) ([]ChatMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.m[id]
	if e == nil || time.Since(e.at) > v1StateTTL || ownerID(e.owner) != ownerID(owner) {
		return nil, errV1StateGone // someone else's answer looks the same as a missing one
	}
	return append([]ChatMessage(nil), e.messages...), nil
}

// save keeps the conversation under id, dropping expired entries and then the oldest ones over the cap on
// answers or on bytes. A conversation larger than the whole byte budget is not kept.
func (s *v1StateStore) save(id, owner string, msgs []ChatMessage) {
	size := v1MessagesSize(msgs)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]*v1Saved{}
	}
	drop := func(k string) {
		s.total -= s.m[k].size
		delete(s.m, k)
	}
	if _, ok := s.m[id]; ok {
		drop(id)
	}
	now := time.Now()
	for k, e := range s.m {
		if now.Sub(e.at) > v1StateTTL {
			drop(k)
		}
	}
	if size > v1StateBytes {
		return
	}
	for len(s.m) > 0 && (len(s.m) >= v1StateMax || s.total+size > v1StateBytes) {
		oldest := ""
		for k, e := range s.m {
			if oldest == "" || e.seq < s.m[oldest].seq {
				oldest = k
			}
		}
		drop(oldest)
	}
	s.seq++
	s.m[id] = &v1Saved{owner: owner, messages: msgs, at: now, size: size, seq: s.seq}
	s.total += size
}

// v1WithHistory puts a saved conversation in front of the request's own messages. System messages in the
// request replace the saved ones, so a client can change its instructions between turns.
func v1WithHistory(saved, fresh []ChatMessage) []ChatMessage {
	hasSystem := false
	for _, m := range fresh {
		if m.Role == "system" {
			hasSystem = true
		}
	}
	var out []ChatMessage
	for _, m := range saved {
		if m.Role == "system" && hasSystem {
			continue
		}
		out = append(out, m)
	}
	if hasSystem { // new instructions first, as a system message belongs at the top
		var sys []ChatMessage
		for _, m := range fresh {
			if m.Role == "system" {
				sys = append(sys, m)
			}
		}
		out = append(sys, out...)
		for _, m := range fresh {
			if m.Role != "system" {
				out = append(out, m)
			}
		}
		return out
	}
	return append(out, fresh...)
}

// v1Timings is the speed block added to chat answers (also without previous_response_id).
func v1Timings(out *InferenceOutput) map[string]any {
	return map[string]any{"prompt_tokens": out.PromptTokens, "cached_tokens": out.CachedTokens,
		"completion_tokens": out.OutputTokens, "tokens_per_second": out.TokensPerSec}
}

// v1AssistantMessage is the answer as it is saved for the next turn.
func v1AssistantMessage(out *InferenceOutput) ChatMessage {
	return ChatMessage{Role: "assistant", Content: out.Text, ToolCalls: out.ToolCalls}
}
