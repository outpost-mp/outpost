package main

// The advisor: one bigger model, chosen in Settings, that gives a second opinion on another model's work.
// It is off until somebody chooses it. It never does the work itself: it returns a few lines of advice, and
// when it is busy, too slow, over the spending cap or gone, the caller carries on without it.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"outpost/internal/llm"
)

const (
	advisorOff = ""
	// advisorClaude and advisorOR are the starts of a setting that names a paid model; chatModelPref
	// ("model:NAME") names a model of this cluster, on whichever node has it loaded.
	advisorClaude = "claude:"
	advisorOR     = "openrouter:"

	adviceMaxOut = 2500            // tokens, a thinking model's thinking included; the prompt asks for far less text
	adviceLimit  = 6 * time.Minute // for the whole call, once a node is free
	maxAdvice    = 6000            // characters kept of an answer that ignored the length it was asked for
)

var (
	errNoAdvisor   = errors.New("no advisor is chosen: an admin can pick one under Settings → Models")
	errAdvisorSame = errors.New("the advisor is the same model that wrote this answer, so it has no second opinion to give")
	errAdvisorPaid = errors.New("the advisor is a paid model, and this account may not use paid models")
	errAdvisorHeld = errors.New("this chat used your Artifacts, which are never sent to paid models, so a paid advisor cannot read it. An advisor on your own nodes can: an admin picks it under Settings → Models")
)

// normAdvisor keeps a well formed choice and turns everything else into "off".
func normAdvisor(s string) string {
	s = strings.TrimSpace(s)
	for _, p := range []string{chatModelPref, advisorClaude, advisorOR} {
		if name, ok := strings.CutPrefix(s, p); ok && strings.TrimSpace(name) != "" && len(s) <= 300 {
			return s
		}
	}
	return advisorOff
}

// advisorName is what people see: the model's name without the part that says where it runs.
func advisorName(choice string) string {
	_, name, _ := strings.Cut(choice, ":")
	switch {
	case strings.HasPrefix(choice, advisorOR):
		return openRouterLabel(name)
	case strings.HasPrefix(choice, advisorClaude):
		return llm.ClaudeLabel(name)
	}
	return name
}

// advisorIs reports whether model, as an answer names it, is the advisor itself.
func advisorIs(choice, model string) bool {
	_, id, _ := strings.Cut(choice, ":")
	return model != "" && (strings.EqualFold(model, id) || strings.EqualFold(model, advisorName(choice)))
}

// advisorPaid reports whether asking this advisor costs money.
func advisorPaid(choice string) bool {
	return choice != advisorOff && !strings.HasPrefix(choice, chatModelPref)
}

func (c *Controller) advisorChoice() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings.Advisor
}

// adviceAsk is one question for the advisor. User is given the number of characters the question may use.
type adviceAsk struct {
	uid       string // who asks: their place in the line, and whether they may pay
	id, title string // where the cost is booked
	job       string // the job's name on the Nodes page
	system    string
	user      func(room int) string
	skip      string        // the model whose work this is; the same model is not asked
	wait      time.Duration // how long to stand in line for a free slot
	capUSD    float64       // most this call may cost; 0 = no limit of its own
	onNode    func()        // called when the wait is over and the advisor starts
	nodesOnly bool          // the text came from Artifacts: a paid model is refused, also when it was chosen after the question
}

type advice struct {
	Text, Model, Node string
	Cost              float64
}

// advise asks the advisor. The caller must not hold a node: the advisor may live on the same one, and
// each would wait for the other's slot.
func (c *Controller) advise(ctx context.Context, a adviceAsk) (*advice, error) {
	choice := c.advisorChoice()
	name := advisorName(choice)
	switch {
	case choice == advisorOff:
		return nil, errNoAdvisor
	case advisorIs(choice, a.skip):
		return nil, errAdvisorSame
	case a.nodesOnly && advisorPaid(choice):
		return nil, errAdvisorHeld
	}
	var out *advice
	var err error
	if advisorPaid(choice) {
		out, err = c.advisePaid(ctx, choice, a)
	} else {
		out, err = c.adviseLocal(ctx, name, a)
	}
	if err != nil {
		return nil, err
	}
	if out.Text = strings.TrimSpace(clipRunes(out.Text, maxAdvice)); out.Text == "" {
		return nil, fmt.Errorf("%s gave no advice: its answer was empty", name)
	}
	return out, nil
}

