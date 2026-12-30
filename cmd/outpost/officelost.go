package main

// What an edited Office file lost. Asked to change one line of a Word or Excel file, a model writes a program that
// opens the file and saves a new one, and now and then the new one lacks a paragraph or a row nobody asked to remove:
// the program overwrote a row instead of adding one, or built the file again and left something out. It ends without an
// error, so neither the model nor the person knew (live lab runs, 2026-12-23: 2 of 8 edits). docLost compares the new
// file with the one it was made from; chat_run_files.go tells the model at once, and the person when it stays that way.

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/xml"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// lostKinds are the kinds of document docLost compares. PDFs and the old binary formats are not edited by a program.
var lostKinds = map[string]bool{"docx": true, "xlsx": true, "pptx": true, "odt": true, "ods": true, "odp": true, "csv": true}

// docLine is one paragraph of a document or one row of a table.
type docLine struct {
	text  string // as shown to people
	toks  []string
	row   bool     // toks are cells, otherwise words
	cells []string // of a spreadsheet's row, the empty ones too: columns line up
	sheet string
}

// docContent is what docLost compares of one version of a document.
type docContent struct {
	kind   string
	lines  []docLine
	sheets []string
	parts  map[string]int // pictures, charts and macros, by what they are called
	short  bool           // only its start was read: it cannot be compared
}

const lostFormula = "=" // what stands for a formula's result in a row

// readDocContent reads a document for docLost; ok is false for a kind it does not compare or a file it cannot read.
func readDocContent(name string, data []byte) (d docContent, ok bool) {
	d.kind = docKind(name)
	if !lostKinds[d.kind] {
		return d, false
	}
	docSlots <- struct{}{}
	defer func() { <-docSlots }()
	var text string
	var err error
	switch d.kind {
	case "docx":
		d.lines, d.short, err = docxLines(data)
	case "xlsx":
		text, _, err = xlsxTextWith(data, lostFormula)
	case "pptx":
		text, _, err = pptxText(data)
	case "odt":
		text, err = odtText(data)
	case "ods":
		text, _, err = odsText(data)
	case "odp":
		text, _, err = odpText(data)
	case "csv":
		text, _, err = csvText(name, data)
	}
	if err != nil {
		return d, false
	}
	d.short = d.short || len(text) >= maxDocText || strings.Contains(text, docStopped) || strings.Contains(text, "(not read past this point") || partCut(d.kind, data)
	table := d.kind == "xlsx" || d.kind == "ods" || d.kind == "csv"
	sheet := ""
	for ln := range strings.SplitSeq(text, "\n") {
		if d.kind != "csv" && docMarks.MatchString(ln) {
			if s, isSheet := strings.CutPrefix(ln, "[sheet "); isSheet {
				sheet = strings.TrimSuffix(s, "]")
				d.sheets = append(d.sheets, sheet)
			}
			continue
		}
		l := docLineOf(ln)
		if table {
			cells := strings.Split(ln, "\t")
			l = rowLine(cells)
			l.cells = cells
		}
		if l.sheet = sheet; len(l.toks) > 0 {
			d.lines = append(d.lines, l)
		}
	}
	d.parts = officeParts(data)
	return d, true
}

func docLineOf(s string) docLine {
	l := docLine{text: strings.Join(strings.Fields(s), " ")}
	splitWords(s, func(w textWord) { l.toks = append(l.toks, w.text) })
	return l
}

func rowLine(cells []string) docLine {
	l := docLine{row: true}
	var shown []string
	for _, c := range cells {
		c = strings.Join(strings.Fields(c), " ")
		if c == "" {
			continue
		}
		tok := foldText(c)
		if f, err := strconv.ParseFloat(c, 64); err == nil {
			tok = strconv.FormatFloat(f, 'g', 12, 64) // 1200 and 1200.0 are the same cell
		}
		l.toks = append(l.toks, tok)
		if c == lostFormula {
			c = "(formula)"
		}
		shown = append(shown, c)
	}
	l.text = strings.Join(shown, " | ")
	return l
}

var reDocxSide = regexp.MustCompile(`^word/(?:header|footer|footnotes|endnotes|comments)\d*\.xml$`)

