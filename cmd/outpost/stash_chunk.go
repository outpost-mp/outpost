package main

// Stash: cutting a resource's text into passages.

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	stashChunkDefault   = 800  // characters per passage
	stashOverlapDefault = 120  // characters repeated at the start of the next passage
	stashChunkMin       = 300  // limits for the Advanced settings
	stashChunkMax       = 2400 // about 600 tokens in English, inside the embedding window; Embed cuts what is not (clipForEmbed)
)

// pageMarkRe is the "[page N]" line the PDF reader writes before each page.
var pageMarkRe = regexp.MustCompile(`(?m)^\[page (\d+)\]\n?`)

// Passage is one piece of a resource: what is embedded, searched and shown.
type Passage struct {
	Res  string `json:"r"`
	N    int    `json:"n"`           // place within the resource, from 1
	Page int    `json:"p,omitempty"` // PDF page the passage starts on
	Head string `json:"h,omitempty"` // the headings it stands under, outermost first
	Text string `json:"t"`

	file string // the resource's name, set when the index is loaded or made
}

const headSep = " › "

// searched is what a passage is found by: its text, and what a person reading the document would know from around it.
// "Tighten to 25 Nm" is of no use without the name of the manual and of the part.
func (p Passage) searched() string {
	about := fileTitle(p.file)
	if p.Head != "" {
		about = strings.TrimPrefix(about+headSep+p.Head, headSep)
	}
	if about == "" {
		return p.Text
	}
	return about + "\n" + p.Text
}

// fileTitle is a file name as words: "crestline-600_manual.pdf" is "crestline 600 manual".
func fileTitle(name string) string {
	return strings.Join(strings.FieldsFunc(strings.TrimSuffix(name, path.Ext(name)), func(r rune) bool { return r == '-' || r == '_' || r == ' ' }), " ")
}

// chunkText cuts text into passages of about size characters. They are cut where the text itself has a joint: before a
// heading, then between paragraphs, lines, sentences and words; a passage never starts or ends in the middle of a word or
// of a table's row. One that goes on in the same section repeats the last overlap characters, and one that goes on in a
// table repeats the table's first row, which says what the columns are.
func chunkText(res, text string, size, overlap int) []Passage {
	return cutPassages(res, "", text, size, overlap)
}

// cutPassages is chunkText for a file: its name says whether to look for headings and tables (not in program code).
func cutPassages(res, file, text string, size, overlap int) []Passage {
	if size <= 0 {
		size = stashChunkDefault
	}
	if overlap < 0 || overlap >= size/2 {
		overlap = min(stashOverlapDefault, size/4)
	}
	units := cutUnits(text, size, isProse(file))
	var out []Passage
	var cur Passage
	n, heads := 0, 0 // characters in cur; where its closing headings begin, 0 when it does not end with one
	flush := func() {
		if t := strings.TrimSpace(cur.Text); t != "" {
			cur.Text, cur.N, cur.Res, cur.file = t, len(out)+1, res, file
			out = append(out, cur)
		}
		cur, n, heads = Passage{}, 0, 0
	}
	start := func(u textUnit, keep string) { // begins a passage with u, after keep
		cur = Passage{Page: u.page, Head: u.under}
		if keep != "" {
			cur.Text, n = keep, utf8.RuneCountInString(keep)
		}
	}
	for i, u := range units {
		long := utf8.RuneCountInString(u.text)
		switch {
		case cur.Text == "":
			start(u, "")
		case u.page != cur.Page:
			flush()
			start(u, u.columns)
		case u.block > 0 && n+u.block > size && 2*n >= size && heads == 0, n+long+len(u.sep) > size:
			before, after := cur, "" // headings at the end belong to what comes next
			if heads > 0 {
				before.Text, after = cur.Text[:heads], strings.TrimSpace(cur.Text[heads:])
			}
			under := u.under
			switch {
			case after != "":
				under = units[i-1].under
			case u.columns != "":
				after = u.columns
			case overlap > 0 && u.level == 0 && u.under == units[i-1].under && !units[i-1].row:
				if after = wordTail(cur.Text, overlap); after != "" {
					after += " …"
				}
			}
			cur = before
			flush()
			start(u, after)
			cur.Head = under
		}
		if cur.Text != "" {
			sep := u.sep
			if strings.HasSuffix(cur.Text, " …") {
				sep = " "
			}
			cur.Text += sep
			n += len(sep)
		}
		if u.level == 0 {
			heads = 0
		} else if heads == 0 {
			heads = len(cur.Text)
		}
		cur.Text += u.text
		n += long
	}
	flush()
	return out
}

