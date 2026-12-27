package main

// How the cells of a table are written: which numbers of an Excel workbook are dates, and what stands between the columns
// of a CSV file.

import (
	"bytes"
	"math"
	"strconv"
	"strings"
	"time"
)

// cellNumber writes a number as Excel does: with 15 digits, so that 0.1+0.2 is 0.3 and not 0.30000000000000004.
func cellNumber(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1<<53 { // a number that a program wrote can have a digit more than Excel shows
		return strconv.FormatInt(int64(v), 10)
	}
	if r, err := strconv.ParseFloat(strconv.FormatFloat(v, 'g', 15, 64), 64); err == nil {
		v = r
	}
	if a := math.Abs(v); a >= 1e21 || a < 1e-9 {
		return strconv.FormatFloat(v, 'g', -1, 64)
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// savedNumber is a number as an .xlsx holds it (9.9999999999999978E-2) as cellNumber writes it.
func savedNumber(s string) string {
	if !strings.ContainsAny(s, ".eE") {
		return s
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return s
	}
	return cellNumber(v)
}

// xlsxDates says which cell styles of a workbook show a number as a date or a time.
type xlsxDates struct {
	kind  []byte // by style number: 'd' a date, 'h' a time that may pass 24 hours ([h]:mm), 0 a plain number
	from0 bool   // days count from 1904 (old Excel for Mac)
}

// xlsxDateStyles reads the style part and the workbook part; parts that cannot be read leave the numbers as they are.
func xlsxDateStyles(styles, workbook []byte) xlsxDates {
	var out xlsxDates
	var st struct {
		Fmts []struct {
			ID   int    `xml:"numFmtId,attr"`
			Code string `xml:"formatCode,attr"`
		} `xml:"numFmts>numFmt"`
		Xfs []struct {
			Fmt int `xml:"numFmtId,attr"`
		} `xml:"cellXfs>xf"`
	}
	if xmlSmall(styles, &st) != nil {
		return out
	}
	var wb struct {
		Pr struct {
			Date1904 string `xml:"date1904,attr"`
		} `xml:"workbookPr"`
	}
	_ = xmlSmall(workbook, &wb)
	out.from0 = wb.Pr.Date1904 == "1" || wb.Pr.Date1904 == "true"
	own := map[int]byte{}
	for _, f := range st.Fmts {
		own[f.ID] = dateFormat(f.Code)
	}
	for _, x := range st.Xfs {
		out.add(x.Fmt, own)
	}
	return out
}

// builtinDateFormat: the formats that have a number but no text in the file (27 to 36 and 50 to 58 are the East Asian ones).
func builtinDateFormat(id int) byte {
	switch {
	case id == 46:
		return 'h'
	case id >= 14 && id <= 22, id >= 27 && id <= 36, id == 45, id == 47, id >= 50 && id <= 58:
		return 'd'
	}
	return 0
}

// dateFormat reads a format such as "dd/mm/yyyy;@", "[$-409]mmm d", "[h]:mm" or `0.00" days"`.
func dateFormat(code string) byte {
	code, _, _ = strings.Cut(strings.ToLower(code), ";") // the part for positive numbers
	if strings.TrimSpace(code) == "general" {
		return 0
	}
	kind := byte(0)
	for i := 0; i < len(code); i++ {
		switch code[i] {
		case '\\', '_', '*': // the next character is shown, or a space as wide
			i++
		case '"':
			j := strings.IndexByte(code[i+1:], '"')
			if j < 0 {
				return kind
			}
			i += j + 1
		case '[':
			j := strings.IndexByte(code[i:], ']')
			if j < 0 {
				return kind
			}
			if in := code[i+1 : i+j]; in != "" && (strings.Trim(in, "h") == "" || strings.Trim(in, "m") == "" || strings.Trim(in, "s") == "") {
				return 'h'
			}
			i += j // a colour, a language, a condition
		case 'd', 'm', 'y', 'h', 's':
			kind = 'd'
		case '#', '?':
			return 0 // a number; the letters are a unit
		}
	}
	return kind
}

// show writes a cell's number as the date or time it stands for, or as it is.
func (d xlsxDates) show(style, val string) string {
	i, err := strconv.Atoi(style)
	if err != nil {
		return val
	}
	return d.at(i, val)
}

// add notes the next cell style, which shows numbers in the format id; own holds the formats that the file describes itself.
func (d *xlsxDates) add(id int, own map[int]byte) {
	k, ok := own[id]
	if !ok {
		k = builtinDateFormat(id)
	}
	d.kind = append(d.kind, k)
}

func (d xlsxDates) at(i int, val string) string {
	if i < 0 || i >= len(d.kind) || d.kind[i] == 0 {
		return val
	}
	n, err := strconv.ParseFloat(val, 64)
	if err != nil || !(n >= 0) || n >= 2958466 { // the end of the year 9999
		return val
	}
	secs := int64(math.Round(n * 86400))
	clock := func(s int64) string {
		if s%60 == 0 {
			return pad2(s/3600) + ":" + pad2(s/60%60)
		}
		return pad2(s/3600) + ":" + pad2(s/60%60) + ":" + pad2(s%60)
	}
	if d.kind[i] == 'h' || secs < 86400 {
		return clock(secs)
	}
	day := secs / 86400
	from := time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC)
	switch {
	case d.from0:
		from = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	case day == 60:
		return val // 29 February 1900, a day that only Excel knows
	case day > 60:
		day--
	}
	out := from.AddDate(0, 0, int(day)).Format("2006-01-02")
	if rest := secs % 86400; rest != 0 {
		out += " " + clock(rest)
	}
	return out
}

func pad2(n int64) string {
	if n < 10 {
		return "0" + strconv.FormatInt(n, 10)
	}
	return strconv.FormatInt(n, 10)
}

// csvSepOf finds what separates the columns: a comma, or the semicolon that Excel writes where the comma is the decimal
// sign, or a tab. skip is the length of a first line "sep=;", which is for Excel.
func csvSepOf(name string, data []byte) (sep byte, skip int) {
	if strings.HasSuffix(strings.ToLower(name), ".tsv") {
		return '\t', 0
	}
	data0 := bytes.TrimPrefix(data, []byte("\uFEFF"))
	if line, _, _ := bytes.Cut(data0, []byte("\n")); len(bytes.TrimSuffix(line, []byte("\r"))) == 5 && strings.EqualFold(string(line[:4]), "sep=") && strings.IndexByte(",;\t|", line[4]) >= 0 {
		return line[4], min(len(data), len(data)-len(data0)+len(line)+1)
	}
	const lines = 20
	seps := []byte{';', '\t', ','} // of two that fit equally well the first
	want, same := make([]int, len(seps)), []bool{true, true, true}
	n, quoted, some := 0, false, false
	count := make([]int, len(seps))
	// decimals: every comma so far stands between two digits, one to a column of the other separators (1,5;2,5).
	decimals, inCol := true, false
	head := data[:min(len(data), 256<<10)]
	digit := func(i int) bool { return i >= 0 && i < len(head) && head[i] >= '0' && head[i] <= '9' }
	end := func() {
		if !some {
			return
		}
		for i := range seps {
			if n == 0 {
				want[i] = count[i]
			}
			same[i] = same[i] && count[i] == want[i] && count[i] > 0
			count[i] = 0
		}
		n, some, inCol = n+1, false, false
	}
	for at, b := range head {
		switch {
		case b == '"':
			quoted = !quoted
		case quoted:
		case b == '\n':
			end()
		default:
			some = some || b != '\r'
			if i := bytes.IndexByte(seps, b); i >= 0 {
				count[i]++
				comma := b == ','
				decimals = decimals && !(comma && (inCol || !digit(at-1) || !digit(at+1)))
				inCol = comma
			}
		}
		if n >= lines {
			break
		}
	}
	if n == 0 {
		end() // one line without an end
	}
	best := -1
	for i := range seps {
		if same[i] && want[i] > 0 && (best < 0 || want[i] > want[best] && !(seps[i] == ',' && decimals)) {
			best = i
		}
	}
	if best < 0 {
		return ',', 0
	}
	return seps[best], 0
}

// csvSepIn is csvSepOf for a file as it was uploaded, in any encoding. named says that a first line "sep=;" gives it.
func csvSepIn(name string, data []byte) (sep byte, named bool) {
	if text, _, ok := decodeText(data[:min(len(data), 256<<10)], ""); ok {
		data = []byte(text)
	}
	sep, skip := csvSepOf(name, data)
	return sep, skip > 0
}
