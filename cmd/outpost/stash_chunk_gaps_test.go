package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// chunked is the passages of a document as "heads| text", with line breaks shown as "/".
func chunked(ps []Passage) (out []string) {
	for _, p := range ps {
		out = append(out, p.Head+"| "+strings.ReplaceAll(p.Text, "\n", "/"))
	}
	return out
}

const plainWords = "The pump is checked twice a year by the person on duty."

// Which short lines are headings, and of which level.
func TestWhatIsAHeading(t *testing.T) {
	long := "Every bolt is tightened by hand first and then with a torque wrench until it clicks."
	for _, c := range []struct {
		line, before, next string
		first              bool // the first line of a text
		level              int
		text               string
	}{
		{line: "# Pumps", level: 1, text: "Pumps"},
		{line: "###### Deep #", level: 6, text: "Deep"},
		{line: "####### Deeper", next: long},
		{line: "#hashtag", next: long},
		{line: "[page 3]", level: markLevel, text: "page 3"},
		{line: "[sheet Costs]", level: markLevel, text: "sheet Costs"},
		{line: "3 Pumps", next: long, level: markLevel, text: "3 Pumps"},
		{line: "3.1 Small pumps", next: long, level: markLevel + 1, text: "3.1 Small pumps"},
		{line: "§ 4.2.1 Small pumps", next: long, level: markLevel + 2, text: "§ 4.2.1 Small pumps"},
		{line: "3.1 Small pumps", next: "3.1.1 Tiny pumps", level: markLevel + 1, text: "3.1 Small pumps"},
		{line: "1. Open the valve", next: "2. Close the valve"}, // a list
		{line: "3.1 Small pumps"},                               // nothing follows
		{line: "3.1 Small pumps are cheap.", next: long},
		{line: "3 Pumps\tprice", next: long},
		{line: "| 3 Pumps", next: long},
		{line: "Service manual", next: "of the pump", first: true, level: titleLevel, text: "Service manual"},
		{line: "service manual", next: long, first: true},
		{line: "Service manual for all of the pumps that we have ever built", next: long, first: true},
		{line: "Service manual for all of the pumps we have built", next: "of the pump", first: true, level: titleLevel, text: "Service manual for all of the pumps we have built"},
		{line: strings.Repeat("W", maxHeading+1), next: long, first: true},
		{line: strings.Repeat("W", maxHeading), next: long, first: true, level: titleLevel, text: strings.Repeat("W", maxHeading)},
		{line: "Tightening", before: "That is all.", next: long, level: plainLevel, text: "Tightening"},
		{line: "Tightening", before: "Is that all?", next: long, level: plainLevel, text: "Tightening"},
		{line: "Tightening", before: "and so on", next: long},
		{line: "Tightening", before: "That is all.", next: "Every bolt."},
		{line: "Tightening", before: "That is all.", next: "every" + long[5:]},
		{line: "Tightening", before: "That is all.", next: long + "\tx"},
		{line: "Tightening", before: "", next: long, level: plainLevel, text: "Tightening"},
	} {
		lines, i := []textLine{{text: "Intro."}, {text: c.before}, {text: c.line}}, 2
		if c.first {
			lines, i = []textLine{{text: c.line}}, 0
		}
		if c.next != "" {
			lines = append(lines, textLine{}, textLine{text: c.next}, textLine{text: "lower case line that is not looked at"})
		}
		if got := headingAt(lines, i, !c.first); got != (heading{c.level, c.text}) {
			t.Errorf("%q before %q: %+v, want level %d %q", c.line, c.next, got, c.level, c.text)
		}
	}
	// A blank stretch of more than two lines ends the look for what follows.
	far := []textLine{{text: "3.1 Small pumps"}, {}, {}, {}, {text: long}}
	if got := headingAt(far, 0, true); got.level != 0 {
		t.Errorf("a line far above the text: %+v", got)
	}
}