// textUnit is a piece of text that is not cut any further: a heading, a table's row, a sentence or a line.
type textUnit struct {
	text    string
	sep     string // what stands between it and the unit before
	page    int
	level   int    // of a heading, from 1; 0 for other text
	under   string // the headings it stands under
	row     bool
	columns string // for a row: the first row of its table, unless it is that itself
	block   int    // for the first unit of a paragraph or section: about how long that is
}

type textLine struct {
	text string
	page int
}

func cutUnits(text string, size int, prose bool) []textUnit {
	var lines []textLine
	page, last := 0, 0
	add := func(s string) {
		if s = strings.Trim(s, "\n"); s != "" {
			for _, l := range strings.Split(s, "\n") {
				lines = append(lines, textLine{strings.TrimRight(l, " \r"), page})
			}
		}
	}
	for _, m := range pageMarkRe.FindAllStringSubmatchIndex(text, -1) {
		add(text[last:m[0]])
		page, _ = strconv.Atoi(text[m[2]:m[3]])
		last = m[1]
	}
	add(text[last:])
	if prose {
		lines = dropRunning(lines)
	}

	var units []textUnit
	var path []heading
	under := func() string {
		var s []string
		for _, h := range path {
			s = append(s, h.text)
		}
		return strings.Join(s, headSep)
	}
	columns, tableEnd := "", -1 // of the table that goes on up to line tableEnd
	first, sep, fenced := 0, "", false
	block := func() { // closes the block that began at unit first
		if first < len(units) {
			for _, u := range units[first:] {
				units[first].block += utf8.RuneCountInString(u.text) + len(u.sep)
			}
		}
		first = len(units)
	}
	put := func(u textUnit) {
		u.sep = sep
		units = append(units, u)
		sep = "\n"
	}
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		t := strings.TrimSpace(l.text)
		if t == "" {
			if len(units) > 0 && units[len(units)-1].level == 0 { // a heading stays with what follows
				block()
			}
			sep = "\n\n"
			continue
		}
		if strings.HasPrefix(t, "```") {
			fenced = !fenced
		}
		if prose && !fenced && i > tableEnd {
			if h := headingAt(lines, i, len(path) > 0); h.level > 0 && utf8.RuneCountInString(t) <= size {
				if len(units) == 0 || units[len(units)-1].level == 0 {
					block()
				}
				for len(path) > 0 && path[len(path)-1].level >= h.level {
					path = path[:len(path)-1]
				}
				put(textUnit{text: t, page: l.page, level: h.level, under: under()})
				path = append(path, h)
				continue
			}
		}
		if prose && !fenced && isRow(l.text) {
			if i > tableEnd {
				columns = ""
				if tableEnd = tableTo(lines, i); tableEnd > i && looksLikeColumns(t) {
					columns = t
				}
			} else if t == columns {
				continue // repeated at the top of a page
			}
			row := t
			for i < tableEnd && !isRow(lines[i+1].text) && lines[i+1].page == l.page { // a cell that goes on in the next line
				i++
				row += "\n" + strings.TrimSpace(lines[i].text)
			}
			if tableRule.MatchString(t) { // the line under the first row of a Markdown table
				put(textUnit{text: t, page: l.page, under: under(), row: true})
				continue
			}
			for j, piece := range fitUnit(row, size) {
				if j > 0 {
					sep = " "
				}
				u := textUnit{text: piece, page: l.page, under: under(), row: true}
				if t != columns && len(columns)*3 < size {
					u.columns = columns
				}
				put(u)
			}
			continue
		}
		sentences := []string{l.text} // a line of code keeps its indent
		if prose {
			sentences = sentenceUnits(t)
		}
		for j, s := range sentences {
			for k, piece := range fitUnit(s, size) {
				if j+k > 0 {
					sep = " "
				}
				put(textUnit{text: piece, page: l.page, under: under()})
			}
		}
	}
	block()
	return units
}

func fitUnit(s string, size int) []string {
	if utf8.RuneCountInString(s) <= size {
		return []string{s}
	}
	return cutWords(s, size)
}

// ---- headings and tables ----

type heading struct {
	level int
	text  string
}

