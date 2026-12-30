package main

// Action blocks in a project chat answer ([start task], [start thread], [to thread], [start research])
// are plain text the model writes, not tool calls. Small models vary the spelling: [start_task],
// [Start Task], <start_task>, and sometimes forget the closing tag at the end of the answer. actionBlock
// reads those variants. It has the same methods as the regexp it replaces, so callers did not change.

import (
	"regexp"
	"strings"
)

type actionBlock struct {
	closed   *regexp.Regexp // open ... close
	unclosed *regexp.Regexp // open at the start of a line, to the end of the answer (nil: not accepted)
}

var (
	// shortTaskRe is "[task] … [/task]", which a local model writes for [start task]. It counts only when it is closed
	// and each tag stands alone on its line (not indented as code), so a sentence that names the tags starts nothing.
	shortTaskRe = regexp.MustCompile(`(?ims)^ {0,3}\[[ \t]*task[ \t]*\][ \t]*\r?\n(.*?)\r?\n {0,3}\[[ \t]*/[ \t]*task[ \t]*\][ \t]*\r?$`)
	// unreadBlockRe is a line that opens what looks like an action block, whatever its spelling: the tag alone on its
	// line, or closed on the same line. It is only looked for in what is left once the blocks Outpost reads are taken out.
	unreadBlockRe = regexp.MustCompile(`(?im)^ {0,3}(?:\*\*)?(?:\[|<)[ \t]*` + unreadName + `[ \t]*(?:[:=][^\]>\n]*)?(?:\]|>)(?:\*\*)?(?:[ \t]*\r?$|[^\n]*(?:\[|<)[ \t]*/[ \t]*` + unreadName + `[ \t]*(?:\]|>)[ \t]*\r?$)`)
)

const unreadName = `(?:(?:start|new|create|begin|open)[ _\-]*(?:a[ _\-]*)?(?:task|thread|research)s?|schedule[ _\-]*(?:a[ _\-]*)?(?:task|thread)|(?:send[ _\-]*)?to[ _\-]*thread|task|research)`

// unreadBlockNote goes above an answer that still holds such a line.
const unreadBlockNote = "**Outpost could not read a block in this answer, so nothing was started for it.** To have that done, ask for it again."

// startClaimRe is an answer saying that it is starting work: "I started a task to …", "Starting one task to cover
// both". English only. A sentence about earlier work ("I already started a task") is not one.
var (
	startClaimRe = regexp.MustCompile(`(?im)(?:\b(?:I(?:['’](?:ve|m)| have| am)?|Outpost(?: has)?)(?: (?:just|now))? |(?:^|[.!?:] +)(?:\*\*)?(?:(?:ok|okay|sure|done)[,.!] +)?)` +
		`(?:started|starting|created|creating|opened|opening|queued|queuing|launched|launching|kicked off|kicking off) ` +
		`(?:a|an|one|two|three|another|the|\d) (?:(?:new|single|separate|follow-up|research) )?(?:task|thread|research)s?\b[^.!?\n]*`)
	earlierRe = regexp.MustCompile(`(?i)\b(?:already|earlier|before|previously|yesterday|last)\b`)
)

// startedNothingNote goes above an answer that says it started work when it started and sent nothing. It is worded so
// that it stays true when the answer meant work started some other time.
const startedNothingNote = "**This answer started nothing.** No task or thread was created by it. If you expected one, ask for it again."

// claimsStart reports whether text, outside code fences and quoted lines, says that it is starting work.
func claimsStart(text string) bool {
	masked, _ := maskQuoted(text)
	for _, s := range startClaimRe.FindAllString(masked, -1) {
		if !earlierRe.MatchString(s) {
			return true
		}
	}
	return false
}

// joinParagraphs puts b under a, or returns the one that is not empty.
func joinParagraphs(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + "\n\n" + b
}

// splitShortTasks takes the "[task]" blocks out of an answer. It runs after the other blocks are out, so one written
// inside a thread's brief, a message or a task's request stays part of that text.
func splitShortTasks(text string) (string, []string) {
	var asks []string
	for _, m := range shortTaskRe.FindAllStringSubmatch(text, -1) {
		if s := strings.TrimSpace(m[1]); s != "" {
			asks = append(asks, s)
		}
	}
	if len(asks) == 0 {
		return text, nil
	}
	rest := strings.TrimSpace(shortTaskRe.ReplaceAllString(text, ""))
	return regexp.MustCompile(`\n{3,}`).ReplaceAllString(rest, "\n\n"), asks
}

// unreadBlock reports whether text, outside code fences and quoted lines, still holds what looks like an action block.
func unreadBlock(text string) bool {
	masked, _ := maskQuoted(text)
	return unreadBlockRe.MatchString(masked) || toolTagLineRe.MatchString(masked)
}

// newActionBlock builds the reader for the block called name ("start task"). A missing closing tag is
// accepted only when unclosedOK, and then only for an opening tag that is alone on its line.
func newActionBlock(name string, unclosedOK bool) *actionBlock {
	words := strings.Fields(name)
	for i := range words {
		words[i] = regexp.QuoteMeta(words[i])
	}
	n := strings.Join(words, `[ _\-]*`)
	open := `(?:\[|<)\s*` + n + `\s*(?:\]|>)`
	closeTag := `(?:\[|<)\s*/\s*` + n + `\s*(?:\]|>)`
	b := &actionBlock{closed: regexp.MustCompile(`(?is)` + open + `\s*(.*?)\s*` + closeTag)}
	if unclosedOK {
		b.unclosed = regexp.MustCompile(`(?ims)^[ \t]*` + open + `[ \t]*\n\s*(.*?)\s*\z`)
	}
	return b
}

func (b *actionBlock) FindAllStringSubmatch(text string, n int) [][]string {
	out := b.closed.FindAllStringSubmatch(text, n)
	if b.unclosed != nil {
		rest := b.closed.ReplaceAllString(text, "")
		if m := b.unclosed.FindStringSubmatch(rest); m != nil && strings.TrimSpace(m[1]) != "" {
			out = append(out, m)
		}
	}
	return out
}

func (b *actionBlock) FindStringSubmatch(text string) []string {
	if all := b.FindAllStringSubmatch(text, 1); len(all) > 0 {
		return all[0]
	}
	return nil
}

func (b *actionBlock) ReplaceAllString(text, repl string) string {
	text = b.closed.ReplaceAllString(text, repl)
	if b.unclosed != nil {
		text = b.unclosed.ReplaceAllString(text, repl)
	}
	return text
}
