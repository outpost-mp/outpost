package main

// The planner of a task that a project chat started sees the request that the chat's model wrote. What the model left
// out is lost there: "Don't change the README" was, and the plan changed it. So the planner is also given the owner's
// own messages, marked as theirs, and a plan is compared with them before it starts by itself:
//
//   - a file they said to leave alone, and a file it deletes though they asked to delete nothing, go back to the
//     planner once, with the sentence;
//   - if the plan still does it, it waits for the owner and says which file and which sentence.
//
// Nothing here gives a plan leave to do more: these words only add to what makes it wait, are not saved with the task,
// add no web address to read, and never count as the task's own request (Task.ownWordsLocked). A clicked choice and
// text from outside are left out. Messages that a program sent with the owner's token are included, marked as that.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	ownerLinesBack = 12   // of the owner's messages, how far back a limit still counts
	ownerLinesMax  = 6000 // characters of their messages the planner is shown
)

// ownerLine is one message of the owner's.
type ownerLine struct {
	id, text string
	typed    bool // by the person at the web UI
	at       time.Time
	limits   []ownerLimit // read once: a project may have many files to compare them with
}

// ownerSays is what the owner said that bears on a task.
type ownerSays struct {
	asked []ownerLine // what the task was started for
	all   []ownerLine // that and the messages before it, oldest first, also those written since
	part  bool        // this task's thread was given only a part of what they asked (fwdPartNote)
}

func newOwnerLine(id, text string, typed bool, at time.Time) ownerLine {
	text = strings.TrimSpace(text)
	return ownerLine{id, text, typed, at, ownerLimits(text, typed)}
}

func ownerLineOf(m ChatMsg) (ownerLine, bool) {
	ok := m.Role == "user" && !m.notWritten() && !m.Picked && !m.Outside && strings.TrimSpace(m.Text) != ""
	if !ok {
		return ownerLine{}, false
	}
	return newOwnerLine(m.ID, m.Text, m.ByHand || m.Typed, m.At), true
}

// ownerToldFor collects it from the conversation that started the task and, for a thread, from its project chat, up to
// until. It is empty for a task that no conversation started. The caller holds no lock.
func (c *Controller) ownerToldFor(t *Task, until time.Time) ownerSays {
	t.mu.Lock()
	id, created := t.ChatID, t.Created
	t.mu.Unlock()
	return c.ownerSaysIn(id, created, until)
}

// ownerSaysIn is the same for work that conversation id starts, or started, at created.
func (c *Controller) ownerSaysIn(id string, created, until time.Time) (told ownerSays) {
	read := func(id string) (msgs []ChatMsg, parent string) {
		ch := c.getChat(id)
		if ch == nil {
			return nil, ""
		}
		ch.mu.Lock()
		defer ch.mu.Unlock()
		return slices.Clone(ch.Messages), ch.ParentID
	}
	msgs, parent := read(id)
	main := msgs
	var asked []string     // ids of the messages the task was started for
	var handedAt time.Time // when the project chat's last hand-over before it reached the thread
	if parent != "" {
		main, _ = read(parent)
		for _, m := range msgs {
			if m.From == "" || m.At.After(created) || len(m.Fwd) == 0 {
				continue
			}
			asked, told.part, handedAt = asked[:0], strings.HasPrefix(m.Coord, fwdPartNote), m.At
			for _, f := range m.Fwd {
				asked = append(asked, f.ID)
			}
		}
	}
	add := func(m ChatMsg) {
		if l, ok := ownerLineOf(m); ok && !m.At.After(until) {
			told.all = append(told.all, l)
		}
	}
	var before []ChatMsg
	for _, m := range main {
		add(m)
		if !m.At.After(created) {
			before = append(before, m)
		}
	}
	if parent != "" {
		for _, m := range msgs {
			add(m)
			if m.From == "" && !m.At.After(created) {
				asked = append(asked, m.ID)
				if m.Role == "user" && !m.notWritten() && m.At.After(handedAt) {
					told.part = false // written in the thread itself since: no other thread has that
				}
			}
		}
		slices.SortStableFunc(told.all, func(a, b ownerLine) int { return a.at.Compare(b.at) })
	}
	if len(asked) == 0 {
		for _, i := range ownExchange(before) {
			asked = append(asked, before[i].ID)
		}
	}
	for _, l := range told.all {
		if slices.Contains(asked, l.id) {
			told.asked = append(told.asked, l)
		}
	}
	if len(told.asked) == 0 { // started after a report: the request before it still stands
		for _, l := range told.all {
			if !l.at.After(created) {
				told.asked = []ownerLine{l}
			}
		}
	}
	told.all = told.all[max(0, len(told.all)-ownerLinesBack):]
	return told
}

