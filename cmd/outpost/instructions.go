package main

import (
	"os"
	"path/filepath"
	"strings"
)

// maxInstructions (in characters) caps the standing rules so they cannot crowd a small
// local model's context window.
const maxInstructions = 8000

func clipInstructions(s string) string {
	return clipRunes(strings.TrimSpace(s), maxInstructions)
}

// instructionFiles are the files at the root of a project's files that hold its
// standing rules, in order of preference: only the first one that has text is used,
// so a repo that also keeps an AGENTS.md or CLAUDE.md for other tools works as it is.
var instructionFiles = []string{"OUTPOST.md", "AGENTS.md", "CLAUDE.md"}

// repoInstructionsFile returns the text of the first non-empty instruction file in dir, or "".
func repoInstructionsFile(dir string) string {
	for _, name := range instructionFiles {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			if f := strings.TrimSpace(string(b)); f != "" {
				return f
			}
		}
	}
	return ""
}

// instructionsText is the task's standing rules: the text copied from
// Settings when the task was created, then the OUTPOST.md (or else AGENTS.md, or else CLAUDE.md) at the root of the
// task's files if there is one (a follow-up round on a project that has its
// own). Projects can later replace the settings text with their own.
func (t *Task) instructionsText() string {
	t.mu.Lock()
	text := t.Instructions
	t.mu.Unlock()
	if f := repoInstructionsFile(t.repoDir()); f != "" {
		if text != "" {
			text += "\n\n"
		}
		text += f
	}
	return clipInstructions(text)
}

// instructionsBlock is the text put at the top of planner, worker, review
// and fix prompts, or "" when there are none: the standing rules, then the
// repository's skills that apply (repo_skills_task.go).
func (t *Task) instructionsBlock() string {
	skills := t.repoSkillsBlock()
	s := t.instructionsText()
	if s == "" {
		return skills
	}
	return "Project instructions (standing rules; follow them):\n" + s + "\n\n" + skills
}
