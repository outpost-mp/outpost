package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
)

// A sheet or a list of texts that unpacks to more than maxXMLPartBytes is read from its start, not left out.
func TestHugeSpreadsheetIsReadFromTheStart(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	part := func(name string, write func(w io.Writer)) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		write(w)
	}
	part("xl/workbook.xml", func(w io.Writer) {
		io.WriteString(w, `<workbook xmlns:r="r"><sheets><sheet name="Big" sheetId="1"/></sheets></workbook>`)
	})
	part("xl/sharedStrings.xml", func(w io.Writer) {
		io.WriteString(w, `<sst><si><t>otter</t></si><si><t>`+strings.Repeat("x", 100)+`</t></si>`)
		pad := strings.Repeat("<si><t/></si>", 1000)
		for n := 0; n < maxXMLPartBytes+1<<20; n += len(pad) {
			io.WriteString(w, pad)
		}
		io.WriteString(w, `</sst>`)
	})
	part("xl/worksheets/sheet1.xml", func(w io.Writer) {
		io.WriteString(w, `<worksheet><sheetData>`)
		pad := strings.Repeat(" ", 1000)
		for i, n := 0, 0; n < maxXMLPartBytes+1<<20; i++ {
			k, _ := fmt.Fprintf(w, `<row><c t="s"><v>0</v></c><c><v>%d</v></c><c t="s"><v>99999999</v></c></row>%s`, i, pad)
			n += k
		}
		io.WriteString(w, `</sheetData></worksheet>`)
	})
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	text, _, err := extractDocument("big.xlsx", buf.Bytes())
	if err != nil || !strings.HasPrefix(text, "[sheet Big]\notter\t0\t(text not read)\notter\t1\t") {
		t.Fatalf("%v, %q", err, clip(text, 200))
	}
	if len(text) < maxDocText/2 {
		t.Errorf("only %d characters kept", len(text))
	}
}

// A Word file whose text part is over the limit says that only its start was read.
func TestHugeWordFileSaysItWasCut(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, `<w:document xmlns:w="w"><w:body><w:p><w:r><w:t>otter</w:t></w:r></w:p>`)
	pad := strings.Repeat("<w:p><w:pPr></w:pPr></w:p>", 1000)
	for n := 0; n < maxXMLPartBytes; n += len(pad) {
		io.WriteString(w, pad)
	}
	io.WriteString(w, `</w:body></w:document>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	text, info, err := extractDocument("big.docx", buf.Bytes())
	if err != nil || !strings.HasPrefix(text, "otter") || !strings.Contains(text, "(cut:") || !info.Cut || info.Warning == "" {
		t.Errorf("%v, %q, %+v", err, clip(text, 200), info)
	}
}
