package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fuzzDocExts are the file types FuzzExtractDocument reads. PDF is left out on purpose: its parser is a
// vendored one that is known to loop, which is why it runs in a child process (docextract_pdf.go).
var fuzzDocExts = []string{
	".docx", ".xlsx", ".xlsb", ".pptx", ".odt", ".ods", ".odp", ".rtf", ".epub", ".zip",
	".tar", ".tgz", ".tbz2", ".gz", ".csv", ".doc", ".xls", ".ppt", ".eml", ".msg", ".mbox",
	".numbers", ".pages", ".key", ".txt",
}

// Limits one hostile upload may cost the controller. A fuzz input is small (well under 1 MB), so anything
// near these numbers is a blow-up, not a big document.
const fuzzDocMaxAlloc = 768 << 20 // bytes allocated in all while reading one input

// fuzzDocMaxTime is how long one input may take. While fuzzing, set OUTPOST_FUZZ_MAX_MS=700: the fuzzer
// quietly kills a worker whose input takes more than about a second and throws that input away, so a
// slow reader is only caught, and its input saved, when the test itself fails first.
var fuzzDocMaxTime = func() time.Duration {
	if ms, err := strconv.Atoi(os.Getenv("OUTPOST_FUZZ_MAX_MS")); err == nil && ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return 10 * time.Second
}()

func fuzzTestdataGz(name string) []byte {
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		return nil
	}
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	b, _ := io.ReadAll(z)
	return b
}

