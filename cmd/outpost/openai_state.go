package main

import (
	"errors"
	"sync"
	"time"
)

// Stateful chat on /v1/chat/completions: a client may send "previous_response_id" (the "id" of an earlier
// answer) and then only the new messages; the controller puts the earlier conversation in front. The
// conversations live in controller memory only (nothing on nodes, nothing on disk), expire after v1StateTTL
// and are kept for at most v1StateMax answers, so a restart or a long pause means the client resends its
// history ("store": false opts a request out). An answer can only be continued by the token owner who got it.
const (
	v1StateTTL = 24 * time.Hour
	v1StateMax = 200
)

type v1Saved struct {
	owner    string
	messages []ChatMessage // the whole conversation including the answer
	at       time.Time
}

type v1StateStore struct {
	mu sync.Mutex
	m  map[string]*v1Saved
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

// save keeps the conversation under id, dropping expired entries and then the oldest ones over the cap.
func (s *v1StateStore) save(id, owner string, msgs []ChatMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]*v1Saved{}
	}
	now := time.Now()
	for k, e := range s.m {
		if now.Sub(e.at) > v1StateTTL {
			delete(s.m, k)
		}
	}
	for len(s.m) >= v1StateMax {
		oldest := ""
		for k, e := range s.m {
			if oldest == "" || e.at.Before(s.m[oldest].at) {
				oldest = k
			}
		}
		delete(s.m, oldest)
	}
	s.m[id] = &v1Saved{owner: owner, messages: msgs, at: now}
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
		for _, m := range fresh {
			if m.Role == "system" {
				out = append([]ChatMessage{m}, out...)
				break
			}
		}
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
