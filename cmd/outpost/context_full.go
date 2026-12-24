package main

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
)

// The controller sizes a prompt by counting three bytes to a token (chatChars). That leaves room to spare in English, and
// in most languages with the models of today, whose vocabularies know them. Others take a token for two bytes or even one:
// Hebrew with Llama 3, or Arabic, Korean and Hindi with models of 2023. Such a prompt is larger than the context and the
// model server refuses it at once, before reading any of it. It says how many tokens it counted, so the next try can be right.

var (
	fullCountsRe = regexp.MustCompile(`\((\d+) tokens\) exceeds the available context size \((\d+) tokens\)`)
	fullRe       = regexp.MustCompile(`(?i)exceeds? the (available )?context (size|length)|maximum context length`)
)

// contextShare is how much of a refused prompt may stay, from the model server's words; 0 when that was not the reason.
func contextShare(err error, answer int) float64 {
	if err == nil || !fullRe.MatchString(err.Error()) {
		return 0
	}
	if m := fullCountsRe.FindStringSubmatch(err.Error()); m != nil {
		had, _ := strconv.Atoi(m[1])
		room, _ := strconv.Atoi(m[2])
		if had > 0 && room > 0 {
			return 0.92 * float64(max(room-min(answer, room/2), room/4)) / float64(had)
		}
	}
	return 0.5
}

// fitWhenFull runs a call and, when the prompt did not fit the model's context, runs it again with less of it: older
// messages go first, then the ends of the longest ones.
func fitWhenFull(spec InferenceSpec, run func(InferenceSpec) (*InferenceOutput, error)) (*InferenceOutput, error) {
	out, err := run(spec)
	share := contextShare(err, spec.Params.MaxTokens)
	if share <= 0 || share >= 1 || len(spec.Messages) < 2 {
		return out, err
	}
	tools, _ := json.Marshal(spec.Tools) // these stay as they are
	budget := int(float64(chatChars(spec.Messages)+len(tools))*share) - len(tools)
	less := slices.Clone(spec.Messages)
	shrinkToolResults(less, budget)
	if less[0].Role == "system" && less[len(less)-1].Role == "user" { // in the middle of tool calls every message belongs to the turn
		less = slices.Clone(fitHistory(less, budget))
	}
	for range len(less) { // one at a time, the longest first; the system message only when nothing else is long
		over := chatChars(less) - budget
		if over <= 0 {
			break
		}
		at := 0
		for i := 1; i < len(less); i++ {
			if n := len(less[i].Content); n > 400 && (at == 0 || n > len(less[at].Content)) {
				at = i
			}
		}
		const note = "\n[…cut: the rest does not fit this model's context]"
		keep := max(len(less[at].Content)-over-len(note), 300)
		if keep >= len(less[at].Content) {
			break
		}
		less[at].Content = clipBytes(less[at].Content, keep) + note
	}
	spec.Messages = less
	again, err2 := run(spec)
	if err2 != nil || again == nil {
		return out, err // the first refusal says more
	}
	again.shortened = true
	return again, nil
}
