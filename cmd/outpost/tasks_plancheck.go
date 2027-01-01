package main

// Before the work starts, a plan is compared with the request it was made from. A local planner now and then gets one rule
// wrong; the workers, the reviewers and the tests all follow the plan, so nothing after it notices. Asked about the whole
// request at once, the same model overlooks its own mistake again, so it is asked about one sentence at a time. A last call
// sees both results of each difference, without knowing which is the plan's, and decides from the request. What is left
// never changes the plan: it puts the person's own sentence beside the instructions, in every prompt of the work.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

// PlanDiff is a place where a plan says something else than the request.
type PlanDiff struct {
	Request string `json:"request"` // the person's sentence, word for word
	Case    string `json:"case"`    // an example where the two differ
	Want    string `json:"want"`    // what the request asks for there
	Got     string `json:"got"`     // what the plan would do there
}

const (
	maxPlanDiffs      = 4
	maxPlanCases      = 8 // the last call reads no more
	maxCheckSentences = 40
	maxCheckRequest   = 8000  // bytes: a longer request is a document, not a list of rules
	maxCheckPlan      = 24000 // bytes of instructions
	planCheckTokens   = 2000
)

const planSentenceSystem = `A person asked for some work. A planner turned the request into instructions. The people who do the work and write its tests see both, and follow the instructions to the letter where they say something, mistakes included. You check whether the instructions carry out one sentence of the request.

Answer with
- "rule": what the sentence demands, with every word that narrows it: only, last, first, since, exactly, older than, at most, at the start, in any order.
- "places": every place in the instructions that touches the thing the sentence is about, in any step or function, also where it is set or changed for another reason. Copy the words.
- "odd": a concrete situation, with values, in which one of those places could break one of those narrowing words.
- "request": what must happen in that situation by the exact words of the sentence.
- "instructions": what happens in that situation when all of those places run literally, step by step. End with the result.
- "same": true when both come to the same, when the request leaves it open, or when the instructions only leave something unsaid. false only when what they do say leads to another result.

If the sentence only names files, tools or the goal, write "none" in the fields and true. Short sentences.`

const planDecideSystem = `A person asked for some work. Two people read the request and each says what must happen in a few situations. Decide for each situation from the request alone who is right. Write
- "case": its number.
- "says": what the request's own words say about this situation, in one sentence.
- "decision": "both" when A and B come to the same thing or do not contradict each other; "A" or "B" when only that one fits the request; "open" when the request does not settle it, or when neither is right.`

// Written out because a model fills in the fields in this order, and has to work a result out before it judges it.
var (
	planSentenceSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["rule","places","odd","request","instructions","same"],"properties":{` +
		`"rule":{"type":"string","maxLength":450},"places":{"type":"string","maxLength":700},"odd":{"type":"string","maxLength":450},"request":{"type":"string","maxLength":450},"instructions":{"type":"string","maxLength":700},"same":{"type":"boolean"}}}`)
	planDecideSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["decisions"],"properties":{"decisions":{"type":"array","maxItems":8,"items":{"type":"object","additionalProperties":false,` +
		`"required":["case","says","decision"],"properties":{"case":{"type":"integer"},"says":{"type":"string","maxLength":300},"decision":{"enum":["both","A","B","open"]}}}}}}`)
)

