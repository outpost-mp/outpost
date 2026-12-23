package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tests for the document readers that mutation testing (testing/mutate) showed were missing. What counts here is
// text that goes missing, or moves to another cell, without a word: a model then answers from half a document.

// wantDoc reads a document and compares its whole text.
func wantDoc(t *testing.T, what, name string, data []byte, want string) {
	t.Helper()
	text, _, err := extractDocument(name, data)
	if err != nil || text != want {
		t.Errorf("%s: %v\n got %q\nwant %q", what, err, text, want)
	}
}

func wantNoDoc(t *testing.T, what, name string, data []byte, want string) {
	t.Helper()
	if text, _, err := extractDocument(name, data); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: read %q, error %v, want %q", what, text, err, want)
	}
}

// le writes numbers the way Office 97-2003 files hold them.
func le(vals ...any) []byte {
	var b []byte
	for _, v := range vals {
		switch v := v.(type) {
		case []byte:
			b = append(b, v...)
		case string:
			b = append(b, v...)
		default:
			b, _ = binary.Append(b, binary.LittleEndian, v)
		}
	}
	return b
}

// testXLS builds an Excel 97-2003 workbook: records for the shared strings, then one sheet named Data.
func testXLS(globals, sheet []byte) []byte {
	bof := rec(0x0809, le(uint16(0x0600), uint16(0x10), uint32(0)))
	name := le(uint8(4), uint8(0), "Data")
	chart := rec(0x0085, le(uint32(0), uint8(0), uint8(2), uint8(5), uint8(0), "Chart"))
	pos := len(bof) + len(globals) + len(chart) + 4 + 6 + len(name) + 4
	book := le(bof, globals, chart, rec(0x0085, le(uint32(pos), uint16(0), name)), rec(0x000A, nil), bof, sheet, rec(0x000A, nil))
	return mkCFB("Workbook", book)
}

func TestExcel97Cells(t *testing.T) {
	at := func(row, col int) []byte { return le(uint16(row), uint16(col), uint16(0)) }
	rkInt := func(v int32, percent uint32) uint32 { return uint32(v<<2) | 2 | percent }
	rkFloat := func(v float64) uint32 { return uint32(math.Float64bits(v)>>32) &^ 3 }
	text := func(row, col int, s string) []byte {
		return rec(0x0204, le(at(row, col), uint16(len(s)), uint8(0), s))
	}
	sheet := le(
		text(0, 0, "Name\tand\nnote"), text(0, 2, "after a gap"),
		rec(0x0203, le(at(1, 0), 1234567.25)), rec(0x0203, le(at(1, 1), -3.0)),
		rec(0x027E, le(at(2, 0), rkInt(-7, 0))), rec(0x027E, le(at(2, 1), rkInt(1999, 1))), rec(0x027E, le(at(2, 2), rkFloat(0.5))),
		rec(0x00BD, le(uint16(3), uint16(1), uint16(0), rkInt(10, 0), uint16(0), rkInt(11, 0), uint16(0), rkInt(12, 0), uint16(3))),
		rec(0x0205, le(at(4, 0), uint8(1), uint8(0))), rec(0x0205, le(at(4, 1), uint8(0), uint8(0))), rec(0x0205, le(at(4, 2), uint8(7), uint8(1))), // the last is an error, not a value
		rec(0x0006, le(at(5, 0), 42.5, uint16(0))),
		rec(0x0006, le(at(5, 1), uint8(0), uint8(0), uint8(0), uint8(0), uint8(0), uint8(0), uint16(0xFFFF), uint16(0))), rec(0x0207, le(uint16(5), uint8(0), "Total")),
		rec(0x0006, le(at(5, 2), uint8(1), uint8(0), uint8(1), uint8(0), uint8(0), uint8(0), uint16(0xFFFF), uint16(0))),
		text(6, 0, "old"), text(6, 0, "new"),
	)
	wantDoc(t, "every kind of cell", "a.xls", testXLS(nil, sheet), strings.Join([]string{
		"[sheet Data]", "Name and note\t\tafter a gap", "1234567.25\t-3", "-7\t19.99\t0.5", "\t10\t11\t12", "TRUE\tFALSE", "42.5\tTotal\tTRUE", "new"}, "\n"))

	wantNoDoc(t, "password", "a.xls", testXLS(rec(0x002F, make([]byte, 6)), sheet), "password protected")
	wantNoDoc(t, "Excel 5", "a.xls", mkCFB("Workbook", rec(0x0809, le(uint16(0x0500), uint16(5)))), "older than Excel 97")
	wantNoDoc(t, "Excel 5 stream", "a.xls", mkCFB("Book", nil), "older than Excel 97")
	wantNoDoc(t, "no sheets", "a.xls", mkCFB("Workbook", le(rec(0x0809, le(uint16(0x0600), uint16(5))), rec(0x000A, nil))), "no sheets")
	wantNoDoc(t, "another Office file", "a.xls", mkCFB("WordDocument", nil), "not an Excel")
}

