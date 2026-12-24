package main

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
	"time"
)

const pptxNS = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`

func testPPTX() []byte {
	slide := func(attrs, title, body string) string {
		return `<p:sld ` + pptxNS + attrs + `><p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>` + title + `</a:t></a:r></a:p><a:p><a:r><a:t>` + body + `</a:t></a:r><a:tab/><a:r><a:t>x</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:sld>`
	}
	return testZip(map[string]string{
		// Order in presentation.xml (slide2 first) wins over the file names.
		"ppt/presentation.xml":             `<p:presentation ` + pptxNS + `><p:sldIdLst><p:sldId id="256" r:id="rId3"/><p:sldId id="257" r:id="rId2"/></p:sldIdLst></p:presentation>`,
		"ppt/_rels/presentation.xml.rels":  `<Relationships><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/><Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide2.xml"/></Relationships>`,
		"ppt/slides/slide1.xml":            slide(` show="0"`, "Costs", "Servers are cheap"),
		"ppt/slides/slide2.xml":            slide("", "Quarterly plan", "Grow revenue"),
		"ppt/slides/_rels/slide2.xml.rels": `<Relationships><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/notesSlide" Target="../notesSlides/notesSlide1.xml"/></Relationships>`,
		"ppt/notesSlides/notesSlide1.xml":  `<p:notes ` + pptxNS + `><p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>Say the number slowly</a:t></a:r></a:p></p:txBody></p:sp><p:sp><p:txBody><a:p><a:fld type="slidenum"><a:t>1</a:t></a:fld></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:notes>`,
	})
}

func TestExtractPPTX(t *testing.T) {
	text, info, err := extractDocument("plan.pptx", testPPTX())
	if err != nil || info.Kind != "pptx" || info.Pages != 2 {
		t.Fatalf("pptx: %v %+v %q", err, info, text)
	}
	want := "[slide 1]\nQuarterly plan\nGrow revenue\tx\n[notes]\nSay the number slowly\n\n[slide 2, hidden]\nCosts\nServers are cheap\tx"
	if text != want {
		t.Fatalf("pptx text:\n%q\nwant\n%q", text, want)
	}
	if info.Words != 14 { // marks are not words
		t.Fatalf("words = %d", info.Words)
	}
	if b := docBlock(info, text); !strings.Contains(b, "2 slides") {
		t.Fatalf("docBlock: %s", b)
	}
	if _, _, err := extractDocument("x.pptx", testZip(map[string]string{"a.txt": "hi"})); err == nil {
		t.Fatal("a zip without a presentation must be refused")
	}
	// No presentation list: slides in number order (slide10 after slide2).
	text, info, err = extractDocument("y.pptx", testZip(map[string]string{
		"ppt/presentation.xml":   `<p:presentation ` + pptxNS + `/>`,
		"ppt/slides/slide10.xml": `<p:sld ` + pptxNS + `><a:t>ten</a:t></p:sld>`,
		"ppt/slides/slide2.xml":  `<p:sld ` + pptxNS + `><a:t>two</a:t></p:sld>`,
	}))
	if err != nil || info.Pages != 2 || strings.Index(text, "two") > strings.Index(text, "ten") {
		t.Fatalf("fallback order: %v %q", err, text)
	}
}

func TestExtractODP(t *testing.T) {
	odp := testZip(map[string]string{"content.xml": `<office:document-content xmlns:office="o" xmlns:draw="d" xmlns:text="t" xmlns:presentation="p"><office:body><office:presentation>
		<draw:page draw:name="1"><draw:frame><draw:text-box><text:p>Welcome</text:p></draw:text-box></draw:frame><presentation:notes><draw:page-thumbnail/><draw:frame><draw:text-box><text:p>Smile</text:p></draw:text-box></draw:frame></presentation:notes></draw:page>
		<draw:page draw:name="2"><draw:frame><draw:text-box><text:p>Bye<text:tab/>now</text:p></draw:text-box></draw:frame><presentation:notes><draw:page-thumbnail/></presentation:notes></draw:page>
		</office:presentation></office:body></office:document-content>`})
	text, info, err := extractDocument("talk.odp", odp)
	if err != nil || info.Pages != 2 || text != "[slide 1]\nWelcome\n\n[notes]\nSmile\n\n[slide 2]\nBye\tnow" {
		t.Fatalf("odp: %v %+v %q", err, info, text)
	}
}

