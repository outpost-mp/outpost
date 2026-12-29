package main

// One text completion for a project, by the project's planner (a cloud model or a node): the
// shared part of "Draft from the files" and "Review a pull request". Nothing is saved here.

import (
	"context"
	"errors"
	"strings"
	"time"
)

var errNoPromptText = errors.New("nothing to send")

// projectCall describes one completion. User is given the number of characters the prompt may use
// (smaller for a node with a small context) and returns "" when there is nothing to send.
type projectCall struct {
	Spend, SpendLabel, Job, Label, System string
	Budget, MaxOut                        int
	Temperature                           float64
	NoThink                               bool // a node's model answers at once: the answer is a word or two
	User                                  func(budget int) string
}

func (c *Controller) projectComplete(ctx context.Context, p *Project, uid string, o projectCall) (*llmResponse, error) {
	planner, model, orModel, maxUSD, err := c.projectPlanner(p, uid)
	if err != nil {
		return nil, err
	}
	budget, maxOut := o.Budget, o.MaxOut
	var step func(ctx context.Context, req llmRequest) (*llmResponse, error)
	if isCloudPlanner(planner) {
		maxOut = max(maxOut, cloudShortOut)
		step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
			asked := req.MaxTokens
			if planner == "openrouter" {
				_ = openRouterCatalog().Refresh(ctx, c.openRouterKey(), false)
			}
			estFor := func(n int) float64 {
				if planner == "openrouter" {
					return openRouterEstimate(orModel, req.Size(), n)
				}
				return estimateCost(model, req.Size(), n)
			}
			if limit, spent, name := c.capFor(p.ID); limit > 0 {
				maxOut, _, ok := fitOutput(estFor, req.MaxTokens, cloudDefaultNeed, limit-spent)
				if !ok {
					return nil, errors.New("this call would pass the " + name)
				}
				req.MaxTokens = maxOut
			}
			if maxUSD > 0 {
				maxOut, _, ok := fitOutput(estFor, req.MaxTokens, cloudDefaultNeed, maxUSD)
				if !ok {
					return nil, errors.New("this call would cost more than the default task cap")
				}
				req.MaxTokens = maxOut
			}
			var resp *llmResponse
			var err error
			if planner == "openrouter" {
				resp, err = callOpenRouter(ctx, c.openRouterKey(), orModel, req)
			} else {
				resp, err = callClaude(ctx, c.anthropicKey(), model, req)
			}
			if err != nil {
				if resp != nil { // the try broke off after it had used tokens
					_ = c.recordSpendFor(planner, o.Spend, o.SpendLabel, c.spendPlannerLabel(planner, model, orModel), resp, ownerID(uid))
				}
				return nil, err
			}
			_ = c.recordSpendFor(planner, o.Spend, o.SpendLabel, c.spendPlannerLabel(planner, model, orModel), resp, ownerID(uid))
			if req.MaxTokens < asked {
				resp.Limit = req.MaxTokens // a spending cap cut it (paidEmptyReason)
			}
			switch {
			case strings.TrimSpace(resp.Text) == "":
				return nil, errors.New(paidEmptyReason(resp))
			case resp.Cut: // a person reads and edits it before it is used
				resp.Text += "\n\n(Cut off: " + cutReason(resp) + ". The end is missing.)"
			}
			return resp, nil
		}
	} else {
		node, aerr := c.acquireModelNode(asUser(ctx, uid), strings.TrimPrefix(planner, "node:"), "", chatWait)
		if aerr != nil {
			return nil, aerr
		}
		defer c.releaseNode(node)
		ctxTok := c.nodeCtx(node)
		maxOut = min(maxOut, ctxTok/3)
		budget = min(budget, max((ctxTok-maxOut)*3-len(o.System)-1500, 3000))
		step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
			spec := InferenceSpec{Messages: []ChatMessage{{Role: "system", Content: req.System}, {Role: "user", Content: req.User}}, Params: InferenceParams{MaxTokens: req.MaxTokens, NoThink: o.NoThink}}
			out, err := c.runInferenceJob(ctx, node, spec, o.Job, 5*time.Minute)
			if err != nil {
				return nil, err
			}
			return &llmResponse{Text: out.Text}, nil
		}
	}
	user := o.User(budget)
	if user == "" {
		return nil, errNoPromptText
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	return step(ctx, llmRequest{System: o.System, User: user, MaxTokens: maxOut, Temperature: o.Temperature, Label: o.Label})
}
