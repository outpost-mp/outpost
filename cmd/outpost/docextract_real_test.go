package main

// What files made by real programs showed (PR "Read the document readers"): each case here is a small copy of a file on
// which the readers gave less, more or something else than its owner sees in it.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/text/encoding/charmap"
)

const (
	relsHead = `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`
	relType  = `http://schemas.openxmlformats.org/officeDocument/2006/relationships/`
)

func rel(id, kind, target string) string {
	return fmt.Sprintf(`<Relationship Id="%s" Type="%s%s" Target="%s"/>`, id, relType, kind, target)
}

// ---- the content decides, not the name ----

func TestDocumentsWithTheWrongEnding(t *testing.T) {
	docx := testDocx(testDocxPara("Rent is due"))
	sheetML := `<?xml version="1.0"?><?mso-application progid="Excel.Sheet"?><Workbook xmlns="urn:schemas-microsoft-com:office:spreadsheet" xmlns:ss="urn:schemas-microsoft-com:office:spreadsheet"><Worksheet ss:Name="Stock"><Table>` +
		`<Row><Cell><Data ss:Type="String">Hinge</Data></Cell><Cell ss:Index="3"><Data ss:Type="Number">37</Data></Cell></Row></Table></Worksheet></Workbook>`
	wantDoc(t, "RTF as .doc", "a.doc", []byte(`{\rtf1\ansi Rent is due\par}`), "Rent is due")
	wantDoc(t, "a .docx as .doc", "a.doc", docx, "Rent is due")
	wantDoc(t, "a .doc as .docx", "a.docx", office97(t, "cells.doc"), "12 Main Street\nSpringfield 555-0142\nName\tPhone\tOwes\nAnn\t\t42\n\t123\t7\nCy\t555\n\t\t49\nEnd")
	wantDoc(t, "a web page as .xls", "a.xls", []byte(`<html><body><table><tr><td>Hinge</td><td>37</td></tr></table></body></html>`), "Hinge | 37")
	wantDoc(t, "tabs as .xls", "a.xls", []byte("Item\tCost\nHinge\t37\n"), "Item\tCost\nHinge\t37")
	wantDoc(t, "the XML of Excel 2003", "a.xls", []byte(sheetML), "[sheet Stock]\nHinge\t\t37")
	wantDoc(t, "the XML of Excel 2003, texts like numbers and merged cells", "a.xls", []byte(`<Workbook xmlns="urn:schemas-microsoft-com:office:spreadsheet" xmlns:ss="urn:schemas-microsoft-com:office:spreadsheet"><Worksheet ss:Name="Stock"><Table>`+
		`<Row><Cell ss:MergeAcross="2"><Data ss:Type="String">Hinges</Data></Cell><Cell><Data ss:Type="String">Total</Data></Cell></Row>`+
		`<Row><Cell><Data ss:Type="String">12.000</Data></Cell><Cell ss:MergeAcross="1"/><Cell><Data ss:Type="DateTime">2026-03-01T00:00:00.000</Data></Cell><Cell><Data ss:Type="DateTime">2026-03-01T09:30:00.000</Data></Cell></Row></Table></Worksheet></Workbook>`),
		"[sheet Stock]\nHinges\t\t\tTotal\n12.000\t\t\t2026-03-01\t2026-03-01T09:30:00")
	wantDoc(t, "the XML of Word 2003", "a.doc", []byte(`<?xml version="1.0"?><w:wordDocument xmlns:w="http://schemas.microsoft.com/office/word/2003/wordml"><w:body><w:p><w:r><w:t>Rent is due</w:t></w:r></w:p></w:body></w:wordDocument>`), "Rent is due")
	wantNoDoc(t, "text as .docx", "a.docx", []byte("Rent is due"), "")
	wantNoDoc(t, "a locked .docx", "a.docx", mkCFB("EncryptedPackage", []byte("xyz")), "password")
	if _, info, err := extractDocument("a.doc", docx); err != nil || info.Kind != "docx" {
		t.Errorf("listed as %q, %v", info.Kind, err)
	}
	wantNoDoc(t, "a half of a zip", "a.docx", docx[:len(docx)/2], "cut short")
}

func TestOfficePartNames(t *testing.T) {
	main := `<w:document xmlns:w="w"><w:body>` + testDocxPara("Rent is due") + `</w:body></w:document>`
	wantDoc(t, "Word for the web", "a.docx", testZip(map[string]string{"word/document2.xml": main, "_rels/.rels": relsHead + rel("rId1", "officeDocument", "word/document2.xml") + `</Relationships>`}), "Rent is due")
	wantDoc(t, "small letters", "a.docx", testZip(map[string]string{"word/Document.XML": main}), "Rent is due")
	wantDoc(t, "backslashes", "a.docx", testZip(map[string]string{`word\document.xml`: main}), "Rent is due")
}

