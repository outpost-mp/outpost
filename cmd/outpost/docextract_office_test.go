package main

import (
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"
)

const testHelvetica = "/Font << /F1 << /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >> >>"

func testDocx(body string) []byte {
	return testZip(map[string]string{"word/document.xml": `<w:document xmlns:w="w" xmlns:mc="mc"><w:body>` + body + `</w:body></w:document>`})
}

func testDocxPara(s string) string { return `<w:p><w:r><w:t>` + s + `</w:t></w:r></w:p>` }

func testODF(body string) []byte {
	return testZip(map[string]string{"content.xml": `<office:document-content xmlns:office="o" xmlns:text="t" xmlns:table="table" xmlns:dc="dc" xmlns:draw="d"><office:body>` + body + `</office:body></office:document-content>`})
}

func TestOfficeXMLReadsOnlyTheTextThatCounts(t *testing.T) {
	box := `<w:txbxContent>` + testDocxPara("Boxed 500 EUR") + `</w:txbxContent>`
	wantDoc(t, "a text box is read once", "a.docx",
		testDocx(`<w:p><w:r><mc:AlternateContent><mc:Choice>`+box+`</mc:Choice><mc:Fallback>`+box+`</mc:Fallback></mc:AlternateContent></w:r></w:p>`), "Boxed 500 EUR")
	stop := func(n string) string {
		return `<w:tc><w:p><w:pPr><w:tabs><w:tab w:val="decimal" w:pos="720"/></w:tabs></w:pPr><w:r><w:t>` + n + `</w:t></w:r></w:p></w:tc>`
	}
	wantDoc(t, "tab stops are not tabs", "a.docx",
		testDocx(`<w:tbl><w:tr><w:tc>`+testDocxPara("Rent")+`</w:tc>`+stop("1200")+`</w:tr><w:tr><w:tc>`+testDocxPara("Power")+`</w:tc>`+stop("150")+`</w:tr></w:tbl>`), "Rent\t1200\nPower\t150")
	wantDoc(t, "real tabs, hyphens and breaks", "a.docx",
		testDocx(`<w:p><w:r><w:t>Call</w:t><w:tab/><w:t>555</w:t><w:noBreakHyphen/><w:t>0142</w:t><w:cr/><w:t>10</w:t><w:noBreakHyphen/><w:t>20 mg</w:t></w:r></w:p>`), "Call\t555-0142\n10-20 mg")
	wantDoc(t, "a moved paragraph is read once", "a.docx",
		testDocx(`<w:p><w:moveFrom><w:r><w:t>moved</w:t></w:r></w:moveFrom></w:p>`+testDocxPara("between")+`<w:p><w:moveTo><w:r><w:t>moved</w:t></w:r></w:moveTo></w:p>`), "between\nmoved")

	wantDoc(t, "odt line break", "a.odt", testODF(`<office:text><text:p>12 Main Street<text:line-break/>Springfield</text:p></office:text>`), "12 Main Street\nSpringfield")
	wantDoc(t, "odt deleted text", "a.odt", testODF(`<office:text><text:tracked-changes><text:changed-region><text:deletion><text:p>The price is 900 EUR</text:p></text:deletion></text:changed-region></text:tracked-changes><text:p>The price is 700 EUR</text:p></office:text>`), "The price is 700 EUR")
	comment := `<office:annotation><dc:creator>Bob</dc:creator><dc:date>2026</dc:date><text:p>was 1100 last year</text:p></office:annotation>`
	wantDoc(t, "odt comment", "a.odt", testODF(`<office:text><text:p>Pay `+comment+`700</text:p></office:text>`), "Pay 700")
	wantDoc(t, "odp comment", "a.odp", testODF(`<office:presentation><draw:page>`+comment+`<text:p>Plan</text:p></draw:page></office:presentation>`), "[slide 1]\nPlan")
	wantDoc(t, "ods comment", "a.ods", testODF(`<office:spreadsheet><table:table table:name="S"><table:table-row><table:table-cell><text:p>Rent</text:p></table:table-cell><table:table-cell>`+comment+`<text:p>1200</text:p></table:table-cell></table:table-row></table:table></office:spreadsheet>`), "[sheet S]\nRent\t1200")
}

