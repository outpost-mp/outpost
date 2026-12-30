package main

// A choice the owner clicks is their decision, also when it merges a pull request or starts a workflow. The words on
// the button are a model's, so they decide nothing: when an answer ends with such a choice, Outpost looks up what it
// would do (which pull request, branch and commit; which workflow file, branch and inputs) and shows that on the
// button in place of the model's words. The click then allows exactly that, and Outpost does it itself, without
// asking the model. Whatever is different by then (a new commit, another target branch, checks that are not green, an
// edited workflow file) brings up the usual card (projects_pr_chat.go, projects_workflow_chat.go).

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// AskAct is what a click on one choice does. A choice may have several.
type AskAct struct {
	Option   int               `json:"option"` // which choice, from 0
	Kind     string            `json:"kind"`   // toolMergePull | toolStartWorkflow
	Key      string            `json:"key"`    // everything that must still be the same (mergeKey, the grant of a start)
	Does     string            `json:"does"`   // for the owner, from Outpost's own data
	Number   int               `json:"number,omitempty"`
	Server   string            `json:"server,omitempty"`
	Workflow string            `json:"workflow,omitempty"`
	Branch   string            `json:"branch,omitempty"`
	Inputs   map[string]string `json:"inputs,omitempty"`
}

const (
	askActsWait = 20 * time.Second // an answer is not held back longer than this for its buttons
	maxAskActs  = 6
)

var onBranchRe = regexp.MustCompile(`(?i)\b(?:on|branch) (?:branch )?([^\s,=]+)`)

// mergeKey names one merge exactly.
func mergeKey(p *Project, h codeHost, pr hostPull) string {
	p.mu.Lock()
	remote := p.GitURL
	p.mu.Unlock()
	return grantID("merge-click", remote, h.Repo(), strconv.Itoa(pr.Number), pr.Base, pr.SHA)
}

// plainName is a title or name written by others as it may stand on a button: one line, nothing invisible.
func plainName(s string, n int) string {
	return clip(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, oneLine(s)), n)
}

// askActs finds what the choices at the end of an answer would merge or start. No lock is held: it asks the git server.
func (c *Controller) askActs(ctx context.Context, p *Project, uid, chatID, text string) []AskAct {
	_, q, ok := splitAsk(text)
	if !ok || !slices.ContainsFunc(q.Options, func(o string) bool {
		o = orderText(optionName(o))
		return mergeOrderRe.MatchString(o) || startOrderRe.MatchString(o)
	}) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, askActsWait)
	defer cancel()
	pp := c.newProjectPulls(ctx, p, uid, chatID)
	if pp == nil {
		return nil
	}
	var out []AskAct
	for i, o := range q.Options {
		o = orderText(optionName(o))
		var acts []AskAct
		if m := mergeOrderRe.FindStringSubmatch(o); m != nil {
			acts = pp.mergeActs(m[1], m[2])
		} else if startOrderRe.MatchString(o) {
			acts = pp.startActs(o)
		}
		if len(out)+len(acts) > maxAskActs {
			break
		}
		for _, a := range acts {
			a.Option = i
			out = append(out, a)
		}
	}
	return out
}

// mergeActs are the merges a choice names, or none unless every one of them can be done.
func (pp *projectPulls) mergeActs(which, base string) (out []AskAct) {
	h, ok := pp.c.hostFor(pp.ctx, pp.p)
	if !ok {
		return nil
	}
	var nums []int
	for _, s := range numberRe.FindAllString(which, -1) {
		if n, err := strconv.Atoi(s); err == nil && !slices.Contains(nums, n) {
			nums = append(nums, n)
		}
	}
	if len(nums) == 0 { // "Merge it": only when there is one it can be
		own, more, err := pp.c.openPulls(pp.ctx, pp.p, h)
		if err != nil || more || len(own) != 1 {
			return nil
		}
		nums = []int{own[0].Number}
	}
	if len(nums) > maxAskActs {
		return nil
	}
	pp.p.mu.Lock()
	usual := pp.p.GitBase
	pp.p.mu.Unlock()
	for _, n := range nums {
		pr, err := pp.c.getPull(pp.ctx, pp.p, h, n)
		if err != nil || !pr.Open || pr.Draft || pr.Conflicts || base != "" && pr.Base != base {
			return nil
		}
		state, _ := checkState(h.Checks(pp.ctx, pr.SHA))
		does := fmt.Sprintf("Merges #%d “%s” into %s (commit %s). Checks: %s.", n, plainName(pr.Title, 80), pr.Base, shortSHA(pr.SHA), plainName(state, 160))
		if usual != "" && pr.Base != usual {
			does += fmt.Sprintf(" This project's pull requests normally go into %s.", usual)
		}
		out = append(out, AskAct{Kind: toolMergePull, Key: mergeKey(pp.p, h, pr), Number: n, Does: does})
	}
	return out
}

