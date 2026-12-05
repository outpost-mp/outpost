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