// The shared strings of a big workbook run over several records, and one string may be split between two, with
// one half in 8-bit and the other in 16-bit characters. One wrong step shifts every string after it.
func TestExcel97SharedStrings(t *testing.T) {
	plain := func(s string) []byte { return le(uint16(len(s)), uint8(0), s) }
	const more = 0x003C
	sst := le(
		rec(0x00FC, le(uint32(8), uint32(8),
			plain("one"),
			uint16(3), uint8(0x08), uint16(2), "two", make([]byte, 8), // formatted: two runs follow
			uint16(5), uint8(0x04), uint32(6), "three", "PHONET", // with a phonetic reading
			uint16(6), uint8(0x01), u16("Łód"))), // cut here
		rec(more, le(uint8(0x01), u16("ź 4"), uint16(6), uint8(0), "fi")),
		rec(more, le(uint8(0), "ve 5", uint16(5), uint8(0x01), u16("ść"))),
		rec(more, le(uint8(0), "six")),
		rec(more, plain("seven")),
		rec(more, plain("eight")),
	)
	var cells []byte
	for i := range 8 {
		cells = append(cells, rec(0x00FD, le(uint16(i), uint16(0), uint16(0), uint32(i)))...)
	}
	cells = append(cells, rec(0x00FD, le(uint16(8), uint16(0), uint16(0), uint32(99)))...) // no such string
	wantDoc(t, "shared strings", "a.xls", testXLS(sst, cells), "[sheet Data]\none\ntwo\nthree\nŁódź 4\nfive 5\nśćsix\nseven\neight")
}

// testDOC builds a Word 97-2003 file from pieces, each stored as 8-bit or as 16-bit text.
func testDOC(flags, version uint16, pieces ...any) []byte {
	const fib = 0x400
	wd := make([]byte, fib)
	put := binary.LittleEndian
	put.PutUint16(wd, 0xA5EC)
	put.PutUint16(wd[2:], version)
	put.PutUint16(wd[0x0A:], flags|0x0200) // the piece table is in 1Table
	put.PutUint16(wd[32:], 14)
	put.PutUint16(wd[62:], 22)
	put.PutUint16(wd[152:], 93)
	ends, pcds, cp := le(uint32(0)), []byte{}, 0
	for _, p := range pieces {
		switch p := p.(type) {
		case string: // 8-bit: the offset is stored doubled, with bit 30 set
			pcds = append(pcds, le(uint16(0), uint32(len(wd)*2)|1<<30, uint16(0))...)
			wd = append(wd, p...)
			cp += len(p)
		case []byte:
			pcds = append(pcds, le(uint16(0), uint32(len(wd)), uint16(0))...)
			wd = append(wd, p...)
			cp += len(p) / 2
		}
		ends = append(ends, le(uint32(cp))...)
	}
	prc := le(uint8(1), uint16(3), "xyz") // formatting that comes before the piece table
	clx := le(prc, uint8(2), uint32(len(ends)+len(pcds)), ends, pcds)
	put.PutUint32(wd[154+33*8:], 7)
	put.PutUint32(wd[154+33*8+4:], uint32(len(clx)))
	return buildCFB([]*cfbNode{{name: "WordDocument", data: append(wd, make([]byte, 5000)...)}, {name: "1Table", data: le("padding", clx)}})
}