// Python's XML library names us-ascii when it is not told an encoding, and other programs write UTF-16: such a document was
// read as empty, and one that a model had made was called damaged.
func TestOfficePartsInOtherEncodings(t *testing.T) {
	utf16 := func(s string) string {
		b := []byte{0xFF, 0xFE}
		for _, u := range utf16.Encode([]rune(s)) {
			b = append(b, byte(u), byte(u>>8))
		}
		return string(b)
	}
	docx := `<w:document xmlns:w="w"><w:body>` + testDocxPara("Caf%s is due") + `</w:body></w:document>`
	odp := `<office:document-content xmlns:office="o" xmlns:draw="d" xmlns:text="t"><draw:page><text:p>Caf%s is due</text:p></draw:page></office:document-content>`
	for name, c := range map[string]struct{ encoding, letter string }{
		"ascii":  {"us-ascii", "&#233;"},
		"latin1": {"ISO-8859-1", "\xe9"},
		"utf-16": {"UTF-16", "é"},
		"UTF8":   {"utf8", "é"},
	} {
		part := func(body string) string {
			s := `<?xml version='1.0' encoding='` + c.encoding + `'?>` + "\n" + fmt.Sprintf(body, c.letter)
			if name == "utf-16" {
				s = utf16(s)
			}
			return s
		}
		wantDoc(t, name+" docx", "a.docx", testZip(map[string]string{"word/document.xml": part(docx)}), "Café is due")
		wantDoc(t, name+" odp", "a.odp", testZip(map[string]string{"content.xml": part(odp)}), "[slide 1]\nCafé is due")
		wantDoc(t, name+" relations", "a.docx", testZip(map[string]string{"word/document2.xml": part(docx),
			"_rels/.rels": part(relsHead[strings.Index(relsHead, "<Rel"):] + rel("rId%.0s1", "officeDocument", "word/document2.xml") + `</Relationships>`)}), "Café is due")
		whole := map[string]string{"[Content_Types].xml": "<Types/>", "_rels/.rels": relsHead + `</Relationships>`, "word/document.xml": part(docx)}
		if p := officeFileProblem("a.docx", testZip(whole)); strings.Contains(p, "well-formed") {
			t.Errorf("%s: %s", name, p)
		}
	}
}

// ---- OpenDocument ----

// The numbers of a chart are in a part of their own; the page holds only the frame.
func TestOpenDocumentCharts(t *testing.T) {
	cell := func(s string) string { return `<table:table-cell><text:p>` + s + `</text:p></table:table-cell>` }
	row := func(cells ...string) string {
		return `<table:table-row>` + strings.Join(cells, "") + `</table:table-row>`
	}
	chart := `<office:document-content xmlns:office="o" xmlns:chart="c" xmlns:text="t" xmlns:table="b"><office:body><office:chart><chart:chart><chart:title><text:p>Rent</text:p></chart:title>` +
		`<table:table table:name="local-table"><table:table-header-rows>` + row(`<table:table-cell><text:p/></table:table-cell>`, cell("North"), cell("South")) +
		`</table:table-header-rows><table:table-rows>` + row(cell("May"), cell("1200"), cell("900")) + row(cell("June"), `<table:table-cell table:number-columns-repeated="2"><text:p>950</text:p></table:table-cell>`) + row(`<table:table-cell table:number-columns-repeated="16384"/>`) + `</table:table-rows></table:table></chart:chart></office:chart></office:body></office:document-content>`
	sheet := `<office:document-content xmlns:office="o" xmlns:text="t" xmlns:table="b"><office:body><office:spreadsheet><table:table>` + row(cell("Hinge"), cell("37")) + `</table:table></office:spreadsheet></office:body></office:document-content>`
	frame := func(n string) string {
		return `<draw:frame><draw:object xlink:href="./Object ` + n + `"/><draw:image xlink:href="./ObjectReplacements/Object ` + n + `"/></draw:frame>`
	}
	const table = "[chart] Rent\n\tNorth\tSouth\nMay\t1200\t900\nJune\t950\t950"
	head := `<office:document-content xmlns:office="o" xmlns:draw="d" xmlns:text="t" xmlns:xlink="x">`
	files := func(body string) []byte {
		return testZip(map[string]string{"content.xml": head + body + `</office:document-content>`, "Object 1/content.xml": chart, "Object 2/content.xml": sheet})
	}
	wantDoc(t, "a slide", "a.odp", files(`<draw:page><text:p>Before</text:p>`+frame("1")+frame("2")+frame("3")+`<text:p>After</text:p></draw:page>`), "[slide 1]\nBefore\n\n"+table+"\n\nHinge\t37\nAfter")
	// One cell, repeated, was copied into its row 51 times: 32 KB of file took 8 GB.
	big := `<c><table:table-row><table:table-cell table:number-columns-repeated="60"><text:p>` + strings.Repeat("a", 4<<20) + `</text:p></table:table-cell></table:table-row></c>`
	if n := len(odfObjectText([]byte(big))); n == 0 || n > 200_000 {
		t.Errorf("a huge cell gave %d characters", n)
	}
	many := `<c>` + strings.Repeat(`<table:table-row><table:table-cell table:number-columns-repeated="60"><text:p>`+strings.Repeat("a", 1500)+`</text:p></table:table-cell></table:table-row>`, 400) + `</c>`
	if n := len(odfObjectText([]byte(many))); n < maxDocText || n > maxDocText+100_000 {
		t.Errorf("many long cells gave %d characters", n)
	}
	wantDoc(t, "a text", "a.odt", files(`<text:p>Before</text:p><text:p>`+frame("1")+`</text:p><text:p>After</text:p>`), "Before\n\n"+table+"\n\nAfter")
}

// ---- Word ----

