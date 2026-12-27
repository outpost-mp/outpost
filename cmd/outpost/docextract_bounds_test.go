package main

import (
	"bytes"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// allocMB runs f and returns the megabytes it allocated in all (not only what stayed live).
func allocMB(f func()) int {
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	f()
	runtime.ReadMemStats(&m1)
	return int((m1.TotalAlloc - m0.TotalAlloc) >> 20)
}

// xlsxRowsByStruct is the sheet reader as it was before the streaming one: the whole part decoded into structs.
// It stays here as the reference for what a normal sheet must give.
func xlsxRowsByStruct(part []byte, shared []string) (string, error) {
	var ws struct {
		Rows []struct {
			Cells []struct {
				Ref string `xml:"r,attr"`
				T   string `xml:"t,attr"`
				V   string `xml:"v"`
				IS  struct {
					T []string `xml:"t"`
					R []struct {
						T string `xml:"t"`
					} `xml:"r"`
				} `xml:"is"`
			} `xml:"c"`
		} `xml:"sheetData>row"`
	}
	if err := newXMLDecoder(bytes.NewReader(part)).Decode(&ws); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, row := range ws.Rows {
		var cells []string
		col := 0
		for _, c := range row.Cells {
			if want := xlsxCol(c.Ref); want > col {
				for ; col < want && col < maxXLSXRowCells; col++ {
					cells = append(cells, "")
				}
			}
			v := c.V
			switch c.T {
			case "s":
				if i, err := strconv.Atoi(c.V); err == nil && i >= 0 && i < len(shared) {
					v = shared[i]
				}
			case "inlineStr":
				v = strings.Join(c.IS.T, "")
				for _, r := range c.IS.R {
					v += r.T
				}
			case "b":
				v = map[string]string{"1": "TRUE", "0": "FALSE"}[c.V]
			}
			cells = append(cells, strings.ReplaceAll(strings.ReplaceAll(v, "\t", " "), "\n", " "))
			col++
		}
		for len(cells) > 0 && cells[len(cells)-1] == "" {
			cells = cells[:len(cells)-1]
		}
		if len(cells) > 0 {
			b.WriteString(strings.Join(cells, "\t") + "\n")
		}
		if b.Len() > maxDocText {
			break
		}
	}
	return b.String(), nil
}

// KN-1: the streaming sheet reader gives exactly what decoding the whole part gave.
func TestXLSXStreamingMatchesStructDecode(t *testing.T) {
	shared := []string{"Item", "Cost", "tab\there", "line\nbreak"}
	wide := `<row>`
	for i := 0; i < 300; i++ {
		wide += `<c><v>` + strconv.Itoa(i) + `</v></c>`
	}
	wide += `</row>`
	long := strings.Repeat(`<row><c r="A1" t="inlineStr"><is><t>`+strings.Repeat("word ", 40)+`</t></is></c></row>`, 3000)
	sheets := map[string]string{
		"plain":        `<?xml version="1.0"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><dimension ref="A1:C2"/><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row><row r="2"><c r="A2" t="s"><v>2</v></c><c r="C2"><v>1200.5</v></c></row></sheetData><pageMargins left="1"/></worksheet>`,
		"types":        `<worksheet><sheetData><row><c r="A1" t="b"><v>1</v></c><c r="B1" t="b"><v>0</v></c><c r="C1" t="b"><v>7</v></c><c r="D1" t="str"><f>A1&amp;"x"</f><v>a &lt; b</v></c><c r="E1" t="s"><v>3</v></c><c r="F1" t="s"><v>99</v></c><c r="G1" t="s"><v>x</v></c><c r="H1" t="e"><v>#N/A</v></c></row></sheetData></worksheet>`,
		"inline":       `<worksheet><sheetData><row><c r="A1" t="inlineStr"><is><t>one</t></is></c><c r="B1" t="inlineStr"><is><r><rPr><b/></rPr><t>Ser</t></r><r><t>ver</t></r></is></c><c r="C1" t="inlineStr"><is><r><t>rich</t></r><t>plain</t><r><t>x</t><t>y</t></r></is><is><t>again</t></is></c><c r="D1" t="inlineStr"><v>ignored</v></c><c r="E1"><is><t>not shown</t></is><v>5</v></c></row></sheetData></worksheet>`,
		"gaps":         `<worksheet><sheetData><row/><row><c r="D4"><v>d</v></c><c r="B4"><v>after</v></c><c r="ZZ4"><v>far</v></c><c><v>next</v></c></row><row><c r="A5"/><c r="B5"/></row><row><c r="C6"><v>c</v></c><c r="D6"/><c r="E6"><v></v></c></row></sheetData></worksheet>`,
		"odd nesting":  `<worksheet><row><c><v>outside</v></c></row><sheetData><x><row><c><v>nested</v></c></row></x><row><y><c><v>deep</v></c></y><c><v>one</v><v>two</v></c><c><v>a<b>skip</b>c</v><z><v>no</v></z></c></row></sheetData><sheetData><row><c><v>second block</v></c></row></sheetData></worksheet><more/>`,
		"prefixes":     `<x:worksheet xmlns:x="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><x:sheetData><x:row><x:c x:r="B1" t="s"><x:v>1</x:v></x:c><x:c r="C1"><x:v><![CDATA[raw <text>]]></x:v></x:c></x:row></x:sheetData></x:worksheet>`,
		"space":        "<worksheet><sheetData>\n <row>\n  <c r=\"A1\"><v> padded </v></c>\n  <c r=\"B1\" t=\"inlineStr\"><is> <t>a\tb</t> <t xml:space=\"preserve\"> c\nd </t></is></c>\n </row>\n</sheetData></worksheet>",
		"wide":         `<worksheet><sheetData>` + wide + `</sheetData></worksheet>`,
		"long":         `<worksheet><sheetData>` + long + `</sheetData></worksheet>`,
		"empty":        `<worksheet><sheetData/></worksheet>`,
		"no data":      `<worksheet/>`,
		"not xml":      `PK not xml at all`,
		"nothing":      ``,
		"cut short":    `<worksheet><sheetData><row><c><v>kept by neither</v></c></row><row><c><v>`,
		"bad nesting":  `<worksheet><sheetData><row><c><v>1</v></c></row></sheetData></wrong>`,
		"old encoding": "<?xml version='1.0' encoding='windows-1252'?><worksheet><sheetData><row><c><v>caf\xe9</v></c></row></sheetData></worksheet>",
	}
	for name, part := range sheets {
		want, wantErr := xlsxRowsByStruct([]byte(part), shared)
		var b bytes.Buffer
		budget := maxXLSXCells
		gotErr := xlsxSheetRows([]byte(part), shared, false, "", xlsxStyles{}, &b, &budget)
		if (gotErr != nil) != (wantErr != nil) {
			t.Errorf("%s: error %v, the struct decoder gave %v", name, gotErr, wantErr)
			continue
		}
		if wantErr == nil && b.String() != want {
			t.Errorf("%s: streaming gave\n%q\nthe struct decoder gave\n%q", name, b.String(), want)
		}
	}
	// A sheet that is not well-formed leaves its heading and nothing else, as before.
	data := testZip(map[string]string{
		"xl/worksheets/sheet1.xml": sheets["cut short"],
		"xl/worksheets/sheet2.xml": sheets["plain"],
	})
	if text, n, err := xlsxText(data); err != nil || n != 2 || text != "\n[sheet sheet1]\n\n[sheet sheet2]\n0\t1\n2\t\t1200.5\n" {
		t.Errorf("broken sheet then good sheet: %v %d %q", err, n, text)
	}
}

// peakHeapMB runs f and returns how many megabytes the live heap grew by at its highest point while f ran.
// A second goroutine collects garbage over and over and reads the heap after each collection, so what is counted
// is what f still holds, not the short-lived garbage a token decoder makes a lot of, and not garbage that other
// tests left waiting for the next collection.
func peakHeapMB(f func()) int {
	live := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	base := live()
	peak := base
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				peak = max(peak, live())
			}
		}
	}()
	f()
	close(stop)
	<-done
	return int((peak - base) >> 20)
}