func TestExtractRTF(t *testing.T) {
	rtf := `{\rtf1\ansi\ansicpg1252\deff0{\fonttbl{\f0\fswiss Helvetica;}}{\colortbl;\red255\green0\blue0;}
{\info{\title Secret title}{\author Someone}}{\header Page header}
{\*\generator Riched20;}\pard\f0\fs24 Hello {\b bold} world.\par
Caf\'e9 costs \'80 5\tab done\par
Unicode: \u8364? and {\uc2\u20320\'c4\'e3} next\par
Emoji \u-10179?\u-8704? end\par
Braces \{ and \} and back\\slash\line
{\field{\*\fldinst HYPERLINK "http://example.local"}{\fldrslt link text}}\par
{\pict\pngblip 89504e470d0a}after picture\par
\bin3 }}}tail}`
	text, info, err := extractDocument("letter.rtf", []byte(rtf))
	if err != nil || info.Kind != "rtf" {
		t.Fatalf("rtf: %v %+v", err, info)
	}
	want := "Hello bold world.\nCafé costs € 5\tdone\nUnicode: € and 你 next\nEmoji 😀 end\nBraces { and } and back\\slash\nlink text\nafter picture\ntail"
	if text != want {
		t.Fatalf("rtf text:\n%q\nwant\n%q", text, want)
	}
	if _, _, err := extractDocument("fake.rtf", []byte("just text")); err == nil {
		t.Fatal("a file without {\\rtf must be refused")
	}
	// Deep nesting and an unterminated file: no panic, no runaway.
	deep := `{\rtf1 ` + strings.Repeat("{", 100000) + "deep" + strings.Repeat("}", 50)
	if text, _, err := extractDocument("deep.rtf", []byte(deep)); err != nil || text != "deep" {
		t.Fatalf("deep: %v %q", err, text)
	}
}

