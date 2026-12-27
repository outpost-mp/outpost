package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// pdfWith is a one-page PDF with the given content stream, resources and further objects (numbered from 5).
func pdfWith(content, resources string, more ...string) []byte {
	var b strings.Builder
	var offs []int
	obj := func(s string) {
		offs = append(offs, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offs), s)
	}
	b.WriteString("%PDF-1.4\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << " + resources + " >> /Contents 4 0 R >>")
	obj(pdfStream("", content))
	for _, o := range more {
		obj(o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, xref)
	return []byte(b.String())
}

func pdfStream(dict, s string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(s), s)
}

// Words, lines and table cells come out apart and in the order the page draws them, whichever way a program places them.
func TestPDFTextPlacement(t *testing.T) {
	const helv = "/Font << /F1 << /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >> " +
		"/R << /Type /Font /Subtype /Type1 /BaseFont /Times-Roman /Encoding /WinAnsiEncoding >> /B << /Type /Font /Subtype /Type1 /BaseFont /Helvetica-Bold /Encoding /WinAnsiEncoding >> " +
		"/C << /Type /Font /Subtype /Type1 /BaseFont /Courier /Encoding /WinAnsiEncoding >> " +
		"/W << /Type /Font /Subtype /TrueType /BaseFont /Wide /Encoding /WinAnsiEncoding /FirstChar 97 /LastChar 98 /Widths [2000 100] /FontDescriptor << /MissingWidth 3000 >> >> " +
		"/T << /Type /Font /Subtype /Type3 /FontMatrix [0.01 0 0 0.01 0 0] /FirstChar 97 /LastChar 98 /Widths [200 10] /Encoding /WinAnsiEncoding >> " +
		"/U << /Type /Font /Subtype /Type0 /Encoding /Identity-H /BaseFont /Uni /ToUnicode 5 0 R /DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /DW 500 /W [1 [2000] 2 3 100] >>] >> " +
		"/G << /Type /Font /Subtype /Type1 /BaseFont /Made /ToUnicode 8 0 R /FirstChar 1 /LastChar 1 /Widths [600] /Encoding << /Type /Encoding /Differences [0 /g0 /g1 /g2 /g3 /g4 65 /A /B] >> >> >>"
	cmap := pdfStream("", "begincmap 1 begincodespacerange <0000> <FFFF> endcodespacerange 1 beginbfrange <0001> <0004> <0061> endbfrange endcmap")
	made := pdfStream("", "/CIDInit /ProcSet findresource begin 12 dict begin begincmap 1 begincodespacerange <00> <FF> endcodespacerange "+
		"2 beginbfchar <01> <0048> <02><00660069> <07> <78> endbfchar 2 beginbfrange <03> <04> [<0074> <D83DDE00>] <05> <06> <0078> endbfrange endcmap end end")
	form := func(res, s string) string {
		return pdfStream("/Type /XObject /Subtype /Form /Matrix [1 0 0 1 0 -100] "+res, s)
	}
	for name, c := range map[string]struct{ content, want string }{
		"lines by Td":              {"BT /F1 12 Tf 72 700 Td (region) Tj 0 -14 Td (fell) Tj ET", "region\nfell"},
		"lines by TD and T*":       {"BT /F1 12 Tf 72 700 Td (a) Tj 0 -14 TD (b) Tj T* (c) Tj ET", "a\nb\nc"},
		"lines by TL and quotes":   {`BT /F1 12 Tf 14 TL 72 700 Td (a) Tj (b) ' 1 0 (c) " ET`, "a\nb\nc"},
		"lines by Tm":              {"BT /F1 12 Tf 1 0 0 1 72 700 Tm (a) Tj 1 0 0 1 72 686 Tm (b) Tj ET", "a\nb"},
		"upside down axis":         {"q 1 0 0 -1 0 792 cm BT /F1 12 Tf 1 0 0 -1 72 100 Tm (first) Tj 1 0 0 -1 72 114 Tm (second) Tj ET Q", "first\nsecond"},
		"table cells":              {"BT /F1 12 Tf 72 700 Td (Hinge) Tj 100 0 Td (37) Tj -100 -14 Td (Bolt) Tj 100 0 Td (1200) Tj ET", "Hinge\t37\nBolt\t1200"},
		"cells as own objects":     {"BT /F1 12 Tf 72 700 Td (Hinge) Tj ET BT /F1 12 Tf 172 700 Td (37) Tj ET", "Hinge\t37"},
		"word gaps in TJ":          {"BT /F1 12 Tf 72 700 Td [(Hel) 20 (lo) -300 (wor) -50 (ld)] TJ ET", "Hello world"},
		"runs that touch":          {"BT /F1 12 Tf 72 700 Td (Hel) Tj /F1 12 Tf (lo) Tj ET", "Hello"},
		"a gap and a space":        {"BT /F1 12 Tf 72 700 Td (one ) Tj 28 0 Td (two) Tj 25 0 Td ( three) Tj ET", "one two three"},
		"placed word by word":      {"BT /F1 10 Tf 72 700 Td (The) Tj 19.5 0 Td (cost) Tj 22 0 Td (fell) Tj ET", "The cost fell"},
		"split inside a word":      {"BT /F1 10 Tf 72 700 Td (illi) Tj 8.9 0 Td (cit) Tj ET", "illicit"},
		"Times is narrower":        {"BT /R 10 Tf 72 700 Td (the page) Tj 36.1 0 Td (fax) Tj ET", "the page fax"},
		"accents are as wide":      {"BT /R 10 Tf 72 700 Td (\355\355\355\355) Tj 13.6 0 Td (t) Tj ET", "íííí t"},
		"bold is wider":            {"BT /B 10 Tf 72 700 Td (building hood) Tj 66.1 0 Td (s) Tj 8.5 0 Td (up) Tj ET", "building hoods up"},
		"Courier":                  {"BT /C 10 Tf 72 700 Td (illi) Tj 24 0 Td (cit) Tj 24 0 Td (x) Tj ET", "illicit x"},
		"a raised number":          {"BT /F1 12 Tf 72 700 Td (x) Tj /F1 7 Tf 4 Ts (2) Tj 0 Ts /F1 12 Tf (+1) Tj ET", "x2+1"},
		"letter spacing":           {"BT /F1 12 Tf 6 Tc 72 700 Td (ab) Tj 25.3 0 Td (cd) Tj ET", "abcd"},
		"word spacing":             {"BT /F1 12 Tf 20 Tw 72 700 Td (a b) Tj 36.7 0 Td (c) Tj ET", "a bc"},
		"narrow type":              {"BT /F1 12 Tf 50 Tz 72 700 Td (aaaa) Tj 13.4 0 Td (b) Tj 6 0 Td (c) Tj ET", "aaaab c"},
		"the font's own widths":    {"BT /W 10 Tf 72 700 Td (a) Tj 20 0 Td (b) Tj 4 0 Td (b) Tj ET", "ab b"},
		"a drawn font":             {"BT /T 10 Tf 72 700 Td (a) Tj 20 0 Td (b) Tj 4 0 Td (b) Tj ET", "ab b"},
		"two-byte codes":           {"BT /U 10 Tf 72 700 Td <0001> Tj 20 0 Td <00020003> Tj 2 0 Td <0004> Tj 8 0 Td <0001> Tj ET", "abcd a"},
		"made-up glyph names":      {"BT /G 10 Tf 72 700 Td <010203040506074142> Tj ET", "Hfit😀xyxAB"},
		"text given beside it":     {"BT /F1 10 Tf 72 700 Td (2026) Tj /Span << /ActualText (-) >> BDC (??) Tj (?) Tj EMC (11) Tj /P << /MCID 1 >> BDC /X BMC (!) Tj EMC EMC EMC (x) Tj ET", "2026-11!x"},
		"marks inside such text":   {"BT /F1 10 Tf 72 700 Td /Span << /ActualText (-) >> BDC /X BMC (?) Tj EMC (?) Tj EMC (11) Tj ET", "-11"},
		"a turned page":            {"q 0 1 -1 0 500 0 cm BT /F1 12 Tf 72 100 Td (one) Tj 40 0 Td (two) Tj -40 -14 Td (next) Tj ET Q", "one\ttwo\nnext"},
		"a moved, enlarged part":   {"q 2 0 0 2 10 5 cm BT /F1 6 Tf 30 300 Td (a) Tj 3.4 0 Td (b) Tj 5.3 0 Td (c) Tj ET Q BT /F1 12 Tf 97 605 Td (d) Tj ET", "ab c d"},
		"Td after Tm":              {"BT /F1 12 Tf 1 0 0 1 72 700 Tm (a) Tj 10 0 Td (b) Tj ET", "a b"},
		"set far above the line":   {"BT /F1 12 Tf 72 700 Td (x) Tj 8 Ts (y) Tj ET", "x\ny"},
		"spacing set by a quote":   {`BT /F1 12 Tf 14 TL 72 700 Td (a) Tj 20 0 (b c) " 36.7 0 Td (d) Tj ET`, "a\nb cd"},
		"width of a range":         {"BT /U 10 Tf 72 700 Td <00020003> Tj 6 0 Td <0004> Tj ET", "bc d"},
		"width of the others":      {"BT /W 10 Tf 72 700 Td (z) Tj 34 0 Td (b) Tj ET", "z b"},
		"a code without a letter":  {"BT /U 10 Tf 72 700 Td <00010009> Tj ET", "a\ufffd"},
		"turned text":              {"BT /F1 12 Tf 72 700 Td (up) Tj 0 1 -1 0 85 700 Tm (side) Tj ET", "up\nside"},
		"large by the matrix":      {"BT /F1 1 Tf 12 0 0 12 72 700 Tm (a) Tj 0 -1.2 Td (b) Tj ET", "a\nb"},
		"font restored by Q":       {"BT /F1 12 Tf ET q BT /U 12 Tf ET Q BT 72 700 Td (ab) Tj ET", "ab"},
		"a form":                   {"BT /F1 12 Tf 72 600 Td (page) Tj ET /X1 Do BT /F1 12 Tf 72 500 Td (end) Tj ET", "page a\nend"},
		"a form that draws itself": {"/X2 Do BT /F1 12 Tf 72 700 Td (end) Tj ET", strings.Repeat("again\n", pdfMaxFormDepth) + "end"},
		"missing operands":         {"BT /F1 12 Tf 72 700 Td (a) Tj Td Tm Tf Tj TJ Tc Do ET Q Q BT /F1 12 Tf 72 600 Td (b) Tj ET", "a\nb"},
		"an unknown font":          {"BT /Nope 12 Tf 72 700 Td (still) Tj ET", "still"},
	} {
		data := pdfWith(c.content, helv+" /XObject << /X1 6 0 R /X2 7 0 R >>", cmap, form("", "BT /U 12 Tf 102 700 Td <0001> Tj ET"),
			form("/Resources << /XObject << /X2 7 0 R >> "+helv+" >>", "BT /F1 12 Tf 72 700 Td (again) Tj ET /X2 Do"), made)
		text, pages, err := pdfText(data)
		if want := "\n[page 1]\n" + c.want + "\n"; err != nil || pages != 1 || text != want {
			t.Errorf("%s: %v\n got %q\nwant %q", name, err, text, want)
		}
	}
}

