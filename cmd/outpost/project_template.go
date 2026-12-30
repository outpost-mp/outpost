package main

// The project chat's prompts show what an action block looks like, with words that say what to write in it. A small local
// model sometimes copies those words. They are no request: a block that holds nothing else starts and sends nothing,
// and the labels copied in front of a real request are taken off, so that neither a thread's name nor a line of a status
// list repeats the instructions.

import (
	"regexp"
	"strings"
	"unicode"
)

// templatePhrases are the words inside the example blocks of projectGuidance, projectThreadGuidance, threadBlockHints
// and projectResearchHelp. project_template_test.go checks that each is still there.
var templatePhrases = []string{
	"a complete request for the planner", "what to change and why", "the files involved", "how to check it",
	"the goal in three to six words, starting with a verb",
	"what the thread has to do", "what helps it", "and what to report back",
	"its title or id from the list below", "what to tell it",
	"the complete question, understandable on its own",
}

var (
	templatePhraseRe = regexp.MustCompile(`(?i)(?:` + phrasesPattern(templatePhrases) + `|\b(?:title|brief|thread|message)[ \t]*:)`)
	// templateLeadRe: the request's placeholder copied in front of the request, whole or in part, at the start of a line.
	templateLeadRe = regexp.MustCompile(`(?im)^[ \t>*_"'\[\]<-]*(?:a[ \t]+complete[ \t]+request[ \t]+for[ \t]+the[ \t]+planner[ \t]*(?:[:.\]>*_"'—-]+|$)[ \t]*` +
		`(?:what[ \t]+to[ \t]+change[ \t]+and[ \t]+why(?:,[ \t]*the[ \t]+files[ \t]+involved,[ \t]*how[ \t]+to[ \t]+check[ \t]+it)?[ \t]*(?:[:.*_"'—-]+|$)[ \t]*)?` +
		`|what[ \t]+to[ \t]+change[ \t]+and[ \t]+why[ \t]*:[*_]*[ \t]*)`)
)

func phrasesPattern(list []string) string {
	out := make([]string, len(list))
	for i, p := range list {
		words := strings.FieldsFunc(p, func(r rune) bool { return !unicode.IsLetter(r) })
		out[i] = `\b` + strings.Join(words, `[^\pL\pN]+`) + `\b`
	}
	return strings.Join(out, "|")
}

// templateOnly reports whether s holds words of the examples and nothing of its own.
func templateOnly(s string) bool {
	if !templatePhraseRe.MatchString(s) {
		return false
	}
	return !strings.ContainsFunc(templatePhraseRe.ReplaceAllString(s, ""), func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) })
}

// withoutTemplate is s without the labels copied from the example, and "" when nothing else was written.
func withoutTemplate(s string) string {
	if templateOnly(s) {
		return ""
	}
	return strings.TrimSpace(templateLeadRe.ReplaceAllString(s, ""))
}

// The example thread of routeGuidance is a real request for a project that has a parser.
const exampleThreadBrief = "Review the parser module and write up how it handles errors, with examples."

// dropTemplates takes the examples' words out of the blocks of an answer: asks, threads, messages to threads and the
// research question. owner is what the owner last wrote. dropped counts the blocks that held nothing else.
func dropTemplates(owner string, asks []string, threads []threadBlock, sends []toThreadBlock, research string) ([]string, []threadBlock, []toThreadBlock, string, int) {
	dropped := 0
	var a []string
	for _, s := range asks {
		if s = withoutTemplate(s); s != "" {
			a = append(a, s)
		} else {
			dropped++
		}
	}
	var th []threadBlock
	for _, b := range threads {
		if templateOnly(b.title) {
			b.title = ""
		}
		b.brief = withoutTemplate(b.brief)
		if b.brief == "" {
			b.brief = b.title
		}
		if b.brief == "" || sameWords(b.brief, exampleThreadBrief) && !strings.Contains(strings.ToLower(owner), "parser") {
			dropped++
			continue
		}
		if b.title == "" {
			b.title = clip(oneLine(chatTitle(b.brief)), 80)
		}
		th = append(th, b)
	}
	var s []toThreadBlock
	for _, m := range sends {
		if m.message = withoutTemplate(m.message); m.message != "" && !templateOnly(m.ref) {
			s = append(s, m)
		} else {
			dropped++
		}
	}
	if research != "" {
		if research = withoutTemplate(research); research == "" {
			dropped++
		}
	}
	return a, th, s, research, dropped
}

// templateBlockNote goes above an answer whose blocks started nothing because they only repeated the example.
const templateBlockNote = "**Outpost started nothing for a block that only repeated the example in its instructions.** To have that done, ask for it again."