// docxLines reads a Word file paragraph by paragraph, the rows of its tables as rows, and its headers, footers and notes.
func docxLines(data []byte) (lines []docLine, short bool, err error) {
	zr, err := openZip(data, "Word (.docx)")
	if err != nil {
		return nil, false, err
	}
	parts := []string{officeMain(zr, "word/document.xml")}
	for _, f := range zr.File {
		if f.Name != parts[0] && reDocxSide.MatchString(f.Name) && len(parts) < 60 {
			parts = append(parts, f.Name)
		}
	}
	size := 0
	for _, name := range parts {
		part, err := zipPart(zr, name)
		if err != nil {
			if name == parts[0] {
				return nil, false, err
			}
			continue
		}
		dec := newXMLWalker(bytes.NewReader(part))
		dec.Strict = false
		var para strings.Builder // the paragraph, or the table cell, being read
		var cells []string
		inText, rows := false, 0
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			switch t := tok.(type) {
			case xml.StartElement:
				switch t.Name.Local {
				case "t":
					inText = true
				case "tab", "br", "cr":
					para.WriteByte(' ')
				case "noBreakHyphen":
					para.WriteByte('-')
				case "tr":
					rows++ // a table inside a cell counts as more text of that cell
				case "Fallback", "moveFrom": // the same drawing once more, for old versions of Word; text that is read where it was moved to
					if dec.Skip() != nil {
						return lines, true, nil
					}
				}
			case xml.EndElement:
				switch t.Name.Local {
				case "t":
					inText = false
				case "p":
					if rows > 0 {
						para.WriteByte(' ')
						break
					}
					if l := docLineOf(para.String()); len(l.toks) > 0 {
						lines = append(lines, l)
					}
					para.Reset()
				case "tc":
					if rows == 1 {
						cells = append(cells, para.String())
						para.Reset()
					}
				case "tr":
					if rows--; rows == 0 {
						if l := rowLine(cells); len(l.toks) > 0 {
							lines = append(lines, l)
						}
						cells = nil
						para.Reset()
					}
				}
			case xml.CharData:
				if inText {
					para.Write(t)
					if size += len(t); size > maxDocText {
						return lines, true, nil
					}
				}
			}
		}
	}
	return lines, false, nil
}

// officeParts counts what a file holds besides text. Programs and libraries can drop these without a word: macros go when
// a workbook is saved again without asking for them, pictures and charts when the content is copied into a new file.
func officeParts(data []byte) map[string]int {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil
	}
	n := map[string]int{}
	for _, f := range zr.File {
		dir, base := path.Split(f.Name)
		switch {
		case strings.HasSuffix(dir, "/media/") || dir == "Pictures/":
			n["picture"]++
		case strings.HasSuffix(dir, "/charts/") && strings.HasPrefix(base, "chart") && strings.HasSuffix(base, ".xml"):
			n["chart"]++
		case base == "vbaProject.bin":
			n["set of macros"]++
		}
	}
	return n
}

const (
	lostNamed    = 4   // things named one by one before the rest is counted
	lostTextLen  = 100 // characters shown of one of them
	lostPostings = 64  // new lines looked at for one word or cell of an old line
	lostNearest  = 16  // of those, the ones with most in common are compared in full
)