const (
	titleLevel = 1 // the first line of a text
	markLevel  = 2 // a sheet, a slide, a file in an archive; also the least level of "#" and "3.1"
	plainLevel = 9 // a short line on its own
	maxHeading = 80
)

var (
	numberedRe = regexp.MustCompile(`^(?:§ ?)?(\d{1,3}(?:\.\d{1,3}){0,4})[.)]?\s+\p{L}`)
	tableRule  = regexp.MustCompile(`^\|?[\s:|-]*--[\s:|-]*$`)
)

// headingAt says whether line i is a heading. Text from a PDF or a Word file has lost its type sizes, so the shape of the
// line and of its neighbours has to do.
func headingAt(lines []textLine, i int, titled bool) heading {
	t := strings.TrimSpace(lines[i].text)
	if m := docMarks.FindString(t); m != "" {
		return heading{markLevel, strings.Trim(m, "[]")}
	}
	if n := len(t) - len(strings.TrimLeft(t, "#")); n > 0 && n <= 6 && strings.HasPrefix(t[n:], " ") {
		return heading{n, clipRunes(strings.Trim(t, "# "), maxHeading)}
	}
	if utf8.RuneCountInString(t) > maxHeading || strings.Contains(t, "\t") || strings.HasPrefix(t, "|") || strings.ContainsAny(t[len(t)-1:], ".,;:!?-") {
		return heading{}
	}
	next := ""
	for _, l := range lines[i+1 : min(i+4, len(lines))] {
		if next = strings.TrimSpace(l.text); next != "" {
			break
		}
	}
	if next == "" {
		return heading{}
	}
	if m := numberedRe.FindStringSubmatch(t); m != nil {
		if n := numberedRe.FindStringSubmatch(next); n != nil && strings.Count(n[1], ".") == strings.Count(m[1], ".") {
			return heading{} // a numbered list
		}
		return heading{markLevel + strings.Count(m[1], "."), t}
	}
	first, _ := utf8.DecodeRuneInString(t)
	if !unicode.IsUpper(first) || len(strings.Fields(t)) > 10 {
		return heading{}
	}
	if !titled && i == 0 {
		return heading{titleLevel, t}
	}
	// Any other short line: only between the end of a sentence and a longer line that begins one.
	before := ""
	if i > 0 {
		before = strings.TrimSpace(lines[i-1].text)
	}
	from, _ := utf8.DecodeRuneInString(next)
	if before != "" && !strings.ContainsAny(before[len(before)-1:], ".!?") || utf8.RuneCountInString(next) < 60 || !unicode.IsUpper(from) || strings.Contains(next, "\t") {
		return heading{}
	}
	return heading{plainLevel, t}
}

// isRow says whether a line is a row of a table, as the document readers and Markdown write them.
func isRow(l string) bool {
	l = strings.TrimSpace(l)
	return strings.Contains(l, "\t") || len(l) > 2 && l[0] == '|' && strings.Count(l, "|") > 2
}

// tableTo finds the last line of the table that begins at line i. A cell of several lines leaves lines that are no rows between
// the rows of a PDF's table.
func tableTo(lines []textLine, i int) int {
	const longCell = 5
	end := i
	for j := i + 1; j < len(lines) && j-end <= longCell; j++ {
		t := strings.TrimSpace(lines[j].text)
		if t == "" || docMarks.MatchString(t) {
			break
		}
		if isRow(t) {
			end = j
		} else if numberedRe.MatchString(t) && headingAt(lines, j, true).level > 0 {
			break
		}
	}
	return end
}

// looksLikeColumns says whether a table's first row names its columns: short cells, none empty, none a number.
func looksLikeColumns(row string) bool {
	sep := "\t"
	if strings.HasPrefix(row, "|") {
		row, sep = strings.Trim(row, "| "), "|"
	}
	for _, c := range strings.Split(row, sep) {
		c = strings.TrimSpace(c)
		digits := strings.Count(strings.Map(func(r rune) rune {
			if unicode.IsDigit(r) {
				return '0'
			}
			return r
		}, c), "0")
		if c == "" || utf8.RuneCountInString(c) > 40 || 2*digits >= utf8.RuneCountInString(c) {
			return false
		}
	}
	return true
}

