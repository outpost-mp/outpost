package main

// A small model can get stuck writing the same lines over and over until its length limit: at 8,000 tokens that is ten
// minutes and more on a slow node, for an answer nobody can use. Task calls watch the streamed text and stop such a call.

import (
	"bytes"
	"context"
	"sync/atomic"
	"time"
)

const (
	repeatSpan   = 5000 // the last characters that must be nothing but one piece repeated (2 to 3 minutes on a slow node)
	repeatPeriod = 400  // the longest piece looked for
	repeatFinish = "repeat"
)

var repeatEvery = 5 * time.Second

// repeatedFrom says whether b ends in repeatSpan characters of one repeated piece, and where the second copy starts.
func repeatedFrom(b []byte) (int, bool) {
	if len(b) < repeatSpan+repeatPeriod {
		return 0, false
	}
	for p := 1; p <= repeatPeriod; p++ {
		i := len(b) - 1
		for i >= p && b[i] == b[i-p] {
			i--
		}
		if len(b)-1-i >= repeatSpan {
			return i + 1, true
		}
	}
	return 0, false
}

// withRepeatStop ends a call whose answer or thinking only repeats itself. What came before the repeats is returned with
// FinishReason repeatFinish; a loop in the thinking, before any answer, ends as "think_limit" so that withThinkBudget asks
// again without thinking.
func withRepeatStop(infer inferFn, live *liveHandle) inferFn {
	return func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		var stopped atomic.Pointer[InferenceOutput]
		live.with(func(_ *liveTask, lc *liveCall) { lc.abuf, lc.rbuf = nil, nil }) // an earlier try's text must not stop this one
		tick := time.NewTicker(repeatEvery)
		go func() {
			defer tick.Stop()
			for {
				select {
				case <-run.Done():
					return
				case <-tick.C:
				}
				var out *InferenceOutput
				live.with(func(_ *liveTask, lc *liveCall) {
					if at, ok := repeatedFrom(lc.abuf); ok {
						out = &InferenceOutput{Text: string(lc.abuf[:at]), OutputTokens: lc.tok, TokensPerSec: lc.tps()}
					} else if _, ok := repeatedFrom(lc.rbuf); ok {
						out = &InferenceOutput{Text: string(lc.abuf), OutputTokens: lc.tok, TokensPerSec: lc.tps()}
						if len(bytes.TrimSpace(lc.abuf)) == 0 {
							out.FinishReason = "think_limit"
						}
					}
				})
				if out != nil {
					out.FinishReason = firstNonEmpty(out.FinishReason, repeatFinish)
					stopped.Store(out)
					cancel()
					return
				}
			}
		}()
		out, err := infer(run, spec)
		if s := stopped.Load(); s != nil && err != nil && ctx.Err() == nil {
			return s, nil
		}
		return out, err
	}
}
