package main

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
	"testing"
)

// Hostile files found on 2026-12-22 by building broken documents on purpose. Each of these was read with
// hundreds of megabytes to gigabytes of memory from an upload of a few kilobytes to a few megabytes.

// zipRepeated packs one part, written in pieces so the test itself stays small.
func zipRepeated(name, piece string, times int) []byte {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, _ := zw.Create(name)
	chunk := []byte(strings.Repeat(piece, 1000))
	for i := 0; i < times/1000; i++ {
		w.Write(chunk)
	}
	zw.Close()
	return b.Bytes()
}

// Three million open elements zip to about 9 KB. The XML decoder keeps every open element, which was
// 570 MB for these and would have been gigabytes at the 64 MB part limit.
func TestDeepXMLIsRefusedCheaply(t *testing.T) {
	sheet := func(inner string) []byte {
		return testZip(map[string]string{
			"xl/workbook.xml":            `<workbook xmlns:r="r"><sheets><sheet name="One" sheetId="1" r:id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
			"xl/worksheets/sheet1.xml":   `<worksheet>` + inner + `</worksheet>`,
		})
	}
	deepSheet := sheet(`<sheetViews>` + strings.Repeat("<a>", 3_000_000))
	for name, data := range map[string][]byte{
		"deep.docx": zipRepeated("word/document.xml", "<w:p>", 3_000_000),
		"deep.odt":  zipRepeated("content.xml", "<a>", 3_000_000),
		"deep.odp":  zipRepeated("content.xml", "<a>", 3_000_000),
		"deep.ods":  zipRepeated("content.xml", "<a>", 3_000_000),
		"deep.xlsx": deepSheet, // elements the sheet reader steps over are under the limit too
	} {
		var err error
		mb := allocMB(func() { _, _, err = extractDocument(name, data) })
		// the unpacked part itself is 9 to 15 MB; the race detector's build allocates about twice as much
		if mb > 150 {
			t.Errorf("%s (%d KB): reading it allocated %d MB (err %v)", name, len(data)>>10, mb, err)
		}
	}
	// small parts decoded whole (relationships, the workbook) get the same limit
	var v struct {
		X []string `xml:"x"`
	}
	if err := xmlSmall([]byte(strings.Repeat("<a>", maxXMLDepth+1)), &v); err != errXMLTooDeep {
		t.Fatalf("xmlSmall: err = %v", err)
	}
	if err := xmlSmall([]byte(strings.Repeat("<a>", maxXMLDepth-1)+"<x>ok</x>"+strings.Repeat("</a>", maxXMLDepth-1)), &v); err != nil {
		t.Fatalf("xmlSmall refused a part within the limit: %v", err)
	}
}

// Elements a reader steps over (a cell's formula, column widths) must not count as still open: with the
// first version of the depth limit a sheet with 512 formulas came back empty.
func TestSheetWithManyFormulasIsReadInFull(t *testing.T) {
	var rows strings.Builder
	rows.WriteString(`<worksheet><sheetViews><sheetView/></sheetViews><cols><col/></cols><sheetData>`)
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&rows, `<row r="%d"><c r="A%d"><f>SUM(B%d:C%d)</f><v>%d</v></c></row>`, i, i, i, i, i)
	}
	rows.WriteString(`</sheetData></worksheet>`)
	doc := testZip(map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="r"><sheets><sheet name="One" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   rows.String(),
	})
	text, _, err := extractDocument("formulas.xlsx", doc)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(text, "\n"); n < 3000 || !strings.HasSuffix(text, "3000") {
		t.Fatalf("%d lines, ends %.20q", n, text[max(0, len(text)-20):])
	}
}

// The walker's own Skip keeps the count of open elements right and stops at the limit.
func TestXMLWalkerSkip(t *testing.T) {
	w := newXMLWalker(strings.NewReader("<r>" + strings.Repeat("<a><b/><c>x</c></a>", 2000) + "<z/></r>"))
	w.Token() // <r>
	for i := 0; i < 2000; i++ {
		if _, err := w.Token(); err != nil { // <a>
			t.Fatal(i, err)
		}
		if err := w.Skip(); err != nil {
			t.Fatal(i, err)
		}
	}
	if tok, err := w.Token(); err != nil || tok.(xml.StartElement).Name.Local != "z" || w.open != 2 {
		t.Fatalf("%v %v open %d", tok, err, w.open)
	}
	w = newXMLWalker(strings.NewReader("<r>" + strings.Repeat("<a>", maxXMLDepth+5)))
	w.Token()
	if err := w.Skip(); err != errXMLTooDeep {
		t.Fatalf("Skip went past the limit: %v", err)
	}
}

// A document nested as deeply as real ones get (tables in tables) still reads in full.
func TestNestedTablesStillRead(t *testing.T) {
	const wNS = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`
	open, shut := "<w:tbl><w:tr><w:tc>", "</w:tc></w:tr></w:tbl>"
	body := strings.Repeat(open, 60) + "<w:p><w:r><w:t>innermost cell</w:t></w:r></w:p>" + strings.Repeat(shut, 60)
	doc := officeZip("", map[string]string{"word/document.xml": `<w:document ` + wNS + `><w:body>` + body + `<w:p><w:r><w:t>after the tables</w:t></w:r></w:p></w:body></w:document>`})
	text, _, err := extractDocument("nested.docx", doc)
	if err != nil || !strings.Contains(text, "innermost cell") || !strings.Contains(text, "after the tables") {
		t.Fatalf("text %q err %v", text, err)
	}
}

// 20 MB of bare commas on one line is one record of twenty million fields: over 3 GB before the fix.
func TestWideCSVLineIsReadAsText(t *testing.T) {
	data := []byte("a,b\n" + strings.Repeat(",", 20<<20) + "\nlast,line\n")
	var text string
	var err error
	mb := allocMB(func() { text, _, err = extractDocument("wide.csv", data) })
	if err != nil {
		t.Fatal(err)
	}
	if mb > 200 {
		t.Fatalf("a %d MB CSV allocated %d MB", len(data)>>20, mb)
	}
	if !strings.HasPrefix(text, "a,b\n,,,") {
		t.Fatalf("the file was not handed over as plain text: %q", text[:20])
	}
	// a wide but real table is still read as a table
	wide := strings.Repeat("x,", 5000) + "end\n"
	text, _, err = extractDocument("ok.csv", []byte(wide+wide))
	if err != nil || !strings.HasPrefix(text, "x\tx\t") {
		t.Fatalf("a 5,000 column table was not read as a table: %.20q %v", text, err)
	}
	// a record spread over lines by quoted line breaks is one record all the same (19,000 commas a line)
	var spread strings.Builder
	for i := 0; i < 400; i++ {
		spread.WriteString(strings.Repeat(",", 19_000) + "\"\n\"")
	}
	mb = allocMB(func() { text, _, err = extractDocument("spread.csv", []byte(spread.String())) })
	if err != nil || mb > 200 || !strings.HasPrefix(text, ",,,") {
		t.Fatalf("a wide record over many lines: %d MB, err %v, %.10q", mb, err, text)
	}
	// one long quoted cell full of commas is read as text too, and nothing of it is lost
	cell := "id,note\n1,\"" + strings.Repeat("a,", 40_000) + "\"\n"
	if text, _, _ = extractDocument("cell.csv", []byte(cell)); !strings.Contains(text, "a,a,a") {
		t.Fatalf("long cell: %.30q", text)
	}
	// the limit follows the separator of the file type
	text, _, _ = extractDocument("wide.tsv", []byte(strings.Repeat("\t", maxCSVColumns+1)+"x\n"))
	if !strings.HasSuffix(text, "x") || strings.Contains(text, "\tx\t") {
		t.Fatalf("tsv: %.20q", text)
	}
}