// A form that draws ten others, each of which draws ten more, must not keep the reader busy.
func TestPDFFormsAreCounted(t *testing.T) {
	var more []string
	for i := range 6 {
		more = append(more, pdfStream(fmt.Sprintf("/Subtype /Form /Resources << /XObject << /X %d 0 R >> >>", 6+i), strings.Repeat("/X Do ", 100)))
	}
	more = append(more, pdfStream("/Subtype /Form", "q Q"))
	text, _, err := pdfText(pdfWith("/X Do BT /F1 12 Tf 72 700 Td (end) Tj ET", "/Font << /F1 << /Subtype /Type1 /BaseFont /Helvetica >> >> /XObject << /X 5 0 R >>", more...))
	if err != nil || !strings.Contains(text, "end") {
		t.Fatalf("%v %q", err, text)
	}
}

// A font's tables name codes in ranges. One range of 65,535 codes, just under the limit on how many are kept, repeated
// (or with a very long text) in a file of about a kilobyte kept the reader busy until its time ran out.
func TestPDFRepeatedCodeRangesAreCounted(t *testing.T) {
	const times = 20000
	long := pdfStream("", "1 beginbfrange <0000> <FFFE> <"+strings.Repeat("0041", 100000)+"> endbfrange")
	table := pdfStream("", "1 beginbfrange "+strings.Repeat("<0000> <FFFE> <0041> ", times)+"endbfrange")
	font := func(rest string) string {
		return "/Font << /F1 << /Subtype /Type0 /Encoding /Identity-H " + rest + " >> >>"
	}
	for name, f := range map[string]string{
		"text":   font("/ToUnicode 5 0 R /DescendantFonts [<< /Subtype /CIDFontType2 >>]"),
		"long":   font("/ToUnicode 6 0 R /DescendantFonts [<< /Subtype /CIDFontType2 >>]"),
		"widths": font("/DescendantFonts [<< /Subtype /CIDFontType2 /W [" + strings.Repeat("0 65534 500 ", times) + "] >>]"),
	} {
		start := time.Now()
		if _, _, err := pdfText(pdfWith("BT /F1 12 Tf 72 700 Td <00010002> Tj ET", f, table, long)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("%s: reading took %s", name, took.Round(time.Second))
		}
	}
}

