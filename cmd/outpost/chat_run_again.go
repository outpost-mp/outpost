package main

// "Run it again" answered from the old output. A model asked to run the same program once more sometimes repeats what
// the last run printed and runs nothing, and says so as if it were new: after the chat's internet switch was turned on,
// the person was told there still was no internet (live lab runs, 2026-12-23: 2 of 4). So when an answer ran nothing but
// repeats an earlier run's output, the model is asked whether the person wanted a new run. If so, the program
// runs and the answer goes on from its output; otherwise the first answer stands. The model decides, not a list of words, so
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

// askRunAgain asks the model what the person's message wanted, in one letter, and returns the call to go on with: the same
// program for A, the model's own call for B. It returns nil when the first answer stands. One question that also had the
// model make the call did worse: with a way to say no it mostly said no, without one it ran the program again to answer
// "What was the sum again?", and made to call a tool it now and then wrote hundreds of words first.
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
		"A: run the same program again, unchanged\nB: run it with a change, or run something else\nC: no run, such as a question about the result above\nReply with only A, B or C."})
	out, err := infer(ctx, ask)
	if err != nil {
		return nil, err
	}
	switch replyLetter(out.Text) {
	case 'A':
		args, _ := json.Marshal(map[string]string{"language": old.Lang, "code": old.Code})
		call := WireToolCall{ID: newID("call"), Type: "function"}
		call.Function.Name, call.Function.Arguments = "run_code", string(args)
		return &InferenceOutput{ToolCalls: []WireToolCall{call}}, nil
	case 'B':
		ask.Messages = append(ask.Messages, ChatMessage{Role: "assistant", Content: "B"}, ChatMessage{Role: "user", Content: "Then call run_code now with the program it asks for."})
		ask.Params.MaxTokens = min(spec.Params.MaxTokens, 600+len(old.Code)*2/3) // about twice the earlier program: no waiting for a model that rambles
		if out, err = infer(ctx, ask); err != nil || len(out.ToolCalls) == 0 {
			return nil, err
		}
		return out, nil
	}
	return nil, nil
}

// replyLetter is the letter a reply gives: "A", "A.", "**A**" or "A: run the program again"; 0 for anything else.
func replyLetter(s string) byte {
	s = strings.TrimLeft(s, " \n*\"'(")
	if s == "" || s[0] < 'A' || s[0] > 'C' {
		return 0
	}
	if next, _ := utf8.DecodeRuneInString(s[1:]); isWordRune(next) || next == ' ' {
		return 0
	}
	return s[0]
}
