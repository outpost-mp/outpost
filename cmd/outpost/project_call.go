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
		step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
			var est float64
			if planner == "openrouter" {
				_ = openRouterCatalog().Refresh(ctx, c.openRouterKey(), false)
				est = openRouterEstimate(orModel, req.Size(), req.MaxTokens)
			} else {
				est = estimateCost(model, req.Size(), req.MaxTokens)
			}
			if limit, spent := c.monthlyCap(); limit > 0 && spent+est > limit {
				return nil, errors.New("this call would pass the monthly spending cap")
			}
			if maxUSD > 0 && est > maxUSD {
				return nil, errors.New("this call would cost more than the default task cap")
			}
			var resp *llmResponse
			var err error
			if planner == "openrouter" {
				resp, err = callOpenRouter(ctx, c.openRouterKey(), orModel, req)
			} else {
				resp, err = callClaude(ctx, c.anthropicKey(), model, req)
			}
			if err != nil {
				return nil, err
			}
			_ = c.recordSpendFor(planner, o.Spend, o.SpendLabel, c.spendPlannerLabel(planner, model, orModel), resp)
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
			spec := InferenceSpec{Messages: []ChatMessage{{Role: "system", Content: req.System}, {Role: "user", Content: req.User}}, Params: InferenceParams{MaxTokens: req.MaxTokens}}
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
