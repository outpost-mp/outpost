package main

import "fmt"

// How long an answer a paid model may write, and how that is kept under a spending cap.
//
// A model's thinking counts toward max_tokens, so the limits for cloud planners are far above the text that is asked
// for. Only what is written is paid for; the caps are held by cutting the limit of a call to what there is room for.
// An answer cut at its limit is paid for and mostly lost (a model cannot be asked to carry on where it stopped), so a
// high limit is the cheaper one.
const (
	cloudPlanOut        = 128000 // all a current Claude model writes: a plan by Fable ran past 32,000 with its thinking
	cloudWriteOut       = 64000  // agent steps, fix rounds, files written by the planner, visual reviews
	cloudProjectChatOut = 64000  // thinking alone used up 16000, and then 32000, on hard questions
	cloudShortOut       = 16000  // short answers: advice, web search notes, rule suggestions, drafts

	planNeed         = 8000 // less room than this under a cap is too little for a plan
	writeNeed        = 8000
	editOut          = 12000 // files the planner changes in place
	cloudDefaultNeed = 4000
)

// plannerOut is the limit for a task's planner call: cloud for a paid model, else local, the limit for a node's model.
func (t *Task) plannerOut(local, cloud int) int {
	if t.cloudPlanner() {
		return cloud
	}
	return local
}

// fitOutput cuts a call's output limit to what room dollars pay for. est is the call's estimated cost with that many
// output tokens. ok is false when not even need tokens (or want, when that is less) fit; cost is then what need would
// cost, and otherwise what the returned limit does. A call with no known price is let through while there is room.
func fitOutput(est func(maxOut int) float64, want, need int, room float64) (maxOut int, cost float64, ok bool) {
	need = min(need, want)
	if full := est(want); full <= room && room > 0 {
		return want, full, true
	}
	low := est(need)
	if low > room || room <= 0 {
		return need, low, false
	}
	if per := (est(want) - low) / float64(max(want-need, 1)); per > 0 {
		need = min(want, need+int((room-low)/per))
	}
	return need, est(need), true
}

// cutReason says why a paid model's answer stopped before its end.
func cutReason(r *llmResponse) string {
	switch {
	case r.Looped:
		return "it was stopped because it only repeated itself"
	case r.StopReason == "model_context_window_exceeded":
		return "the request and the answer together filled the model's context window"
	case r.Afford > 0:
		return fmt.Sprintf("the OpenRouter credit paid for only %s tokens, thinking included", fmtInt(r.Afford))
	case r.ModelMax > 0:
		return fmt.Sprintf("it reached the most this model can write (%s tokens, thinking included)", fmtInt(r.ModelMax))
	case r.Limit > 0:
		return fmt.Sprintf("it reached its limit of %s tokens, thinking included", fmtInt(r.Limit))
	}
	return "it reached the length limit, thinking included"
}

// refused reports whether the provider says the model would not answer.
func refused(r *llmResponse) bool {
	return r.StopReason == "refusal" || r.StopReason == "content_filter"
}