func TestWord97Pieces(t *testing.T) {
	doc := testDOC(0, 0xC1,
		"First \x93piece\x94.\r", u16("Второй — кусок.\r"), "Last\x0bline\x0cnew page\r",
		"See \x13 HYPERLINK \"http://example.local\" \x13 PAGE \x14 7 \x15 \x14the site\x15 now\r",
		"Ann\x0741\x07\x07Bo\x0739\x07\x07", "pic\x01\x08ture")
	wantDoc(t, "8-bit and 16-bit pieces, a field in a field, a table", "a.doc", doc, strings.Join([]string{
		"First “piece”.", "Второй — кусок.", "Last", "line", "new page", "See the site now", "Ann\t41", "Bo\t39", "picture"}, "\n"))
	wantNoDoc(t, "password", "a.doc", testDOC(0x0100, 0xC1, "x"), "password protected")
	wantNoDoc(t, "Word 95", "a.doc", testDOC(0, 104, "x"), "older than Word 97")
	wantNoDoc(t, "another Office file", "a.doc", mkCFB("Workbook", nil), "not a Word 97-2003")
}

// pptAtom and pptBox build a PowerPoint 97-2003 stream: a record, and one that holds others.
func pptAtom(inst, typ uint16, body []byte) []byte {
	return le(inst<<4, typ, uint32(len(body)), body)
}

func pptBox(inst, typ uint16, kids ...[]byte) []byte {
	return le(inst<<4|0x0F, typ, uint32(len(slices.Concat(kids...))), slices.Concat(kids...))
}

func TestPowerPoint97Text(t *testing.T) {
	wide := func(s string) []byte { return pptAtom(0, 0x0FA0, u16(s)) }
	bytes8 := func(s string) []byte { return pptAtom(0, 0x0FA8, []byte(s)) }
	next := pptAtom(0, 0x03F3, make([]byte, 20))
	master := pptBox(0, 0x03F8, wide("Click to edit Master title style"))
	deck := pptBox(0, 0x03E8, master,
		pptBox(1, 0x0FF0, next, wide("Master list")),
		pptBox(0, 0x0FF0, next, wide("Plan für 2027\rNorth\vSouth"), wide("*"), next, bytes8("Costs \x80 5"), bytes8("Costs \x80 5"), next),
		pptBox(2, 0x0FF0, next, wide("Say it slowly"), next))
	text := func(stream []byte) string {
		s, _, err := pptText(mkCFB("PowerPoint Document", stream))
		if err != nil {
			t.Error(err)
		}
		return strings.TrimSpace(s)
	}
	if got, want := text(deck), "[slide 1]\nPlan für 2027\nNorth\nSouth\n\n[slide 2]\nCosts € 5\n\n[slide 3]\n\n[notes]\nSay it slowly"; got != want {
		t.Errorf("slide list:\n got %q\nwant %q", got, want)
	}
	// Files written by other programs keep the text in each slide's drawing.
	other := le(master, pptBox(0, 0x03EE, pptBox(0, 0x040C, wide("Welcome"), wide("*"))), pptBox(0, 0x03F0, bytes8("Smile")), pptBox(0, 0x03EE, bytes8("Bye")), wide("stray"))
	if got, want := text(other), "[slide 1]\nWelcome\n\n[notes]\nSmile\n\n[slide 2]\nBye"; got != want {
		t.Errorf("text in the drawings:\n got %q\nwant %q", got, want)
	}
	wantNoDoc(t, "password", "a.ppt", buildCFB([]*cfbNode{{name: "PowerPoint Document", data: deck}, {name: "EncryptedSummary", data: []byte("x")}}), "password protected")
	wantNoDoc(t, "another Office file", "a.ppt", mkCFB("Workbook", nil), "not a PowerPoint")
}