// KN-1: a sheet part that is nothing but empty cells used about 100 times its size in memory when it was decoded
// whole (431 MB for 4 MB of cells). The streaming reader keeps one row and stops at the cell limit.
func TestXLSXHostileSheetStaysSmall(t *testing.T) {
	second := `<worksheet><sheetData><row><c><v>second</v></c></row></sheetData></worksheet>`
	for name, body := range map[string]string{
		"one row":   `<row><c><v>first</v></c>` + strings.Repeat(`<c/>`, maxXLSXCells+10) + `<c><v>late</v></c></row>`,
		"many rows": `<row><c><v>first</v></c></row>` + strings.Repeat(`<row><c/><c/><c/></row>`, maxXLSXCells/4+10) + `<row><c><v>late</v></c></row>`,
	} {
		sheet := `<worksheet><sheetData>` + body + `</sheetData></worksheet>`
		data := testZip(map[string]string{"xl/worksheets/sheet1.xml": sheet, "xl/worksheets/sheet2.xml": second})
		var text string
		var err error
		xlsxPartsRead.Store(0)
		start := time.Now()
		mb := peakHeapMB(func() { text, _, err = xlsxText(data) })
		t.Logf("%s: the live heap grew by %d MB for a part of %d MB", name, mb, len(sheet)>>20)
		if err != nil || mb > 48 || time.Since(start) > 30*time.Second {
			t.Errorf("%s: %v, the heap grew by %d MB for a part of %d MB, %v", name, err, mb, len(sheet)>>20, time.Since(start))
		}
		// Past the cell limit the read stops and says so; what came before is kept.
		if text != "\n[sheet sheet1]\nfirst\n(not read past this point: the workbook has too many cells)\n" || xlsxPartsRead.Load() != 1 {
			t.Errorf("%s: text %q, %d parts read", name, text, xlsxPartsRead.Load())
		}
	}
	// A row of many cells with text ends at the text limit, and a row never keeps more cells than a sheet can have.
	sheet := `<worksheet><sheetData><row>` + strings.Repeat(`<c><v>1</v></c>`, 3*maxXLSXRowCells) + `</row></sheetData></worksheet>`
	text, _, err := xlsxText(testZip(map[string]string{"xl/worksheets/sheet1.xml": sheet}))
	if err != nil || strings.Count(text, "\t") != maxXLSXRowCells-1 {
		t.Errorf("wide row: %v, %d cells kept", err, strings.Count(text, "\t")+1)
	}
}

