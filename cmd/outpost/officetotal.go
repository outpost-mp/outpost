package main

// Totals an edit left behind. Asked to add a row and a total, a model types a number it worked out from the rows that
// were there before: "Rent 1200, Power 150, Internet 60, Total 1350" (three real runs, 2026-12-24). staleTotals finds
// exactly that: a total typed as a number that is the sum of the old rows and not of the rows above it now. Any other
// difference is left alone, because a last row can be an average, a price or a discount. A formula is right by itself.

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// totalWords begin the label of a row that adds up the rows above it, folded as foldText does.
var totalWords = func() (out []string) {
	for w := range strings.FieldsSeq("total sum gesamt summe somme suma razem toplam итого всего 合計 合计 总计 總計 총계 합계 المجموع סה\"כ jumlah tổng") {
		out = append(out, foldText(w))
	}
	return out
}()

func isTotalLabel(s string) bool {
	s = foldText(strings.TrimLeft(s, " *_\"'"))
	for _, w := range totalWords {
		if strings.HasPrefix(s, w) {
			return true
		}
	}
	return strings.HasPrefix(s, "grand total")
}

// totalSpot is where a column of numbers begins: the same table before and after an edit has the same one.
type totalSpot struct {
	sheet string
	col   int
	first string // label of the first row with a number
}

// numberRow is one number of a table with the sum of the numbers above it, since the last cell of text in its column.
type numberRow struct {
	totalSpot
	line  docLine
	label string
	val   float64
	above float64
	count int     // numbers above it
	last  bool    // the next cell of the column is not a number
	total bool    // one of the numbers above it is itself the sum of those above that
	slack float64 // what rounding the numbers above can make their sum differ by
}

// numberRows lists the numbers of a workbook, column by column in the order of the rows.
func numberRows(d docContent) []numberRow {
	type run struct {
		totalSpot
		sum  float64
		n    int
		dec  int  // most decimals of a number in it
		tot  bool // it holds a total
		prev int  // index in out of the number before
	}
	var out []numberRow
	open := map[int]*run{}
	sheet := ""
	for i, l := range d.lines {
		if i == 0 || l.sheet != sheet {
			sheet = l.sheet
			clear(open)
		}
		name := sheet
		if len(d.sheets) < 2 {
			name = "" // an only sheet may have got a new name
		}
		label := ""
		if len(l.toks) > 0 {
			label = l.toks[0]
		}
		for col, c := range l.cells {
			c = strings.TrimSpace(c)
			if c == "" {
				continue
			}
			v, err := strconv.ParseFloat(c, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				delete(open, col) // a heading or a formula: what is above it is another table, or not known
				continue
			}
			r := open[col]
			if r == nil {
				r = &run{totalSpot: totalSpot{name, col, label}}
				open[col] = r
			} else {
				out[r.prev].last = false
			}
			if _, frac, ok := strings.Cut(c, "."); ok {
				r.dec = max(r.dec, len(frac))
			}
			out = append(out, numberRow{r.totalSpot, l, label, v, r.sum, r.n, true, r.tot, float64(r.n+1) / 2 * math.Pow10(-r.dec)})
			r.tot = r.tot || r.n >= 2 && sameSum(v, r.sum)
			r.sum, r.n, r.prev = r.sum+v, r.n+1, len(out)-1
		}
	}
	return out
}

func sameSum(a, b float64) bool {
	return math.Abs(a-b) < 0.005+1e-9*math.Abs(a)
}

// staleTotals names the totals of the new version that add up the rows of the old one, for people and the model.
func staleTotals(was, now docContent) (out []string) {
	if was.kind != now.kind || was.short || now.short {
		return nil
	}
	olds := map[totalSpot][]float64{} // sums of the rows before the edit
	for _, r := range numberRows(was) {
		if r.count >= 2 && sameSum(r.val, r.above) {
			olds[r.totalSpot] = append(olds[r.totalSpot], r.above)
		} else if r.last && r.count >= 1 {
			olds[r.totalSpot] = append(olds[r.totalSpot], r.above+r.val)
		}
	}
	for _, r := range numberRows(now) {
		// Without the label an entry that is by chance the sum of some others would be called wrong.
		if !isTotalLabel(r.label) || r.count < 2 || r.total || math.Abs(r.val-r.above) <= r.slack+0.005 {
			continue // right, or percentages that add up to 99.9, or below another total, such as "Total due"
		}
		if slices.ContainsFunc(olds[r.totalSpot], func(sum float64) bool { return sameSum(sum, r.val) }) {
			out = append(out, fmt.Sprintf(`the row %q still has the sum from before the edit, %s; the numbers above it now add up to %s`,
				clipRunes(r.line.text, 60), showSum(r.val), showSum(r.above)))
			if len(out) == lostNamed {
				break
			}
		}
	}
	return out
}

func showSum(v float64) string {
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}
