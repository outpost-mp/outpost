package main

import (
	"strings"
	"testing"
)

func TestTemplatePhrasesAreInThePrompts(t *testing.T) {
	prompts := strings.ToLower(projectGuidance(&Project{}, true) + projectThreadGuidance + threadBlockHints + projectResearchHelp)
	for _, p := range templatePhrases {
		if !strings.Contains(prompts, p) {
			t.Errorf("no prompt says %q any more: update templatePhrases", p)
		}
	}
	if !strings.Contains(routeGuidance, exampleThreadBrief) {
		t.Error("routeGuidance has another example brief: update exampleThreadBrief")
	}
}

func TestWithoutTemplate(t *testing.T) {
	for in, want := range map[string]string{
		"A complete request for the planner: what to change and why, the files involved, how to check it.": "",
		"A complete request for the planner: What to change and why, the files involved, how to check it":  "",
		"A complete request for the planner.":                                                                             "",
		"What to change and why:\nThe files involved:\nHow to check it:":                                                  "",
		"A complete request for the planner: What to change and why: add farewell.py.":                                    "add farewell.py.",
		"A complete request for the planner: add farewell.py with a test.":                                                "add farewell.py with a test.",
		"**What to change and why:** add farewell.py":                                                                     "add farewell.py",
		"Plan only\nA complete request for the planner: add greet.py":                                                     "Plan only\nadd greet.py",
		"A complete request for the planner: what to change and why, the files involved, how to check it.\nAdd greet.py.": "Add greet.py.",
		"Explain how to check it works":                                                                                   "Explain how to check it works",
		"Tell me what to change and why the build fails":                                                                  "Tell me what to change and why the build fails",
		"Write a complete request for the planner module docs":                                                            "Write a complete request for the planner module docs",
	} {
		if got := withoutTemplate(in); got != want {
			t.Errorf("withoutTemplate(%q) = %q, want %q", in, got, want)
		}
	}
	if got := statusLine("A complete request for the planner: what to change and why, the files involved, how to check it.\nAdded greet.py."); got != "Added greet.py." {
		t.Errorf("status line %q", got)
	}
}

// A local model copied the [start task] example of its instructions, and a task was made of it.
func TestProjectBlocksDropTheExample(t *testing.T) {
	c, p, ch, _, _ := projectWithThreads(t)
	for _, block := range []string{
		"[start task]\nA complete request for the planner: what to change and why, the files involved, how to check it.\n[/start task]",
		"[start thread]\nTitle: the goal in three to six words, starting with a verb\nBrief: what the thread has to do, what helps it, and what to report back\n[/start thread]",
		"[start thread]\nTitle: Parser error handling review\nBrief: " + exampleThreadBrief + "\n[/start thread]",
		"[to thread]\nThread: its title or id from the list below\nMessage: what to tell it\n[/to thread]",
	} {
		m := c.projectBlocks(p, ch.ID, block, offerScope{}, false)
		if len(m.Tasks)+len(m.Threads) != 0 || m.Error != "" || m.Text != templateBlockNote {
			t.Errorf("%q: tasks %v, threads %v, error %q, text %q", block, m.Tasks, m.Threads, m.Error, m.Text)
		}
	}
}