// KN-1: the parts that are decoded whole (relationships, workbook, EPUB package file) are refused when they are
// larger than any real one, instead of becoming a struct per element.
func TestSmallXMLPartsAreRefusedWhenHuge(t *testing.T) {
	var v struct {
		Rel []struct {
			ID string `xml:"Id,attr"`
		} `xml:"Relationship"`
	}
	if err := xmlSmall([]byte(`<Relationships><Relationship Id="r1"/></Relationships>`), &v); err != nil || len(v.Rel) != 1 {
		t.Fatalf("small part: %v %+v", err, v)
	}
	huge := []byte(`<Relationships>` + strings.Repeat(`<Relationship/>`, maxXMLSmallPart/15+1) + `</Relationships>`)
	v.Rel = nil
	if mb := allocMB(func() {
		if err := xmlSmall(huge, &v); err == nil || len(v.Rel) != 0 {
			t.Errorf("a %d MB relationships part was decoded (%d entries)", len(huge)>>20, len(v.Rel))
		}
	}); mb > 1 {
		t.Errorf("refusing the part allocated %d MB", mb)
	}
	// A workbook whose relationships part is huge still reads its sheets, by their file names.
	data := testZip(map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Budget" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": string(huge),
		"xl/worksheets/sheet1.xml":   `<worksheet><sheetData><row><c><v>42</v></c></row></sheetData></worksheet>`,
	})
	if text, _, err := xlsxText(data); err != nil || !strings.Contains(text, "[sheet Budget]\n42") {
		t.Errorf("workbook with a huge relationships part: %v %q", err, text)
	}
	// An EPUB whose package file is huge is an error, not a long decode.
	opf := `<package><manifest>` + strings.Repeat(`<item/>`, maxXMLSmallPart/7+1) + `</manifest></package>`
	epub := testZip(map[string]string{
		"META-INF/container.xml": `<container><rootfiles><rootfile full-path="content.opf"/></rootfiles></container>`,
		"content.opf":            opf,
	})
	if mb := allocMB(func() {
		if _, _, err := epubText(epub); err == nil {
			t.Error("an EPUB with a huge package file was read")
		}
	}); mb > 40 {
		t.Errorf("the huge EPUB package file allocated %d MB", mb)
	}
}