// Both versions of an edited Word file are read alike, whichever way the program that saved it wrote a hyphen.
func TestDocLostKnowsNonBreakingHyphens(t *testing.T) {
	a, _ := readDocContent("a.docx", testDocx(`<w:p><w:r><w:t>Call 555</w:t><w:noBreakHyphen/><w:t>0142</w:t></w:r></w:p>`))
	b, _ := readDocContent("a.docx", testDocx(testDocxPara("Call 555-0142")))
	if len(a.lines) != 1 || a.lines[0].text != b.lines[0].text {
		t.Fatalf("%+v and %+v", a.lines, b.lines)
	}
}

// office97-cells.doc was written by LibreOffice: a table with an empty first, middle and last cell, and a non-breaking hyphen.
func TestOldWordTableKeepsEmptyCells(t *testing.T) {
	wantDoc(t, "cells.doc", "cells.doc", office97(t, "cells.doc"),
		"12 Main Street\nSpringfield 555-0142\nName\tPhone\tOwes\nAnn\t\t42\n\t123\t7\nCy\t555\n\t\t49\nEnd")
}

func TestOldWordRowEndProperties(t *testing.T) {
	ttp := []byte{0x16, 0x24, 1, 0x17, 0x24, 1}
	for _, c := range []struct {
		what  string
		props []byte
		end   bool
		long  int64
	}{
		{"row end", ttp, true, -1},
		{"a cell", ttp[:3], false, -1},
		{"after a table definition", append([]byte{0x08, 0xD6, 4, 0, 9, 9, 9}, ttp...), true, -1},
		{"after many tab stops", append([]byte{0x15, 0xC6, 255, 1, 0, 0, 0, 0, 1, 7, 7, 7}, ttp...), true, -1},
		{"kept in the Data stream", []byte{0x46, 0x66, 5, 0, 0, 0}, false, 5},
		{"cut short", []byte{0x08, 0xD6, 255, 255, 0x17, 0x24, 1}, false, -1},
		{"cut in tab stops", []byte{0x15, 0xC6, 255, 200, 0, 0}, false, -1},
	} {
		if end, long := wordEndsRow(c.props); end != c.end || long != c.long {
			t.Errorf("%s: %v %d", c.what, end, long)
		}
	}
	for i := range 64 { // never past the end
		wordEndsRow([]byte{0x15, 0xC6, 255, 200, 0, 0, 0, 0}[:min(i, 8)])
	}
}

// ---- PowerPoint 97-2003 ----

func pptRec(verInst, typ uint16, d ...[]byte) []byte {
	b := make([]byte, 8)
	for _, x := range d {
		b = append(b, x...)
	}
	binary.LittleEndian.PutUint16(b, verInst)
	binary.LittleEndian.PutUint16(b[2:], typ)
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	return b
}

func le32(v ...uint32) (b []byte) {
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, x)
	}
	return b
}

func pptText8(s string) []byte { return pptRec(0, 0x0FA8, []byte(s)) }

// pptEntry is what the slide list has for a slide: its number and the text of its placeholders.
func pptEntry(ref uint32, texts ...string) []byte {
	b := pptRec(0, 0x03F3, le32(ref, 0, 0, 0, 0))
	for _, s := range texts {
		b = append(b, pptText8(s)...)
	}
	return b
}

func pptDrawn(typ uint16, texts ...string) []byte {
	var boxes []byte
	for _, s := range texts {
		boxes = append(boxes, pptRec(0x0F, 0xF004, pptRec(0x0F, 0xF00D, pptText8(s)))...)
	}
	return pptRec(0x0F, typ, pptRec(0x0F, 0x040C, pptRec(0x0F, 0xF002, boxes)))
}

func pptFile(stream, user []byte) []byte {
	kids := []*cfbNode{{name: "PowerPoint Document", data: stream}}
	if user != nil {
		kids = append(kids, &cfbNode{name: "Current User", data: user})
	}
	return buildCFB(kids)
}

