package main

import (
	"encoding/binary"
	"math"
	"os"
	"strings"
	"testing"
	"unicode/utf16"
)

// A small BIFF12 writer for tests: rec makes one record, wide an XLWideString.
func xlsbRec(id int, d []byte) []byte {
	var out []byte
	if id >= 0x80 {
		out = append(out, byte(id&0x7F)|0x80, byte(id>>7))
	} else {
		out = append(out, byte(id))
	}
	n := len(d)
	for {
		c := byte(n & 0x7F)
		if n >>= 7; n > 0 {
			out = append(out, c|0x80)
			continue
		}
		out = append(out, c)
		break
	}
	return append(out, d...)
}

func xlsbWide(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := binary.LittleEndian.AppendUint32(nil, uint32(len(u)))
	for _, c := range u {
		out = binary.LittleEndian.AppendUint16(out, c)
	}
	return out
}

func xlsbCell(col int, rest ...[]byte) []byte {
	out := binary.LittleEndian.AppendUint32(nil, uint32(col))
	out = append(out, 0, 0, 0, 0) // style
	for _, r := range rest {
		out = append(out, r...)
	}
	return out
}

// testXlsb is a workbook with two sheets: every kind of cell on the first, one text cell on the second.
func testXlsb() []byte {
	le := binary.LittleEndian
	wb := xlsbRec(131, nil) // BrtBeginBook
	for i, name := range []string{"Stock", "Notes"} {
		d := make([]byte, 8)
		le.PutUint32(d[4:], uint32(i+1))
		d = append(d, xlsbWide("rId"+string(rune('1'+i)))...)
		wb = append(wb, xlsbRec(156, append(d, xlsbWide(name)...))...)
	}
	sst := xlsbRec(159, make([]byte, 8)) // BrtBeginSst
	for _, s := range []string{"Part", "Count", "Hinge"} {
		sst = append(sst, xlsbRec(19, append([]byte{0}, xlsbWide(s)...))...)
	}
	u32 := func(v uint32) []byte { return le.AppendUint32(nil, v) }
	s1 := xlsbRec(129, nil) // BrtBeginSheet
	s1 = append(s1, xlsbRec(0, make([]byte, 17))...)
	s1 = append(s1, xlsbRec(7, xlsbCell(0, u32(0)))...)
	s1 = append(s1, xlsbRec(7, xlsbCell(1, u32(1)))...)
	s1 = append(s1, xlsbRec(0, make([]byte, 17))...)
	s1 = append(s1, xlsbRec(7, xlsbCell(0, u32(2)))...)
	s1 = append(s1, xlsbRec(2, xlsbCell(1, u32(37<<2|2)))...)                                  // RK integer 37
	s1 = append(s1, xlsbRec(2, xlsbCell(2, u32(1250<<2|3)))...)                                // RK integer / 100 = 12.5
	s1 = append(s1, xlsbRec(5, xlsbCell(4, le.AppendUint64(nil, math.Float64bits(0.125))))...) // a gap at column 3
	s1 = append(s1, xlsbRec(0, make([]byte, 17))...)
	s1 = append(s1, xlsbRec(6, xlsbCell(0, xlsbWide("Latch\tbig")))...)
	s1 = append(s1, xlsbRec(4, xlsbCell(1, []byte{1}))...)
	s1 = append(s1, xlsbRec(9, xlsbCell(2, le.AppendUint64(nil, math.Float64bits(49)), []byte{0, 0, 0, 0, 0, 0}))...)
	s1 = append(s1, xlsbRec(8, xlsbCell(3, xlsbWide("ok"), []byte{0, 0}))...)
	s1 = append(s1, xlsbRec(62, xlsbCell(4, []byte{0}, xlsbWide("rich")))...)
	s1 = append(s1, xlsbRec(1, xlsbCell(5))...)    // blank
	s1 = append(s1, xlsbRec(426, []byte{1, 2})...) // a two-byte id the reader does not know
	s2 := xlsbRec(0, make([]byte, 17))
	s2 = append(s2, xlsbRec(6, xlsbCell(0, xlsbWide("Tromsø")))...)
	return testZip(map[string]string{
		"xl/workbook.bin":            string(wb),
		"xl/_rels/workbook.bin.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="t" Target="worksheets/sheet1.bin"/><Relationship Id="rId2" Type="t" Target="/xl/worksheets/sheet2.bin"/></Relationships>`,
		"xl/sharedStrings.bin":       string(sst),
		"xl/worksheets/sheet1.bin":   string(s1),
		"xl/worksheets/sheet2.bin":   string(s2),
	})
}

func TestXlsbText(t *testing.T) {
	text, info, err := extractDocument("stock.xlsb", testXlsb())
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != "xlsb" || info.Pages != 2 {
		t.Fatalf("info = %+v", info)
	}
	for _, want := range []string{
		"[sheet Stock]\nPart\tCount\nHinge\t37\t12.5\t\t0.125\nLatch big\tTRUE\t49\tok\trich\n",
		"[sheet Notes]\nTromsø",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if _, _, err := extractDocument("x.xlsb", testZip(map[string]string{"a.txt": "x"})); err == nil || !strings.Contains(err.Error(), "workbook.bin") {
		t.Fatalf("a zip that is no workbook: %v", err)
	}
	// Cut anywhere, the reader must not panic.
	whole := testXlsb()
	for i := 0; i < len(whole); i += 7 {
		_, _, _ = extractDocument("cut.xlsb", whole[:i])
	}
	var seen []int
	biff12([]byte{0x81, 0x01, 0x02, 9, 9, 0x05, 0x7F}, func(id int, d []byte) bool { seen = append(seen, id, len(d)); return true })
	if len(seen) != 2 || seen[0] != 129 || seen[1] != 2 {
		t.Fatalf("records = %v (a record longer than the data must end the walk)", seen)
	}
}

// Real workbooks from a folder given by OUTPOST_XLSB_SAMPLES (not in the repo): each must read without error.
func TestXlsbSamples(t *testing.T) {
	dir := os.Getenv("OUTPOST_XLSB_SAMPLES")
	if dir == "" {
		t.Skip("OUTPOST_XLSB_SAMPLES not set")
	}
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		data, err := os.ReadFile(dir + "/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		text, _, err := extractDocumentMax(f.Name(), data, 64<<20, maxDocText)
		if err != nil {
			t.Fatalf("%s: %v", f.Name(), err)
		}
		t.Logf("%s:\n%.900s", f.Name(), text)
	}
}

func FuzzXlsb(f *testing.F) {
	f.Add(testXlsb())
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _ = extractDocument("f.xlsb", data)
	})
}
