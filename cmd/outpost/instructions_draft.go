package main

// "Draft from the files" (like Claude Code's /init): the project's planner reads a summary of the
// project's files (the file list, README, build and package manifests, any existing instruction
// file) and writes a first set of standing rules. Nothing is saved: the text goes into the
// project's Instructions box for the owner to edit and save.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

const draftSystem = `You write the standing instructions for a coding project, like the file that coding assistants read before they touch a project. You are given the project's file list and the text of its key files. Write a short Markdown list of rules for the people and models who will change this code. Cover only what you can see in the files:
- what the project is, in one line
- the language, framework and main folders
- how to build, test and run it (the exact commands the files show)
- conventions that are visible (formatting, naming, dependencies kept or avoided)
- anything a newcomer would likely get wrong

Do not invent commands, tools or rules the files do not show. Do not repeat the file list. Keep it under 40 lines and 4000 characters. Answer with the instructions only, no preface.`

// draftKeyFiles are read first, in this order, from the project's root.
var draftKeyFiles = []string{"OUTPOST.md", "AGENTS.md", "CLAUDE.md", "README.md", "README", "README.txt", "go.mod", "package.json", "pyproject.toml",
	"setup.py", "requirements.txt", "Cargo.toml", "pom.xml", "build.gradle", "Makefile", "build.sh", "Dockerfile", ".editorconfig"}

// draftPrompt builds the user message from the repo, within budget characters.
func draftPrompt(repo string, budget int) string {
	files := promptFiles(repo)
	if len(files) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Project files:\n" + clipText(listFilesIn(files, ""), min(budget/3, 6000)) + "\n")
	left := budget - b.Len()
	for _, name := range draftKeyFiles {
		if left < 400 {
			break
		}
		sp, err := safeJoin(repo, name)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(sp)
		if err != nil || !textFile(data) {
			continue
		}
		s := clipText(strings.TrimSpace(string(data)), min(3000, left))
		if s == "" {
			continue
		}
		fmt.Fprintf(&b, "\n--- %s ---\n%s\n", name, s)
		left = budget - b.Len()
	}
	return b.String()
}

// cleanDraft strips a code fence a model may wrap the answer in.
func cleanDraft(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if i := strings.Index(s, "\n"); i >= 0 {
			s = s[i+1:]
		}
		s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "```"))
	}
	return clipInstructions(s)
}

// draftInstructions asks the project's planner for the text.
func (c *Controller) draftInstructions(ctx context.Context, p *Project, uid string) (string, error) {
	planner, model, orModel, maxUSD, err := c.projectPlanner(p, uid)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	repo, name := p.repoDir(), p.Name
	p.mu.Unlock()
	budget, maxOut := 16000, 1500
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
			_ = c.recordSpendFor(planner, "projdraft_"+p.ID, name+" · instructions draft", c.spendPlannerLabel(planner, model, orModel), resp)
			return resp, nil
		}
	} else {
		node, aerr := c.acquireModelNode(ctx, strings.TrimPrefix(planner, "node:"), "", chatWait)
		if aerr != nil {
			return "", aerr
		}
		defer c.releaseNode(node)
		ctxTok := c.nodeCtx(node)
		maxOut = min(maxOut, ctxTok/3)
		budget = min(budget, max((ctxTok-maxOut)*3-len(draftSystem)-1500, 3000))
		step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
			spec := InferenceSpec{Messages: []ChatMessage{{Role: "system", Content: req.System}, {Role: "user", Content: req.User}}, Params: InferenceParams{MaxTokens: req.MaxTokens}}
			out, err := c.runInferenceJob(ctx, node, spec, "Instructions draft", 5*time.Minute)
			if err != nil {
				return nil, err
			}
			return &llmResponse{Text: out.Text}, nil
		}
	}
	user := draftPrompt(repo, budget)
	if user == "" {
		return "", errors.New("the project has no files yet: add some first, then draft the instructions")
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	resp, err := step(ctx, llmRequest{System: draftSystem, User: user, MaxTokens: maxOut, Temperature: 0.2, Label: "Drafting project instructions"})
	if err != nil {
		return "", err
	}
	text := cleanDraft(resp.Text)
	if text == "" {
		return "", errors.New("the planner gave no text; try again or pick a different planner for the project")
	}
	return text, nil
}

// handleDraftInstructions: POST /api/projects/{id}/draft-instructions returns {"text": ...}.
func (c *Controller) handleDraftInstructions(w http.ResponseWriter, r *http.Request) {
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": "no such project"})
		return
	}
	text, err := c.draftInstructions(r.Context(), p, c.me(r).ID)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"text": text})
}
