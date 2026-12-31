package main

// What the person asked for, held on to where a small model lets it slip: the exact examples of the request are put
// beside the plan's version of it, and a fix round that changes what the tests expect has to do it a second time.

import (
	"os"
	"regexp"
	"slices"
	"strings"
)

const (
	maxExamples     = 8
	maxExampleBytes = 900
	maxExampleLine  = 220
)

var (
	exampleFenceRe = regexp.MustCompile("(?s)```[^\n]*\n.*?```")
	exampleSpanRe  = regexp.MustCompile("`[^`\n]+`|\"[^\"\n]+\"")
)

// isExample says whether a quoted piece of a request shows input, output or a command, and not just the name of a file
// or a function.
func isExample(s string) bool {
	return s != "" && (strings.ContainsAny(s, " \t{[\"'=%<>|\\") || s[0] >= '0' && s[0] <= '9')
}

// sentenceAround is the sentence of line that holds line[from:to], cut to about maxExampleLine bytes.
func sentenceAround(line string, from, to int) string {
	quoted := exampleSpanRe.FindAllStringIndex(line, -1)
	start, end := 0, len(line)
	for i := 0; i+1 < len(line); i++ {
		if (line[i] != '.' && line[i] != '!' && line[i] != '?') || line[i+1] != ' ' ||
			slices.ContainsFunc(quoted, func(q []int) bool { return i >= q[0] && i < q[1] }) {
			continue
		}
		if i < from {
			start = i + 2
		} else if i >= to {
			end = i + 1
			break
		}
	}
	if end-start > maxExampleLine { // keep what leads up to the example
		start = max(start, from-maxExampleLine/2)
		end = min(end, max(to, start+maxExampleLine))
		for start < from && line[start]&0xC0 == 0x80 {
			start++
		}
		for end < len(line) && line[end]&0xC0 == 0x80 {
			end++
		}
	}
	return strings.TrimSpace(line[start:end])
}

// requestExamples picks out of a request its code blocks and the sentences that quote an example, word for word.
func requestExamples(req string) []string {
	var out []string
	size := 0
	add := func(s string) {
		if s != "" && len(out) < maxExamples && size+len(s) <= maxExampleBytes && !slices.Contains(out, s) {
			out = append(out, s)
			size += len(s)
		}
	}
	for _, block := range exampleFenceRe.FindAllString(req, -1) {
		add(block)
	}
	for _, line := range strings.Split(exampleFenceRe.ReplaceAllString(req, "\n"), "\n") {
		for _, at := range exampleSpanRe.FindAllStringIndex(line, -1) {
			if isExample(line[at[0]+1 : at[1]-1]) {
				add(sentenceAround(line, at[0], at[1]))
			}
		}
	}
	return out
}

// examplesBlock puts the request's examples after what the planner wrote, "" when it has none.
func examplesBlock(req string) string {
	ex := requestExamples(req)
	if len(ex) == 0 {
		return ""
	}
	return "\nThe user's own examples, word for word. Output, input and commands must be exactly as shown here, down to spaces, leading zeros and quoting, and tests expect exactly that. Where the instructions or the summary say otherwise, these are right:\n- " +
		strings.Join(ex, "\n- ") + "\n"
}

// testFilesNow are all the test files of the project as they are.
func (t *Task) testFilesNow() map[string]string {
	out := map[string]string{}
	for _, f := range listRepo(t.repoDir()) {
		if !isTestPath(f.Path) || f.Bytes > 1<<20 {
			continue
		}
		if full, err := safeJoin(t.repoDir(), f.Path); err == nil {
			if b, err := os.ReadFile(full); err == nil {
				out[f.Path] = string(b)
			}
		}
	}
	return out
}

var (
	testLiteralRe = regexp.MustCompile("\"(?:\\\\.|[^\"\\\\\n])*\"|'(?:\\\\.|[^'\\\\\n])*'|`[^`\n]*`|\\b\\d+(?:\\.\\d+)?\\b")
	// lines whose values are no expectation: imports and comments
	testAsideRe = regexp.MustCompile(`^\s*(?:import\b|from\s+\S+\s+import\b|const .*=\s*require\(|//|#|\*|(?:\w+\s+|\.\s+|_\s+)?"[\w./-]+"\s*$)`)
)

// testValues counts the values written out in a test file.
func testValues(text string) map[string]int {
	out := map[string]int{}
	for _, line := range strings.Split(text, "\n") {
		if testAsideRe.MatchString(line) {
			continue
		}
		for _, v := range testLiteralRe.FindAllString(line, -1) {
			if len(v) > 1 && (v[0] == '"' || v[0] == '\'' || v[0] == '`') {
				v = v[1 : len(v)-1]
			}
			out[v]++
		}
	}
	return out
}

// expectChange says what a change to a test file did to what it expects: the values that are gone and those that are
// new. weaker is false when it only adds, or when the request itself shows every new value and none of the old ones.
func expectChange(was, now, request string) (gone, added []string, weaker bool) {
	a, b := testValues(was), testValues(now)
	for v, n := range a {
		if b[v] < n {
			gone = append(gone, v)
		}
	}
	for v, n := range b {
		if a[v] < n {
			added = append(added, v)
		}
	}
	slices.Sort(gone)
	slices.Sort(added)
	if weakerTests(was, now) {
		return gone, added, true
	}
	if len(gone) == 0 {
		return gone, added, false
	}
	asked := len(added) > 0 &&
		!slices.ContainsFunc(added, func(v string) bool { return len(v) < 4 || !strings.Contains(request, v) }) &&
		!slices.ContainsFunc(gone, func(v string) bool { return len(v) >= 4 && strings.Contains(request, v) })
	return gone, added, !asked
}

// rewrittenTests are the test files among those a fix round changed that now expect something else than before it.
// what says the difference, for the next fix round.
func (t *Task) rewrittenTests(before map[string]string, changed []string, request string) (files []string, what string) {
	values := func(v []string) string {
		if len(v) == 0 {
			return "nothing"
		}
		var q []string
		for _, s := range v[:min(len(v), 5)] {
			q = append(q, "`"+clip(s, 60)+"`")
		}
		return strings.Join(q, ", ")
	}
	var said []string
	for _, f := range changedTests(changed) {
		was, had := before[shortRel(f)]
		if !had {
			continue
		}
		full, err := safeJoin(t.repoDir(), f)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil && !os.IsNotExist(err) {
			continue
		}
		gone, added, weaker := expectChange(was, string(b), request)
		if weaker {
			files = append(files, shortRel(f))
			said = append(said, "in "+shortRel(f)+" it took out "+values(gone)+" and put in "+values(added))
		}
	}
	return files, strings.Join(said, "; ")
}
