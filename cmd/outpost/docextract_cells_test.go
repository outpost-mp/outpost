package main

import (
	"strings"
	"testing"
)

// An Excel date is a number with a date format. It was read as the number: "45292" told a model nothing about when.
func TestExcelDates(t *testing.T) {
	styles := `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="3"><numFmt numFmtId="164" formatCode="[$-409]d\-mmm\-yy;@"/><numFmt numFmtId="165" formatCode="0.0&quot; days&quot;"/><numFmt numFmtId="166" formatCode="[h]:mm"/></numFmts>` +
		`<cellXfs><xf numFmtId="0"/><xf numFmtId="14"/><xf numFmtId="164"/><xf numFmtId="165"/><xf numFmtId="166"/><xf numFmtId="22"/><xf numFmtId="20"/></cellXfs></styleSheet>`
	sheet := `<worksheet><sheetData><row><c s="0"><v>45292</v></c><c s="1"><v>45292</v></c><c s="2"><v>45350</v></c><c s="3"><v>45292</v></c><c s="4"><v>1.5</v></c><c s="5"><v>45292.75</v></c><c s="6"><v>0.3541666666666667</v></c><c s="1" t="s"><v>0</v></c><c s="1"><v>1</v></c><c s="1"><v>-3</v></c></row></sheetData></worksheet>`
	parts := map[string]string{"xl/worksheets/sheet1.xml": sheet, "xl/styles.xml": styles, "xl/sharedStrings.xml": `<sst><si><t>none</t></si></sst>`,
		"xl/workbook.xml": `<workbook><workbookPr/></workbook>`}
	text, _, err := xlsxText(testZip(parts))
	if want := "45292\t2024-01-01\t2024-02-28\t45292\t36:00\t2024-01-01 18:00\t08:30\tnone\t1900-01-01\t-3\n"; err != nil || !strings.HasSuffix(text, "\n"+want) {
		t.Errorf("%v\n%q\n%q", err, text, want)
	}
	parts["xl/workbook.xml"] = `<workbook><workbookPr date1904="1"/></workbook>`
	if text, _, _ := xlsxText(testZip(parts)); !strings.Contains(text, "45292\t2028-01-02\t") {
		t.Errorf("days from 1904: %q", text)
	}
	// Two versions of a workbook are compared by their numbers.
	if text, _, _ := xlsxTextWith(testZip(parts), "=f"); !strings.Contains(text, "45292\t45292\t45350") {
		t.Errorf("for comparing: %q", text)
	}
	for code, want := range map[string]byte{"General": 0, "0.00": 0, `#,##0 "m"`: 0, `#,##0\ m`: 0, "yyyy-mm-dd": 'd', "mm:ss.0": 'd', "[Red]0": 0, "[mm]:ss": 'h', "@": 0, `"Date: "d`: 'd', `0" d"`: 0, "[DBNum1]yyyy": 'd', `"open`: 0} {
		if got := dateFormat(code); got != want {
			t.Errorf("%s: %q, want %q", code, got, want)
		}
	}
}

// Excel writes semicolons between the columns where the comma is the decimal sign. Read as commas, "1,50" fell apart into
// two columns.
func TestCSVWithOtherSeparators(t *testing.T) {
	for in, c := range map[string]struct{ text, sep string }{
		"Name;Preis\r\nApfel;1,50\r\nBirne;2,30\r\n": {"Name\tPreis\nApfel\t1,50\nBirne\t2,30\n", "semicolon"},
		"a;1,5\nb;2,5\n":                                 {"a\t1,5\nb\t2,5\n", "semicolon"},
		"sep=;\r\na;b\r\n1;2,5\r\n":                      {"a\tb\n1\t2,5\n", "semicolon"},
		"name\tprice\nx\t1,5\n":                          {"name\tprice\nx\t1,5\n", "tab"},
		"item,note\nx,\"a; b\"\ny,c;d\n":                 {"item\tnote\nx\ta; b\ny\tc;d\n", ""},
		"a,b,c\n1,2\n3,4,5\n":                            {"a\tb\tc\n1\t2\n3\t4\t5\n", ""},
		"\"x;y\nz\";2\n3;4":                              {"x;y\nz\t2\n3\t4\n", "semicolon"},
		"just one column\nof text, with a comma\nhere\n": {"just one column\nof text\t with a comma\nhere\n", ""},
	} {
		text, info, err := extractDocument("t.csv", []byte(in))
		if err != nil || text != strings.TrimSpace(c.text) || info.Sep != c.sep {
			t.Errorf("%q: %q (%s) %v", in, text, info.Sep, err)
		}
	}
	text, info, _ := extractDocument("t.csv", []byte("a;b\n1;2\n"))
	if b := docBlock(info, text); !strings.Contains(b, "semicolon-separated") {
		t.Error(b)
	}
}