// numberedRequest puts [1], [2] and so on before the sentences of a request and returns the sentences too. What stands in
// a code block stays as it is.
func numberedRequest(req string) (text string, sentences []string) {
	var b strings.Builder
	fenced := false
	for _, line := range strings.Split(req, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			b.WriteString(line + "\n")
			continue
		}
		if fenced || strings.TrimSpace(line) == "" {
			b.WriteString(line + "\n")
			continue
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		b.WriteString(indent)
		for i, s := range splitSentences(strings.TrimSpace(line)) {
			if i > 0 {
				b.WriteByte(' ')
			}
			sentences = append(sentences, s)
			fmt.Fprintf(&b, "[%d] %s", len(sentences), s)
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n"), sentences
}

// splitSentences cuts a line after . ! ? and ; followed by a space, outside quotes and brackets.
func splitSentences(line string) (out []string) {
	quoted := exampleSpanRe.FindAllStringIndex(line, -1)
	depth, start := 0, 0
	for i := 0; i < len(line); i++ {
		if slices.ContainsFunc(quoted, func(q []int) bool { return i >= q[0] && i < q[1] }) {
			continue
		}
		switch line[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth = max(0, depth-1)
		case '.', '!', '?', ';':
			// Not after "1." or "e.g.": what is before has to be a few words.
			if depth == 0 && i+1 < len(line) && line[i+1] == ' ' && strings.Count(line[start:i], " ") >= 2 && !strings.HasSuffix(line[start:i], "e.g") && !strings.HasSuffix(line[start:i], "i.e") {
				out = append(out, line[start:i+1])
				start = i + 2
			}
		}
	}
	if s := strings.TrimSpace(line[min(start, len(line)):]); s != "" {
		out = append(out, s)
	}
	return out
}

// planCheckText is what the check reads of a plan: what workers are told, without the documentation.
func planCheckText(p *Plan) string {
	var b strings.Builder
	var docs []string
	for _, a := range p.Assumptions {
		fmt.Fprintf(&b, "Decided by the planner: %s: %s\n", a.Topic, a.Choice)
	}
	for _, s := range p.Subtasks {
		if len(s.Files) > 0 && !slices.ContainsFunc(s.Files, func(f string) bool { return !docFileRe.MatchString(f) && path.Base(f) != "requirements.txt" }) {
			docs = append(docs, s.Files...)
			continue
		}
		fmt.Fprintf(&b, "\n--- Instructions %s: %s (files: %s)\n%s\n", s.ID, s.Title, strings.Join(s.Files, ", "), s.Instructions)
	}
	if b.Len() > 0 && len(docs) > 0 {
		fmt.Fprintf(&b, "\nAlso written, with instructions of their own: %s\n", strings.Join(docs, ", "))
	}
	if b.Len() > 0 && p.TestCommand != "" {
		fmt.Fprintf(&b, "\nAfter the work, Outpost itself runs the tests with: %s\n", p.TestCommand)
	}
	return b.String()
}

// comparePlan asks about each sentence of the request while more() allows it, then has the differences decided. found are
// the differences the first calls saw, kept those where only the request's result was right.
func comparePlan(req string, p *Plan, more func() bool, ask func(llmRequest) (string, error)) (found, kept []PlanDiff, err error) {
	text := planCheckText(p)
	numbered, sentences := numberedRequest(req)
	if len(sentences) == 0 || len(sentences) > maxCheckSentences || len(req) > maxCheckRequest || len(text) > maxCheckPlan || strings.TrimSpace(text) == "" {
		return nil, nil, nil
	}
	call := func(system, user string, shape json.RawMessage, into any) (read bool, err error) {
		answer, err := ask(llmRequest{System: system, User: user, MaxTokens: planCheckTokens, Temperature: 0.2, JSONSchema: shape, Label: "Checking the plan"})
		return err == nil && json.Unmarshal([]byte(extractJSON(answer)), into) == nil, err
	}
	// The same beginning every time, so that the node reads it only once.
	both := "The request:\n" + numbered + "\n\nThe instructions:\n" + text
	unread := 0
	for i, s := range sentences {
		if !more() || len(found) == maxPlanCases {
			break
		}
		var v struct {
			Odd, Request, Instructions string
			Same                       *bool
		}
		read, err := call(planSentenceSystem, fmt.Sprintf("%s\n\nLook only at sentence [%d]: %s", both, i+1, s), planSentenceSchema, &v)
		if err != nil {
			return found, nil, err
		}
		if !read || v.Same == nil {
			if unread++; unread == 3 { // this model can't do it
				return found, nil, errPlanCheckUnread
			}
			continue
		}
		d := PlanDiff{Request: s, Case: oneLine(v.Odd), Want: oneLine(v.Request), Got: oneLine(v.Instructions)}
		if !*v.Same && d.Case != "" && d.Want != "" && d.Got != "" && !strings.EqualFold(d.Want, d.Got) {
			found = append(found, d)
		}
	}
	if len(found) == 0 {
		return nil, nil, nil
	}
	var decided struct {
		Decisions []struct {
			Case     int
			Decision string
		}
	}
	if read, err := call(planDecideSystem, planDecidePrompt(req, found), planDecideSchema, &decided); err != nil {
		return found, nil, err
	} else if !read {
		return found, nil, errPlanCheckUnread
	}
	seen := map[int]bool{}
	for _, v := range decided.Decisions {
		i := v.Case - 1
		if i < 0 || i >= len(found) || seen[i] || len(kept) == maxPlanDiffs {
			continue
		}
		if seen[i] = true; v.Decision == requestSide(i) {
			kept = append(kept, found[i])
		}
	}
	return found, kept, nil
}

// requestSide is who says the request's result for case i. It changes from case to case, so that a model which always
// says A is right only half of the time.
func requestSide(i int) string { return []string{"B", "A"}[i%2] }

// planDecidePrompt shows both results of each case without saying which is the plan's.
func planDecidePrompt(req string, ds []PlanDiff) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The request:\n%s\n", req)
	for i, d := range ds {
		x, y := d.Want, d.Got
		if requestSide(i) == "B" {
			x, y = y, x
		}
		fmt.Fprintf(&b, "\nSituation %d: %s\nA says: %s\nB says: %s\n", i+1, d.Case, x, y)
	}
	return b.String()
}

// maxPlanCheck is how long the check may hold up a plan. No new sentence is started after planCheckAsks, so that a slow
// node still decides about what it found.
const (
	maxPlanCheck  = 10 * time.Minute
	planCheckAsks = 7 * time.Minute
)

var (
	errPlanNotChecked  = errors.New("the planner is a paid model now")
	errPlanCheckUnread = errors.New("the answer could not be read")
)

// checkPlan looks for rules of the request that a local planner got wrong and notes them in the plan. Nothing it meets
// stops the task: without an answer the plan stays as it is.
func (c *Controller) checkPlan(ctx context.Context, t *Task, plan *Plan) {
	c.mu.Lock()
	on := c.settings.PlanCheck
	c.mu.Unlock()
	if !on || t.cloudPlanner() || plan.Mockup || plan.Fallback || plan.onlyReads() {
		return
	}
	start := time.Now()
	short, cancel := context.WithTimeout(ctx, maxPlanCheck)
	defer cancel()
	found, kept, err := comparePlan(roundRequestText(t), plan, func() bool { return time.Since(start) < planCheckAsks }, func(req llmRequest) (string, error) {
		if t.cloudPlanner() { // picked while this waited: the check is never paid for
			return "", errPlanNotChecked
		}
		resp, err := c.plannerCall(short, t, req)
		if err != nil {
			return "", err
		}
		return resp.Text, nil
	})
	if ctx.Err() != nil {
		return
	}
	plan.Differs = kept
	took := time.Since(start).Round(time.Second)
	if err != nil {
		t.logf("info", "The plan could not be fully compared with the request (%v, %s).", err, took)
	}
	for _, d := range kept {
		t.logf("warn", "The plan goes against the request, so workers are told to follow the request: %s (with the plan: %s)", clip(d.Request, 300), clip(d.Got, 300))
	}
	if err == nil {
		t.logf("info", "Compared the plan with the request (%s): %d possible differences, %d confirmed.", took, len(found), len(kept))
	}
}

// planNow is the task's plan, nil before there is one.
func (t *Task) planNow() *Plan {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Plan
}

// differsBlock puts the sentences of the request that the plan goes against after the plan's instructions. They are the
// person's own words, so they do no harm where the check was wrong.
func differsBlock(p *Plan) string {
	if p == nil || len(p.Differs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nThe plan and its instructions get these points of the request wrong. Follow the user's words here, in the code and in what tests expect:\n")
	for _, d := range p.Differs {
		fmt.Fprintf(&b, "- The user says: %s\n  For example: %s\n  Right: %s\n  Wrong, from the instructions: %s\n", d.Request, d.Case, d.Want, d.Got)
	}
	return b.String()
}