func TestExcelSheets(t *testing.T) {
	sheet := func(rows string) string { return `<worksheet><sheetData>` + rows + `</sheetData></worksheet>` }
	wantDoc(t, "kinds of cells", "a.xlsx", testZip(map[string]string{
		"xl/workbook.xml":      `<workbook><sheets><sheet name="One"/></sheets></workbook>`,
		"xl/sharedStrings.xml": `<sst><si><t>東京</t><rPh sb="0" eb="2"><t>トウキョウ</t></rPh></si><si><t>second</t></si></sst>`,
		"xl/worksheets/sheet1.xml": sheet(
			`<row><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c><c r="C1" t="s"><v>7</v></c></row>` +
				`<row><c r="A2" t="b"><v>1</v></c><c r="B2" t="b"><v>0</v></c><c r="D2"><f>SUM(A1)</f><v>3</v></c></row>` +
				`<row><c r="A3" t="inlineStr"><is><t>in the</t></is></c><c r="B3" t="inlineStr"><is><r><t>ce</t></r><r><t>ll</t></r></is></c></row>` +
				`<row><c r="A4" t="str"><v>two` + "\n" + `lines</v></c><c r="AB4"><v>28</v></c></row>` +
				`<row><c r="A5"/></row>`),
	}), "[sheet One]\n東京\tsecond\t7\nTRUE\tFALSE\t\t3\nin the\tcell\ntwo lines"+strings.Repeat("\t", 27)+"28")

	// A workbook whose list of sheets is missing is read by its parts.
	wantDoc(t, "no list of sheets", "a.xlsx", testZip(map[string]string{
		"xl/worksheets/sheet2.xml": sheet(`<row><c><v>2</v></c></row>`),
		"xl/worksheets/sheet1.xml": sheet(`<row><c><v>1</v></c></row>`),
		"xl/worksheets/notes.txt":  "x",
		"xl/styles.xml":            sheet(`<row><c><v>9</v></c></row>`),
	}), "[sheet sheet1]\n1\n\n[sheet sheet2]\n2")
	wantDoc(t, "one part missing", "a.xlsx", testZip(map[string]string{
		"xl/workbook.xml": `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>` +
			`<sheet name="Gone" r:id="r9"/><sheet name="Here" r:id="r1"/><sheet name="Again" r:id="r1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="r1" Target="/xl/worksheets/x.xml"/><Relationship Id="r9" Target="worksheets/gone.xml"/></Relationships>`,
		"xl/worksheets/x.xml":        sheet(`<row><c><v>5</v></c></row>`),
	}), "[sheet Here]\n5")
	wantNoDoc(t, "no sheets", "a.xlsx", testZip(map[string]string{"xl/workbook.xml": "<workbook/>"}), "no sheets")
	wantNoDoc(t, "not a workbook", "a.xlsx", []byte("x"), "not a valid Excel")
}

func TestOpenDocumentSheets(t *testing.T) {
	ods := func(rows string) []byte {
		return testZip(map[string]string{"content.xml": `<d xmlns:table="urn:table" xmlns:text="urn:text"><table:table table:name="S">` + rows + `</table:table></d>`})
	}
	cell := func(attr, text string) string {
		return `<table:table-cell ` + attr + `><text:p>` + text + `</text:p></table:table-cell>`
	}
	wantDoc(t, "repeats", "a.ods", ods(
		`<table:table-row>`+cell(`table:number-columns-repeated="3"`, "x")+cell("", "y")+`</table:table-row>`+
			`<table:table-row>`+cell("", "a\nb")+`<table:covered-table-cell/>`+cell("", "c")+` stray <table:table-cell/></table:table-row>`),
		"[sheet S]\nx\tx\tx\ty\na b\t\tc")
	text, _, err := extractDocument("a.ods", ods(`<table:table-row table:number-rows-repeated="5000">`+cell(`table:number-columns-repeated="5000"`, "x")+`</table:table-row>`))
	if err != nil || strings.Count(text, "\n") != 100 || strings.Count(text, "x") != 100*100 {
		t.Errorf("a cell repeated 25 million times: %v, %d lines, %d cells", err, strings.Count(text, "\n"), strings.Count(text, "x"))
	}
	wantNoDoc(t, "no sheets", "a.ods", testZip(map[string]string{"content.xml": "<d/>"}), "no sheets")
	wantNoDoc(t, "no content", "a.ods", testZip(map[string]string{"x": ""}), "content.xml is missing")
}