// docLost says what the document before holds and after does not, in words that go into a sentence; nil when nothing is
// missing, or when the two cannot be compared. A line that was changed is not missing. When most of the text was
// written anew (a translation, a new draft) the lines cannot be told apart, and only pictures and the like count.
func docLost(before, after docContent) []string {
	if before.kind != after.kind || before.short || after.short {
		return nil
	}
	var out []string
	lost, kept := lostLines(before.lines, after.lines)
	added := len(after.lines) - (len(before.lines) - len(lost))
	if n := len(before.lines); len(lost) == n && n > 0 && added*10 >= n*7 || len(lost)*2 > n && n >= 8 && added*10 >= len(lost)*7 {
		lost, kept = nil, nil
	}
	// A sheet that went with its rows is named once, not row by row. One that was renamed kept them.
	inSheet, lostIn := map[string]int{}, map[string]int{}
	for _, l := range before.lines {
		inSheet[l.sheet]++
	}
	for _, i := range lost {
		lostIn[before.lines[i].sheet]++
	}
	gone := map[string]bool{}
	for _, s := range before.sheets {
		if !slices.Contains(after.sheets, s) && lostIn[s]*2 > inSheet[s] && !gone[s] {
			gone[s] = true
			out = append(out, fmt.Sprintf("the sheet %q", clipRunes(s, lostTextLen)))
		}
	}
	var texts, rows []string
	for _, i := range lost {
		switch l := before.lines[i]; {
		case gone[l.sheet]:
		case l.row:
			rows = append(rows, fmt.Sprintf("the row %q", clipRunes(l.text, lostTextLen)))
		default:
			texts = append(texts, fmt.Sprintf("the text %q", clipRunes(l.text, lostTextLen)))
		}
	}
	out = append(out, nameSome(texts, "paragraph")...)
	out = append(out, nameSome(rows, "row")...)
	// Cells that went from rows that are still there: a column left out, or formulas saved as plain numbers.
	var cells []string
	formulas := 0
	for i, j := range kept {
		a, b := before.lines[i], after.lines[j]
		if !a.row || !b.row {
			continue
		}
		left := map[string]int{}
		for _, t := range b.toks {
			left[t]++
		}
		var missing []string
		for _, t := range a.toks {
			if left[t]--; left[t] < 0 {
				missing = append(missing, t)
			}
		}
		if slices.Contains(missing, lostFormula) {
			formulas++
		}
		if len(b.toks) < len(a.toks) {
			for _, t := range missing[:min(len(missing), len(a.toks)-len(b.toks))] {
				if t != lostFormula {
					cells = append(cells, fmt.Sprintf("%q", clipRunes(t, 40)))
				}
			}
		}
	}
	if n := len(cells); n > 0 {
		slices.Sort(cells) // kept is a map: the same two files must always give the same words
		out = append(out, fmt.Sprintf("%s from rows that are still there, such as %s", count(n, "cell"), strings.Join(cells[:min(n, 3)], ", ")))
	}
	if formulas > 0 {
		out = append(out, "the formulas in "+count(formulas, "row"))
	}
	for _, what := range []string{"picture", "chart", "set of macros"} {
		if n := before.parts[what] - after.parts[what]; n > 0 {
			out = append(out, count(n, what))
		}
	}
	return out
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	if what == "set of macros" {
		return strconv.Itoa(n) + " sets of macros"
	}
	return strconv.Itoa(n) + " " + what + "s"
}

func nameSome(all []string, what string) []string {
	if len(all) <= lostNamed {
		return all
	}
	return append(slices.Clone(all[:lostNamed-1]), count(len(all)-lostNamed+1, "more "+what))
}

// lostLines matches the lines of a document before and after a change. lost are the old lines that no new line stands
// for, kept says which new line stands for the others. Each word or cell of a new line stands for one old one, so of two
// equal lines both are looked for, and two paragraphs that were joined into one are both found in it.
func lostLines(before, after []docLine) (lost []int, kept map[int]int) {
	lost, kept = lostNear(before, after)
	return placeShort(before, after, lost, kept), kept
}

