package main

import (
	"strings"
	"testing"
)

// A cell shown as 15% reached the model as 0.15, and money arrived without its currency.
func TestExcelPercentagesAndCurrencies(t *testing.T) {
	for _, c := range []struct{ format, in, want string }{
		{"0%", "0.15", "15%"},
		{"0%", "0.07", "7%"}, // not 7.000000000000001%
		{"0.00%", "0.15", "15.00%"},
		{"0%", "0.15125", "15.125%"}, // no digit is lost
		{"0.0%;[Red]-0.0%", "-0.5", "-50.0%"},
		{`0"%"`, "15", "15%"},
		{`0.0\%`, "15", "15.0%"},
		{`"$"#,##0.00`, "1234.5", "$1234.50"},
		{`"$"#,##0.00_);[Red]\("$"#,##0.00\)`, "-3", "-$3.00"},
		{`_("$"* #,##0.00_);_("$"* \(#,##0.00\);_("$"* "-"??_);_(@_)`, "0", "$0.00"},
		{`[$$-409]#,##0`, "12", "$12"},
		{`[$£-809]#,##0.00`, "2", "£2.00"},
		{`#,##0.00 [$€-407]`, "9.5", "9.50 €"},
		{`#,##0.00\ "€"`, "9.5", "9.50 €"},
		{`#,##0 "kr"`, "40", "40 kr"},
		{`[$CHF-807]\ #,##0.00`, "5", "CHF 5.00"},
		{`"US$"#,##0`, "5", "US$5"},
		{`¥#,##0`, "500", "¥500"},
		{`€ General`, "1.5", "€ 1.5"},
		{`$#,##0.0,,"M"`, "1500000", "$1500000.0"}, // the whole number, not the millions
		// Not money and not a percentage: as before.
		{"General", "0.15", "0.15"},
		{"#,##0.00", "1234.5", "1234.5"},
		{`0.0" days"`, "3", "3"},
		{`#,##0 "m"`, "3", "3"},
		{`[$-409]#,##0`, "3", "3"},
		{`[Red]0;(0)`, "3", "3"},
		{"0.00E+00", "3", "3"},
		{`"Yes";"Yes";"No"`, "1", "1"},
		{`"open`, "1", "1"},
		{"0%", "words", "words"},
		{"0%", "1e308", "1e308"},
	} {
		if got := (xlsxStyles{format: []cellFormat{numberFormat(c.format)}}).at(0, c.in); got != c.want {
			t.Errorf("%s of %s: %q, want %q", c.format, c.in, got, c.want)
		}
	}
}

// The formats of a workbook reach its cells, and two versions of it are still compared by their numbers.
func TestExcelPercentagesInAWorkbook(t *testing.T) {
	parts := map[string]string{
		"xl/styles.xml": `<styleSheet><numFmts count="1"><numFmt numFmtId="164" formatCode="&quot;$&quot;#,##0.00"/></numFmts>` +
			`<cellXfs><xf numFmtId="0"/><xf numFmtId="9"/><xf numFmtId="10"/><xf numFmtId="164"/><xf numFmtId="44"/></cellXfs></styleSheet>`,
		"xl/workbook.xml":          `<workbook/>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c s="1"><v>0.15</v></c><c s="2"><v>0.15</v></c><c s="3"><v>20</v></c><c s="4"><v>20</v></c><c s="3" t="str"><v>n/a</v></c></row></sheetData></worksheet>`,
	}
	text, _, err := xlsxText(testZip(parts))
	if want := "15%\t15.00%\t$20.00\t20\tn/a\n"; err != nil || !strings.HasSuffix(text, "\n"+want) {
		t.Errorf("%v\n%q\n%q", err, text, want)
	}
	if text, _, _ := xlsxTextWith(testZip(parts), "=f"); !strings.Contains(text, "0.15\t0.15\t20\t20") {
		t.Errorf("for comparing: %q", text)
	}
}