func TestRTFText(t *testing.T) {
	for _, tc := range []struct{ name, rtf, want string }{
		{"table", `\trowd Ann\cell 41\cell\row Bo\cell 39\cell\row`, "Ann\t41\nBo\t39"},
		{"line ends", `a\par b\line c\sect d\page e\` + "\n" + `f`, "a\nb\nc\nd\ne\nf"},
		{"symbols", `a\emdash b\endash c \bullet  \lquote d\rquote  \ldblquote e\rdblquote  x\~y z\_w so\-ft`, "a—b–c • ‘d’ “e” x y z-w soft"},
		{"characters with and without stand-ins", `{\uc0 \u937 \u8804 }\u937 ??`, "Ω≤Ω?"},
		{"a stand-in never eats the next group", `\u937{x}`, "Ωx"},
		{"half a pair, then a letter", `\u-10179 ?\u65 ?\u-8704 ?b`, "A\uFFFDb"},
		{"unknown destination", `a{\*\new b{c}}d`, "ad"},
		{"skipped in a group only", `{\footnote\pard n}{\pict 00}{\i t}`, "nt"},
		{"data that looks like text", `a\bin4 }}\{b`, "ab"},
		{"data that claims to be endless", `a\bin99999999 b`, "a"},
		{"a tab", "a\tb", "a\tb"},
	} {
		wantDoc(t, tc.name, "a.rtf", []byte(`{\rtf1 `+tc.rtf+`}`), tc.want)
	}
	// Deeper than the reader follows: the groups are counted, so the text after them is not taken for theirs.
	deep := `{\rtf1 {\info ` + strings.Repeat("{", maxRTFDepth+10) + "hidden" + strings.Repeat("}", maxRTFDepth+10) + "}shown}"
	wantDoc(t, "deep groups", "a.rtf", []byte(deep), "shown")
}

func TestBooks(t *testing.T) {
	container := `<container><rootfiles><rootfile full-path="/b/book.opf"/></rootfiles></container>`
	page := func(s string) string { return "<html><body><p>" + s + "</p></body></html>" }
	book := func(opf string, pages map[string]string) []byte {
		files := map[string]string{"META-INF/container.xml": container, "b/book.opf": `<package>` + opf + `</package>`}
		for k, v := range pages {
			files[k] = v
		}
		return testZip(files)
	}
	wantDoc(t, "no reading order", "a.epub", book(`<metadata><title> T </title></metadata>`, map[string]string{"b/2.HTM": page("two"), "b/1.xhtml": page("one"), "b/3.html": page("three"), "b/s.css": "p{}"}),
		"T\n\n[chapter 1]\none\n\n[chapter 2]\ntwo\n\n[chapter 3]\nthree")
	wantDoc(t, "a page listed twice, one missing", "a.epub", book(`<manifest><item id="a" href="a.html"/><item id="b" href="gone.html"/></manifest><spine><itemref idref="a"/><itemref idref="b"/><itemref idref="a"/></spine>`,
		map[string]string{"b/a.html": page("text")}), "[chapter 1]\ntext")
	wantNoDoc(t, "no pages", "a.epub", book("", nil), "no chapters")
	wantNoDoc(t, "no package file", "a.epub", testZip(map[string]string{"META-INF/container.xml": container}), "b/book.opf is missing")
	wantNoDoc(t, "none named", "a.epub", testZip(map[string]string{"META-INF/container.xml": "<container/>"}), "no package file")
}

func TestPresentations(t *testing.T) {
	const relNS = `xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	slide := func(s string) string { return `<sld><p><t>` + s + `</t></p></sld>` }
	files := map[string]string{
		"ppt/presentation.xml": `<p ` + relNS + `><sldIdLst><sldId r:id="r1"/><sldId r:id="r2"/><sldId r:id="r3"/></sldIdLst></p>`,
		"ppt/_rels/presentation.xml.rels": `<Relationships><Relationship Id="r1" Target="slides/slide1.xml"/><Relationship Id="r2" Target="slides/gone.xml"/>` +
			`<Relationship Id="r3" Target="slides/slide3.xml"/></Relationships>`,
		"ppt/slides/slide1.xml": slide("one"), "ppt/slides/slide3.xml": slide("three"),
		"ppt/slides/_rels/slide1.xml.rels": `<Relationships><Relationship Type="x/image" Target="../media/a.png"/><Relationship Type="x/notesSlide" Target="../n1.xml"/></Relationships>`,
		"ppt/slides/_rels/slide3.xml.rels": `<Relationships><Relationship Type="x/notesSlide" Target="../n3.xml"/></Relationships>`,
		"ppt/n1.xml":                       `<n><p><t>Wait 10 seconds</t></p><p><t>1</t></p></n>`,
		"ppt/n3.xml":                       `<n><p><t>3</t></p></n>`, // only the slide number
		"ppt/media/a.png":                  `<n><p><t>picture</t></p></n>`,
	}
	// The slides keep their numbers when one cannot be read.
	wantDoc(t, "notes and a missing slide", "a.pptx", testZip(files), "[slide 1]\none\n[notes]\nWait 10 seconds\n\n[slide 3]\nthree")
	wantNoDoc(t, "no slides", "a.pptx", testZip(map[string]string{"ppt/presentation.xml": "<p/>"}), "no slides")
}

// An archive says what it did not read.
func TestArchiveSaysWhatIsMissing(t *testing.T) {
	files := map[string]string{}
	for i := range maxZipDocs + 2 {
		files[fmt.Sprintf("d%02d.csv", i)] = fmt.Sprintf("a,b%d\n", i)
	}
	files["bad.docx"] = "not a document"
	text, _, err := extractDocument("a.zip", testZip(files))
	if err != nil {
		t.Fatal(err)
	}
	read, over, bad := strings.Count(text, "[file d"), strings.Count(text, "(only 10 documents are read from one zip)"), strings.Count(text, "bad.docx (not a valid Word (.docx) file)")
	// The first one over the limit is named with the reason, the rest are counted.
	if read+bad != maxZipDocs || over != 1 || !strings.Contains(text, "; and 2 more documents") {
		t.Errorf("%d read, %d over the limit, %d damaged of %d:\n%s", read, over, bad, len(files), text)
	}

	many := map[string]string{}
	for i := range maxZipListed + 3 {
		many[fmt.Sprintf("p%d.png", i)] = ""
	}
	text, info, err := extractDocument("a.zip", testZip(many))
	if err != nil || info.Pages != len(many) || strings.Count(text, ".png") != maxZipListed || !strings.Contains(text, "(and 3 more files)") {
		t.Errorf("a long listing: %v %+v, %d listed", err, info, strings.Count(text, ".png"))
	}
	if strings.Contains(text, "Not read") {
		t.Error("pictures are listed, not missed")
	}
}

// eml writes an email of these parts, each "header lines|body".
func eml(kind string, parts ...string) string {
	b := "Content-Type: multipart/" + kind + "; boundary=" + kind + "\r\n\r\n"
	for _, p := range parts {
		b += "--" + kind + "\r\n" + strings.Replace(p, "|", "\r\n\r\n", 1) + "\r\n"
	}
	return b + "--" + kind + "--\r\n"
}

func TestEmailBodies(t *testing.T) {
	const plain, html = "Content-Type: text/plain|", "Content-Type: text/html|"
	const head = "From: a@example.local\r\nSubject: s\r\n"
	body := func(name, mail, want string) {
		t.Helper()
		text, _, err := extractDocument("a.eml", []byte(head+mail))
		_, got, _ := strings.Cut(text, "\n\n")
		if err != nil || got != want {
			t.Errorf("%s: %v\n got %q\nwant %q", name, err, got, want)
		}
	}
	body("both kinds", eml("alternative", plain+"Hello", html+"<p>Hello in HTML</p>"), "Hello")
	body("the HTML first", eml("alternative", html+"<p>Hello in HTML</p>", plain+"Hello"), "Hello")
	body("an empty plain part", eml("alternative", plain+" \r\n", html+"<p>The real text</p>"), "The real text")
	body("only HTML", html[:len(html)-1]+"\r\n\r\n<p>Just this</p>", "Just this")
	// A mailing list adds its footer as a second part, in plain text.
	body("an HTML message with a plain footer", eml("mixed", html+"<p>The real text</p>", plain+"To leave this list, write to us."), "The real text\n\nTo leave this list, write to us.")
	body("text around a picture", eml("mixed", plain+"Before", "Content-Type: image/png|x", plain+"After"), "Before\n\nAfter")
	body("both kinds, then a footer", eml("mixed", eml("alternative", plain+"Hello", html+"<p>Hello in HTML</p>"), plain+"Footer"), "Hello\n\nFooter")

	text, _, err := extractDocument("a.eml", []byte(head+eml("mixed", plain+"Hi",
		"Content-Type: application/pdf; name=\"=?UTF-8?Q?R=C3=A9sum=C3=A9.pdf?=\"|x",
		"Content-Type: text/plain\r\nContent-Disposition: attachment; filename=notes.txt|secret notes",
		"Content-Type: text/plain; name=log.txt|log lines",
		"Content-Type: application/x-thing|x",
		"Content-Type: message/rfc822|From: b@example.local\r\nSubject: inner\r\n\r\nForwarded text")))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"(not read): Résumé.pdf, notes.txt, log.txt, unnamed application/x-thing", "[forwarded message]", "Subject: inner", "Forwarded text"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	if strings.Contains(text, "secret notes") || strings.Contains(text, "log lines") {
		t.Errorf("an attachment listed as not read was read:\n%s", text)
	}
}

func TestOutlookFallbacks(t *testing.T) {
	att := func(n int, kids ...*cfbNode) *cfbNode {
		return &cfbNode{name: fmt.Sprintf("__attach_version1.0_#%08d", n), dir: true, kids: append(kids, &cfbNode{name: "__properties_version1.0", data: make([]byte, 8)})}
	}
	narrow := func(id, s string) *cfbNode { return &cfbNode{name: "__substg1.0_" + id + "001E", data: []byte(s)} }
	when := func(id uint32, ts time.Time) []byte {
		return le(id<<16|0x0040, uint32(0), uint64(ts.Unix()+11644473600)*10_000_000)
	}
	text, _, err := extractDocument("a.msg", buildCFB([]*cfbNode{
		{name: "__properties_version1.0", data: le(make([]byte, 32), le(uint32(0x0E06<<16|0x0003), uint32(0), uint64(9)), le(uint32(0x0039<<16|0x0040), uint32(0), uint64(0)), when(0x0E06, time.Date(2026, 3, 4, 5, 6, 0, 0, time.UTC)))},
		narrow("0037", "Caf\xe9\x00"), narrow("0C1A", "Ann"), narrow("0C1F", "ann@example.local"),
		{name: "__substg1.0_10090102", data: []byte("compressed")},
		att(0, msgStream("3704", "SHORT~1.DOC")), att(1, msgStream("3001", "Picture")), att(2),
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"From: Ann <ann@example.local>", "Subject: Café\n", "Date: 2026-03-04 05:06 UTC", "SHORT~1.DOC, Picture, unnamed attachment", "stored only as compressed RTF"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
}

// "From " starts a message only after an empty line: inside a paragraph it is text.
func TestMailboxSplitsOnlyBetweenMessages(t *testing.T) {
	for _, nl := range []string{"\n", "\r\n"} {
		box := strings.ReplaceAll("From a Mon\nSubject: one\n\nWhat we heard\nFrom the shop: closed.\n\nFrom b Mon\nSubject: two\n\nBye\n", "\n", nl)
		text, info, err := extractDocument("a.mbox", []byte(box))
		if err != nil || info.Pages != 2 || !strings.Contains(text, "What we heard\nFrom the shop: closed.") || !strings.Contains(text, "[message 2]\nSubject: two\n\nBye") {
			t.Errorf("%q: %v %+v\n%s", nl, err, info, text)
		}
	}
}

func TestPDFPages(t *testing.T) {
	pages := make([]string, maxDocPages+2)
	for i := range pages {
		pages[i] = "x"
	}
	text, info, err := extractDocument("a.pdf", testPDF(pages...))
	if err != nil || info.Pages != len(pages) || strings.Count(text, "[page ") != maxDocPages || !strings.Contains(text, "(only the first 500 of 502 pages were read)") {
		t.Errorf("a long PDF: %v %+v, %d pages read", err, info, strings.Count(text, "[page "))
	}
}
