package main

// Reactions: the owner marks an answer 👍 or 👎 (and may say what went wrong).
// The mark is kept on the message in the chat file on the controller, never on a
// node. The next answers in that chat are told about recent marks (a short
// block in the system prompt), and a 👎 with a note offers the usual
// "Remember" suggestion so the lesson can become a Memory fact.

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// The reactions on offer, from the right-click menu on an answer. The first
// three are good marks, the last two bad ones.
var reactGood = []string{"👍", "❤️", "🎉"}
var reactBad = []string{"👎", "😕"}

func reactKind(e string) string {
	for _, x := range reactGood {
		if x == e {
			return reactUp
		}
	}
	for _, x := range reactBad {
		if x == e {
			return reactDown
		}
	}
	return ""
}

const (
	reactUp       = "up"
	reactDown     = "down"
	maxReactNote  = 300
	reactKeepDown = 4 // most recent 👎 told to the model
	reactKeepUp   = 2 // most recent 👍
)

// handleChatReact sets or clears the reaction on an answer: {"msg_id", "react": one of the emojis above or "", "note"}.
func (c *Controller) handleChatReact(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MsgID string `json:"msg_id"`
		React string `json:"react"`
		Note  string `json:"note"`
	}
	ch := c.chatForChange(w, r, &req)
	if ch == nil {
		return
	}
	if req.React != "" && reactKind(req.React) == "" {
		writeJSON(w, 400, map[string]string{"error": "that reaction is not one of the choices"})
		return
	}
	note := ""
	if reactKind(req.React) == reactDown {
		note = clipText(strings.TrimSpace(req.Note), maxReactNote)
	}
	ch.mu.Lock()
	i := ch.msgIndex(req.MsgID)
	if i < 0 || ch.Messages[i].Role != "assistant" {
		ch.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("answer")})
		return
	}
	m := &ch.Messages[i]
	if m.SuggestRule && m.Suggest == m.ReactNote && note != m.ReactNote {
		m.Suggest, m.SuggestRule = "", false // the offer to remember it was about the note as it was
	}
	m.React, m.ReactNote = req.React, note
	if note != "" && m.Suggest == "" && c.memorySuggestOn() {
		m.Suggest, m.SuggestRule = note, true
	}
	ch.saveLocked()
	ch.mu.Unlock()
	taskLive.changed("chat_" + ch.ID)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// reactionPrompt tells the model how its recent answers in this chat were
// received. Called with ch.mu held. Empty when nothing was marked.
func reactionPrompt(ch *Chat) string {
	var down, up []string
	for i := len(ch.Messages) - 1; i >= 0; i-- {
		m := ch.Messages[i]
		kind := reactKind(m.React)
		if m.Role != "assistant" || kind == "" {
			continue
		}
		ask := ""
		for j := i - 1; j >= 0; j-- {
			if ch.Messages[j].Role == "user" {
				ask = ch.Messages[j].Text
				break
			}
		}
		line := fmt.Sprintf("- (%s) Request: %q. Your answer began: %q", m.React, clipText(strings.Join(strings.Fields(ask), " "), 160), clipText(strings.Join(strings.Fields(m.Text), " "), 160))
		if kind == reactDown && len(down) < reactKeepDown {
			if m.ReactNote != "" {
				line += ". The user said: " + clipText(m.ReactNote, maxReactNote)
			}
			down = append(down, line)
		} else if kind == reactUp && len(up) < reactKeepUp {
			up = append(up, line)
		}
	}
	if len(down)+len(up) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nFeedback the user gave on your earlier answers in this chat (most recent first). Avoid what they disliked and keep doing what they liked:")
	if len(down) > 0 {
		b.WriteString("\nDisliked:\n" + strings.Join(down, "\n"))
	}
	if len(up) > 0 {
		b.WriteString("\nLiked:\n" + strings.Join(up, "\n"))
	}
	return b.String()
}

// errInstructionsFull: the rule would have been cut off at the end of the instructions, without a word.
var errInstructionsFull = errors.New("the instructions are full, so the rule does not fit: shorten them first, or save the rule to memory instead")

// addRuleToInstructions appends a rule to the standing instructions of a chat,
// or of its project when it is a project conversation (where instructions reach
// the planner of every task too). byOwner: the project's owner asks for it at the web UI. It returns where it went.
func (c *Controller) addRuleToInstructions(ch *Chat, rule string, byOwner bool) (string, error) {
	rule = "- " + strings.TrimSpace(rule)
	if p := c.getProject(ch.ProjectID); ch.ProjectID != "" && p != nil {
		p.mu.Lock()
		old, oldOthers := p.Instructions, p.InstrOthers
		text := strings.TrimSpace(old + "\n" + rule)
		if clipInstructions(text) != text {
			p.mu.Unlock()
			return "", errInstructionsFull
		}
		p.Instructions = text
		p.instrWrittenLocked(byOwner, false)
		p.mu.Unlock()
		if err := p.save(); err != nil {
			p.mu.Lock()
			if p.Instructions == text { // the card stays up, so a second press must not add the rule twice
				p.Instructions, p.InstrOthers = old, oldOthers
			}
			p.mu.Unlock()
			return "", err
		}
		c.projectEvent(p, "instructions", "Updated project instructions")
		return "project instructions", nil
	}
	ch.mu.Lock()
	text := strings.TrimSpace(ch.Instructions + "\n" + rule)
	if clipChatInstructions(text) != text {
		ch.mu.Unlock()
		return "", errInstructionsFull
	}
	ch.Instructions = text
	ch.saveLocked()
	ch.mu.Unlock()
	taskLive.changed("chat_" + ch.ID)
	return "this chat's instructions", nil
}
