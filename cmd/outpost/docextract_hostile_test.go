package main

import (
	"archive/zip"
	"bytes"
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

// Twelve million open elements zip to about 35 KB. The XML decoder keeps every open element, which was
// 570 MB for three million of them and would have been gigabytes at the 64 MB part limit.
func TestDeepXMLIsRefusedCheaply(t *testing.T) {
	for name, data := range map[string][]byte{
		"deep.docx": zipRepeated("word/document.xml", "<w:p>", 12_000_000),
		"deep.odt":  zipRepeated("content.xml", "<a>", 12_000_000),
		"deep.odp":  zipRepeated("content.xml", "<a>", 12_000_000),
		"deep.ods":  zipRepeated("content.xml", "<a>", 12_000_000),
	} {
		var err error
		mb := allocMB(func() { _, _, err = extractDocument(name, data) })
		// the unpacked part itself is 36 to 60 MB and is read twice at most
		if mb > 200 {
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
	// the limit follows the separator of the file type
	text, _, _ = extractDocument("wide.tsv", []byte(strings.Repeat("\t", maxCSVColumns+1)+"x\n"))
	if !strings.HasSuffix(text, "x") || strings.Contains(text, "\tx\t") {
		t.Fatalf("tsv: %.20q", text)
	}
}