func (c *Controller) adviseLocal(ctx context.Context, model string, a adviceAsk) (*advice, error) {
	node, err := c.acquireModelNode(asUser(ctx, a.uid), "auto", model, a.wait)
	if err != nil {
		return nil, err
	}
	defer c.releaseNode(node)
	if a.onNode != nil {
		a.onNode()
	}
	ctx, cancel := context.WithTimeout(ctx, adviceLimit)
	defer cancel()
	ctxTok := c.nodeCtx(node)
	maxOut := min(adviceMaxOut, ctxTok/3)
	user := a.user(max((ctxTok-maxOut)*3-len(a.system)-1500, 3000))
	infer := func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		if c.inferStub != nil {
			return c.inferStub(ctx, node, spec)
		}
		return c.runInferenceJob(ctx, node, spec, a.job, adviceLimit)
	}
	note := ""
	out, err := withThinkBudget(infer, maxOut, thinkBudgetOf(maxOut), &note)(ctx, InferenceSpec{
		Messages: []ChatMessage{{Role: "system", Content: a.system}, {Role: "user", Content: user}},
		Params:   InferenceParams{MaxTokens: maxOut}})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%s took longer than %d minutes, so it was stopped", model, int(adviceLimit.Minutes()))
		}
		return nil, err
	}
	return &advice{Text: out.Text, Model: model, Node: c.nodeLabel(node)}, nil
}

func (c *Controller) advisePaid(ctx context.Context, choice string, a adviceAsk) (*advice, error) {
	if !c.userMayPay(a.uid) {
		return nil, errAdvisorPaid
	}
	if a.onNode != nil {
		a.onNode()
	}
	ctx, cancel := context.WithTimeout(ctx, adviceLimit)
	defer cancel()
	room := 200000
	if or, ok := strings.CutPrefix(choice, advisorOR); ok {
		_ = openRouterCatalog().Refresh(ctx, c.openRouterKey(), false)
		if m := openRouterCatalog().Get(or); m != nil && m.Ctx > 0 {
			room = min(room, m.Ctx*2) // characters: about half of its context
		}
	}
	req := llmRequest{System: a.system, User: a.user(room), MaxTokens: cloudShortOut, Label: "advice"}
	provider, model := "claude", strings.TrimPrefix(choice, advisorClaude)
	if or, ok := strings.CutPrefix(choice, advisorOR); ok {
		provider, model = "openrouter", or
	}
	estFor := func(n int) float64 {
		if provider == "openrouter" {
			return openRouterEstimate(model, req.Size(), n)
		}
		return estimateCost(model, req.Size(), n)
	}
	project := c.spendProject(a.id)
	if limit, spent, name := c.capFor(a.id); limit > 0 {
		maxOut, _, ok := fitOutput(estFor, req.MaxTokens, cloudDefaultNeed, limit-spent)
		if !ok {
			return nil, errors.New("asking the advisor would pass the " + name)
		}
		req.MaxTokens = maxOut
	}
	if a.capUSD > 0 {
		maxOut, _, ok := fitOutput(estFor, req.MaxTokens, cloudDefaultNeed, a.capUSD)
		if !ok {
			return nil, errors.New("asking the advisor would pass the spending cap")
		}
		req.MaxTokens = maxOut
	}
	var resp *llmResponse
	var err error
	if provider == "openrouter" {
		resp, err = callOpenRouter(ctx, c.openRouterKey(), model, req)
	} else {
		resp, err = callClaude(ctx, c.anthropicKey(), model, req)
	}
	if err != nil {
		if resp != nil { // the try broke off after it had used tokens
			_ = c.recordSpendIn(project, provider, a.id, a.title, c.spendPlannerLabel(provider, model, model), resp, a.uid)
		}
		return nil, err
	}
	_ = c.recordSpendIn(project, provider, a.id, a.title, c.spendPlannerLabel(provider, model, model), resp, a.uid)
	if strings.TrimSpace(resp.Text) == "" {
		return nil, fmt.Errorf("%s gave no advice: %s", advisorName(choice), paidEmptyReason(resp))
	}
	text := resp.Text
	if resp.Cut {
		text += "\n(Cut off: " + cutReason(resp) + ".)"
	}
	return &advice{Text: text, Model: advisorName(choice), Cost: resp.CostUSD}, nil
}
