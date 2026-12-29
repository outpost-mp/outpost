package main

// How the cells of a table are written: which numbers of an Excel workbook are shown as dates, percentages or money, and
// what stands between the columns of a CSV file.

import (
	"bytes"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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

// cellFormat is what a number format does to a number that a model has to know: that it is a date, a percentage or money.
// The number keeps all its digits (a model adds them up), so this is not how Excel rounds it or groups its thousands.
type cellFormat struct {
	date           byte   // 'd' a date, 'h' a time that may pass 24 hours ([h]:mm)
	scale          bool   // a percentage: 0.15 is shown as 15
	prefix, suffix string // the currency, and the percent sign
	decimals       int    // the fewest decimals a percentage or money is shown with
}

// xlsxStyles is the number format of each cell style of a workbook.
type xlsxStyles struct {
	format []cellFormat // by style number
	from0  bool         // days count from 1904 (old Excel for Mac)
}

// xlsxNumberStyles reads the style part and the workbook part; parts that cannot be read leave the numbers as they are.
func xlsxNumberStyles(styles, workbook []byte) xlsxStyles {
	var out xlsxStyles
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
	own := map[int]cellFormat{}
	for _, f := range st.Fmts {
		own[f.ID] = numberFormat(f.Code)
	}
	for _, x := range st.Xfs {
		out.add(x.Fmt, own)
	}
	return out
}

// builtinFormat: the formats that have a number but no text in the file (27 to 36 and 50 to 58 are the East Asian ones).
// Those of money (5 to 8 and 41 to 44) show the currency of whoever opens the file, so none is guessed for them.
func builtinFormat(id int) cellFormat {
	switch {
	case id == 9:
		return cellFormat{scale: true, suffix: "%"}
	case id == 10:
		return cellFormat{scale: true, suffix: "%", decimals: 2}
	case id == 46:
		return cellFormat{date: 'h'}
	case id >= 14 && id <= 22, id >= 27 && id <= 36, id == 45, id == 47, id >= 50 && id <= 58:
		return cellFormat{date: 'd'}
	}
	return cellFormat{}
}

// numberFormat reads a format such as "0.00%", `"$"#,##0.00`, "#,##0 [$€-407]" or "dd/mm/yyyy".
func numberFormat(code string) cellFormat {
	if d := dateFormat(code); d != 0 {
		return cellFormat{date: d}
	}
	var f cellFormat
	var before, after strings.Builder // the text shown on each side of the digits
	var money [2]string               // a currency named as such, on each side
	digits, point, percent, literal := false, false, false, false
	side := func() int {
		if digits {
			return 1
		}
		return 0
	}
	text := func(s string) {
		b := &before
		if digits {
			b = &after
		}
		if strings.Contains(s, "%") {
			literal = true
		}
		for _, r := range s {
			if b.Len() < 64 && !strings.ContainsRune("%()+-", r) {
				b.WriteRune(r)
			}
		}
	}
scan:
	for i := 0; i < len(code); {
		c, n := utf8.DecodeRuneInString(code[i:])
		i += n
		switch c {
		case ';':
			break scan // the part for positive numbers
		case '\\':
			r, n := utf8.DecodeRuneInString(code[i:])
			if n > 0 {
				text(string(r))
				i += n
			}
		case '_', '*': // a space as wide as the next character, or that character repeated to fill the cell
			_, n := utf8.DecodeRuneInString(code[i:])
			i += n
		case '"':
			j := strings.IndexByte(code[i:], '"')
			if j < 0 {
				break scan
			}
			text(code[i : i+j])
			i += j + 1
		case '[':
			j := strings.IndexByte(code[i:], ']')
			if j < 0 {
				break scan
			}
			if in, ok := strings.CutPrefix(code[i:i+j], "$"); ok { // [$€-407]: a currency and a language
				if k := strings.LastIndexByte(in, '-'); k >= 0 {
					in = in[:k]
				}
				if in = strings.TrimSpace(in); in != "" && utf8.RuneCountInString(in) <= maxCurrency {
					money[side()] = in
				}
			}
			i += j + 1
		case '0', '#', '?':
			digits = true
			if point && c == '0' && f.decimals < 10 {
				f.decimals++
			}
		case '.':
			if digits {
				point = true
			} else {
				text(".")
			}
		case ',':
		case '%':
			percent = true
		default:
			if len(code)-i+n >= 7 && strings.EqualFold(code[i-n:i-n+7], "general") {
				digits, i = true, i-n+7
				break
			}
			text(string(c))
		}
	}
	if !digits {
		return cellFormat{}
	}
	for k, s := range []string{before.String(), after.String()} {
		space := ""
		if k == 0 && strings.HasSuffix(s, " ") || k == 1 && strings.HasPrefix(s, " ") {
			space = " "
		}
		if money[k] == "" && isCurrency(strings.TrimSpace(s)) {
			money[k] = strings.TrimSpace(s)
		}
		if money[k] == "" {
			continue
		}
		if k == 0 {
			f.prefix = money[k] + space
		} else {
			f.suffix = space + money[k]
		}
	}
	if percent || literal {
		f.scale = percent // "%" in quotes is only text after the number
		f.suffix = "%" + f.suffix
	}
	if f.prefix == "" && f.suffix == "" {
		return cellFormat{}
	}
	return f
}

const maxCurrency = 8 // letters

// currencyNames are the ways of writing money without a currency sign.
var currencyNames = func() map[string]bool {
	out := map[string]bool{}
	for s := range strings.FieldsSeq("AED ARS AUD BDT BGN BRL CAD CHF CLP CNY COP CZK DKK EGP EUR GBP HKD HRK HUF IDR ILS INR ISK JPY KES KRW LKR MXN MYR NGN NOK NZD PEN PHP PKR PLN RON RSD RUB SAR SEK SGD THB TRY TWD UAH USD VND ZAR " +
		"kr kr. Kr Kč zł Ft lei Lei лв лв. руб руб. р. Fr Fr. CHF. RM Rp Rs Rs. R TL kn din. Br 元 円 원") {
		out[s] = true
	}
	return out
}()

func isCurrency(s string) bool {
	if utf8.RuneCountInString(s) > maxCurrency {
		return false
	}
	return currencyNames[s] || strings.IndexFunc(s, func(r rune) bool { return unicode.Is(unicode.Sc, r) }) >= 0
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

// show writes a cell's number as what it stands for, or as it is.
func (d xlsxStyles) show(style, val string) string {
	i, err := strconv.Atoi(style)
	if err != nil {
		return val
	}
	return d.at(i, val)
}

// add notes the next cell style, which shows numbers in the format id; own holds the formats that the file describes itself.
func (d *xlsxStyles) add(id int, own map[int]cellFormat) {
	f, ok := own[id]
	if !ok {
		f = builtinFormat(id)
	}
	d.format = append(d.format, f)
}

func (d xlsxStyles) at(i int, val string) string {
	if i < 0 || i >= len(d.format) {
		return val
	}
	f := d.format[i]
	if f.date == 0 {
		return f.number(val)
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
	if f.date == 'h' || secs < 86400 {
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

// number writes a percentage or an amount of money: 0.15 as 15%, 1234.5 as $1234.50.
func (f cellFormat) number(val string) string {
	if f.prefix == "" && f.suffix == "" {
		return val
	}
	n, err := strconv.ParseFloat(val, 64)
	if f.scale {
		n *= 100
	}
	if err != nil || math.IsInf(n, 0) || math.IsNaN(n) {
		return val
	}
	s, sign := cellNumber(n), ""
	if rest, ok := strings.CutPrefix(s, "-"); ok {
		s, sign = rest, "-"
	}
	if !strings.Contains(s, "e") {
		whole, frac, _ := strings.Cut(s, ".")
		if len(frac) < f.decimals {
			s = whole + "." + frac + strings.Repeat("0", f.decimals-len(frac))
		}
	}
	return sign + f.prefix + s + f.suffix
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
	titled := false // a first line without any separator is a title over the table
	count := make([]int, len(seps))
	// decimals: every comma so far stands between two digits, one to a column of the other separators (1,5;2,5).
	decimals, inCol := true, false
	head := data[:min(len(data), 256<<10)]
	digit := func(i int) bool { return i >= 0 && i < len(head) && head[i] >= '0' && head[i] <= '9' }
	end := func() {
		if !some {
			return
		}
		if n == 0 && !titled && !slices.ContainsFunc(count, func(c int) bool { return c > 0 }) {
			titled, some = true, false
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
	if titled && n < 2 { // one line below it says too little
		return ',', 0
	}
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
