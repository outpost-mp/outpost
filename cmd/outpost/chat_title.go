package main

import (
	"context"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// A new chat starts with its first message cut to 60 characters as the title. After the
// first answer, the model that gave it is asked once for a short real title, as the
// big chat apps do. Any failure keeps the cut-down title.

// autoTitleOff switches the title call off; the tests that count a chat's model calls turn it off.
var autoTitleOff atomic.Bool

const chatTitleAsk = "Give this conversation a title of 3 to 6 words that says what it is about. " +
	"Reply with the title only: no quotes, no full stop, no explanation."

// cleanChatTitle turns a model's reply into a title, or "" when it is not usable.
func cleanChatTitle(s string) string {
	s = strings.TrimSpace(plainText(s))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "Title:"), "title:"))
	s = strings.Trim(s, "\"'`*#“”‘’«»„「」『』《》 ")
	s = strings.TrimRight(s, ".:;,。．：；，、؛،।")
	least := 3
	if r, _ := utf8.DecodeRuneInString(s); gramLen(r) > 0 {
		least = 2 // two characters are a whole word in Chinese
	}
	if n := utf8.RuneCountInString(s); n < least || n > 80 || len(strings.Fields(s)) > 12 {
		return ""
	}
	return chatTitle(s)
}

// maybeAutoTitle asks for the title of a chat whose title is still the automatic one.
// hist is the conversation the answer was given to. It runs in the background and
// asks once per chat, and again after the next answer when that call failed.
func (c *Controller) maybeAutoTitle(ch *Chat, hist []ChatMessage, answer string) {
	ch.mu.Lock()
	if autoTitleOff.Load() || !ch.AutoTitle || strings.TrimSpace(answer) == "" {
		ch.mu.Unlock()
		return
	}
	ch.AutoTitle = false
	node, model, old := ch.aff.node, ch.aff.model, ch.Title
	ch.mu.Unlock()
	if node == "" {
		return
	}
	if first := lastUserText(hist); c.slowReader(node, model) && first != "" {
		// Only what the title is about: the whole prompt again would keep a slow node (chat_slow.go) from the next message.
		hist = []ChatMessage{{Role: "user", Content: "The person wrote:\n" + clip(first, 600) + "\n\nThe answer was:\n" + clip(answer, 600) + "\n\n" + chatTitleAsk}}
	} else {
		hist = append(append([]ChatMessage(nil), hist...), ChatMessage{Role: "assistant", Content: answer}, ChatMessage{Role: "user", Content: chatTitleAsk})
	}
	go func() {
		ctx, cancel := context.WithTimeout(forItem(context.Background(), ch.ID), 90*time.Second) // forItem: the record goes with the chat
		defer cancel()
		spec := InferenceSpec{Messages: fitHistory(hist, (c.nodeCtx(node)-64)*3), Params: InferenceParams{MaxTokens: 32, NoThink: true}}
		out, err := c.runInferenceJob(ctx, node, spec, "Chat: title", time.Minute)
		if err != nil || out == nil {
			// Not answered, such as a slow node that was busy with the next message: the next answer asks again.
			ch.mu.Lock()
			if ch.Title == old {
				ch.AutoTitle = true
				ch.saveLocked()
			}
			ch.mu.Unlock()
			return
		}
		t := cleanChatTitle(out.Text)
		if t == "" {
			return
		}
		ch.mu.Lock()
		if ch.Title == old { // the user has not renamed it meanwhile
			ch.Title = t
			ch.saveLocked()
		}
		ch.mu.Unlock()
		taskLive.changed("chat_" + ch.ID)
	}()
}