// FuzzExtractDocument gives every document reader broken files. A reader may refuse a file, but it must not
// crash the process (a stack overflow or an out-of-memory kill is not caught by extractDocument's recover),
// hang, or allocate far more than the file's size explains.
func FuzzExtractDocument(f *testing.F) {
	ext := func(e string) uint8 {
		for i, x := range fuzzDocExts {
			if x == e {
				return uint8(i)
			}
		}
		panic("unknown ext " + e)
	}
	const wNS = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`
	f.Add(ext(".docx"), officeZip("", map[string]string{"word/document.xml": `<w:document ` + wNS + `><w:body><w:p><w:r><w:t>hello</w:t></w:r></w:p></w:body></w:document>`}))
	f.Add(ext(".xlsx"), testZip(map[string]string{
		"xl/workbook.xml":            `<workbook xmlns:r="r"><sheets><sheet name="One" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/sharedStrings.xml":       `<sst><si><t>name</t></si><si><r><t>a</t></r><r><t>b</t></r></si></sst>`,
		"xl/worksheets/sheet1.xml":   `<worksheet><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1"><v>2</v></c><c r="XFD1" t="inlineStr"><is><t>x</t></is></c></row></sheetData></worksheet>`,
	}))
	f.Add(ext(".xlsb"), testXlsb())
	f.Add(ext(".pptx"), testPPTX())
	f.Add(ext(".odt"), testZip(map[string]string{"content.xml": `<office:document-content xmlns:office="o" xmlns:text="t"><office:body><office:text><text:p>hello <text:s/>there</text:p></office:text></office:body></office:document-content>`}))
	f.Add(ext(".ods"), testZip(map[string]string{"content.xml": `<office:document-content xmlns:office="o" xmlns:table="tb" xmlns:text="t"><office:body><office:spreadsheet><table:table table:name="S"><table:table-row table:number-rows-repeated="3"><table:table-cell table:number-columns-repeated="4"><text:p>1</text:p></table:table-cell></table:table-row></table:table></office:spreadsheet></office:body></office:document-content>`}))
	f.Add(ext(".odp"), testZip(map[string]string{"content.xml": `<office:document-content xmlns:office="o" xmlns:draw="d" xmlns:text="t"><office:body><office:presentation><draw:page><text:p>slide</text:p></draw:page></office:presentation></office:body></office:document-content>`}))
	f.Add(ext(".rtf"), []byte(`{\rtf1\ansi{\fonttbl{\f0 Arial;}}\uc1 Hello \u8364? \'e9 {\*\generator x;}\par{\pict\bin4 abcd}second\par}`))
	f.Add(ext(".epub"), testEPUB(nil))
	f.Add(ext(".zip"), testZip(map[string]string{"a.txt": "hello", "dir/b.md": "# title", "c.bin": "\x00\x01"}))
	tarSeed := testTar([]tarFile{{name: "a.txt", body: []byte("hello")}})
	f.Add(ext(".tar"), tarSeed)
	f.Add(ext(".tgz"), gz(tarSeed, "a.tar"))
	f.Add(ext(".gz"), gz([]byte("plain text"), "a.txt"))
	f.Add(ext(".csv"), []byte("a,b,\"c\nd\"\n1,2,3\n"))
	f.Add(ext(".eml"), []byte("From: a@example.local\r\nTo: b@example.local\r\nSubject: =?utf-8?q?hi?=\r\nContent-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: text/plain\r\n\r\nbody\r\n--x\r\nContent-Type: message/rfc822\r\n\r\nSubject: inner\r\n\r\ninner body\r\n--x--\r\n"))
	f.Add(ext(".mbox"), []byte("From a@example.local Mon Jan  1 00:00:00 2026\nSubject: one\n\nbody one\n\nFrom b@example.local Mon Jan  1 00:00:01 2026\nSubject: two\n\nbody two\n"))
	f.Add(ext(".msg"), testMsg("hello", time.Unix(1_800_000_000, 0)))
	for name, e := range map[string]string{
		"office97-memo.doc.gz": ".doc", "office97-table.doc.gz": ".doc", "office97-calc.xls.gz": ".xls",
		"office97-stock.xls.gz": ".xls", "office97-deck.ppt.gz": ".ppt", "iwork-stock.numbers.gz": ".numbers",
		"mail-ship.msg.gz": ".msg",
	} {
		if b := fuzzTestdataGz(name); b != nil {
			f.Add(ext(e), b)
		}
	}
	f.Add(ext(".pages"), testZip(map[string]string{"Index/Document.iwa": iwaPart(iwaObject(11, iwaStorage, iwaStorageMsg(0, "hello")))}))
	f.Add(ext(".key"), testZip(map[string]string{"Index/Slide-7.iwa": iwaPart(iwaObject(11, iwaStorage, iwaStorageMsg(0, "hello")))}))
	f.Add(ext(".txt"), []byte("plain"))

	f.Fuzz(func(t *testing.T, kind uint8, data []byte) {
		name := "f" + fuzzDocExts[int(kind)%len(fuzzDocExts)]
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		// Read on another goroutine, so that a reader that never returns fails the test (and has its input
		// saved) instead of hanging the fuzzer.
		type result struct {
			text string
			info DocInfo
			err  error
		}
		done := make(chan result, 1)
		go func() {
			text, info, err := extractDocument(name, data)
			done <- result{text, info, err}
		}()
		var text string
		var info DocInfo
		var err error
		select {
		case r := <-done:
			text, info, err = r.text, r.info, r.err
		case <-time.After(fuzzDocMaxTime):
			t.Fatalf("%s (%d bytes) was still being read after %s", name, len(data), fuzzDocMaxTime)
		}
		runtime.ReadMemStats(&m1)
		if alloc := m1.TotalAlloc - m0.TotalAlloc; alloc > fuzzDocMaxAlloc {
			t.Fatalf("%s (%d bytes) allocated %d MB", name, len(data), alloc>>20)
		}
		if err == nil && len(text) > maxDocText+200 {
			t.Fatalf("%s gave %d characters, over the limit", name, len(text))
		}
		if err != nil && text != "" {
			t.Fatalf("%s gave both text and an error", name)
		}
		if strings.ContainsRune(info.Name, 0) {
			t.Fatal("name changed")
		}
	})
}
