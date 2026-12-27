package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
)

// A form's answers are in its fields and not in the page's text: a filled-in form read like an empty one.
func TestPDFFormsAndNotes(t *testing.T) {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /AcroForm << /Fields [5 0 R 6 0 R 7 0 R 8 0 R 9 0 R 10 0 R 12 0 R 14 0 R] >> >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Resources << " + testHelvetica + " >> /Contents 4 0 R /Annots [5 0 R 6 0 R 7 0 R 8 0 R 9 0 R 10 0 R 11 0 R 13 0 R 14 0 R 15 0 R] >>",
		pdfStream("", "BT /F1 12 Tf 72 700 Td (Name:) Tj ET"),
		"<< /Subtype /Widget /FT /Tx /T (name) /TU (Your name) /V (Ingrid Vale) >>",
		"<< /Subtype /Widget /FT /Tx /T (empty) >>",
		"<< /Subtype /Widget /FT /Btn /T (paid) /V /Yes /AS /Yes >>",
		"<< /Subtype /Widget /FT /Btn /T (late) /V /Off /AS /Off >>",
		"<< /Subtype /Widget /FT /Ch /T (land) /V (NO) /Opt [[(NO) (Norway)] [(SE) (Sweden)]] >>",
		"<< /Subtype /Widget /FT /Tx /T (code) /Ff 8192 /V (tiger) >>", // a password
		"<< /Subtype /FreeText /Contents <FEFF00530065006500200070002E0033> >>",
		"<< /FT /Tx /T (address) /V (12 Main Street) /Kids [13 0 R] >>",
		"<< /Subtype /Widget /T (line) /Parent 12 0 R >>",
		"<< /Subtype /Widget /FT /Tx /F 2 /T (hidden) /V (secret) >>",
		"<< /Subtype /Text /Contents (a comment) >>",
	}
	const want = "[page 1]\nName:\n[filled in]\nYour name: Ingrid Vale\npaid: [x]\nland: Norway\nSee p.3\naddress.line: 12 Main Street"
	wantDoc(t, "a form", "a.pdf", tinyPDF(objs), want)
}

func TestPDFSaysWhenItCannotBeRead(t *testing.T) {
	secret, err := os.ReadFile("../../internal/pdf/testdata/secret.pdf")
	if err != nil {
		t.Fatal(err)
	}
	wantNoDoc(t, "a password", "a.pdf", secret, "password")
	open, _ := os.ReadFile("../../internal/pdf/testdata/aes-256.pdf")
	wantDoc(t, "encrypted without a password", "a.pdf", open, "[page 1]\nRent is due")

	good := testPDF("Rent is due on the first of the month")
	wantDoc(t, "without its index", "a.pdf", good[:bytes.LastIndex(good, []byte("xref\n0"))], "[page 1]\nRent is due on the first of the month")

	// A font that does not say which letters it draws.
	data := pdfWith("BT /U 12 Tf 72 700 Td <00010002000300040005> Tj 0 -14 Td <00010002000300040005> Tj 0 -14 Td <0001000200030004> Tj ET",
		"/Font << /U << /Type /Font /Subtype /Type0 /Encoding /Identity-H /BaseFont /Uni /DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /DW 500 >>] >> >>")
	if text, info, err := extractDocument("a.pdf", data); err != nil || !strings.Contains(info.Warning, "which letters") {
		t.Errorf("%q %+v %v", text, info, err)
	}
	if _, info, err := extractDocument("a.pdf", good); err != nil || info.Warning != "" {
		t.Errorf("a good one: %+v %v", info, err)
	}
}

// Letters that a program sets close together stay a word, words with a narrow gap stay apart.
func TestPDFNarrowGaps(t *testing.T) {
	for content, want := range map[string]string{
		"BT /F1 10 Tf 72 700 Td [(Rent) -200 (is) -150 (due)] TJ ET": "Rent is due",
		"BT /F1 10 Tf 72 700 Td [(Re) -60 (n) 40 (t)] TJ ET":         "Rent",
	} {
		wantDoc(t, content, "a.pdf", pdfWith(content, testHelvetica), "[page 1]\n"+want)
	}
}

func TestPDFManyPagesIsQuick(t *testing.T) {
	line := strings.Repeat("(Rent is due on the first) Tj 0 -12 Td ", 60)
	pages := make([]string, 500)
	for i := range pages {
		pages[i] = "x) Tj " + line + "(y"
	}
	data := testPDF(pages...)
	start := time.Now()
	if _, info, err := extractDocument("a.pdf", data); err != nil || info.Pages != 500 {
		t.Fatalf("%+v %v", info, err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("500 pages took %s", d)
	} else {
		t.Log(d)
	}
}