// dropRunning leaves out the lines that stand at the top or at the bottom of most pages, such as "Service Manual, edition
// 4   17". Their numbers are the same everywhere or count the pages: the rows of a table look alike too, and theirs do not.
func dropRunning(lines []textLine) []textLine {
	const top, bottom = 0, 1
	at := func(i, edge int) bool {
		if edge == top {
			return i == 0 || lines[i-1].page != lines[i].page
		}
		return i == len(lines)-1 || lines[i+1].page != lines[i].page
	}
	pages := 0
	for i := range lines {
		if at(i, top) {
			pages++
		}
	}
	if pages < 4 {
		return lines
	}
	drop := map[int]bool{}
	for _, edge := range []int{top, bottom} {
		alike := map[string][]int{} // the lines at this edge that differ in their numbers only
		for i, l := range lines {
			if at(i, edge) && len(l.text) < 200 {
				shape := strings.Join(strings.Fields(digitRun.ReplaceAllString(l.text, " 0 ")), " ")
				alike[shape] = append(alike[shape], i)
			}
		}
		for _, group := range alike {
			if 3*len(group) < 2*pages {
				continue
			}
			same, counts := map[string]int{}, map[string]int{} // by the number's place in the line
			keys := func(i, k int, num string) (string, string) {
				n := 0
				for _, r := range num {
					n = (10*n + digitValue(r)) % 1000000
				}
				return fmt.Sprint(k, "=", num), fmt.Sprint(k, "+", n-lines[i].page)
			}
			for _, i := range group {
				for k, num := range digitRun.FindAllString(lines[i].text, -1) {
					a, b := keys(i, k, num)
					same[a]++
					counts[b]++
				}
			}
			var running []int
			for _, i := range group {
				ok := true
				for k, num := range digitRun.FindAllString(lines[i].text, -1) {
					a, b := keys(i, k, num)
					ok = ok && 3*max(same[a], counts[b]) >= 2*pages
				}
				if ok {
					running = append(running, i)
				}
			}
			if 3*len(running) >= 2*pages {
				for _, i := range running {
					drop[i] = true
				}
			}
		}
	}
	out := make([]textLine, 0, len(lines))
	for i, l := range lines {
		if !drop[i] {
			out = append(out, l)
		}
	}
	return out
}

var digitRun = regexp.MustCompile(`\p{Nd}+`)

// digitValue is the value of a digit of any script: their ten digits begin at ...0 (Latin, Arabic, Thai) or ...6 (Hindi).
func digitValue(r rune) int {
	if zero := r &^ 0xF; unicode.IsDigit(zero) {
		return int(r - zero)
	}
	return int(r&0xF) - 6
}

// isProse says whether a file is a document rather than program code or settings, where "# x" is a remark and no heading.
func isProse(file string) bool {
	switch strings.ToLower(path.Ext(file)) {
	case "", ".txt", ".md", ".markdown", ".rst", ".adoc", ".log", ".tsv":
		return true
	}
	return docKind(file) != ""
}

// wordTail is the last about n characters of s, starting at a word.
func wordTail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return ""
	}
	t := string(r[len(r)-n:])
	if i := strings.IndexAny(t, " \n\t"); i >= 0 && i < len(t)-1 {
		t = t[i+1:]
	}
	return strings.TrimSpace(t)
}

// sentenceEnd matches the end of a sentence. Chinese and Japanese put no space after it.
var sentenceEnd = regexp.MustCompile(`[.!?؟۔।။።]["')\]»”]?\s+|[。！？][」』）”]?\s*`)

func sentenceUnits(line string) []string {
	var out []string
	last := 0
	for _, m := range sentenceEnd.FindAllStringIndex(line, -1) {
		out = append(out, strings.TrimSpace(line[last:m[1]]))
		last = m[1]
	}
	if t := strings.TrimSpace(line[last:]); t != "" {
		out = append(out, t)
	}
	return out
}

// cutWords cuts s into pieces of at most size characters at spaces (a word longer than size is cut where it stands).
func cutWords(s string, size int) []string {
	var out []string
	cur := ""
	for _, w := range strings.Fields(s) {
		for utf8.RuneCountInString(w) > size {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			r := []rune(w)
			out = append(out, string(r[:size]))
			w = string(r[size:])
		}
		if cur != "" && utf8.RuneCountInString(cur)+1+utf8.RuneCountInString(w) > size {
			out = append(out, cur)
			cur = ""
		}
		if cur != "" {
			cur += " "
		}
		cur += w
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
