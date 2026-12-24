package main

// "Run it again" answered from the old output. A model asked to run the same program once more sometimes repeats what
// the last run printed and runs nothing, and says so as if it were new: after the chat's internet switch was turned on,
// the person was told there still was no internet (live lab runs, 2026-12-23: 2 of 4). So when an answer ran nothing but
// repeats an earlier run's output, the model is asked whether the person wanted a new run. If so, it is made to call a
// tool and the answer goes on from there; otherwise the first answer stands. The model decides, not a list of words, so
// this works in any language.

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

// repeatsOldRun returns the newest earlier run whose output the answer repeats, nil when it repeats none.
func (r *codeRunner) repeatsOldRun(answer string) *CodeRun {
	said := map[string]bool{}
	splitWords(answer, func(w textWord) { said[w.text] = true })
	for i := len(r.prior) - 1; i >= 0 && i >= len(r.prior)-3; i-- {
		words, found := 0, 0
		seen := map[string]bool{}
		splitWords(clipEnd(r.prior[i].Stdout, 300), func(w textWord) { // as much as the model saw of it (runsSummary)
			if !seen[w.text] {
				seen[w.text] = true
				words++
				if said[w.text] {
					found++
				}
			}
		})
		if words > 0 && found*2 >= words {
			return &r.prior[i]
		}
	}
	return nil
}

type asideKey struct{}

// isAside reports a model call whose reply is for Outpost only.
func isAside(ctx context.Context) bool { return ctx.Value(asideKey{}) != nil }

const runAgainCap = 6000 // characters of the earlier program shown again

// askRunAgain asks the model what the person's message wanted and, when that was a run, asks for the call. It returns nil
// when the first answer stands. Two short questions work better than one: told to run the program or say no, a real
// model mostly said no, and told that nothing had run yet, it ran the program again to answer "What was the sum again?".
func (r *codeRunner) askRunAgain(ctx context.Context, infer inferFn, spec InferenceSpec, answer string) (*InferenceOutput, error) {
	old := r.repeatsOldRun(answer)
	at := len(spec.Messages) - 1
	if old == nil || spec.Messages[at].Role != "user" { // after other tools it had what it needed to answer
		return nil, nil
	}
	asked := clipRunes(strings.TrimSpace(firstNonEmpty(spec.Messages[at].typed, spec.Messages[at].Content)), 400)
	ctx = context.WithValue(ctx, asideKey{}, true)
	ask := spec
	ask.Params.NoThink, ask.Params.ThinkBudget, ask.Params.MaxTokens = true, 0, 8
	ask.Messages = append(slices.Clone(spec.Messages), ChatMessage{Role: "assistant", Content: answer}, ChatMessage{Role: "user", Content: "(A check by Outpost.) About the message \"" + asked + "\": what does it ask for?\n" +
		"A: run the program again, for a new result\nB: anything else, such as a question about the result above\nReply with only A or B."})
	out, err := infer(ctx, ask)
	if err != nil || !saysA(out.Text) {
		return nil, err
	}
	note := "\n\n(Note from Outpost: no program has run for this message yet; the output above is from an earlier run. Call run_code now."
	if r.c.chatNetOpen(r.ch) {
		note += " Programs in this chat can use the internet now."
	}
	if len(old.Code) <= runAgainCap {
		note += " The earlier program was:\n```" + old.Lang + "\n" + strings.TrimRight(old.Code, "\n") + "\n```"
	}
	ask.Messages = slices.Clone(spec.Messages)
	ask.Messages[at].addOwn(note + ")")
	// Room for a program about twice as long as the earlier one: a model that rambles here would keep the person waiting.
	ask.Params.MaxTokens, ask.Params.ToolChoice = min(spec.Params.MaxTokens, 600+len(old.Code)*2/3), json.RawMessage(`"required"`)
	if out, err = infer(ctx, ask); err != nil || len(out.ToolCalls) == 0 {
		return nil, err
	}
	return out, nil
}

// saysA reports whether a reply to the question is A: "A", "A.", "**A**", "A: run the program again".
func saysA(s string) bool {
	s = strings.TrimLeft(s, " \n*\"'(")
	rest, ok := strings.CutPrefix(s, "A")
	next, _ := utf8.DecodeRuneInString(rest)
	return ok && !isWordRune(next) && next != ' '
}