func TestOldPowerPointReadsTextBoxes(t *testing.T) {
	list := pptRec(0x0F, 0x03E8,
		pptRec(0x0F, 0x0FF0, pptEntry(3, "Quarter results", "*"), pptEntry(2, "Outlook", "* without tax")),
		pptRec(0x2F, 0x0FF0, pptEntry(4, "Say hello")))
	want := "[slide 1]\nQuarter results\nRevenue 4.2M\n10\n10\n\n[slide 2]\nOutlook\n* without tax\nCosts 1.1M\n\n[notes]\nSay hello\nCall Ann"

	// As PowerPoint saves it: the parts are stored in any order, old versions stay, and the persist directory says which counts.
	s := append([]byte{}, list...)
	place := func(b []byte) uint32 { s = append(s, b...); return uint32(len(s) - len(b)) }
	old := place(pptDrawn(pptSlide, "Revenue 3.9M (old)"))
	oldDir := place(pptRec(0, 0x1772, le32(3|1<<20, old)))
	oldEdit := place(pptRec(0, 0x0FF5, le32(0, 0, 0, oldDir, 1, 5, 0)))
	two := place(pptDrawn(pptSlide, "Costs 1.1M"))
	one := place(pptDrawn(pptSlide, "Quarter results", "Revenue 4.2M", "10", "10"))
	notes := place(pptDrawn(pptNotes, "Call Ann"))
	dir := place(pptRec(0, 0x1772, le32(2|3<<20, two, one, notes)))
	edit := place(pptRec(0, 0x0FF5, le32(0, 0, oldEdit, dir, 1, 5, 0)))
	wantDoc(t, "with a persist directory", "a.ppt", pptFile(s, pptRec(0, 0x0FF6, le32(20, 0xE391C05F, edit))), want)

	// Without a directory the slides are taken as they are stored, and one that the list lacks is not lost.
	plain := append([]byte{}, list...)
	plain = append(plain, pptDrawn(pptSlide, "Revenue 4.2M", "10", "10")...)
	plain = append(plain, pptDrawn(pptSlide, "Costs 1.1M")...)
	plain = append(plain, pptDrawn(pptNotes, "Call Ann")...)
	wantDoc(t, "without one", "a.ppt", pptFile(plain, nil), want)
	wantDoc(t, "a slide the list lacks", "a.ppt", pptFile(append(plain, pptDrawn(pptSlide, "More")...), nil), want+"\n\n[slide 3]\nMore")
}

// A list that names one large slide thousands of times is read within the budget.
func TestOldPowerPointRepeatedSlideIsCheap(t *testing.T) {
	var refs []byte
	for range 20_000 {
		refs = append(refs, pptEntry(1)...)
	}
	s := pptRec(0x0F, 0x03E8, pptRec(0x0F, 0x0FF0, pptEntry(1, "Title"), refs))
	at := uint32(len(s))
	s = append(s, pptRec(0x0F, pptSlide, pptText8(strings.Repeat(" ", 1<<20)), pptText8("one"))...)
	dir := uint32(len(s))
	s = append(s, pptRec(0, 0x1772, le32(1|1<<20, at))...)
	edit := uint32(len(s))
	s = append(s, pptRec(0, 0x0FF5, le32(0, 0, edit, dir, 1, 5, 0))...) // names itself as the save before it
	d := pptFile(s, pptRec(0, 0x0FF6, le32(20, 0xE391C05F, edit)))
	var text string
	if mb := allocMB(func() { text, _, _ = extractDocument("a.ppt", d) }); mb > 400 {
		t.Errorf("%d MB allocated", mb)
	}
	if n := strings.Count(text, "one"); n < 1 || n > 10 {
		t.Errorf("read %d times", n)
	}
}

// ---- PDF ----

func TestPDFTextAfterAnInlineImage(t *testing.T) {
	page := func(images ...string) []byte {
		c := "BT /F1 12 Tf 72 700 Td (before \\(BI ID\\)) Tj ET "
		for _, s := range images {
			c += "q 8 0 0 8 72 600 cm BI /W 8 /H 3 /BPC 1 /IM true ID " + s + "\nQ "
		}
		return pdfWith(c+"BT /F1 12 Tf 72 500 Td (after one) Tj 0 -14 Td (after two) Tj ET", testHelvetica)
	}
	const want = "[page 1]\nbefore (BI ID)\nafter one\nafter two"
	for _, bin := range []string{"\x01\x02\x03 EI", "\x10(\x80\x81\nEI", "\x10)\x80 EI", "\x10<\x80\x81 EI", "a>b EI", "\x01{\x02 EI", "( EI \x80\x01 EI", "<~87cURD]i~>EI", " EI"} {
		text, _, err := pdfText(page(bin))
		if text = strings.TrimSpace(text); err != nil || text != want {
			t.Errorf("%q: %q %v", bin, text, err)
		}
		text, _, err = pdfText(page(bin, "(( EI", bin))
		if text = strings.TrimSpace(text); err != nil || text != want {
			t.Errorf("%q three times: %q %v", bin, text, err)
		}
	}
}