// The numbers of clauses are counted by Word and are not in the text.
func TestDocxNumbering(t *testing.T) {
	numbering := `<w:numbering xmlns:w="w"><w:abstractNum w:abstractNumId="1">` +
		`<w:lvl w:ilvl="0"><w:start w:val="1"/><w:numFmt w:val="decimal"/><w:pStyle w:val="Heading1"/><w:lvlText w:val="%1."/></w:lvl>` +
		`<w:lvl w:ilvl="1"><w:start w:val="1"/><w:numFmt w:val="decimal"/><w:lvlText w:val="%1.%2"/></w:lvl>` +
		`<w:lvl w:ilvl="2"><w:start w:val="1"/><w:numFmt w:val="lowerRoman"/><w:lvlText w:val="(%3)"/></w:lvl></w:abstractNum>` +
		`<w:abstractNum w:abstractNumId="2"><w:lvl w:ilvl="0"><w:start w:val="1"/><w:numFmt w:val="bullet"/><w:lvlText w:val="x"/></w:lvl></w:abstractNum>` +
		`<w:num w:numId="1"><w:abstractNumId w:val="1"/></w:num><w:num w:numId="2"><w:abstractNumId w:val="2"/></w:num>` +
		`<w:num w:numId="3"><w:abstractNumId w:val="1"/><w:lvlOverride w:ilvl="0"><w:startOverride w:val="7"/></w:lvlOverride></w:num></w:numbering>`
	styles := `<w:styles xmlns:w="w"><w:style w:styleId="Heading1"><w:pPr><w:numPr><w:numId w:val="1"/></w:numPr></w:pPr></w:style><w:style w:styleId="Mine"><w:basedOn w:val="Heading1"/></w:style></w:styles>`
	p := func(num, level, text string) string {
		return `<w:p><w:pPr><w:numPr><w:ilvl w:val="` + level + `"/><w:numId w:val="` + num + `"/></w:numPr></w:pPr><w:r><w:t>` + text + `</w:t></w:r></w:p>`
	}
	styled := func(style, text string) string {
		return `<w:p><w:pPr><w:pStyle w:val="` + style + `"/></w:pPr><w:r><w:t>` + text + `</w:t></w:r></w:p>`
	}
	body := styled("Heading1", "Term") + p("1", "1", "Start") + p("1", "1", "End") + p("1", "2", "early") + p("1", "2", "late") + styled("Mine", "Rent") + p("1", "1", "Amount") +
		p("2", "0", "a point") + p("0", "0", "no number") + p("3", "0", "Anew")
	data := testZip(map[string]string{"word/document.xml": `<w:document xmlns:w="w"><w:body>` + body + `</w:body></w:document>`, "word/numbering.xml": numbering, "word/styles.xml": styles,
		"word/_rels/document.xml.rels": relsHead + rel("r1", "numbering", "numbering.xml") + rel("r2", "styles", "styles.xml") + `</Relationships>`})
	wantDoc(t, "clauses", "a.docx", data, "1. Term\n1.1 Start\n1.2 End\n(i) early\n(ii) late\n2. Rent\n2.1 Amount\n• a point\nno number\n7. Anew")
}

func TestListNumber(t *testing.T) {
	for _, c := range []struct {
		n            int
		format, want string
	}{{28, "lowerLetter", "bb"}, {3, "upperLetter", "C"}, {1994, "upperRoman", "MCMXCIV"}, {5000, "lowerRoman", "5000"}, {7, "decimalZero", "07"}, {12, "ordinal", "12th"}, {22, "ordinal", "22nd"},
		{0, "lowerLetter", "0"}, {3, "none", ""}, {2, "russianLower", "б"}, {4, "anything", "4"}} {
		if got := listNumber(c.n, c.format); got != c.want {
			t.Errorf("%d as %s: %q, want %q", c.n, c.format, got, c.want)
		}
	}
}

