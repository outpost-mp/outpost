package main

// Draft project instructions from the code (like Claude Code's /init): a node
// model reads the project's file list and its README, build files and any
// existing instruction file, and writes a short set of standing rules. The
// text is only returned to the Edit dialog; nothing is saved until the owner
// presses Save. Node planners only, so the files never leave the cluster.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const instrDraftSystem = `You write the standing rules for a project, the way a senior developer would brief a new colleague in a few lines. Small local coding models will read your text before every task in this project, so be short and concrete.

Cover only what you can see in the material: the language and framework, how to build and run the tests, the folder layout in a line, conventions to follow (naming, error handling, formatting), and things never to touch (generated or vendored folders). Do not invent facts, do not describe individual functions, and do not repeat the README. If the project already has an instruction file, keep its rules and tighten them.

Answer with the rules only, as a plain list with one rule per line starting with "- ", at most 1500 characters in total.`

// instrDraftFiles are the files read besides the file list, most useful first.
var instrDraftFiles = []string{"OUTPOST.md", "AGENTS.md", "CLAUDE.md", "README.md", "README", "go.mod", "package.json",
	"pyproject.toml", "requirements.txt", "Cargo.toml", "Makefile", "build.sh", "pom.xml", "build.gradle"}

const instrDraftBudget = 9000

var instrDraftTimeout = 5 * time.Minute

// instrDraftInput is the model's user message for a project: the test command,
// the file list and the start of each well-known file that exists.
func instrDraftInput(p *Project) string {
	repo := p.repoDir()
	p.mu.Lock()
	cmd, existing := p.TestCommand, strings.TrimSpace(p.Instructions)
	p.mu.Unlock()
	var b strings.Builder
	if cmd != "" {
		b.WriteString("Test command: " + cmd + "\n\n")
	}
	if existing != "" {
		b.WriteString("Current project instructions (keep what is right):\n" + clipText(existing, 2000) + "\n\n")
	}
	b.WriteString("Project files:\n" + clipText(listFilesText(repo, ""), 3000) + "\n")
	left := instrDraftBudget
	for _, name := range instrDraftFiles {
		if left < 500 {
			break
		}
		data, err := os.ReadFile(filepath.Join(repo, name))
		if err != nil || len(strings.TrimSpace(string(data))) == 0 {
			continue
		}
		part := clipText(strings.TrimSpace(string(data)), min(3000, left))
		left -= len(part)
		b.WriteString("\n--- " + name + " ---\n" + part + "\n")
	}
	return b.String()
}

// cleanInstrDraft keeps the model's rule list: drops code fences and a lead-in
// line, and clips it to the instructions limit.
func cleanInstrDraft(s string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			continue
		}
		out = append(out, strings.TrimRight(l, " \t"))
	}
	return clipInstructions(strings.Join(out, "\n"))
}

func (c *Controller) handleProjectInstructionsDraft(w http.ResponseWriter, r *http.Request) {
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": "no such project"})
		return
	}
	p.mu.Lock()
	planner := p.Planner
	p.mu.Unlock()
	if isCloudPlanner(planner) {
		writeJSON(w, 409, map[string]string{"error": "Drafting reads the project's files, so it only runs on a node's model. Give the project a node planner first."})
		return
	}
	text, err := c.draftInstructions(r.Context(), p, strings.TrimPrefix(planner, "node:"))
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"text": text})
}

func (c *Controller) draftInstructions(ctx context.Context, p *Project, pref string) (string, error) {
	if len(listRepo(p.repoDir())) == 0 {
		return "", errors.New("the project has no files yet; run a task or add files first")
	}
	ctx, cancel := context.WithTimeout(ctx, instrDraftTimeout)
	defer cancel()
	node, err := c.acquireModelNode(ctx, pref, "", chatWait)
	if err != nil {
		return "", err
	}
	defer c.releaseNode(node)
	spec := InferenceSpec{
		Messages: []ChatMessage{{Role: "system", Content: instrDraftSystem}, {Role: "user", Content: instrDraftInput(p)}},
		Params:   InferenceParams{MaxTokens: 700, NoThink: true},
	}
	out, err := c.runInferenceJob(ctx, node, spec, "Drafting project instructions", instrDraftTimeout)
	if err != nil {
		return "", err
	}
	text := cleanInstrDraft(out.Text)
	if text == "" {
		return "", errors.New("the model returned nothing; try again")
	}
	return text, nil
}