func TestCutInlineImages(t *testing.T) {
	for in, want := range map[string]string{
		"q (BI ID x EI ) Tj":     "q (BI ID x EI ) Tj",
		"% BI ID\nq":             "% BI ID\nq",
		"/BI gs /ID gs":          "/BI gs /ID gs",
		"BI /W 1 ID never ended": "BI /W 1 ID never ended",
		"q BI /W 1 ID ( EI Q":    "q   Q",
		// No white space before the EI: the next image's EI is not the end of this one.
		"BI /W 8 /H 3 /BPC 1 /IM true ID \x01\x02\xffEI Q BT (total 900 EUR) Tj ET BI /W 8 /H 3 /BPC 1 /IM true ID \x01\x02\x00EI Q": "  Q BT (total 900 EUR) Tj ET   Q",
		"BI /F /RL ID \x01\x02\xffEI Q BT (total 900 EUR) Tj ET BI /F /RL ID \x01\x02\x00EI Q":                                       "  Q BT (total 900 EUR) Tj ET   Q",
		"BI /F /RL ID xEI Q (one) Tj BI /F /RL ID yEI Q (two) Tj BI /F /RL ID z EI Q":                                                "  Q (one) Tj   Q (two) Tj   Q",
		// The settings say how long the bytes are, so an EI among them does not end the image.
		"BI/W 2/H 2/BPC 8/CS/RGB ID a EI Q (b) TEI Q":                      "  Q",
		"BI /W 10 /H 1 /BPC 8 /CS [/I /RGB 1 <00>] ID\r\na EI Q (b)\nEI Q": "  Q",
		"BI /F /Fl /L 9 ID a EI Q (b EI Q":                                 "  Q",
		"BI /W 9 /H 9 /BPC 8 /CS /G ID short EI Q":                         "  Q", // wrong settings: by the look of it
		"BI /W 1 ID ( EI": " ",
		"BI ID":           "BI ID",
		"(BI ID \\":       "(BI ID \\",
		"<BI ID":          "<BI ID",
	} {
		if got, _ := cutInlineImages([]byte(in)); string(got) != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func FuzzCutInlineImages(f *testing.F) {
	f.Add([]byte("q BI /W 8 ID \x10(\x80\x81 EI Q BT (a) Tj ET"))
	f.Add([]byte("BI /W 1 ID ~>EI Q BI ID x EI"))
	f.Fuzz(func(t *testing.T, s []byte) {
		if out, found := cutInlineImages(s); len(out) > len(s) || !found && string(out) != string(s) {
			t.Fatalf("%q became %q (%v)", s, out, found)
		}
	})
}

// A PDF's index is at its end: the child has to take every size that a caller accepts (Artifacts 50 MB, a .gz 64 MB).
func TestLargePDFIsReadWhole(t *testing.T) {
	if testing.Short() {
		t.Skip("writes tens of megabytes")
	}
	const page = "BT /F1 12 Tf 72 700 Td (one two three four) Tj ET"
	text, _, err := extractDocumentMax("big.pdf", pdfWith(page, testHelvetica, pdfStream("", strings.Repeat("x", 45<<20))), maxResourceBytes, maxDocText)
	if err != nil || !strings.Contains(text, "one two three four") {
		t.Errorf("45 MB: %q %v", text, err)
	}
	text, _, err = extractDocument("big.pdf.gz", gz(pdfWith(page, testHelvetica, pdfStream("", strings.Repeat("x", 60<<20))), "big.pdf"))
	if err != nil || !strings.Contains(text, "one two three four") {
		t.Errorf("60 MB in a .gz: %q %v", text, err)
	}
	if _, _, err := pdfTextSafe(make([]byte, pdfMaxBytes+1)); err == nil || !strings.Contains(err.Error(), "larger than 64 MB") {
		t.Errorf("too large: %v", err)
	}
}

// ---- what was left out is said ----

func TestTextThatStopsEarlySaysSo(t *testing.T) {
	empties := strings.Repeat(",", 40) + "\n"
	text, info, err := extractDocument("a.csv", []byte(strings.Repeat("a,b"+empties, 20000)+"LAST,1\n"))
	if err != nil || info.Cut || !strings.HasSuffix(text, "LAST\t1") {
		t.Errorf("empty columns took the place of rows: cut=%v %v %q", info.Cut, err, text[max(0, len(text)-40):])
	}
	// Rows that are all empty still count, and are not in the text: its length says nothing.
	text, info, err = extractDocument("a.csv", []byte("a,b\n"+strings.Repeat(",,\n", maxDocText+10)+"LAST,1\n"))
	if err != nil || !info.Cut || !strings.HasSuffix(text, docStopped) {
		t.Errorf("csv: cut=%v %v, %d characters", info.Cut, err, len(text))
	}
	row := `<w:tr><w:tc>` + testDocxPara("abcdefgh") + `</w:tc>` + strings.Repeat(`<w:tc><w:p/></w:tc>`, 20) + `</w:tr>`
	d := testDocx(`<w:tbl>` + strings.Repeat(row, maxDocText/20) + `</w:tbl>` + testDocxPara("LAST"))
	text, info, err = extractDocument("a.docx", d)
	if err != nil || !info.Cut || strings.Count(text, "…(cut") != 1 {
		t.Errorf("docx: cut=%v %v, %d characters", info.Cut, err, len(text))
	}
	if c, _ := readDocContent("a.csv", []byte("a,b\n"+strings.Repeat(",,\n", maxDocText+10))); !c.short {
		t.Error("a file read in part is compared")
	}
	rtf := `{\rtf1\ansi ` + strings.Repeat(`abc`+strings.Repeat(`\cell`, 10)+`\row`+"\n", maxDocText/12)
	if _, info, err = extractDocument("a.rtf", []byte(rtf+`LAST}`)); err != nil || !info.Cut {
		t.Errorf("rtf: cut=%v %v", info.Cut, err)
	}
	if text, info, err = extractDocument("a.csv", []byte(strings.Repeat("abcdefg,b\n", maxDocText/10))); err != nil || info.Cut {
		t.Errorf("a file that just fits: cut=%v %v, %d characters", info.Cut, err, len(text))
	}
}

func TestArchiveNamesWhatWasNotRead(t *testing.T) {
	many := map[string]string{}
	for i := range 230 {
		many[fmt.Sprintf("n%03d.txt", i)] = "hello"
	}
	text, _, err := extractDocument("a.zip", testZip(many))
	if err != nil || strings.Count(text, "[file ") != maxZipTextFiles || !strings.Contains(text, "Not read: 30 more text files (only 200 are read from one zip)") {
		t.Errorf("%v %q", err, text[max(0, len(text)-100):])
	}
	var files []tarFile
	for i := range 8 {
		n := fmt.Sprintf("r%d.docx", i)
		files = append(files, tarFile{name: "docs/._" + n, body: []byte("\x00\x05\x16\x07\x00\x02")}, tarFile{name: "docs/" + n, body: testDocx(testDocxPara("report " + n))})
	}
	text, _, err = extractDocument("a.tar", testTar(files))
	if err != nil || strings.Count(text, "\nreport ") != 8 || strings.Contains(text, "Not read") {
		t.Errorf("%v %q", err, text)
	}
}

func TestRTFTableInATable(t *testing.T) {
	wantDoc(t, "nested table", "a.rtf",
		[]byte(`{\rtf1\ansi A\nestcell B\nestcell{\*\nesttableprops\trowd\nestrow}{\nonesttables\par}C\nestcell D\nestcell{\*\nesttableprops\nestrow}{\nonesttables\par}out\cell\row}`), "A\tB\nC\tD\nout")
}

// ---- email ----

func TestEmailAttachmentsBesideThePlainText(t *testing.T) {
	const head = "From: a@example.local\r\nSubject: Offer\r\nMIME-Version: 1.0\r\n"
	const plain, page = "Content-Type: text/plain|See the offer.", "Content-Type: text/html|<p>See the offer.</p>"
	pdf := "Content-Type: application/pdf; name=offer.pdf\r\nContent-Disposition: attachment; filename=offer.pdf|xx"
	inner := "Content-Type: message/rfc822|Subject: Earlier\r\n\r\nThe old offer"
	wantDoc(t, "Apple Mail", "a.eml", []byte(head+eml("alternative", plain, eml("mixed", page, pdf, inner))),
		"From: a@example.local\nSubject: Offer\nAttachments (not read): offer.pdf\n\nSee the offer.\n\n[forwarded message]\nSubject: Earlier\n\nThe old offer")
	// What comes after the alternative is read again.
	wantDoc(t, "a footer", "a.eml", []byte(head+eml("mixed", eml("alternative", plain, page), "Content-Type: text/html|<p>Footer</p>", pdf)),
		"From: a@example.local\nSubject: Offer\nAttachments (not read): offer.pdf\n\nSee the offer.\n\nFooter")
}

func TestEmailInvitationKeepsItsMessage(t *testing.T) {
	text, _, err := extractDocument("a.eml", []byte("Subject: Meeting\r\n"+eml("alternative", "Content-Type: text/html|<p>Bring the contract.</p>", "Content-Type: text/calendar; method=REQUEST|BEGIN:VCALENDAR\r\nEND:VCALENDAR")))
	if err != nil || !strings.Contains(text, "Bring the contract.") || !strings.Contains(text, "BEGIN:VCALENDAR") {
		t.Errorf("%v %q", err, text)
	}
}

func TestEmailWithSloppyHeaders(t *testing.T) {
	wantDoc(t, "a name without quotes", "a.eml", []byte("Subject: Report\r\nContent-Type: text/html; charset=iso-8859-1; name=my page.html\r\n\r\n<p>Hello <b>Ren\xe9e</b></p>"),
		"Subject: Report\n\nHello Renée")
	wantDoc(t, "in a message of several parts", "a.eml", []byte("Subject: Report\r\nContent-Type: multipart/mixed; name=my mail; boundary=\"b\"\r\n\r\n--b\r\n\r\nHi\r\n--b\r\n"+
		"Content-Type: application/pdf; name=my report.pdf\r\nContent-Disposition: attachment; filename=my report.pdf\r\n\r\nxx\r\n--b--\r\n"),
		"Subject: Report\nAttachments (not read): my report.pdf\n\nHi")
	if text, _, err := extractDocument("a.eml", []byte("Subject: x\r\nContent-Type: multipart/mixed; name=no boundary\r\n\r\nThe text")); err != nil || !strings.Contains(text, "The text") {
		t.Errorf("no boundary: %v %q", err, text)
	}
}

// Many saves that name one large list without a place in it, and a long content type with many bad parameters, took time
// that grew with the square of the file.
func TestHostileDocumentsAreReadInLinearTime(t *testing.T) {
	s := pptRec(0x0F, 0x03E8, pptRec(0x0F, 0x0FF0, pptEntry(1, "Title")))
	s = append(s, pptRec(0x0F, pptSlide, pptText8("one"))...)
	dir, last := uint32(len(s)), uint32(0)
	s = append(s, pptRec(0, 0x1772, make([]byte, 2<<20))...)
	for len(s) < 4<<20 {
		edit := uint32(len(s))
		s = append(s, pptRec(0, 0x0FF5, le32(0, 0, last, dir, 1, 5, 0))...)
		last = edit
	}
	ppt := pptFile(s, pptRec(0, 0x0FF6, le32(20, 0xE391C05F, last)))
	eml := []byte("From: ann@example.local\r\nContent-Type: a/" + strings.Repeat("b", 400_000) + "; =x" + strings.Repeat(";a", 40_000) + "\r\n\r\nhello\r\n")
	for name, d := range map[string][]byte{"a.ppt": ppt, "a.eml": eml} {
		start := time.Now()
		_, _, err := extractDocument(name, d)
		if took := time.Since(start); took > 8*time.Second {
			t.Errorf("%s: %v (%v)", name, took, err)
		}
	}
}