func testEPUB(extra map[string]string) []byte {
	files := map[string]string{
		"mimetype":               "application/epub+zip",
		"META-INF/container.xml": `<container><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
		"OEBPS/content.opf": `<package xmlns="http://www.idpf.org/2007/opf" xmlns:dc="http://purl.org/dc/elements/1.1/"><metadata><dc:title>The Lab Book</dc:title><dc:creator>A. Writer</dc:creator></metadata>
			<manifest><item id="cover" href="cover.xhtml" media-type="application/xhtml+xml"/><item id="c1" href="text/ch%201.xhtml" media-type="application/xhtml+xml"/><item id="c2" href="text/ch2.xhtml" media-type="application/xhtml+xml"/></manifest>
			<spine><itemref idref="cover"/><itemref idref="c2"/><itemref idref="c1"/></spine></package>`,
		"OEBPS/cover.xhtml":     `<html><head><title>Cover</title></head><body><img src="c.jpg"/></body></html>`,
		"OEBPS/text/ch 1.xhtml": `<?xml version="1.0"?><html><head><title>x</title><style>p{}</style></head><body><h1>One</h1><p>First &amp; best.</p></body></html>`,
		"OEBPS/text/ch2.xhtml":  `<html><body><h1>Two</h1><p>Second.</p><script>bad()</script></body></html>`,
	}
	for k, v := range extra {
		files[k] = v
	}
	return testZip(files)
}

func TestExtractEPUB(t *testing.T) {
	text, info, err := extractDocument("book.epub", testEPUB(nil))
	if err != nil || info.Kind != "epub" || info.Pages != 2 {
		t.Fatalf("epub: %v %+v %q", err, info, text)
	}
	want := "The Lab Book by A. Writer\n\n[chapter 1]\nTwo\n\nSecond.\n\n[chapter 2]\nOne\n\nFirst & best."
	if text != want {
		t.Fatalf("epub text:\n%q\nwant\n%q", text, want)
	}
	// Obfuscated fonts are fine; encrypted chapters are DRM.
	if _, _, err := extractDocument("f.epub", testEPUB(map[string]string{"META-INF/encryption.xml": `<encryption><EncryptedData><CipherData><CipherReference URI="OEBPS/fonts/a.otf"/></CipherData></EncryptedData></encryption>`})); err != nil {
		t.Fatalf("font obfuscation: %v", err)
	}
	if _, _, err := extractDocument("d.epub", testEPUB(map[string]string{"META-INF/encryption.xml": `<encryption><EncryptedData><CipherData><CipherReference URI="OEBPS/text/ch2.xhtml"/></CipherData></EncryptedData></encryption>`})); err == nil || !strings.Contains(err.Error(), "DRM") {
		t.Fatalf("drm: %v", err)
	}
	if _, _, err := extractDocument("n.epub", testZip(map[string]string{"x": "y"})); err == nil {
		t.Fatal("not an epub")
	}
}

func TestExtractZip(t *testing.T) {
	inner := testZip(map[string]string{"word/document.xml": `<w:document xmlns:w="w"><w:body><w:p><w:r><w:t>Inner doc text</w:t></w:r></w:p></w:body></w:document>`})
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, _ := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Unix(0, 0)})
		w.Write([]byte(body))
	}
	add("proj/", "")
	add("proj/README.md", "# Hello\nRead me.")
	add("proj/main.go", "package main")
	add("proj/logo.png", "\x89PNG....")
	add("proj/.git/config", "[core] secret")
	add("proj/spec.docx", string(inner))
	add("proj/nested.zip", string(testZip(map[string]string{"x.txt": "never read"})))
	add("proj/latin.txt", "caf\xe9")
	zw.Close()
	text, info, err := extractDocument("proj.zip", buf.Bytes())
	if err != nil || info.Kind != "zip" || info.Pages != 7 {
		t.Fatalf("zip: %v %+v %q", err, info, text)
	}
	for _, want := range []string{"[contents]\nproj/README.md (16 B)", "proj/logo.png", "proj/.git/config", "[file proj/README.md]\n# Hello\nRead me.", "[file proj/main.go]\npackage main", "[file proj/spec.docx]\nInner doc text", "proj/latin.txt (4 B)", "[file proj/latin.txt]\ncafé"} {
		if !strings.Contains(text, want) {
			t.Fatalf("zip text lacks %q:\n%s", want, text)
		}
	}
	for _, bad := range []string{"[core] secret", "never read", "PNG"} {
		if strings.Contains(text, bad) {
			t.Fatalf("zip text has %q:\n%s", bad, text)
		}
	}
	if _, _, err := extractDocument("x.zip", []byte("not a zip")); err == nil {
		t.Fatal("bad zip")
	}
}

// A zip bomb: a small upload that unpacks to far more than the limits. Reading it stops at the
// per-file and per-zip limits, and the header's claimed size is not trusted.
func TestExtractZipBomb(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	zeros := bytes.Repeat([]byte("a"), 1<<20)
	for i := 0; i < 30; i++ {
		w, _ := zw.Create("big" + strings.Repeat("x", i) + ".txt")
		for j := 0; j < 8; j++ { // 8 MB each, 240 MB in all
			w.Write(zeros)
		}
	}
	zw.Close()
	if buf.Len() > 2<<20 {
		t.Fatalf("bomb is %d bytes", buf.Len())
	}
	start := time.Now()
	text, info, err := extractDocument("bomb.zip", buf.Bytes())
	if err != nil || info.Pages != 30 || len(text) > maxDocText+100 {
		t.Fatalf("bomb: %v %+v len=%d", err, info, len(text))
	}
	if !strings.Contains(text, "(cut: the file is longer)") || !strings.Contains(text, "Not read: the rest (read limit reached)") {
		t.Fatalf("the first big file should be cut and the rest named as not read:\n%s", text[len(text)-300:])
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("bomb took %v", d)
	}
}

// Readers must not panic on junk in any of their parts.
func TestNewReadersJunk(t *testing.T) {
	junk := map[string][]byte{
		"a.pptx": testZip(map[string]string{"ppt/presentation.xml": "<<<", "ppt/_rels/presentation.xml.rels": "\x00\x01"}),
		"a.odp":  testZip(map[string]string{"content.xml": "<draw:page><text:p>unclosed"}),
		"a.epub": testZip(map[string]string{"META-INF/container.xml": `<container><rootfiles><rootfile full-path="../../etc/passwd"/></rootfiles></container>`}),
		"a.rtf":  []byte(`{\rtf1 \u \'zz \bin999999999999 x`),
		"a.zip":  []byte("PK\x03\x04junk"),
	}
	for name, data := range junk {
		extractDocument(name, data) // an error is fine; a panic fails the test
	}
}

func TestOdsText(t *testing.T) {
	content := `<?xml version="1.0"?><office:document-content xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" xmlns:table="urn:oasis:names:tc:opendocument:xmlns:table:1.0" xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0"><office:body><office:spreadsheet>
<table:table table:name="Budget">
<table:table-row><table:table-cell><text:p>Item</text:p></table:table-cell><table:table-cell table:number-columns-repeated="2"/><table:table-cell><text:p>Cost</text:p></table:table-cell></table:table-row>
<table:table-row table:number-rows-repeated="2"><table:table-cell><text:p>Rent</text:p></table:table-cell><table:table-cell table:number-columns-repeated="16380"/></table:table-row>
<table:table-row table:number-rows-repeated="1048570"><table:table-cell table:number-columns-repeated="1024"/></table:table-row>
</table:table>
<table:table table:name="Notes"><table:table-row><table:table-cell><text:p>first</text:p><text:p>second<text:s/>line</text:p></table:table-cell></table:table-row></table:table>
</office:spreadsheet></office:body></office:document-content>`
	text, info, err := extractDocument("budget.ods", testZip(map[string]string{"content.xml": content, "mimetype": "application/vnd.oasis.opendocument.spreadsheet"}))
	if err != nil || info.Kind != "ods" || info.Pages != 2 {
		t.Fatal(err, info)
	}
	want := "[sheet Budget]\nItem\t\t\tCost\nRent\nRent\n\n[sheet Notes]\nfirst second line"
	if text != want {
		t.Fatalf("got %q\nwant %q", text, want)
	}
	for _, n := range []string{"a.docm", "a.dotx", "a.xltx", "a.potx", "a.ppsx"} {
		if docKind(n) == "" {
			t.Fatal(n)
		}
	}
}

// A table in a Word file is read row by row, whatever paragraphs its cells hold; a table that lays out a page keeps its lines.
func TestWordTablesAreRows(t *testing.T) {
	cell := func(paras ...string) string {
		s := "<w:tc>"
		for _, p := range paras {
			s += "<w:p><w:r><w:t>" + p + "</w:t></w:r></w:p>"
		}
		return s + "</w:tc>"
	}
	read := func(body string) string {
		got, err := docxText(testZip(map[string]string{"word/document.xml": `<w:document xmlns:w="w"><w:body>` + body + `</w:body></w:document>`}))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := read("<w:p><w:r><w:t>Who to call</w:t></w:r></w:p><w:tbl><w:tr>" + cell("Subject") + cell("Person") + cell("Extension") + "</w:tr><w:tr>" + cell("IT", "help desk") + cell("") + cell("300") + "</w:tr></w:tbl><w:p><w:r><w:t>End</w:t></w:r></w:p>")
	if want := "Who to call\nSubject\tPerson\tExtension\nIT help desk\t\t300\nEnd\n"; got != want {
		t.Errorf("%q", got)
	}
	inner := "<w:tbl><w:tr>" + cell("Net") + cell("10") + "</w:tr></w:tbl>"
	got = read("<w:tbl><w:tr>" + cell("Dear all,", "thank you.") + "<w:tc>" + inner + "</w:tc></w:tr></w:tbl>")
	if want := "Dear all,\nthank you.\nNet\t10\n"; got != want {
		t.Errorf("a page laid out in a table: %q", got)
	}
	got = read("<w:tbl><w:tr>" + cell("one") + "<w:tc><w:p><w:r><w:t>cut off")
	if got != "one\tcut off\n" {
		t.Errorf("a file that ends in a table: %q", got)
	}
	deep := strings.Repeat("<w:tbl><w:tr><w:tc>", 30) + "<w:p><w:r><w:t>deep</w:t></w:r></w:p>" + strings.Repeat("</w:tc></w:tr></w:tbl>", 30) + cell("after")
	if got = read(deep); !strings.Contains(got, "deep") || !strings.Contains(got, "after") {
		t.Errorf("tables in tables: %q", got)
	}
}
