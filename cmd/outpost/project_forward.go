package main

// What a thread gets from the project chat: the owner's own messages, word for word with their files, and beside them
// what the project chat adds (how it reads the request, context, what to look out for). The page shows the two apart
// (ChatMsg.Fwd and ChatMsg.Coord); the thread's model reads both in ChatMsg.Text.

import (
	"slices"
	"strings"
	"time"
	"unicode"
)

// FwdMsg is a message the owner wrote in the project chat, as it was passed on to a thread.
type FwdMsg struct {
	ID   string    `json:"id"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
	// Own: a person wrote or clicked it at the web UI, so it answers a question (ownReplyAt). Typed: they wrote it.
	Own   bool `json:"own,omitempty"`
	Typed bool `json:"typed,omitempty"`
}

const (
	maxFwdMsgs  = 4 // of the owner's messages that go along with one hand-over
	fwdPartNote = "Do only this part here; the rest of the message is being handled elsewhere."
	fwdNotesTag = "[Notes from the project chat, not the owner's words]"
)

// ownExchange picks the owner's messages a hand-over answers, oldest first: the newest one, and the ones before it
// when each only answered a question of the project chat ("yes, the second one" says nothing alone). It is empty when
// the project chat acts on a report instead. The indices are places in msgs.
func ownExchange(msgs []ChatMsg) []int {
	var out []int
	for i := len(msgs) - 1; i >= 0 && len(out) < maxFwdMsgs; i-- {
		m := msgs[i]
		if m.Role == "user" {
			if len(m.Tasks)+len(m.Threads) > 0 && len(out) == 0 {
				continue // started with the Task choice, maybe while the answer was being written
			}
			if m.Auto != "" || m.From != "" || len(m.Tasks)+len(m.Threads) > 0 {
				break
			}
			out = append(out, i)
			continue
		}
		if len(out) == 0 || m.Known != nil || m.Heard != nil {
			continue
		}
		if len(m.Threads)+len(m.Tasks) > 0 || m.Error != "" || !asksBack(m.Text) {
			break
		}
	}
	slices.Reverse(out)
	return out
}

// asksBack reports whether an answer ends with a question, or with one and its choices.
func asksBack(text string) bool {
	if _, _, ok := splitAsk(text); ok {
		return true
	}
	return strings.HasSuffix(strings.TrimRight(strings.TrimSpace(text), "*_` )\""), "?")
}

// forwarded returns the owner's messages of the exchange for a thread. A picture sent without words has none to pass on.
func forwarded(msgs []ChatMsg) []FwdMsg {
	var out []FwdMsg
	for _, i := range ownExchange(msgs) {
		if t := strings.TrimSpace(msgs[i].Text); t != "" {
			out = append(out, FwdMsg{ID: msgs[i].ID, Text: t, At: msgs[i].At, Own: msgs[i].byPerson(), Typed: msgs[i].byPerson() && !msgs[i].Picked})
		}
	}
	return out
}

// sameWords compares two texts by their letters and digits only.
func sameWords(a, b string) bool {
	plain := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, s)
	}
	return plain(a) == plain(b)
}

// handOver puts the owner's words and the project chat's notes into one message for a thread. part says that the
// request was split over more than one thread. Notes that only repeat the owner are left out.
func (m *ChatMsg) handOver(own []FwdMsg, notes string, part bool) {
	notes = strings.TrimSpace(notes)
	words := make([]string, 0, len(own))
	for _, f := range own {
		words = append(words, f.Text)
	}
	all := strings.Join(words, "\n\n")
	if all == "" {
		m.Text, m.Coord = notes, notes
		return
	}
	if rest, ok := strings.CutPrefix(notes, all); ok && (rest == "" || strings.HasPrefix(rest, "\n")) {
		notes = strings.TrimSpace(rest)
	}
	if sameWords(notes, all) {
		notes = ""
	}
	if part {
		notes = strings.TrimSpace(fwdPartNote + "\n\n" + notes)
	}
	m.Fwd, m.Coord, m.Text = own, notes, all
	if notes != "" {
		m.Text += "\n\n" + fwdNotesTag + "\n" + notes
	}
}

// addNote adds a line from Outpost, for the model and on the page.
func (m *ChatMsg) addNote(s string) {
	m.Text += "\n\n" + s
	m.Also = strings.TrimSpace(m.Also + "\n\n" + s)
}

// asked is what a message from the project chat asks of its thread: the project chat's words for it, which name only
// this thread's part, or else the owner's. Outpost's own lines (Also) ask for nothing.
func (m ChatMsg) asked() string {
	if s := strings.TrimSpace(strings.TrimPrefix(m.Coord, fwdPartNote)); s != "" {
		return s
	}
	if m.Also != "" {
		return strings.TrimSpace(strings.TrimSuffix(m.Text, m.Also))
	}
	return m.Text
}

// ownerInThreadLocked is what the owner last wrote in a thread itself, for the project chat, which was not asked and
// does not answer it. "" when nothing. th.mu is held.
func ownerInThreadLocked(th *Chat) string {
	for i := len(th.Messages) - 1; i >= 0; i-- {
		if m := th.Messages[i]; m.Role == "user" && !m.notWritten() && m.Text != "" {
			return m.Text
		}
	}
	return ""
}
