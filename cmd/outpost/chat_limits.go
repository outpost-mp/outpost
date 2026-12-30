package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// How long one chat answer may take at the node's measured speed. It stays well
// inside chatTimeout so a slow node ends an answer itself instead of timing out.
const chatAnswerBudget = 10 * time.Minute

// chatOutCap is how many tokens one chat answer may use: about a quarter of the
// context (4K to 16K), never more than half of it (the prompt must fit), and
// never more than the node can write in chatAnswerBudget at tps tokens a second
// (0 means unknown). A thinking model's thinking counts against it.
func chatOutCap(ctxTok int, tps float64) int {
	n := min(max(ctxTok/4, 4096), 16384)
	if tps > 0 {
		n = min(n, max(int(tps*chatAnswerBudget.Seconds()), 1024))
	}
	return min(n, ctxTok/2)
}

// thinkBudgetOf is how much of an answer of maxOut tokens a thinking model may
// spend on thinking before it is asked to answer without: the rest is for the answer.
func thinkBudgetOf(maxOut int) int { return maxOut * 55 / 100 }

// How long a chat may show nothing but "Thinking" on a slow node, and the least thinking it gets anyway.
const (
	chatThinkTime   = 90 * time.Second
	chatThinkMinTok = 512
)

// chatThinkBudget is thinkBudgetOf, held to what a node writing tps tokens a second (0: unknown) thinks in
// chatThinkTime. Its share of the length limit alone is minutes of waiting on a slow node, which is most
// nodes without a GPU and any node with a model that is big for it (below about 25 tokens a second).
func chatThinkBudget(maxOut int, tps float64) int {
	n := thinkBudgetOf(maxOut)
	if tps > 0 {
		n = min(n, max(int(tps*chatThinkTime.Seconds()), chatThinkMinTok))
	}
	return n
}

// chatSpeed is the node's measured speed or, for a node without a GPU that was never measured, the speed expected of
// the model it has loaded. 0 if unknown.
func (c *Controller) chatSpeed(id string) float64 {
	if tps := c.nodeSpeed(id); tps > 0 {
		return tps
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	n, hb := c.nodes[id], c.peekLiveLocked(id).hb
	if n == nil || n.Hello == nil || hb == nil || len(n.Hello.GPUs) > 0 || isAppleSilicon(n.Hello) {
		return 0
	}
	m := c.models[hb.LoadedModel]
	if m == nil {
		return 0
	}
	return estimateCPUTokPerSec(n.Hello, costOf(m.BytesTotal, pickShape(m.Shape, c.catShapes[m.Name])))
}

// nodeSpeed is the node's measured generation speed in tokens a second, 0 if unknown.
func (c *Controller) nodeSpeed(id string) float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.nodes[id]; n != nil && n.Bench != nil {
		if n.Bench.GenTPS > 0 {
			return n.Bench.GenTPS
		}
		return n.Bench.TokPerSec
	}
	return 0
}

// withThinkBudget wraps infer so a thinking model cannot spend a whole answer
// on thinking: past budget tokens of it the call is stopped and asked again
// without thinking. note is set when that happened.
func withThinkBudget(infer inferFn, maxOut, budget int, note *string) inferFn {
	return func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		if spec.Params.MaxTokens < maxOut || spec.Params.ThinkBudget > 0 {
			return infer(ctx, spec)
		}
		spec.Params.ThinkBudget = budget
		out, err := infer(ctx, spec)
		if err != nil || out == nil || out.FinishReason != "think_limit" {
			return out, err
		}
		spec.Params.ThinkBudget, spec.Params.NoThink = 0, true
		*note = "The model's thinking used up its share of the length limit, so it was asked again to answer directly."
		if budget < thinkBudgetOf(maxOut) {
			*note = "The model was still thinking after a long while on this slow node, so it was asked again to answer directly."
		}
		return infer(ctx, spec)
	}
}

// withRoomForAnswer wraps infer, for tasks, so that an answer cut off at its length limit after much thinking is
// asked again without thinking: thinking that stayed under its share can still leave too little for a long file or
// tool call. note is set when that happened. "Much" is as many characters of thinking as the limit has tokens, about
// a quarter of it: with less, a second try would be cut at nearly the same place.
func withRoomForAnswer(infer inferFn, note *string) inferFn {
	return func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		out, err := infer(ctx, spec)
		if err != nil || out == nil || spec.Params.NoThink || out.FinishReason != "length" || len(out.Reasoning) < spec.Params.MaxTokens {
			return out, err
		}
		spec.Params.NoThink, spec.Params.ThinkBudget = true, 0
		again, err := infer(ctx, spec)
		if ctx.Err() != nil {
			return again, err // stopped by the person
		}
		if err != nil || again == nil || strings.TrimSpace(again.Text) == "" && len(again.ToolCalls) == 0 {
			return out, nil // what the first try finished is better than nothing
		}
		*note = "The answer was cut off after much thinking, so it was asked again to answer directly."
		return again, nil
	}
}

// maxThinkNotes is how many characters of cut off thinking a task's second try gets, about 4,000 tokens.
const maxThinkNotes = 14000