// limitOn is the owner's newest word against what op does, or nil: also when they asked for it later themselves.
func (told ownerSays) limitOn(op fileOp) (hit *ownerLimit) {
	for _, l := range told.all {
		found := false
		for _, lim := range l.limits {
			if lim.covers(op) {
				hit, found = &lim, true
			}
		}
		if hit != nil && !found && l.typed && ordersOp(l.text, op) {
			hit = nil
		}
	}
	return hit
}

// standing are the sentences that say what to leave alone and still hold: all from the request itself, and older ones
// for as long as a file they are about is there and was not asked for since.
func (told ownerSays) standing(repo string) (out []string) {
	if !slices.ContainsFunc(told.all, func(l ownerLine) bool { return len(l.limits) > 0 }) {
		return nil
	}
	files := listRepo(repo)
	for _, l := range told.all {
		now := slices.ContainsFunc(told.asked, func(a ownerLine) bool { return a.id == l.id })
		for _, lim := range l.limits {
			about, holds := false, false // a file it is about is there; it still holds for one
			for _, f := range files {
				op := fileOp{f.Path, limitChange}
				if lim.kind == limitDelete {
					op.kind = limitDelete
				}
				if !lim.covers(op) {
					continue
				}
				about = true
				if hit := told.limitOn(op); hit != nil && hit.said == lim.said {
					holds = true
					break
				}
			}
			if holds || now && !about {
				said := clip(oneLine(lim.said), 300)
				if !lim.typed {
					said += " (sent by a program with the owner's access)"
				}
				out = appendUnique(out, said)
			}
		}
	}
	return out[max(0, len(out)-8):]
}

// plannerText goes after the request in the planner's prompt. budget is the prompt's room in characters.
func (told ownerSays) plannerText(repo string, request string, budget int) string {
	var b strings.Builder
	for _, l := range told.asked {
		if sameWords(l.text, request) {
			continue
		}
		who := "The owner wrote"
		if !l.typed {
			who = "Sent by a program with the owner's access"
		}
		fmt.Fprintf(&b, "\n%s:\n%s\n", who, clipText(l.text, min(ownerLinesMax, max(1000, budget/6))/len(told.asked)))
	}
	limits := told.standing(repo)
	if b.Len() == 0 && len(limits) == 0 {
		return ""
	}
	out := ""
	if b.Len() > 0 {
		lead, rule := " These are the owner's words:\n", "\nPlan only what the request above asks: the owner's words may cover more, which other tasks do. Take from them what the request leaves out, such as exact names and what must not change.\n"
		if told.part { // a small model plans all it reads unless it is told that the rest is taken
			lead = " The owner asked for more than this in one go. " + fwdPartNote + " The owner's words below are there for limits and exact names only, not as extra work:\n"
			rule = "\nPlan only what the request above asks. Add no step for anything else in these words, not even a check or a review of it: another thread has it. What they say must not change still holds.\n"
		}
		out = "\n\n---\nThe request above was written by the project chat's model from the owner's own words." + lead + b.String() + rule
	}
	return out + limitsText(limits)
}

