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
	p.mu.Lock()
	repo, name := p.repoDir(), p.Name
	p.mu.Unlock()
	resp, err := c.projectComplete(ctx, p, uid, projectCall{
		Spend: spendIDFor("projdraft_", p, uid), SpendLabel: name + " · instructions draft", Job: "Instructions draft", Label: "Drafting project instructions",
		System: draftSystem, Budget: 16000, MaxOut: 1500, Temperature: 0.2,
		User: func(budget int) string { return draftPrompt(repo, budget) },
	})
	if errors.Is(err, errNoPromptText) {
		return "", errors.New("the project has no files yet: add some first, then draft the instructions")
	}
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
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	text, err := c.draftInstructions(r.Context(), p, c.me(r).ID)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"text": text})
}