// thinkingAsNotes wraps infer, inside withThinkBudget, for tasks: the second try, which answers without thinking, gets the end
// of the thinking that was cut off as notes. Without them a planner thought for minutes and then planned as if it had not.
// Steps after a tool result go without: there the notes would stand in for the next user message. used is set when it happened.
func thinkingAsNotes(infer inferFn, ctxTok int, used *bool) inferFn {
	thought := ""
	return func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		last := len(spec.Messages) - 1
		if spec.Params.NoThink && thought != "" && spec.Messages[last].Role == "user" {
			room := (ctxTok-spec.Params.MaxTokens)*3 - 400
			b, _ := json.Marshal(spec.Tools)
			room -= len(b)
			for _, m := range spec.Messages {
				b, _ := json.Marshal(m.ToolCalls)
				room -= len(m.Content) + len(b) + 6000*len(m.Images)
			}
			if room = min(room, maxThinkNotes); room >= 1000 {
				if len(thought) > room {
					thought = "…" + strings.ToValidUTF8(thought[len(thought)-room:], "")
				}
				spec.Messages = slices.Clone(spec.Messages)
				spec.Messages[last].Content += "\n\nYour own notes from thinking about this, cut off when they got too long:\n<notes>\n" + thought +
					"\n</notes>\nUse what is right in them. Now give the complete answer directly, in the format asked for above."
				*used = true
			}
		}
		out, err := infer(ctx, spec)
		if err == nil && out != nil && out.FinishReason == "think_limit" {
			thought = strings.TrimSpace(out.Reasoning)
		}
		return out, err
	}
}

// chatAutoContinues is how many times a chat answer that stopped at the length
// limit is carried on automatically before it is left cut off with the Continue button.
const chatAutoContinues = 3

// withAutoContinue wraps infer so an answer that stopped at the length limit is
// carried on by asking the model to continue, up to chatAutoContinues times and
// never past chatTimeout in all. It stops when a round adds nothing, when the
// conversation would no longer fit the context, or when the call was a tool call.
// The pieces are joined into one answer; note says how many rounds were added.
func withAutoContinue(infer inferFn, ctxTok, maxOut int, note *string) inferFn {
	return func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		start := time.Now()
		out, err := infer(ctx, spec)
		if err != nil || out == nil || spec.Params.MaxTokens < maxOut {
			return out, err
		}
		rounds := 0
		for rounds < chatAutoContinues && out.FinishReason == "length" && strings.TrimSpace(out.Text) != "" && len(out.ToolCalls) == 0 {
			// Room left: the prompt so far, the answer so far and another full answer must fit.
			if ctx.Err() != nil || time.Since(start) > chatTimeout/2 || (ctxTok > 0 && out.PromptTokens+out.OutputTokens+maxOut > ctxTok) {
				break
			}
			next := spec
			next.Messages = append(append([]ChatMessage(nil), spec.Messages...),
				ChatMessage{Role: "assistant", Content: out.Text, Reasoning: tailBytes(out.Reasoning, 16<<10)},
				ChatMessage{Role: "user", Content: chatContinueAsk})
			more, err := infer(ctx, next)
			if err != nil || more == nil || strings.TrimSpace(more.Text) == "" {
				break // keep what there is; the answer stays marked as cut off
			}
			joined := *out
			joined.Text += more.Text
			joined.FinishReason = more.FinishReason
			joined.OutputTokens += more.OutputTokens
			joined.Reasoning = strings.TrimSpace(joined.Reasoning + "\n\n" + more.Reasoning)
			joined.ThinkSecs += more.ThinkSecs
			joined.Model = more.Model
			if more.TokensPerSec > 0 { // a last piece of a few words has none
				joined.TokensPerSec = more.TokensPerSec
			}
			out = &joined
			rounds++
		}
		if rounds > 0 {
			*note = fmt.Sprintf("Carried on automatically %d time%s after hitting the length limit.", rounds, map[bool]string{true: "", false: "s"}[rounds == 1])
		}
		return out, nil
	}
}

// tailBytes is the last n bytes of s (from a character boundary).
func tailBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

// chatContinueAsk is what auto-continue asks after an answer that was cut off.
const chatContinueAsk = "Please continue from exactly where you stopped."

// withAnswerAfterThinking wraps infer for a thinking model that ends its turn without leaving its thinking: a short
// answer after a tool result came back as thinking only, and the person saw an empty answer (lab, 2026-12-23,
// Qwen3.5 4B). It is asked again without thinking. The first try's thinking stays on the answer.
func withAnswerAfterThinking(infer inferFn) inferFn {
	return func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		out, err := infer(ctx, spec)
		if err != nil || out == nil || spec.Params.NoThink || out.FinishReason != "stop" || len(out.ToolCalls) > 0 ||
			strings.TrimSpace(out.Text) != "" || strings.TrimSpace(out.Reasoning) == "" {
			return out, err
		}
		spec.Params.NoThink = true
		again, err := infer(ctx, spec)
		if err != nil || again == nil || strings.TrimSpace(again.Text) == "" && len(again.ToolCalls) == 0 {
			if ctx.Err() != nil {
				return again, err // stopped by the person
			}
			return out, nil
		}
		if again.Reasoning == "" {
			again.Reasoning, again.ThinkSecs = out.Reasoning, out.ThinkSecs
		}
		return again, nil
	}
}
