package main

// What a chat keeps of an answer that did not end well: the text written before Stop or an error, an answer whose model got
// stuck repeating itself, and an answer with nothing in it.

import (
	"context"
	"regexp"
	"strings"
)

// repeatNote goes on an answer that withRepeatStop ended.
const repeatNote = "Stopped: the model kept writing the same thing over and over. Regenerate, or pick another model."

// partialText is the answer text the call has streamed so far. The live view keeps the last liveBufBytes of it.
func partialText(live *liveHandle) string {
	var s string
	live.with(func(_ *liveTask, lc *liveCall) {
		s = string(lc.abuf)
		if len(s) >= liveBufBytes {
			s = "…" + s
		}
	})
	return strings.TrimSpace(plainText(strings.ToValidUTF8(s, "")))
}

// withPartial wraps infer to note in kept what a call had written when it ended with an error. A call that works clears it.
func withPartial(infer inferFn, live *liveHandle, kept *string) inferFn {
	return func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		out, err := infer(ctx, spec)
		*kept = ""
		if err != nil {
			*kept = partialText(live)
		}
		return out, err
	}
}

// blankAnswerError says why an answer with no text has none, as far as Outpost can tell.
func blankAnswerError(out *InferenceOutput, usedTools bool) string {
	switch {
	case out != nil && out.FinishReason == repeatFinish:
		return "the model got stuck repeating itself; try again or pick another model"
	case usedTools || out != nil && len(out.ToolCalls) > 0:
		return "the model kept asking for tools and never wrote an answer; try again or pick another model"
	case out != nil && strings.TrimSpace(out.Reasoning) != "":
		return "the model thought about it but never wrote an answer; try again or pick another model"
	}
	return emptyAnswerError
}

// termCodes are the colour and cursor codes of a terminal. In an answer they are only noise, and printed by the
// command line client they could move the cursor or hide text.
var termCodes = regexp.MustCompile(`\x1b(\[[0-9;:?<=>]*[ -/]*[@-~]|\]([^\x07\x1b\n]*(\x07|\x1b\\))?)`) // a title code without its end is only its first two characters

// plainText drops terminal codes and control characters from a model's text; line breaks and tabs stay.
func plainText(s string) string {
	if strings.IndexFunc(s, isControl) < 0 {
		return s
	}
	s = strings.ReplaceAll(termCodes.ReplaceAllString(s, ""), "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		if isControl(r) {
			return -1
		}
		return r
	}, s)
}

func isControl(r rune) bool {
	return r < 0x20 && r != '\n' && r != '\t' || r >= 0x7f && r <= 0x9f
}