// Each passage says under which headings it stands, and a heading goes with what follows it, never at the end of a passage.
func TestPassagesUnderTheirHeadings(t *testing.T) {
	text := "# Manual\n\n" + plainWords + "\n\n## Pumps\n\n### Small\n\n" + plainWords + " " + plainWords + "\n\n## Valves\n\n" + plainWords
	got := chunked(cutPassages("r", "manual.md", text, 120, 0))
	want := []string{
		"| # Manual//" + plainWords,
		"Manual| ## Pumps//### Small//" + plainWords,
		"Manual › Pumps › Small| " + plainWords,
		"Manual| ## Valves//" + plainWords,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Program code has no headings and keeps its indent; neither has a fenced block in a document.
	for _, p := range cutPassages("r", "run.py", "# Pumps\ndef f():\n    return 1\n", 300, 0) {
		if p.Head != "" || !strings.Contains(p.Text, "\n    return 1") {
			t.Errorf("code: %+v", p)
		}
	}
	fenced := "# Manual\n\n```\n# not a heading\n```\n\n" + strings.Repeat(plainWords+" ", 8)
	for i, p := range cutPassages("r", "manual.md", fenced, 200, 0) {
		if strings.Contains(p.Head, "not a heading") || i > 0 && p.Head != "Manual" {
			t.Errorf("passage %d under %q", i, p.Head)
		}
	}
}

// A passage that goes on in the same section repeats the end of the one before, from a whole word on; a new section does not.
func TestWhatAPassageRepeats(t *testing.T) {
	var s []string
	for i := range 12 {
		s = append(s, fmt.Sprintf("Sentence number %02d has some words in it.", i))
	}
	ps := cutPassages("r", "a.txt", strings.Join(s, " "), 200, 40)
	if len(ps) < 3 {
		t.Fatalf("%d passages", len(ps))
	}
	for i, p := range ps[1:] {
		tail, rest, ok := strings.Cut(p.Text, " … ")
		if !ok || !strings.HasSuffix(ps[i].Text, tail) || utf8.RuneCountInString(tail) > 40 || utf8.RuneCountInString(tail) < 30 || !strings.HasPrefix(rest, "Sentence") {
			t.Errorf("passage %d repeats %q of %q", i+1, tail, ps[i].Text)
		}
		if n := utf8.RuneCountInString(p.Text); n > 200+45 {
			t.Errorf("passage %d has %d characters", i+1, n)
		}
	}
	for _, p := range cutPassages("r", "a.txt", strings.Join(s, " "), 200, 0) {
		if strings.Contains(p.Text, "…") || utf8.RuneCountInString(p.Text) > 200 {
			t.Errorf("nothing was to be repeated: %q", p.Text)
		}
	}
	if got := chunked(cutPassages("r", "a.md", "# A\n\n"+strings.Join(s[:4], " ")+"\n\n# B\n\n"+strings.Join(s[4:8], " "), 200, 40)); len(got) != 2 || strings.Contains(got[1], "…") {
		t.Errorf("a new section repeats the old one: %q", got)
	}
	for in, want := range map[string]string{"one two three": "three", "abcdefghijkl": "efghijkl", "short": "", "exactly8": "", "abcdefghijk\n": "efghijk"} {
		if got := wordTail(in, 8); got != want {
			t.Errorf("the end of %q: %q, want %q", in, got, want)
		}
	}
}

// Rows of a table stay whole, and each passage of a long table begins with the names of its columns.
func TestTablesInPassages(t *testing.T) {
	rows := []string{"| Part | Torque |", "| --- | --- |"}
	for i := range 14 {
		rows = append(rows, fmt.Sprintf("| bolt %02d | %d Nm |", i, 20+i))
	}
	ps := cutPassages("r", "a.md", "# Torques\n\n"+strings.Join(rows, "\n")+"\n\n"+plainWords, 150, 40)
	if len(ps) < 3 {
		t.Fatalf("%d passages", len(ps))
	}
	seen := map[string]int{}
	for i, p := range ps {
		for l := range strings.SplitSeq(p.Text, "\n") {
			if strings.HasPrefix(l, "|") {
				if !slices.Contains(rows, l) {
					t.Errorf("passage %d has half a row: %q", i, l)
				}
				seen[l]++
			}
		}
		if strings.Contains(p.Text, "bolt") && strings.Count(p.Text, rows[0]) != 1 {
			t.Errorf("passage %d names the columns %d times: %q", i, strings.Count(p.Text, rows[0]), p.Text)
		}
		if strings.Contains(p.Text, "…") {
			t.Errorf("passage %d repeats part of a table: %q", i, p.Text)
		}
	}
	for _, r := range rows[2:] {
		if seen[r] != 1 {
			t.Errorf("%q is there %d times", r, seen[r])
		}
	}
	// The table's names on top of each page of a PDF are taken once, and a cell that goes on in the next line stays with its row.
	pdf := "[page 1]\nPart\tTorque\nbolt\t20 Nm\nnut\tby hand\nand then a quarter turn\nstud\t30 Nm\n[page 2]\nPart\tTorque\nring\t40 Nm"
	us := cutUnits(pdf, 400, true)
	var got []string
	for _, u := range us {
		got = append(got, fmt.Sprintf("%d %v %s (%s)", u.page, u.row, strings.ReplaceAll(u.text, "\n", "/"), u.columns))
	}
	want := []string{"1 true Part\tTorque ()", "1 true bolt\t20 Nm (Part\tTorque)", "1 true nut\tby hand/and then a quarter turn (Part\tTorque)", "1 true stud\t30 Nm (Part\tTorque)", "2 true ring\t40 Nm (Part\tTorque)"}
	if !slices.Equal(got, want) {
		t.Errorf("units\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestWhatIsATable(t *testing.T) {
	for l, want := range map[string]bool{"a\tb": true, "| a | b |": true, " | a | b | ": true, "| a |": false, "a | b | c | d": false, "||": false, "|||": true, "text": false, " a \t": false} {
		if isRow(l) != want {
			t.Errorf("%q is a row: %v", l, !want)
		}
	}
	for l, want := range map[string]bool{"Part\tTorque": true, "| Part | Torque |": true, "|Part|Torque|": true, "Part\t": false, "Part\t20": false, "Part\tM8": false, "Part\tNo 8": true,
		"| Part | " + strings.Repeat("x", 41) + " |": false, "| Part | " + strings.Repeat("x", 40) + " |": true} {
		if looksLikeColumns(l) != want {
			t.Errorf("%q names columns: %v", l, !want)
		}
	}
	table := func(lines ...string) int {
		var ls []textLine
		for _, l := range lines {
			ls = append(ls, textLine{text: l})
		}
		return tableTo(ls, 0)
	}
	for name, c := range map[string]struct {
		lines []string
		end   int
	}{
		"rows only":              {[]string{"a\tb", "c\td", "text"}, 1},
		"a cell of five lines":   {[]string{"a\tb", "1", "2", "3", "4", "c\td"}, 5},
		"a cell of six lines":    {[]string{"a\tb", "x", "x", "x", "x", "x", "c\td"}, 0},
		"an empty line ends it":  {[]string{"a\tb", "", "c\td"}, 0},
		"a page mark ends it":    {[]string{"a\tb", "[page 2]", "c\td"}, 0},
		"a new section ends it":  {[]string{"a\tb", "3.1 Small pumps", "c\td"}, 0},
		"a numbered cell inside": {[]string{"a\tb", "3 pumps and,", "c\td"}, 2},
	} {
		if got := table(c.lines...); got != c.end {
			t.Errorf("%s: it ends at line %d, want %d", name, got, c.end)
		}
	}
}

// Lines that stand on top or at the bottom of most pages are left out, unless there are few pages or they stand elsewhere.
func TestRunningLines(t *testing.T) {
	pages := func(n int, head func(i int) string) (out []textLine) {
		for i := range n {
			out = append(out, textLine{head(i), i + 1}, textLine{fmt.Sprintf("Text %c of its own.", 'a'+i), i + 1}, textLine{fmt.Sprintf("Last %c line.", 'k'+i), i + 1})
		}
		return out
	}
	same := func(i int) string { return fmt.Sprintf("Service Manual, edition 4   %d", i+1) }
	if got := dropRunning(pages(4, same)); len(got) != 8 {
		t.Errorf("four pages: %d lines left, want 8", len(got))
	}
	if got := dropRunning(pages(3, same)); len(got) != 9 {
		t.Errorf("three pages: %d lines left, want all 9", len(got))
	}
	some := func(most int) func(int) string {
		return func(i int) string {
			if i < most {
				return "Service Manual"
			}
			return fmt.Sprintf("Part %c", 'a'+i)
		}
	}
	if got := dropRunning(pages(6, some(4))); len(got) != 14 {
		t.Errorf("on four of six pages: %d lines left, want 14", len(got))
	}
	if got := dropRunning(pages(6, some(3))); len(got) != 18 {
		t.Errorf("on three of six pages: %d lines left, want 18", len(got))
	}
	if got := dropRunning(pages(4, func(int) string { return strings.Repeat("w", 200) })); len(got) != 12 {
		t.Error("a paragraph was taken for a running line")
	}
	inside := pages(4, same)
	inside = slices.Insert(inside, 1, textLine{same(7), 1}, textLine{"More.", 1})
	if got := dropRunning(inside); !slices.Contains(got, textLine{same(7), 1}) {
		t.Error("the same words in the middle of a page went, too")
	}
}

// What a passage is found by, beside its own text.
func TestWhatAPassageIsFoundBy(t *testing.T) {
	for _, c := range []struct {
		p    Passage
		want string
	}{
		{Passage{Text: "t"}, "t"},
		{Passage{Text: "t", Head: "Pumps"}, "Pumps\nt"},
		{Passage{Text: "t", file: "crestline-600_manual v2.pdf"}, "crestline 600 manual v2\nt"},
		{Passage{Text: "t", file: "a.pdf", Head: "Pumps"}, "a › Pumps\nt"},
	} {
		if got := c.p.searched(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.p, got, c.want)
		}
	}
}