// KN-2: an Outlook message whose 500 attachment storages all name one large stream as their file name. Every
// name was read and kept whole (500 copies of the stream as text); now a name is read up to msgMaxName bytes and
// the list ends at msgMaxNames.
func TestMsgSharedStreamNamesStaySmall(t *testing.T) {
	const big = 4 << 20
	var kids []*cfbNode
	for i := 0; i < 500; i++ {
		kids = append(kids, &cfbNode{name: fmt.Sprintf("__attach_version1.0_#%08X", i), dir: true, kids: []*cfbNode{msgStream("3707", "x")}})
	}
	kids[0].kids = append(kids[0].kids, &cfbNode{name: "__substg1.0_37010102", data: bytes.Repeat([]byte{'A', 0}, big/2)})
	kids = append(kids, msgStream("0037", "Quarterly numbers"), msgStream("1000", "See the attached files."))
	data := buildCFB(kids)
	// Point every name entry at the large stream: copy its start sector and size (directory entries are 128 bytes,
	// the name first, the start sector at 0x74 and the size at 0x78).
	find := func(name string) (at []int) {
		n := u16(name + "\x00")
		for off := 512; off+128 <= len(data); off += 128 {
			if bytes.HasPrefix(data[off:], n) {
				at = append(at, off)
			}
		}
		return at
	}
	src := find("__substg1.0_37010102")
	names := find("__substg1.0_3707001F")
	if len(src) != 1 || len(names) != 500 {
		t.Fatalf("test file: %d data entries, %d name entries", len(src), len(names))
	}
	for _, off := range names {
		copy(data[off+0x74:off+0x80], data[src[0]+0x74:src[0]+0x80])
	}
	var text string
	var err error
	start := time.Now()
	mb := allocMB(func() { text, err = msgText(data) })
	if err != nil || mb > 32 || len(text) > 2*msgMaxNames || time.Since(start) > 30*time.Second {
		t.Fatalf("%v: %d MB allocated, %d bytes of text, %v", err, mb, len(text), time.Since(start))
	}
	longest := strings.Repeat("A", msgMaxName/2)
	if !strings.Contains(text, "Subject: Quarterly numbers\nAttachments (not read): "+longest+", "+longest) || strings.Contains(text, longest+"A") ||
		!strings.HasSuffix(text, "\nSee the attached files.\n") {
		t.Errorf("text: %.200q ... %q", text, text[max(0, len(text)-60):])
	}
	if n := strings.Count(text, longest); n < 2 || n > msgMaxNames/(msgMaxName/2)+1 {
		t.Errorf("%d names listed", n)
	}

	// A normal message is read as before: every property under its limit is whole.
	to := strings.Repeat("Ola Nordmann <ola@example.local>; ", 400) // a long recipient list, 27,200 UTF-16 bytes
	body := strings.Repeat("A line of the message. ", 20000)        // 460,000 characters
	normal := buildCFB([]*cfbNode{msgStream("0037", "Shipment for Tromsø"), msgStream("0E04", to), msgStream("1000", body),
		{name: "__attach_version1.0_#00000000", dir: true, kids: []*cfbNode{msgStream("3707", strings.Repeat("n", 255)+".pdf")}}})
	text, err = msgText(normal)
	want := "To: " + strings.TrimSpace(to) + "\nSubject: Shipment for Tromsø\nAttachments (not read): " + strings.Repeat("n", 255) + ".pdf\n\n" + strings.TrimSpace(body) + "\n"
	if err != nil || text != want {
		t.Errorf("normal message: %v, %d bytes (want %d): %.80q", err, len(text), len(want), text)
	}
}

// A workbook with one sheet says so too when its cells run past the limit (the note used to be written only
// on reaching a further sheet).
func TestXLSXOneSheetCutShortSaysSo(t *testing.T) {
	row := `<row><c><v>1</v></c>` + strings.Repeat(`<c/>`, maxXLSXRowCells-1) + `</row>`
	sheet := `<worksheet><sheetData>` + strings.Repeat(row, maxXLSXCells/maxXLSXRowCells+2) + `</sheetData></worksheet>`
	text, _, err := xlsxText(testZip(map[string]string{"xl/worksheets/sheet1.xml": sheet}))
	if err != nil || !strings.HasSuffix(text, "(not read past this point: the workbook has too many cells)\n") {
		t.Fatalf("%v; the text ends %q", err, text[max(0, len(text)-80):])
	}
}