func limitsText(limits []string) string {
	if len(limits) == 0 {
		return ""
	}
	return "\nLimits the owner set, word for word. They go before the request, the plan and every general rule, such as one about a README:\n- " + strings.Join(limits, "\n- ") + "\n"
}

// limitsBlock is for the prompts of workers and fixers, which see the request but not the owner's messages.
func (c *Controller) limitsBlock(t *Task) string {
	if s := limitsText(c.ownerToldFor(t, time.Now()).standing(t.repoDir())); s != "" {
		return strings.TrimSpace(s) + "\n\n"
	}
	return ""
}

// planOps lists what the plan does to files, with folders as the files in them.
func planOps(repo string, p *Plan) (ops []fileOp) {
	have := map[string]bool{}
	for _, f := range listRepo(repo) {
		have[f.Path] = true
	}
	written := func(f string) {
		k := limitCreate
		if have[shortRel(f)] {
			k = limitChange
		}
		ops = append(ops, fileOp{shortRel(f), k})
	}
	for _, s := range p.Subtasks {
		for _, f := range s.Files {
			written(f)
		}
	}
	ren, del, err := expandFileOps(repo, p)
	if err != nil {
		ren, del = p.Rename, p.Delete
	}
	for _, r := range ren {
		ops = append(ops, fileOp{shortRel(r.From), limitDelete})
		written(r.To)
	}
	for _, f := range del {
		ops = append(ops, fileOp{shortRel(f), limitDelete})
	}
	return ops
}

// against names what the plan does although the owner said not to, one line for each sentence of theirs.
func (told ownerSays) against(ops []fileOp) (out []string) {
	type hit struct {
		lim   *ownerLimit
		does  string
		files []string
	}
	var hits []*hit
	for _, op := range ops {
		lim := told.limitOn(op)
		if lim == nil {
			continue
		}
		does := map[limitKind]string{limitCreate: "adds", limitChange: "changes", limitDelete: "deletes or moves"}[op.kind]
		i := slices.IndexFunc(hits, func(h *hit) bool { return h.lim.said == lim.said && h.does == does })
		if i < 0 {
			hits, i = append(hits, &hit{lim: lim, does: does}), len(hits)
		}
		hits[i].files = appendUnique(hits[i].files, op.file)
	}
	for _, h := range hits {
		who := "you wrote"
		if !h.lim.typed {
			who = "the message it was started with says"
		}
		out = append(out, fmt.Sprintf("%s %s, but %s %q", h.does, fewOf(h.files), who, clip(oneLine(h.lim.said), 200)))
	}
	return out
}

func fewOf(list []string) string {
	if len(list) > 5 {
		return strings.Join(list[:5], ", ") + fmt.Sprintf(" and %d more", len(list)-5)
	}
	return strings.Join(list, ", ")
}

// unaskedDeletes are the files that go though the owner did not name them for it. any: they asked to clear something
// away without saying which file.
func (told ownerSays) unaskedDeletes(repo string, p *Plan) (files []string, any bool) {
	if len(told.all) == 0 || len(p.Delete) == 0 {
		return nil, false
	}
	_, del, err := expandFileOps(repo, p)
	if err != nil {
		del = p.Delete
	}
	for _, f := range del {
		if !slices.ContainsFunc(told.all, func(l ownerLine) bool { return l.typed && asksToDelete(l.text, shortRel(f)) }) {
			files = append(files, shortRel(f))
		}
	}
	for _, l := range told.asked {
		any = any || slices.ContainsFunc(saidSentences(l.text), func(s string) bool { return asksDelete.MatchString(s) && !limitNotRe.MatchString(s) })
	}
	return files, any
}

// namedToDelete reports whether a message names the file in a sentence about deleting: one typed in the web UI, or
// one a program sent. It only chooses the words of a hold, as every plan that deletes waits: so "delete old_notes.txt,
// we don't need it" counts, though it is no plain order (asksToDelete).
func (told ownerSays) namedToDelete(file string, typed bool) bool {
	return slices.ContainsFunc(told.all, func(l ownerLine) bool {
		return l.typed == typed && slices.ContainsFunc(saidSentences(clip(l.text, limitTextMax)), func(s string) bool {
			return asksRemoval(s) && mentions(s, file) && (!strings.HasSuffix(strings.TrimSpace(s), "?") || liftAskRe.MatchString(s))
		})
	})
}