// lostNear is lostLines before its last step: lines found word for word, or mostly.
func lostNear(before, after []docLine) (lost []int, kept map[int]int) {
	kept = make(map[int]int, len(before))
	key := func(l docLine) string { return strings.Join(l.toks, "\x00") }
	same := map[string][]int{}
	for j, l := range after {
		k := key(l)
		same[k] = append(same[k], j)
	}
	whole := make([]bool, len(after)) // stands for an old line word for word
	var open []int
	for i, l := range before {
		k := key(l)
		if js := same[k]; len(js) > 0 {
			kept[i], whole[js[0]], same[k] = js[0], true, js[1:]
			continue
		}
		open = append(open, i)
	}
	if len(open) == 0 {
		return nil, kept
	}
	free := make([]map[string]int, len(after)) // what of a new line stands for nothing yet
	at := map[string][]int{}
	for j, l := range after {
		if whole[j] {
			continue
		}
		free[j] = map[string]int{}
		for _, t := range l.toks {
			if free[j][t]++; free[j][t] == 1 && len(at[t]) < lostPostings {
				at[t] = append(at[t], j)
			}
		}
	}
	for _, i := range open {
		l := before[i]
		shared := map[int]int{} // how many words or cells it has in common with a new line
		for _, t := range l.toks {
			for _, j := range at[t] {
				shared[j]++
			}
		}
		near := slices.SortedFunc(maps.Keys(shared), func(a, b int) int { return cmp.Or(shared[b]-shared[a], a-b) })
		best, bestScore := -1, 0.0
		for _, j := range near[:min(len(near), lostNearest)] {
			if s := lineScore(l, after[j], free[j]); s > bestScore {
				best, bestScore = j, s
			}
		}
		if bestScore < 0.5 {
			lost = append(lost, i)
			continue
		}
		kept[i] = best
		for _, t := range l.toks {
			free[best][t]--
		}
	}
	return lost, kept
}

// placeShort is the last step of lostLines, which takes out of lost the short lines that changed whole.
func placeShort(before, after []docLine, lost []int, kept map[int]int) []int {
	// A short text such as a date or "Draft" changes whole. It counts as changed when a new short text stands in its
	// place, between the same neighbours. Not so for a row: a new row in the place of an old one is the usual accident.
	taken := map[int]bool{}
	for _, j := range kept {
		taken[j] = true
	}
	// The walks below are kept short for a list of many thousand short lines of which few are kept: the nearest kept
	// line after each old line is worked out once, the one before it is followed along (lost is in rising order, and a
	// line that finds its place here is kept from then on), and the new lines that are still free are found by skipping.
	nextKept := make([]int, len(before)+1) // the new line of the nearest kept old line at or after i, or len(after)
	nextKept[len(before)] = len(after)
	for i := len(before) - 1; i >= 0; i-- {
		if j, ok := kept[i]; ok {
			nextKept[i] = j
		} else {
			nextKept[i] = nextKept[i+1]
		}
	}
	skip := make([]int, len(after)+1) // skip[j]: a new line at or after j that may still be free
	for j := range skip {
		skip[j] = j
	}
	freeFrom := func(j int) int { // the first short new line at or after j that stands for nothing yet, or len(after)
		for j < len(after) {
			switch {
			case skip[j] != j:
				skip[j] = skip[skip[j]]
				j = skip[j]
			case taken[j] || after[j].row || len(after[j].toks) > 4:
				skip[j] = j + 1
				j++
			default:
				return j
			}
		}
		return j
	}
	seen, from := 0, -1 // old lines before seen have been looked at; from is the new line of the last kept one of them
	return slices.DeleteFunc(lost, func(i int) bool {
		for ; seen < i; seen++ {
			if j, ok := kept[seen]; ok {
				from = j
			}
		}
		if l := before[i]; l.row || len(l.toks) > 4 {
			return false
		}
		if j := freeFrom(from + 1); j < nextKept[i+1] {
			kept[i], taken[j] = j, true
			return true
		}
		return false
	})
}

// lineScore is how much of the old line l is in the new one, from 0 to 1. In a row, what names it (its first cell, and
// any text) weighs more than numbers, which are what an edit changes: "Power, 150" is not "Total, 150".
func lineScore(l, in docLine, free map[string]int) float64 {
	if l.row != in.row {
		return 0
	}
	used := map[string]int{}
	var all, found float64
	for k, t := range l.toks {
		w := 1.0
		if l.row {
			if _, err := strconv.ParseFloat(t, 64); err != nil && t != lostFormula {
				w = 2
			}
			if k == 0 {
				w *= 2
			}
		}
		all += w
		if used[t]++; used[t] <= free[t] {
			found += w
		}
	}
	if l.row && len(in.toks) > 0 && in.toks[0] == l.toks[0] && l.toks[0] != lostFormula && free[l.toks[0]] > 0 {
		return 0.5 + found/all/2
	}
	return found / all
}
