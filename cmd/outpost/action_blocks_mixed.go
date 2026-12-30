package main

// A local model that was trained to call tools in a format of its own (Qwen's <tool_call><function=…><parameter=…>)
// sometimes writes an action block in it, or in a mix of the two: "<tool_call> <function=start task] … </parameter>".
// plainBlockTags turns those into the block they stand for before the blocks are read.

import (
	"regexp"
	"slices"
	"strings"
)

const toolTag = `<[ \t]*/?[ \t]*(?:tool_call|(?:function|parameter)(?:[ \t]*=[^>\]\n]*)?)[ \t]*[\]>]`

var (
	// mixedOpenRe opens a block as if it were a function of that name, at the start of a line.
	mixedOpenRe = regexp.MustCompile(`(?im)^[ \t]*(?:<tool_call>\s*)?<[ \t]*function[ \t]*=[ \t]*["'\[]?[ \t]*(start|to|schedule)[ _\-]*(task|thread|research)[ \t]*["']?[ \t]*[\]>]+`)
	mixedEndRe  = regexp.MustCompile(`(?i)<[ \t]*/[ \t]*(?:function|tool_call)[ \t]*>`)
	// blockParamRe is a parameter that the block writes as a line of its own; the text of any other is the block's text.
	blockParamRe = regexp.MustCompile(`(?i)<[ \t]*parameter[ \t]*=[ \t]*["']?(title|brief|thread|message|when)["']?[ \t]*[\]>][ \t]*\n?`)
	toolTagRe    = regexp.MustCompile(`(?i)` + toolTag)
	// toolTagEndRe are such tags on lines of their own, or left at the very end.
	toolTagEndRe = regexp.MustCompile(`(?im)(?:^[ \t]*(?:` + toolTag + `[ \t]*)+$|(?:\s*` + toolTag + `)+\s*\z)`)
	// toolTagLineRe is what is left of a call that nothing could read, at the start of a line.
	toolTagLineRe = regexp.MustCompile(`(?im)^ {0,3}(?:<tool_call>|<[ \t]*function[ \t]*=)`)
	anyBlockTagRe = regexp.MustCompile(`(?im)(?:\[|<)[ \t]*(/?)[ \t]*(?:start[ _\-]*(?:task|thread|research)|to[ _\-]*thread|schedule[ _\-]*task)[ \t]*(?:\]|>)`)
)

// plainBlockTags rewrites the blocks of an answer that are written as tool calls. text has its quoted parts masked.
func plainBlockTags(text string) string {
	for from := 0; ; {
		m := mixedOpenRe.FindStringSubmatchIndex(text[from:])
		if m == nil {
			break
		}
		name := strings.ToLower(text[from+m[2]:from+m[3]] + " " + text[from+m[4]:from+m[5]])
		head, body := text[:from+m[0]], text[from+m[1]:]
		rest := "" // what follows this block
		if next := mixedOpenRe.FindStringIndex(body); next != nil {
			body, rest = body[:next[0]], body[next[0]:]
		}
		if t := anyBlockTagRe.FindStringSubmatchIndex(body); t != nil {
			body, rest = body[:t[0]], body[t[0]:]+rest
			if t[2] != t[3] { // its own closing tag
				rest = rest[t[1]-t[0]:]
			}
		} else if e := mixedEndRe.FindStringIndex(body); e != nil {
			body, rest = body[:e[0]], body[e[1]:]+rest
		}
		body = blockParamRe.ReplaceAllStringFunc(body, func(p string) string {
			k := blockParamRe.FindStringSubmatch(p)[1]
			return "\n" + strings.ToUpper(k[:1]) + strings.ToLower(k[1:]) + ": "
		})
		body = strings.TrimSpace(toolTagRe.ReplaceAllString(body, "\n"))
		if name == "schedule task" {
			body = strings.Replace(body, "Brief: ", "", 1)
		}
		block := "\n[" + name + "]\n" + body + "\n[/" + name + "]\n"
		if body == "" {
			block = "\n"
		}
		text = head + block + rest
		from = len(head) + len(block)
	}
	if anyBlockTagRe.MatchString(text) { // stray closing tags in or behind a block
		for _, b := range []*actionBlock{taskBlockRe, threadBlockRe, toThreadBlockRe, researchBlockRe, scheduleBlockRe} {
			for _, m := range b.FindAllStringSubmatch(text, -1) {
				if clean := toolTagEndRe.ReplaceAllString(m[1], ""); clean != m[1] {
					text = strings.Replace(text, m[1], clean, 1)
				}
			}
		}
		text = toolClosersRe.ReplaceAllString(text, "")
	}
	return text
}

// toolClosersRe are lines with nothing but closing tags of a call.
var toolClosersRe = regexp.MustCompile(`(?im)^[ \t]*(?:</[ \t]*(?:tool_call|function|parameter)[ \t]*>[ \t]*)+$`)

// startedRe is the other half of a report of a start: "First task is already started."
var startedRe = regexp.MustCompile(`(?i)\b(?:tasks?|threads?|work|it|both|one|part)\b[^.!?\n]{0,40}\b(?:is|are|was|has|have)\b(?: been)? (?:already|now)(?: been)? (?:started|running|under ?way|in progress|being worked on)[\s.!…*]*$`)

const saidStartNote = "Outpost left out a second task that asked for nothing: its text only said that the work had started."

// dropSaidStarts takes out task blocks that only report a start: a model that had written one task for both parts of a
// request put "First task is already started. I've started one task that covers both changes" in a second block, and
// both parts were done twice. The same request twice counts once. The last block left is never dropped.
func dropSaidStarts(asks []string) (out []string, note string) {
	for i, a := range asks {
		if len(asks)-i-1+len(out) > 0 {
			if slices.ContainsFunc(out, func(o string) bool { return sameWords(o, a) }) {
				continue
			}
			if reportsStart(a) {
				note = saidStartNote
				continue
			}
		}
		out = append(out, a)
	}
	return out, note
}

// reportsStart: the text begins by saying that work was started and says in the chat's own voice that it started it, or
// says nothing else at all.
func reportsStart(s string) bool {
	const near = 12 // from its start on: "Log a line that says: I started a task" is a request
	says := func(x string) bool {
		at := startedRe.FindStringIndex(x)
		if at == nil && claimsStart(x) {
			at = startClaimRe.FindStringIndex(x)
		}
		return at != nil && at[0] <= near
	}
	lines := saidSentences(s)
	if len(lines) == 0 || !says(lines[0]) {
		return false
	}
	return claimsStart(s) || !slices.ContainsFunc(lines, func(x string) bool { return !says(x) })
}