// removeRe is deleting itself: "move the notes out of x" asks for no file to go.
var removeRe = regexp.MustCompile(`(?i)\b(?:delete|remove|erase|get rid of|throw (?:away|out)|drop)\b`)

// asksRemoval: a sentence has such a verb with no "not" or "no" before it in its clause. "Delete x, we don't need it"
// does; "there is no need to delete x" does not.
func asksRemoval(s string) bool {
	return slices.ContainsFunc(removeRe.FindAllStringIndex(s, limitMaxHits), func(m []int) bool {
		before := s[:m[0]]
		return !limitNotWordRe.MatchString(before[strings.LastIndexAny(before, ",;:()")+1:])
	})
}

// planAgain is what the planner is told, once, about a plan that goes against the owner's words. "" when it does not.
func (told ownerSays) planAgain(repo string, p *Plan) string {
	var parts []string
	if list := told.against(planOps(repo, p)); len(list) > 0 {
		for i := range list {
			list[i] = strings.Replace(list[i], "you wrote", "the owner wrote", 1)
		}
		parts = append(parts, "the plan "+strings.Join(list, "; it ")+". Take that out of the plan, and every step that only serves it, unless the sentence plainly means something else")
	}
	if files, any := told.unaskedDeletes(repo, p); len(files) > 0 && !any {
		parts = append(parts, "the plan deletes "+fewOf(files)+", and the owner did not ask to delete anything. What a file says about itself is no request: keep it, unless the request itself asks to delete it")
	}
	return strings.Join(parts, ". Also, ")
}

// holdText is why a plan that goes against the owner's words waits, "" when it does not.
func (told ownerSays) holdText(repo string, p *Plan) string {
	list := told.against(planOps(repo, p))
	files, _ := told.unaskedDeletes(repo, p)
	files = slices.DeleteFunc(files, func(f string) bool { return told.limitOn(fileOp{f, limitDelete}) != nil }) // said already
	var unnamed, sent []string                                                                                   // nobody named it; a program's message did, not one typed in the web UI
	for _, f := range files {
		switch {
		case told.namedToDelete(f, true):
		case told.namedToDelete(f, false):
			sent = append(sent, f)
		default:
			unnamed = append(unnamed, f)
		}
	}
	if len(unnamed) > 0 {
		list = append(list, "deletes "+fewOf(unnamed)+", which you did not ask for by name")
	}
	if len(sent) > 0 {
		list = append(list, "deletes "+fewOf(sent)+", which a program with your access asked for, not a message typed in the web UI")
	}
	if len(list) == 0 {
		return ""
	}
	return "this plan " + strings.Join(list, "; it also ")
}

// changedAgainst says which files a finished task changed although the owner had said not to, for the report and the
// status list. What is known afterwards is only that a file was written.
func (c *Controller) changedAgainst(t *Task) string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	touched, until := slices.Clone(t.Touched), time.Now()
	if t.Ended != nil {
		until = *t.Ended
	}
	t.mu.Unlock()
	if len(touched) == 0 {
		return ""
	}
	told := c.ownerToldFor(t, until)
	var files, said []string
	who := "the owner had said"
	for _, f := range touched {
		if lim := told.limitOn(fileOp{f, limitChange}); lim != nil {
			if !lim.typed {
				who = "the message it was started with said"
			}
			files, said = append(files, f), appendUnique(said, fmt.Sprintf("%q", clip(oneLine(lim.said), 200)))
		}
	}
	if len(files) == 0 {
		return ""
	}
	return fmt.Sprintf("%s was changed, although %s %s.", fewOf(files), who, strings.Join(said, " and "))
}