func TestDocxNotesHeadersAndGraphics(t *testing.T) {
	foot := `<w:footnotes xmlns:w="w"><w:footnote w:id="0"><w:p/></w:footnote><w:footnote w:id="5">` + testDocxPara("Not in August.") + `</w:footnote></w:footnotes>`
	end := `<w:endnotes xmlns:w="w"><w:endnote w:id="5">` + testDocxPara("See the annex.") + `</w:endnote></w:endnotes>`
	hdr := `<w:hdr xmlns:w="w">` + testDocxPara("DRAFT 3") + `</w:hdr>`
	chart := `<c:chartSpace xmlns:c="c" xmlns:a="a"><c:chart><c:title><a:p><a:r><a:t>Sales</a:t></a:r></a:p></c:title><c:plotArea><c:barChart><c:ser>` +
		`<c:tx><c:strRef><c:strCache><c:pt idx="0"><c:v>North</c:v></c:pt></c:strCache></c:strRef></c:tx>` +
		`<c:cat><c:strRef><c:strCache><c:pt idx="0"><c:v>May</c:v></c:pt><c:pt idx="1"><c:v>June</c:v></c:pt></c:strCache></c:strRef></c:cat>` +
		`<c:val><c:numRef><c:numCache><c:formatCode>General</c:formatCode><c:pt idx="0"><c:v>4.0999999999999996</c:v></c:pt><c:pt idx="1"><c:v>9</c:v></c:pt></c:numCache></c:numRef></c:val></c:ser></c:barChart></c:plotArea></c:chart></c:chartSpace>`
	smart := `<dgm:dataModel xmlns:dgm="d" xmlns:a="a"><dgm:pt><dgm:t><a:p><a:r><a:t>Plan</a:t></a:r></a:p></dgm:t></dgm:pt><dgm:pt><dgm:t><a:p><a:r><a:t>Build</a:t></a:r></a:p></dgm:t></dgm:pt></dgm:dataModel>`
	body := `<w:p><w:r><w:t>Rent is due</w:t></w:r><w:r><w:footnoteReference w:id="5"/></w:r><w:r><w:t> monthly</w:t></w:r><w:r><w:endnoteReference w:id="5"/></w:r></w:p>` +
		`<w:p><w:r><w:sym w:font="Wingdings" w:char="F0FE"/><w:t> paid</w:t></w:r></w:p>` +
		`<w:p><w:r><w:drawing><c:chart xmlns:c="c" r:id="r5" xmlns:r="r"/></w:drawing></w:r></w:p><w:p><w:r><w:drawing><dgm:relIds xmlns:dgm="d" xmlns:r="r" r:dm="r6"/></w:drawing></w:r></w:p>`
	data := testZip(map[string]string{"word/document.xml": `<w:document xmlns:w="w"><w:body>` + body + `</w:body></w:document>`, "word/footnotes.xml": foot, "word/endnotes.xml": end,
		"word/header1.xml": hdr, "word/header2.xml": hdr, "word/footer1.xml": strings.ReplaceAll(hdr, "DRAFT 3", "Kestrel Ltd"), "word/charts/chart1.xml": chart, "word/diagrams/data1.xml": smart,
		"word/_rels/document.xml.rels": relsHead + rel("r1", "footnotes", "footnotes.xml") + rel("r2", "endnotes", "endnotes.xml") + rel("r3", "header", "header1.xml") + rel("r4", "header", "header2.xml") +
			rel("r7", "footer", "footer1.xml") + rel("r5", "chart", "charts/chart1.xml") + rel("r6", "diagramData", "diagrams/data1.xml") + `</Relationships>`})
	wantDoc(t, "notes, headers, chart, SmartArt", "a.docx", data,
		"Rent is due[^1] monthly[^2]\n☑ paid\n\n[chart] Sales\n\tNorth\nMay\t4.1\nJune\t9\n\nPlan\nBuild\n\n[footnotes]\n[^1] Not in August.\n[^2] See the annex.\n\n[header]\nDRAFT 3\n\n[footer]\nKestrel Ltd")
	_, info, err := extractDocument("a.docx", data)
	if err != nil || info.Words != 27 {
		t.Errorf("%d words, %v", info.Words, err)
	}
}

func TestDocxRubyIsNotDoubled(t *testing.T) {
	wantDoc(t, "reading aid", "a.docx", testDocx(`<w:p><w:r><w:ruby><w:rt><w:r><w:t>とうきょう</w:t></w:r></w:rt><w:rubyBase><w:r><w:t>東京</w:t></w:r></w:rubyBase></w:ruby></w:r></w:p>`), "東京")
}

func TestODTSpacesNotesAndHeaders(t *testing.T) {
	content := `<office:document-content xmlns:office="o" xmlns:text="urn:text"><office:body><office:text><text:p>Rent<text:s text:c="3"/>700<text:note><text:note-citation>1</text:note-citation><text:note-body><text:p>Not in August.</text:p></text:note-body></text:note> EUR</text:p></office:text></office:body></office:document-content>`
	styles := `<office:document-styles xmlns:office="o" xmlns:text="t" xmlns:style="s"><office:master-styles><style:master-page><style:header><text:p>DRAFT 3</text:p></style:header><style:footer><text:p>Kestrel Ltd</text:p></style:footer></style:master-page></office:master-styles></office:document-styles>`
	wantDoc(t, "odt", "a.odt", testZip(map[string]string{"content.xml": content, "styles.xml": styles}), "Rent   700[^1] EUR\n\n[footnotes]\n[^1] Not in August.\n\n[header]\nDRAFT 3\n\n[footer]\nKestrel Ltd")
}

// oldWord builds a document of Word 6 or 95: a header of numbers, then the letters.
func oldWord(lid uint16, mac bool, text []byte) []byte {
	le := binary.LittleEndian
	b := make([]byte, 0x300)
	le.PutUint16(b, 0xA5DC)
	le.PutUint16(b[2:], 104)
	le.PutUint16(b[6:], lid)
	if mac {
		le.PutUint16(b[0x14:], 0x100)
	}
	le.PutUint32(b[0x18:], 0x300)
	le.PutUint32(b[0x1C:], uint32(0x300+len(text)))
	return append(b, text...)
}

func TestWord95(t *testing.T) {
	wantDoc(t, "western", "a.doc", mkCFB("WordDocument", oldWord(0x0409, false, []byte("Caf\xe9 \x93Kestrel\x94\rRent\r"))), "Café “Kestrel”\nRent")
	ru, _ := charmap.Windows1251.NewEncoder().String("Договор аренды склада на пять лет\r")
	wantDoc(t, "Russian", "a.doc", mkCFB("WordDocument", oldWord(0x0419, false, []byte(ru))), "Договор аренды склада на пять лет")
	wantDoc(t, "from a Mac", "a.doc", mkCFB("WordDocument", oldWord(0x0409, true, []byte("Caf\x8e\r"))), "Café")

	// Saved with "fast save": the text is in pieces, the second first.
	b := oldWord(0x0409, false, []byte("is due\rRent "))
	le := binary.LittleEndian
	le.PutUint16(b[0x0A:], 4)
	plc := le32(0, 5, 12)
	for _, off := range []uint32{0x300 + 7, 0x300} {
		plc = append(append(append(plc, 0, 0), le32(off)...), 0, 0)
	}
	clx := append(append([]byte{2}, le32(uint32(len(plc)))...), plc...)
	le.PutUint32(b[0x160:], uint32(len(b)))
	le.PutUint32(b[0x164:], uint32(len(clx)))
	wantDoc(t, "pieces", "a.doc", mkCFB("WordDocument", append(b, clx...)), "Rent is due")
	le.PutUint32(b[0x160:], 0xFFFFFFF0)
	wantNoDoc(t, "pieces outside the file", "a.doc", mkCFB("WordDocument", b), "damaged")
}

