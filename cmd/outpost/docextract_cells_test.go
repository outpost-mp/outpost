package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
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
		"1,5;2,5;3,5\n4,5;5,5;6,5\n":                     {"1,5\t2,5\t3,5\n4,5\t5,5\t6,5\n", "semicolon"},
		"x;1,2,3\ny;4,5,6\n":                             {"x;1\t2\t3\ny;4\t5\t6\n", ""},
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
	if b := docBlock(info, text); !strings.Contains(b, "semicolon-separated") || strings.Contains(b, "must skip") {
		t.Error(b)
	}
	text, info, _ = extractDocument("t.csv", []byte("sep=,\r\na,b\r\n1,2\r\n"))
	if b := docBlock(info, text); !strings.Contains(b, "comma-separated and has one more line at its top") {
		t.Error(b)
	}
}

// The same in the two binary kinds of workbook. The .xls was written by a real writer (Python's xlwt); no program that writes
// .xlsb was at hand, so that one is made here after Microsoft's description.
func TestExcelDatesInBinaryWorkbooks(t *testing.T) {
	gz, err := os.ReadFile("testdata/office97-dates.xls.gz")
	if err != nil {
		t.Fatal(err)
	}
	zr, _ := gzip.NewReader(bytes.NewReader(gz))
	xls, _ := io.ReadAll(zr)
	text, _, err := extractDocument("dates.xls", xls)
	if want := "2024-03-05\t2024-03-06\t45292\t45292\n2024-03-05 14:30"; err != nil || !strings.HasSuffix(text, want) {
		t.Errorf("xls: %v %q", err, text)
	}
	le := binary.LittleEndian
	xf := func(id uint16) []byte { return xlsbRec(47, le.AppendUint16([]byte{0, 0}, id)) }
	styles := xlsbRec(44, append(le.AppendUint16(nil, 164), xlsbWide("yyyy\\-mm\\-dd")...))
	styles = append(styles, xf(14)...) // a style of the other list, which cells do not name
	styles = append(styles, xlsbRec(617, nil)...)
	styles = append(styles, append(xf(0), xf(164)...)...)
	styles = append(styles, xlsbRec(618, nil)...)
	cell := func(col, style byte, n uint32) []byte {
		return xlsbRec(2, le.AppendUint32([]byte{col, 0, 0, 0, style, 0, 0, 0}, n<<2|2))
	}
	d := append([]byte{0, 0, 0, 0, 1, 0, 0, 0}, xlsbWide("rId1")...)
	text, _, err = extractDocument("dates.xlsb", testZip(map[string]string{
		"xl/workbook.bin":            string(xlsbRec(156, append(d, xlsbWide("S")...))),
		"xl/_rels/workbook.bin.rels": `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.bin"/></Relationships>`,
		"xl/styles.bin":              string(styles),
		"xl/worksheets/sheet1.bin":   string(append(append(xlsbRec(0, make([]byte, 17)), cell(0, 0, 45292)...), cell(1, 1, 45292)...)),
	}))
	if err != nil || !strings.HasSuffix(text, "45292\t2024-01-01") {
		t.Errorf("xlsb: %v %q", err, text)
	}
}
