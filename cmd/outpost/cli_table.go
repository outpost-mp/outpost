package main

// Tables of the command line client. A column is as wide as its longest cell. In a terminal that is too narrow for
// that, the widest columns are shortened (with …) so a row stays one line, but never the first one: it holds the name or
// the ID that the next command needs. In a pipe or a file nothing is shortened.

import (
	"io"
	"os"
	"strings"
)

// cliWidth is how many columns w has: 0 for anything that is not a terminal. A variable so a test can set it.
var cliWidth = func(w io.Writer) int {
	if f, ok := w.(*os.File); ok {
		return termColumns(f)
	}
	return 0
}

// cliMinCol is how far a column is shortened; a terminal narrower than that wraps.
const cliMinCol = 8

func cliTable(w io.Writer, rows [][]string) {
	if len(rows) == 0 {
		return
	}
	wide := make([]int, len(rows[0]))
	for _, r := range rows {
		for i := range r {
			r[i] = cliLine(r[i])
			wide[i] = max(wide[i], columns(r[i]))
		}
	}
	if width := cliWidth(w); width > 0 && len(wide) > 1 {
		for {
			sum, most := 2*(len(wide)-1), 1
			for i, n := range wide {
				sum += n
				if i > 0 && n > wide[most] {
					most = i
				}
			}
			if sum <= width || wide[most] <= cliMinCol {
				break
			}
			wide[most] = max(cliMinCol, wide[most]-(sum-width), secondWidest(wide, most))
		}
	}
	for _, r := range rows {
		var b strings.Builder
		for i, cell := range r {
			if i > 0 {
				b.WriteString("  ")
			}
			b.WriteString(cliCol(cell, wide[i]))
		}
		io.WriteString(w, strings.TrimRight(b.String(), " ")+"\n")
	}
}

// secondWidest is one less than the widest column or the width of the next one, so that equal columns shrink together.
func secondWidest(wide []int, most int) int {
	n := 0
	for i, v := range wide {
		if i > 0 && i != most {
			n = max(n, v)
		}
	}
	return min(n, wide[most]-1)
}

// cliLine is a name or a title as one line without control characters: some of them come from a model.
func cliLine(s string) string {
	return strings.Join(strings.Fields(plainText(s)), " ")
}