// A document can hold others, each with streams of the same names; and some programs leave the last sector short.
func TestOldOfficeStreams(t *testing.T) {
	inner := oldWord(0x0409, false, []byte("The inner one\r"))
	outer := oldWord(0x0409, false, []byte("The outer one\r"))
	data := buildCFB([]*cfbNode{{name: "ObjectPool", dir: true, kids: []*cfbNode{{name: "WordDocument", data: inner}}}, {name: "WordDocument", data: outer}})
	wantDoc(t, "a document inside", "a.doc", data, "The outer one")

	whole := mkCFB("WordDocument", append(oldWord(0x0409, false, bytes.Repeat([]byte("Rent "), 700)), "END\r"...))
	text, _, err := extractDocument("a.doc", whole[:len(whole)-300])
	if err != nil || !strings.HasPrefix(text, "Rent Rent") {
		t.Errorf("a short last sector: %.30q %v", text, err)
	}
}

// ---- Excel ----

func biff5(sheet ...[]byte) []byte {
	bof := func(kind uint16) []byte { return binary.LittleEndian.AppendUint16([]byte{0, 5}, kind) }
	globals := append(rec(0x0809, bof(5)), rec(0x0042, []byte{0xE3, 0x04})...) // 1251
	name := []byte("\xd1\xea\xeb\xe0\xe4")                                     // Склад
	at := len(globals) + 4 + 7 + len(name) + 4
	globals = append(globals, rec(0x0085, append(append(le32(uint32(at)), 0, 0, byte(len(name))), name...))...)
	globals = append(globals, rec(0x000A, nil)...)
	out := append(globals, rec(0x0809, bof(0x10))...)
	for _, s := range sheet {
		out = append(out, s...)
	}
	return append(out, rec(0x000A, nil)...)
}

func biffCell(typ, row, col uint16, d ...byte) []byte {
	le := binary.LittleEndian
	return rec(typ, append(le.AppendUint16(le.AppendUint16(le.AppendUint16(nil, row), col), 0), d...))
}

func f64(v float64) []byte { return binary.LittleEndian.AppendUint64(nil, math.Float64bits(v)) }

func TestExcel95(t *testing.T) {
	data := biff5(biffCell(0x0204, 0, 0, append([]byte{5, 0}, "\xcf\xe5\xf2\xeb\xff"...)...), biffCell(0x0203, 0, 1, f64(37)...),
		biffCell(0x0205, 1, 0, 0x07, 1), biffCell(0x0205, 1, 1, 0x2A, 1), biffCell(0x0205, 1, 2, 1, 0))
	wantDoc(t, "Excel 95", "a.xls", mkCFB("Book", data), "[sheet Склад]\nПетля\t37\n#DIV/0!\t#N/A\tTRUE")
}

// office97-locked.xls was saved by LibreOffice with the password that Excel uses when only the structure is protected,
// office97-secret.xls with a real one.
func TestExcelEncryptedWithoutAPassword(t *testing.T) {
	wantDoc(t, "no password to a person", "a.xls", office97(t, "locked.xls"), "[sheet s]\nItem\tCost\tRatio\nHinge\t37\t0.5\nCafé\t1200.25\t#DIV/0!")
	wantNoDoc(t, "a real password", "a.xls", office97(t, "secret.xls"), "password")
}