// startActs is the run a choice names, when it names one workflow file and nothing that Outpost cannot place.
func (pp *projectPulls) startActs(order string) []AskAct {
	pp.p.mu.Lock()
	base := pp.p.GitBase
	pp.p.mu.Unlock()
	branch := base
	if m := onBranchRe.FindStringSubmatch(order); m != nil {
		branch = strings.TrimRight(m[1], ".!")
	}
	if branch = cleanBranch(branch); branch == "" {
		return nil
	}
	in := map[string]any{}
	for _, w := range strings.FieldsFunc(strings.TrimRight(order, ".!"), func(r rune) bool { return r == ' ' || r == ',' }) {
		if k, v, ok := strings.Cut(w, "="); ok {
			if k == "" || v == "" {
				return nil
			}
			in[k] = v
		}
	}
	inputs, shown, err := workflowInputs(in)
	if err != nil {
		return nil
	}
	for _, s := range pp.c.workflowServers(pp.p, pp.uid) {
		files, err := s.Files(pp.ctx, branch)
		if err != nil {
			continue
		}
		name := ""
		for f := range files {
			if workflowNameRe.MatchString(f) && startOrdered(order, s.name, f, branch, base, inputs) {
				if name != "" {
					return nil // it could be either
				}
				name = f
			}
		}
		if name == "" {
			continue
		}
		file, ok := workflowText(pp.ctx, s, name, branch)
		if !ok {
			return nil
		}
		does := fmt.Sprintf("Starts %s on %s, branch %s", name, s.name, branch)
		if shown != "" {
			does += ", with " + shown
		}
		return []AskAct{{Kind: toolStartWorkflow, Key: startKey(s, name, branch, file, inputs), Server: s.name, Workflow: name, Branch: branch, Inputs: inputs,
			Does: does + ". Outpost cannot undo it."}}
	}
	return nil
}

// orderedLocked is what a click on the choice text allows, when msgID is the chat's latest question. ch.mu is held.
func (ch *Chat) orderedLocked(msgID, text string) (out []AskAct) {
	i := ch.msgIndex(msgID)
	if i < 0 || ch.Messages[i].Role != "assistant" || len(ch.Messages[i].Acts) == 0 {
		return nil
	}
	for _, m := range ch.Messages[i+1:] {
		if m.Role == "user" && m.Auto == "" { // answered already
			return nil
		}
	}
	_, q, ok := splitAsk(ch.Messages[i].Text)
	if !ok {
		return nil
	}
	for k, o := range q.Options {
		if optionName(o) != text {
			continue
		}
		if out != nil {
			return nil // two choices read the same
		}
		for _, a := range ch.Messages[i].Acts {
			if a.Option == k {
				out = append(out, a)
			}
		}
	}
	return out
}

// clicked reports whether the owner's click allows the action with this key, and it was not done on that click before.
// Only clickAtOnce acts on a click: a model that answers the message, as with Regenerate, gets the usual card.
func (pp *projectPulls) clicked(key string) bool {
	return pp.byClick && slices.ContainsFunc(pp.asked.order, func(a AskAct) bool { return a.Key == key }) &&
		!slices.Contains(pp.c.doneFor(pp.chatID, pp.asked.id), "click:"+key)
}

// clickAtOnce does what the clicked choice says, without a model. ok is false for every other message.
func (c *Controller) clickAtOnce(ctx context.Context, p *Project, ch *Chat) (msg ChatMsg, ok bool) {
	order := c.askedMessage(ch.ID).order
	if len(order) == 0 {
		return ChatMsg{}, false
	}
	ch.mu.Lock()
	uid := ch.Owner
	ch.mu.Unlock()
	pp := c.newProjectPulls(ctx, p, uid, ch.ID)
	if pp == nil || !pp.mayMerge {
		return ChatMsg{}, false
	}
	pp.byClick = true
	msg.Role = "assistant"
	var lines []string
	for _, a := range order {
		got := pp.do(a, func(s string) { msg.Reads = append(msg.Reads, s) })
		failed := strings.HasPrefix(got, "error: ")
		switch {
		case ctx.Err() != nil:
			msg.Error = "stopped"
		case got == actionDeclined:
			got = "Not done: you did not say yes on the card."
		case failed:
			got = "Not done: " + strings.TrimPrefix(got, "error: ")
		}
		lines = append(lines, got)
		if failed || msg.Error != "" { // what follows may count on it
			if n := len(order) - len(lines); n > 0 {
				lines = append(lines, fmt.Sprintf("The other %d of this choice did not run either.", n))
			}
			break
		}
	}
	msg.Text = strings.Join(lines, "\n\n")
	return msg, true
}

// do is the tool behind one act, which looks everything up again.
func (pp *projectPulls) do(a AskAct, note func(string)) string {
	if a.Kind == toolStartWorkflow {
		s, err := pickServer(pp.c.workflowServers(pp.p, pp.uid), a.Server)
		if err != nil {
			return "error: " + err.Error()
		}
		in := map[string]any{}
		for k, v := range a.Inputs {
			in[k] = v
		}
		return pp.startWorkflow(s, workflowArgs{Server: a.Server, Workflow: a.Workflow, Branch: a.Branch, Inputs: in}, a.Branch, note)
	}
	h, ok := pp.c.hostFor(pp.ctx, pp.p)
	if !ok {
		return "error: the project has no repository with a token (Project settings, Repository)"
	}
	return pp.merge(h, a.Number, note)
}
