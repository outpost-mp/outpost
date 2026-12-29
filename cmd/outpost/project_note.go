package main

// What the owner writes in a thread is answered there. The project chat gets one light line about it, so that it
// knows what was said and the owner finds the place again. No model is asked, nothing is answered, and the chat does
// not count as new. The line is on an answer of its own (ChatMsg.Heard): its text is for the project chat's model.

import (
	"fmt"
	"strings"
)

// HeardNote is that line: what the owner wrote in a thread, newest last, and how the thread answered the newest.
type HeardNote struct {
	Thread string   `json:"thread"`
	Title  string   `json:"title"`
	Said   []string `json:"said"`
	Picked bool     `json:"picked,omitempty"` // the newest is a click on one of the thread's choices
	Did    string   `json:"did,omitempty"`    // for the page; the model gets it only when it holds no outside text
}

const (
	heardMax     = 3 // of the owner's messages, when they go on writing in the same thread
	heardSaidLen = 240
)

func (h *HeardNote) text(outside bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[From Outpost: for your information, already answered in the thread] In the thread %q (%s) the owner wrote:\n", h.Title, h.Thread)
	for _, s := range h.Said {
		b.WriteString("- " + s + "\n")
	}
	if h.Did != "" && !outside {
		b.WriteString("The thread's answer begins: " + h.Did + "\n")
	}
	return b.String() + "(End of the note.)"
}

// ownerAskedLocked is what the owner typed in the thread itself when that is what the last answer is to, or "".
// picked: they clicked a choice, whose words are the thread's model's. th.mu is held.
func ownerAskedLocked(th *Chat) (said string, picked bool) {
	for i := len(th.Messages) - 1; i >= 0; i-- {
		if m := th.Messages[i]; m.Role == "user" {
			if m.notWritten() || m.Card || m.Known != nil {
				return "", false
			}
			return firstNonEmpty(strings.TrimSpace(m.Text), "(a picture or a file)"), m.Picked
		}
	}
	return "", false
}

// threadHeard tells the project chat about an answer that is not reported to it (reportsUp).
func (c *Controller) threadHeard(th *Chat, msg ChatMsg) {
	if msg.Error == "stopped" {
		return
	}
	th.mu.Lock()
	said, picked := ownerAskedLocked(th)
	parent := th.ParentID
	h := HeardNote{Thread: th.ID, Title: th.Title, Picked: picked, Did: statusLine(msg.Text)}
	outside := msg.Outside || recentOutsideLocked(th)
	th.mu.Unlock()
	if said == "" || parent == "" {
		return
	}
	if msg.Error != "" {
		h.Did = "It could not answer."
	}
	said = clip(oneLine(said), heardSaidLen)
	switch {
	case picked && outside:
		said = "one of the choices the thread offered" // the words may come from a page it read
	case picked:
		said += " (a choice the thread offered)"
	}
	go c.postWhenFree(parent, func() *ChatMsg {
		n := h
		n.Said = []string{said}
		return &ChatMsg{Text: n.text(outside), Heard: &n}
	})
}

// addHeardLocked puts such a line in the project chat. While nothing else was said there, the line of the same thread
// is written again instead of adding one for every message. ch.mu is held.
func (ch *Chat) addHeardLocked(m *ChatMsg) {
	if n := len(ch.Messages); n > 0 {
		if old := ch.Messages[n-1].Heard; old != nil && old.Thread == m.Heard.Thread {
			quotes := m.Heard.Did != "" && strings.Contains(m.Text, m.Heard.Did)
			m.Heard.Said = append(append([]string(nil), old.Said...), m.Heard.Said...)
			m.Heard.Said = m.Heard.Said[max(0, len(m.Heard.Said)-heardMax):]
			m.Text = m.Heard.text(!quotes)
			m.Catch = ch.Messages[n-1].Catch
			ch.Messages = ch.Messages[:n-1]
		}
	}
	ch.Messages = append(ch.Messages, *m)
}