func TestCellNumbers(t *testing.T) {
	for v, want := range map[float64]string{0.1 + 0.2: "0.3", 1.1 * 1.1: "1.21", 4111111111111111: "4111111111111111", 37: "37", -0.5: "-0.5", 1e-12: "1e-12", 1e25: "1e+25", 1200.25: "1200.25", 0: "0"} {
		if got := cellNumber(v); got != want {
			t.Errorf("%v: %q, want %q", v, got, want)
		}
	}
	for in, want := range map[string]string{"0.30000000000000004": "0.3", "4111111111111111": "4111111111111111", "007": "007", "1.50": "1.5", "x": "x", "1E-3": "0.001"} {
		if got := savedNumber(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestSheetsKeepFarColumns(t *testing.T) {
	sheet := `<worksheet><sheetData><row><c r="A1"><v>1</v></c><c r="KN1"><v>300</v></c><c r="KO1" t="e"><v>#REF!</v></c></row></sheetData></worksheet>`
	wantDoc(t, "xlsx", "a.xlsx", testZip(map[string]string{"xl/workbook.xml": `<workbook/>`, "xl/worksheets/sheet1.xml": sheet}), "[sheet sheet1]\n1"+strings.Repeat("\t", 299)+"300\t#REF!")
	ods := `<office:spreadsheet><table:table table:name="S"><table:table-row><table:table-cell><text:p>1</text:p></table:table-cell><table:table-cell table:number-columns-repeated="298"/><table:table-cell><text:p>300</text:p></table:table-cell><table:table-cell table:number-columns-repeated="16000"/></table:table-row></table:table></office:spreadsheet>`
	wantDoc(t, "ods", "a.ods", testODF(ods), "[sheet S]\n1"+strings.Repeat("\t", 299)+"300")
}

func TestXlsbErrorCells(t *testing.T) {
	book := xlsbRec(156, append(append(make([]byte, 4), le32(1)...), append(xlsbWide("rId1"), xlsbWide("S")...)...))
	sheet := append(xlsbRec(0, make([]byte, 17)), xlsbRec(3, xlsbCell(0, []byte{0x17}))...)
	wantDoc(t, "an error", "a.xlsb", testZip(map[string]string{"xl/workbook.bin": string(book), "xl/worksheets/sheet1.bin": string(sheet),
		"xl/_rels/workbook.bin.rels": relsHead + rel("rId1", "worksheet", "worksheets/sheet1.bin") + `</Relationships>`}), "[sheet S]\n#REF!")
}

// ---- PowerPoint, RTF, email, zip ----

// A presentation saved many times keeps its older versions in the file.
func TestPPTReadsTheNewestVersion(t *testing.T) {
	doc := func(title string) []byte {
		return pptRec(0x0F, 0x03E8, pptRec(0x0F, 0x0FF0, pptEntry(2, title)))
	}
	var stream []byte
	edit := func(title string, last uint32) uint32 {
		at := uint32(len(stream))
		stream = append(stream, doc(title)...)
		slide := uint32(len(stream))
		stream = append(stream, pptDrawn(pptSlide)...)
		dir := uint32(len(stream))
		stream = append(stream, pptRec(0, 0x1772, le32(2<<20|1, at, slide))...)
		cur := uint32(len(stream))
		stream = append(stream, pptRec(0, 0x0FF5, le32(0, 0, last, dir, 1, 0, 0))...)
		return cur
	}
	old := edit("Old plan", 0)
	cur := edit("New plan", old)
	wantDoc(t, "two versions", "a.ppt", pptFile(stream, pptRec(0, 0x0FF6, le32(0x14, 0xE391C05F, cur, 0, 0))), "[slide 1]\nNew plan")
	wantNoDoc(t, "locked", "a.ppt", pptFile(stream, pptRec(0, 0x0FF6, le32(0x14, 0xF3D1C4DF, cur, 0, 0))), "password")
}

func TestPPTXGraphics(t *testing.T) {
	smart := `<dgm:dataModel xmlns:dgm="d" xmlns:a="a"><dgm:pt><dgm:t><a:p><a:r><a:t>Plan</a:t></a:r></a:p></dgm:t></dgm:pt></dgm:dataModel>`
	data := testZip(map[string]string{"ppt/presentation.xml": `<p:presentation xmlns:p="p" xmlns:r="r"><p:sldIdLst><p:sldId r:id="r1"/></p:sldIdLst></p:presentation>`,
		"ppt/_rels/presentation.xml.rels":   relsHead + rel("r1", "slide", "slides/slide1.xml") + `</Relationships>`,
		"ppt/slides/slide1.xml":             `<p:sld xmlns:p="p" xmlns:a="a" xmlns:r="r" xmlns:dgm="d"><p:sp><a:p><a:r><a:t>Year</a:t></a:r></a:p></p:sp><p:graphicFrame><dgm:relIds r:dm="r2"/></p:graphicFrame></p:sld>`,
		"ppt/slides/_rels/slide1.xml.rels":  relsHead + rel("r2", "diagramData", "../diagrams/data1.xml") + `</Relationships>`,
		"ppt/diagrams/data1.xml":            smart,
		"ppt/slides/_rels/unused.xml.rels":  relsHead + `</Relationships>`,
		"ppt/slideLayouts/slideLayout1.xml": `<x/>`})
	text, _, err := extractDocument("a.pptx", data)
	if err != nil || strings.Join(strings.Fields(text), " ") != "[slide 1] Year Plan" {
		t.Errorf("%q %v", text, err)
	}
}

func TestRTFStarsAndTail(t *testing.T) {
	wantDoc(t, "a star in the text", "a.rtf", []byte(`{\rtf1\ansi Total \b\*due\b0  now\par}`), "Total due now")
	wantDoc(t, "bytes after the end", "a.rtf", append([]byte(`{\rtf1\ansi Rent is due\par}`), "\x00\x00garbage"...), "Rent is due")
}

func TestMsgOldEncodings(t *testing.T) {
	eight := func(id, s string) *cfbNode { return &cfbNode{name: "__substg1.0_" + id + "001E", data: []byte(s)} }
	prop := func(tag uint32, v uint32) []byte {
		return append(append(le32(tag), 0, 0, 0, 0), append(le32(v), 0, 0, 0, 0)...)
	}
	ru, _ := charmap.Windows1251.NewEncoder().String("Договор")
	props := append(make([]byte, 32), prop(0x3FFD0003, 1251)...)
	text, _, err := extractDocument("a.msg", buildCFB([]*cfbNode{{name: "__properties_version1.0", data: props}, eight("0037", ru), eight("1000", ru+" 700")}))
	if err != nil || !strings.Contains(text, "Subject: Договор") || !strings.HasSuffix(text, "Договор 700") {
		t.Errorf("%q %v", text, err)
	}

	// The example of MS-OXRTFCP 4.1: the body is only there as compressed RTF.
	packed := append(le32(0x2D, 0x2B, 0x75465A4C, 0xA7C7C5F1), 0x03, 0x00, 0x0A, 0x00, 0x72, 0x63, 0x70, 0x67, 0x31, 0x32, 0x35, 0x42, 0x32, 0x0A, 0xF3, 0x20, 0x68, 0x65, 0x6C, 0x09, 0x00, 0x20, 0x62, 0x77, 0x05, 0xB0, 0x6C, 0x64, 0x7D, 0x0A, 0x80, 0x0F, 0xA0)
	if got := string(rtfUnpack(packed)); got != "{\\rtf1\\ansi\\ansicpg1252\\pard hello world}\r\n" {
		t.Errorf("unpacked %q", got)
	}
	text, _, err = extractDocument("a.msg", buildCFB([]*cfbNode{{name: "__properties_version1.0", data: make([]byte, 32)}, msgStream("0037", "Hi"), {name: "__substg1.0_10090102", data: packed}}))
	if err != nil || !strings.HasSuffix(text, "\nhello world") {
		t.Errorf("%q %v", text, err)
	}
	for i := range packed { // never past the end
		rtfUnpack(packed[:i])
	}
}

func TestZipNamesLockedFiles(t *testing.T) {
	data := testZip(map[string]string{"plan.txt": "Rent is due"})
	for _, sig := range []string{"PK\x03\x04", "PK\x01\x02"} { // set the bit for "encrypted" in both heads
		at := bytes.Index(data, []byte(sig)) + map[string]int{"PK\x03\x04": 6, "PK\x01\x02": 8}[sig]
		data[at] |= 1
	}
	text, _, err := extractDocument("a.zip", data)
	if err != nil || !strings.Contains(text, "plan.txt") || !strings.Contains(text, "(password protected)") || strings.Contains(text, "Rent") {
		t.Errorf("%q %v", text, err)
	}
}

// ---- Keynote ----

// The parts of a Keynote file are in no order. The show says which slide comes when, and which are skipped.
func TestKeynoteOrder(t *testing.T) {
	ref := func(num int, id uint64) []byte { return pbBytes(num, pbInt(1, id)) }
	slide := func(id uint64, title string) string {
		return iwaPart(iwaObject(id, keySlide, nil), iwaObject(id+1, iwaStorage, iwaStorageMsg(3, title)))
	}
	tree := append(append(ref(2, 51), ref(2, 52)...), ref(2, 53)...)
	files := map[string]string{
		"Index/Slide-1.iwa": slide(10, "Last"), "Index/Slide-2.iwa": slide(20, "First"), "Index/Slide-3.iwa": slide(30, "Skipped"),
		"Index/Document.iwa": iwaPart(iwaObject(2, keyShow, pbBytes(3, tree)), iwaObject(51, keySlideNode, ref(2, 20)), iwaObject(52, keySlideNode, append(ref(2, 30), pbInt(4, 1)...)), iwaObject(53, keySlideNode, ref(2, 10))),
	}
	const want = "[slide 1]\nFirst\n\n[slide 2, hidden]\nSkipped\n\n[slide 3]\nLast"
	wantDoc(t, "in the order of the show", "a.key", testZip(files), want)
	// Saved as a package and then zipped by the Finder or a mail program: the parts are in a zip of their own.
	wantDoc(t, "a zipped package", "a.key", testZip(map[string]string{"Talk.key/Index.zip": string(testZip(files)), "Talk.key/Data/a.jpg": "x"}), want)
}

// ---- hostile files ----

// zipListedOften is a zip with one packed file that its list of files names n times.
func zipListedOften(name string, body []byte, n int) []byte {
	z := testZip(map[string]string{name: string(body)})
	at := bytes.Index(z, []byte("PK\x01\x02"))
	end := bytes.LastIndex(z, []byte("PK\x05\x06"))
	tail := bytes.Clone(z[end:])
	binary.LittleEndian.PutUint16(tail[8:], uint16(n))
	binary.LittleEndian.PutUint16(tail[10:], uint16(n))
	binary.LittleEndian.PutUint32(tail[12:], uint32(n*(end-at)))
	return append(append(bytes.Clone(z[:at]), bytes.Repeat(z[at:end], n)...), tail...)
}

func TestReadersOfRealFilesStaySmall(t *testing.T) {
	limit := 10 * time.Second
	if raceEnabled {
		limit = time.Minute // the race detector makes these readers about seven times slower
	}
	quick := func(what string, f func()) {
		t.Helper()
		var mb int
		d := workTime(t, func() { mb = allocMB(f) }) // the readers' own work, however busy the machine is
		if mb > 900 {
			t.Errorf("%s: %d MB", what, mb)
		}
		if d > limit {
			t.Errorf("%s took %s", what, d)
		}
	}
	note := `<w:footnotes xmlns:w="w"><w:footnote w:id="5">` + testDocxPara(strings.Repeat("word ", 60000)) + `</w:footnote></w:footnotes>`
	lists := `<w:numbering xmlns:w="w"><w:abstractNum w:abstractNumId="1"><w:lvl w:ilvl="0"><w:numFmt w:val="lowerLetter"/><w:lvlText w:val="` + strings.Repeat("%1", 5000) + `"/></w:lvl></w:abstractNum><w:num w:numId="1"><w:abstractNumId w:val="1"/></w:num></w:numbering>`
	loop := `<w:styles xmlns:w="w"><w:style w:styleId="A"><w:basedOn w:val="B"/></w:style><w:style w:styleId="B"><w:basedOn w:val="A"/></w:style></w:styles>`
	para := `<w:p><w:pPr><w:numPr><w:ilvl w:val="0"/><w:numId w:val="1"/></w:numPr></w:pPr></w:p><w:p><w:pPr><w:pStyle w:val="A"/></w:pPr><w:r><w:footnoteReference w:id="5"/></w:r></w:p><w:p><w:r><w:drawing><c:chart xmlns:c="c" r:id="r5" xmlns:r="r"/></w:drawing></w:r></w:p>`
	chart := `<c:chartSpace xmlns:c="c"><c:chart>` + strings.Repeat(`<c:ser><c:val><c:numCache><c:pt idx="399"><c:v>1</c:v></c:pt><c:pt idx="2000000000"><c:v>1</c:v></c:pt></c:numCache></c:val></c:ser>`, 3000) + `</c:chart></c:chartSpace>`
	data := testZip(map[string]string{"word/document.xml": `<w:document xmlns:w="w"><w:body>` + strings.Repeat(para, 20000) + `</w:body></w:document>`, "word/numbering.xml": lists, "word/styles.xml": loop, "word/footnotes.xml": note, "word/charts/chart1.xml": chart,
		"word/_rels/document.xml.rels": relsHead + rel("r1", "footnotes", "footnotes.xml") + rel("r2", "numbering", "numbering.xml") + rel("r3", "styles", "styles.xml") + rel("r5", "chart", "charts/chart1.xml") + `</Relationships>`})
	quick("docx", func() {
		if text, _, err := extractDocument("a.docx", data); err != nil || len(text) > maxDocText+100 {
			t.Errorf("%d %v", len(text), err)
		}
	})
	cell := `<Row><Cell Index="2000000000"><Data>x</Data></Cell><Cell Index="16000"><Data>y</Data></Cell></Row>`
	quick("Excel 2003", func() {
		_, _, _ = extractDocument("a.xls", []byte(`<Workbook xmlns="urn:schemas-microsoft-com:office:spreadsheet"><Worksheet><Table>`+strings.Repeat(cell, 100000)))
	})
	quick("Excel 95", func() {
		_, _, _ = extractDocument("a.xls", mkCFB("Book", biff5(bytes.Repeat(biffCell(0x0205, 65535, 255, 7, 1), 500000))))
	})
	quick("packed RTF", func() {
		b := append(le32(0, 0xFFFFFFFF, 0x75465A4C, 0), bytes.Repeat([]byte{0xFF, 0, 0x0F, 0, 0x0F, 0, 0x0F, 0, 0x0F, 0, 0x0F, 0, 0x0F, 0, 0x0F, 0, 0x0F}, 1<<20)...)
		if n := len(rtfUnpack(b)); n > msgMaxBody+200 {
			t.Errorf("%d bytes", n)
		}
	})
	// Found by the review: small files that name one large thing many times, or send a reader over the rest of the file
	// again and again. Each took from ten seconds to hours.
	quick("RTF, closing braces", func() {
		_, _, _ = extractDocument("a.rtf", []byte(`{\rtf1 hello}`+strings.Repeat("}", 8<<20)+`\par`))
	})
	quick("Keynote, one Index.zip many times", func() {
		_, _, _ = extractDocument("a.key", zipListedOften("Index.zip", bytes.Repeat([]byte{0}, 25<<20), 2000))
	})
	quick("docx, charts that are not there", func() {
		_, _, _ = extractDocument("a.docx", testZip(map[string]string{"word/document.xml": `<w:document xmlns:w="w" xmlns:r="r"><w:body>` + strings.Repeat(`<c:chart id="q"/>`, 400000) + `</w:body></w:document>`,
			"word/_rels/document.xml.rels": relsHead + strings.Repeat(rel("r", "chart", "x"), 20000) + `</Relationships>`}))
	})
	quick("odt, spaces", func() {
		text, _, err := extractDocument("a.odt", testZip(map[string]string{"content.xml": `<office:document-content xmlns:office="o" xmlns:text="urn:text"><office:text><text:p>x` + strings.Repeat(`<text:s text:c="100"/>`, 2<<20) + `</text:p></office:text></office:document-content>`}))
		if err != nil || !strings.HasPrefix(text, "x") {
			t.Errorf("%.20q %v", text, err)
		}
	})
	same := func(n int, kid func(i int) *cfbNode) []byte {
		var kids []*cfbNode
		for i := range n {
			kids = append(kids, kid(i))
		}
		return buildCFB(kids)
	}
	quick("msg, many properties", func() {
		props := make([]byte, 5000)
		_, _, _ = extractDocument("a.msg", same(3000, func(int) *cfbNode { return &cfbNode{name: "__properties_version1.0", data: props} }))
	})
	quick("ppt, many storages", func() {
		_, _, _ = extractDocument("a.ppt", same(3000, func(int) *cfbNode {
			return &cfbNode{name: "PP97_DUALSTORAGE", dir: true, kids: []*cfbNode{{name: "x", data: []byte("x")}}}
		}))
	})
	locked := office97(t, "locked.xls")
	for i := range 300 {
		b := bytes.Clone(locked)
		for k := range 6 {
			b[(i*7919+k*104729)%len(b)] ^= byte(0x5A + i + k)
		}
		_, _, _ = extractDocument("a.xls", b)
	}
}
