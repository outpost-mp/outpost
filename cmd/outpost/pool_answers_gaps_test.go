package main

import (
	"strings"
	"testing"
)

// An answer has collapsed when its last 2,000 bytes are one tiny piece, 10,000 in a code block; the limits count exactly.
func TestWhenAnAnswerHasCollapsed(t *testing.T) {
	long := "0123456789abcdef"
	for name, c := range map[string]struct {
		pieces []string
		want   bool
	}{
		"one sign":                         {[]string{strings.Repeat("a", collapseSpan+1)}, true},
		"one sign, one byte short":         {[]string{strings.Repeat("a", collapseSpan)}, false},
		"after a sound start":              {[]string{"The answer is", strings.Repeat("a", collapseSpan+1)}, true},
		"with a sound end":                 {[]string{strings.Repeat("a", 3*collapseSpan), "b"}, false},
		"the longest piece":                {[]string{strings.Repeat(long, collapseSpan/len(long)+2)}, true},
		"a longer piece":                   {[]string{strings.Repeat(long+"g", collapseSpan/len(long)+2)}, false},
		"spaces":                           {[]string{strings.Repeat(" ", 2*collapseSpan)}, false},
		"new lines":                        {[]string{strings.Repeat("\n", 2*collapseSpan)}, false},
		"signs in a code block":            {[]string{"```\n", strings.Repeat("-", 2*collapseSpan)}, false},
		"very many in a code block":        {[]string{"```\n", strings.Repeat("-", collapseCode+1)}, true},
		"after a code block":               {[]string{"```\nx\n```\n", strings.Repeat("-", collapseSpan+1)}, true},
		"a code block that is set in":      {[]string{"list:\n  ```go\n", strings.Repeat("-", 2*collapseSpan)}, false},
		"the marks come in parts":          {[]string{"`", "``", "\n", strings.Repeat("-", 2*collapseSpan)}, false},
		"marks in the middle of a line":    {[]string{"use ``` here\n", strings.Repeat("-", 2*collapseSpan)}, true},
		"marks after spaces inside a line": {[]string{"a ```\n", strings.Repeat("-", 2*collapseSpan)}, true},
		"four marks open one block":        {[]string{"````\n", strings.Repeat("-", 2*collapseSpan)}, false},
	} {
		var a answerTail
		for _, p := range c.pieces {
			a.add(p)
		}
		if a.collapsed() != c.want {
			t.Errorf("%s: %v", name, !c.want)
		}
		// The same text word by word, as a model streams it, and far more of it than is kept.
		var b answerTail
		b.add(strings.Repeat("sound text, ", 5000) + "\n")
		n := b.n
		for _, r := range strings.Join(c.pieces, "") {
			b.add(string(r))
			n++
		}
		if b.collapsed() != c.want {
			t.Errorf("%s, streamed after a long text: %v", name, !c.want)
		}
		if b.n != n || len(b.b) > 4*collapseCode || len(b.b) < min(n, collapseCode+collapsePiece) {
			t.Errorf("%s: %d bytes seen, want %d; %d kept", name, b.n, n, len(b.b))
		}
	}
}

// What counts as an answer of nothing but repeats, to the byte.
func TestShortAnswersThatOnlyRepeat(t *testing.T) {
	piece16 := "abcdefghijklmnop"
	for _, c := range []struct{ said, want string }{
		{strings.Repeat("a", 24), "a"},
		{strings.Repeat("a", 23), ""},
		{strings.Repeat("abcd", 6), "abcd"},
		{strings.Repeat("abcde", 6), "abcde"},
		{strings.Repeat("abcde", 5) + "abcd", ""},
		{strings.Repeat("abcde", 6) + "ab", "abcde"},
		{strings.Repeat(piece16, 6), piece16},
		{strings.Repeat(piece16+"q", 8), ""},
		{"  " + strings.Repeat("ab", 12) + "\n", "ab"},
		{strings.Repeat("a", 30) + "b", ""},
		{"", ""},
	} {
		if got := repeatedPiece(c.said); got != c.want {
			t.Errorf("%q: %q, want %q", c.said, got, c.want)
		}
	}
	for _, c := range []struct {
		said, want string
		bad        bool
	}{
		{"OK", "OK", false},
		{strings.Repeat("OK ", 20), "OK", false},
		{strings.Repeat("ok.", 20), "OK", false},
		{strings.Repeat("KO", 20), "OK", false}, // cut in the middle of the word
		{strings.Repeat("no ", 20), "OK", true},
		{strings.Repeat("O", 40), "OK", true},
		{strings.Repeat("!", 40), "OK", true},
		{"Yes, it is: " + strings.Repeat("!", 90), "OK", true},
		{strings.Repeat("23 ", 20), "23", false},
		{strings.Repeat("7", 40), "23", true},
	} {
		if onlyRepeats(c.said, c.want) != c.bad {
			t.Errorf("%q for %q: %v", c.said, c.want, !c.bad)
		}
	}
}

// The long question holds the answer it is judged by, and fits the context the model was loaded with.
func TestTheLongQuestionOfAPool(t *testing.T) {
	for _, words := range []int{50, poolSlowWords, poolLongWords} {
		text := poolLongText(words)
		if !strings.Contains(text, "Shelf 3 holds "+poolLongAnswer+" boxes") {
			t.Errorf("%d words: the answer is not in the text", words)
		}
		if strings.Contains(text, "Shelf 4 holds "+poolLongAnswer+" ") || strings.Contains(text, "Shelf 2 holds "+poolLongAnswer+" ") {
			t.Error("the shelf beside it has the same answer")
		}
		if n := len(strings.Fields(text)); n < words || n > words+40 {
			t.Errorf("%d words asked for, %d written", words, n)
		}
		if !strings.HasPrefix(text, "Read this") || !strings.HasSuffix(text, "number only.") {
			t.Error("the text has no question")
		}
	}
	for ctx, want := range map[int]int{1000: 400, 2048: 819, 1 << 20: poolLongWords} {
		if got := poolLongFor(ctx); got != want {
			t.Errorf("context %d: %d words, want %d", ctx, got, want)
		}
	}
}