// Chinese, Japanese and Korean files often name only the numbers of their glyphs, with no table from them to letters.
func TestPDFLettersOfGlyphNumbers(t *testing.T) {
	read := func(shown, info, descendant string, more ...string) string {
		font := "/Font << /F << /Type /Font /Subtype /Type0 /BaseFont /X /Encoding /Identity-H /DescendantFonts " +
			"[<< /Type /Font /CIDSystemInfo << /Registry (Adobe) /Ordering (" + info + ") /Supplement 0 >> " + descendant + " >>] >> >>"
		text, _, err := pdfText(pdfWith("BT /F 12 Tf 72 700 Td <"+shown+"> Tj ET", font, more...))
		if err != nil {
			t.Fatal(err)
		}
		_, text, _ = strings.Cut(text, "[page 1]\n")
		return strings.TrimSpace(text)
	}
	// Adobe's collections say which letter each number is.
	for info, c := range map[string]struct{ shown, want string }{
		"Japan1": {"0CD40E8A07A00226", "日本語の"}, "GB1": {"11CF0ED3", "中文"}, "CNS1": {"029502D6", "中文"}, "Korea1": {"0CE004D6", "한글"},
	} {
		if got := read(c.shown, info, "/Subtype /CIDFontType0"); got != c.want {
			t.Errorf("%s: %q, want %q", info, got, c.want)
		}
	}
	// A TrueType font program has its own table from letters to glyphs: here 日 is glyph 3 and 本 glyph 4.
	program := "\x00\x01\x00\x00\x00\x01\x00\x10\x00\x00\x00\x00cmap\x00\x00\x00\x00\x00\x00\x00\x1c\x00\x00\x00\x00" +
		"\x00\x00\x00\x01\x00\x03\x00\x0a\x00\x00\x00\x0c" + // all of Unicode
		"\x00\x0c\x00\x00\x00\x00\x00\x28\x00\x00\x00\x00\x00\x00\x00\x02" +
		"\x00\x00\x65\xe5\x00\x00\x65\xe5\x00\x00\x00\x03" + "\x00\x00\x67\x2c\x00\x00\x67\x2c\x00\x00\x00\x04"
	const trueType = "/Subtype /CIDFontType2 /FontDescriptor << /FontFile2 5 0 R >>"
	if got := read("00030004", "Identity", trueType, pdfStream("", program)); got != "日本" {
		t.Errorf("TrueType: %q", got)
	}
	// The same font with its own numbers for the codes: code 1 is glyph 4, code 2 glyph 3, code 3 nothing.
	if got := read("000100020003", "Identity", trueType+" /CIDToGIDMap 6 0 R", pdfStream("", program), pdfStream("", "\x00\x00\x00\x04\x00\x03")); got != "本日\uFFFD" {
		t.Errorf("TrueType with CIDToGIDMap: %q", got)
	}
	// A CMap of the file's own says which number each code is. One that cannot be followed says nothing, and a huge number
	// is not a glyph.
	font := func(cmap string) string {
		text, _, err := pdfText(pdfWith("BT /F 12 Tf 72 700 Td <0001> Tj ET",
			"/Font << /F << /Type /Font /Subtype /Type0 /BaseFont /X /Encoding 7 0 R /DescendantFonts [<< /Type /Font "+trueType+" /CIDToGIDMap 6 0 R >>] >> >>",
			pdfStream("", program), pdfStream("", "\x00\x00\x00\x04\x00\x03"), pdfStream("", cmap)))
		if err != nil {
			t.Fatal(err)
		}
		_, text, _ = strings.Cut(text, "[page 1]\n")
		return strings.TrimSpace(text)
	}
	const space = "1 begincodespacerange <0000> <FFFF> endcodespacerange "
	for cmap, want := range map[string]string{
		space + "1 begincidrange <0000> <0001> 1 endcidrange":                   "日",
		"1 begincidrange <0000> <0001> 1 endcidrange":                           "\uFFFD",
		space + "1 begincidrange <0000> <FFFF> 4611686018427387904 endcidrange": "\uFFFD",
	} {
		if got := font(cmap); got != want {
			t.Errorf("%s: %q, want %q", cmap, got, want)
		}
	}
	if got := read("0003", "Identity", "/Subtype /CIDFontType0"); got != "\uFFFD" {
		t.Errorf("nothing to go by: %q", got)
	}
}
