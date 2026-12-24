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

// askRunAgain asks the model what the person's message wanted, in replies of one letter, and returns the call to go on
// with: the same program, or the model's own call when the message wants a change. It returns nil when the first answer
// stands. One question at a time, because a real model (Qwen3.6 35B) got these right and the shorter ways wrong: asked
// to make the call or say no it mostly said no, and given three letters it chose "no run" for "Again please.".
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
	ask.Messages = append(slices.Clone(spec.Messages), ChatMessage{Role: "assistant", Content: answer})
	pick := func(q string) (byte, error) {
		ask.Messages = append(ask.Messages, ChatMessage{Role: "user", Content: q + "\nReply with only A or B."})
		out, err := infer(ctx, ask)
		if err != nil {
			return 0, err
		}
		l := replyLetter(out.Text)
		ask.Messages = append(ask.Messages, ChatMessage{Role: "assistant", Content: string(l)})
		return l, nil
	}
	l, err := pick("(A check by Outpost.) About the message \"" + asked + "\": what does it ask for?\n" +
		"A: run the program again, for a new result\nB: anything else, such as a question about the result above")
	if err != nil || l != 'A' {
		return nil, err
	}
	if l, err = pick("Which program?\nA: the same one, unchanged\nB: one with a change that the message asks for"); err != nil {
		return nil, err
	}
	if l != 'B' {
		args, _ := json.Marshal(map[string]string{"language": old.Lang, "code": old.Code})
		call := WireToolCall{ID: newID("call"), Type: "function"}
		call.Function.Name, call.Function.Arguments = "run_code", string(args)
		return &InferenceOutput{ToolCalls: []WireToolCall{call}}, nil
	}
	ask.Messages = append(ask.Messages, ChatMessage{Role: "user", Content: "Then call run_code now with that program."})
	ask.Params.MaxTokens = min(spec.Params.MaxTokens, 600+len(old.Code)*2/3) // about twice the earlier program: no waiting for a model that rambles
	out, err := infer(ctx, ask)
	if err != nil || len(out.ToolCalls) == 0 {
		return nil, err
	}
	return out, nil
}

// replyLetter is the letter a reply gives: A or B, as "A", "A.", "**A**" or "A: run the program again"; 0 for anything else.
func replyLetter(s string) byte {
	s = strings.TrimLeft(s, " \n*\"'(")
	if s == "" || s[0] != 'A' && s[0] != 'B' {
		return 0
	}
	if next, _ := utf8.DecodeRuneInString(s[1:]); isWordRune(next) || next == ' ' {
		return 0
	}
	return s[0]
}
