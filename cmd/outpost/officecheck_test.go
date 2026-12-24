package main

import (
	"archive/zip"
	"bytes"
	"os"
	"strings"
	"testing"
)

const wNS = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`
const sNS = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"`

func officeZip(main string, parts map[string]string) []byte {
	files := map[string]string{"[Content_Types].xml": `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`,
		"_rels/.rels": `<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"/>`}
	for k, v := range parts {
		files[k] = v
	}
	_ = main
	return testZip(files)
}

func TestOfficeFileProblem(t *testing.T) {
	doc := func(inner string) []byte {
		return officeZip("", map[string]string{"word/document.xml": `<?xml version="1.0"?><w:document ` + wNS + `>` + inner + `</w:document>`})
	}
	sheet := func(rows, shared string) []byte {
		parts := map[string]string{"xl/workbook.xml": `<workbook ` + sNS + `><sheets><sheet name="A" sheetId="1"/></sheets></workbook>`,
			"xl/worksheets/sheet1.xml": `<worksheet ` + sNS + `><sheetData>` + rows + `</sheetData></worksheet>`}
		if shared != "" {
			parts["xl/sharedStrings.xml"] = `<sst ` + sNS + `>` + shared + `</sst>`
		}
		return officeZip("", parts)
	}
	p := `<w:p><w:r><w:t>Hello</w:t></w:r></w:p>`
	var twice bytes.Buffer
	zw := zip.NewWriter(&twice)
	for _, name := range []string{"[Content_Types].xml", "xl/worksheets/sheet1.xml", "xl/worksheets/sheet1.xml"} {
		w, _ := zw.Create(name)
		w.Write([]byte("<x/>"))
	}
	zw.Close()
	cases := []struct {
		name string
		data []byte
		want string // "" = fine; else a piece of the problem
	}{
		{"ok.docx", doc(`<w:body>` + p + `<w:sectPr/></w:body>`), ""},
		{"bg.docx", doc(`<w:background w:color="FFFFFF"/><w:body>` + p + `</w:body>`), ""},
		{"after.docx", doc(`<w:body>` + p + `</w:body>` + p), "outside the document body"},
		{"two.docx", doc(`<w:body>` + p + `</w:body><w:body>` + p + `</w:body>`), "more than one body"},
		{"tail.docx", officeZip("", map[string]string{"word/document.xml": `<w:document ` + wNS + `><w:body/></w:document><w:p ` + wNS + `/>`}), "after its root element"},
		{"broken.docx", doc(`<w:body><w:p></w:body>`), "not well-formed"},
		{"nomain.docx", officeZip("", nil), "word/document.xml is missing"},
		{"text.docx", []byte("just text"), "not a zip"},
		{"ok.xlsx", sheet(`<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1"><v>12</v></c><c r="C1" t="inlineStr"><is><t>x</t></is></c><c r="D1" t="str"><f>A1</f><v>Item</v></c></row>`, `<si><t>Item</t></si>`), ""},
		{"inline.xlsx", sheet(`<row r="1"><c r="A1" t="inline"><is><t>Total</t></is></c></row>`, ""), `t="inline"`},
		{"inlinev.xlsx", sheet(`<row r="1"><c r="A1" t="inlineStr"><v>Total</v></c></row>`, ""), "holds <v>"},
		{"sharedmiss.xlsx", sheet(`<row r="1"><c r="A1" t="s"><v>0</v></c></row>`, ""), "no xl/sharedStrings.xml"},
		{"sharedhigh.xlsx", sheet(`<row r="1"><c r="A1" t="s"><v>3</v></c></row>`, `<si><t>a</t></si>`), "has 1"},
		{"ok.pptx", officeZip("", map[string]string{"ppt/presentation.xml": `<p:presentation xmlns:p="x"/>`}), ""},
		{"twice.xlsx", twice.Bytes(), "sheet1.xml twice"},
		{"notes.txt", []byte("anything"), ""},
		{"data.csv", []byte("a,b"), ""},
	}
	for _, c := range cases {
		got := officeFileProblem(c.name, c.data)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// Real files from Word, Excel, LibreOffice, python-docx or openpyxl in the folder OUTPOST_OFFICE_SAMPLES (not in
// the repo) must all pass: the check must never call a good file damaged.
func TestOfficeFileProblemSamples(t *testing.T) {
	dir := os.Getenv("OUTPOST_OFFICE_SAMPLES")
	if dir == "" {
		t.Skip("OUTPOST_OFFICE_SAMPLES not set")
	}
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		data, err := os.ReadFile(dir + "/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		if p := officeFileProblem(f.Name(), data); p != "" {
			t.Errorf("%s: %s", f.Name(), p)
		}
	}
	t.Logf("%d files", len(files))
}
