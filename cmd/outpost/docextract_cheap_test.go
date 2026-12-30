package main

// A document of a few kilobytes must not cost the controller gigabytes or minutes (whole-repo read of 2026-12-29,
// D-1 to D-3): one text named by many cells, one stream named by many directory entries, many short lines.

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"maps"
	"math/rand"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func cheapZip(t *testing.T, parts map[string][]byte) []byte {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for n, d := range parts {
		w, _ := zw.Create(n)
		w.Write(d)
	}
	zw.Close()
	return b.Bytes()
}

func cheapAlloc(f func()) (uint64, time.Duration) {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	t0 := time.Now()
	f()
	d := time.Since(t0)
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc, d
}

func TestCheapCellsODS(t *testing.T) {
	const cells, cellLen = 20, 50_000
	var x strings.Builder
	x.WriteString(`<?xml version="1.0"?><office:document-content xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" xmlns:table="urn:oasis:names:tc:opendocument:xmlns:table:1.0" xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0"><office:body><office:spreadsheet><table:table table:name="T"><table:table-row>`)
	for i := 0; i < cells; i++ {
		x.WriteString(`<table:table-cell table:number-columns-repeated="100"><text:p>` + strings.Repeat("a", cellLen) + `</text:p></table:table-cell>`)
	}
	x.WriteString(`</table:table-row></table:table></office:spreadsheet></office:body></office:document-content>`)
	data := cheapZip(t, map[string][]byte{"content.xml": []byte(x.String())})
	var text string
	alloc, d := cheapAlloc(func() { text, _, _ = odsText(data) })
	t.Logf("ODS: zip %d bytes, content.xml %d bytes -> allocated %d MB, returned text %d MB, %v", len(data), x.Len(), alloc>>20, len(text)>>20, d)
	if alloc > 64<<20 || len(text) > 4*maxDocText || len(text) < 1000 {
		t.Fatalf("allocated %d MB for %d bytes of text: want under 64 MB, and between 1,000 bytes and four documents of text", alloc>>20, len(text))
	}
}

func cheapVar(n int) []byte {
	var o []byte
	for {
		c := byte(n & 0x7F)
		n >>= 7
		if n > 0 {
			o = append(o, c|0x80)
		} else {
			return append(o, c)
		}
	}
}
func cheapRec(id int, d []byte) []byte {
	var o []byte
	if id >= 128 {
		o = append(o, byte(id&0x7F)|0x80, byte(id>>7))
	} else {
		o = append(o, byte(id))
	}
	o = append(o, cheapVar(len(d))...)
	return append(o, d...)
}
func cheapWide(s string) []byte {
	u := utf16.Encode([]rune(s))
	o := binary.LittleEndian.AppendUint32(nil, uint32(len(u)))
	for _, c := range u {
		o = binary.LittleEndian.AppendUint16(o, c)
	}
	return o
}

func TestCheapCellsXLSB(t *testing.T) {
	const cols, strLen = 2000, 50_000
	le := binary.LittleEndian
	wb := cheapRec(156, append(append(make([]byte, 8), cheapWide("rId1")...), cheapWide("S")...))
	rels := `<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="x" Target="worksheets/sheet1.bin"/></Relationships>`
	sst := cheapRec(19, append([]byte{0}, cheapWide(strings.Repeat("a", strLen))...))
	sheet := cheapRec(0, nil)
	for c := 0; c < cols; c++ {
		d := le.AppendUint32(nil, uint32(c))
		d = le.AppendUint32(d, 0)
		d = le.AppendUint32(d, 0)
		sheet = append(sheet, cheapRec(7, d)...)
	}
	data := cheapZip(t, map[string][]byte{"xl/workbook.bin": wb, "xl/_rels/workbook.bin.rels": []byte(rels), "xl/sharedStrings.bin": sst, "xl/worksheets/sheet1.bin": sheet})
	var text string
	var err error
	alloc, d := cheapAlloc(func() { text, _, err = xlsbText(data) })
	t.Logf("XLSB: zip %d bytes, parts %d bytes -> allocated %d MB, returned text %d MB, %v err=%v", len(data), len(sst)+len(sheet), alloc>>20, len(text)>>20, d, err)
	if alloc > 64<<20 || len(text) > 4*maxDocText || len(text) < 1000 {
		t.Fatalf("allocated %d MB for %d bytes of text: want under 64 MB, and between 1,000 bytes and four documents of text", alloc>>20, len(text))
	}
}

// protobuf helpers
func cheapPBV(num int, v uint64) []byte { return append(cheapVar(num<<3), cheapVar(int(v))...) }
func cheapPBB(num int, b []byte) []byte {
	return append(append(cheapVar(num<<3|2), cheapVar(len(b))...), b...)
}
func cheapIWAObj(id uint64, typ int, msg []byte) []byte {
	info := append(cheapPBV(1, uint64(typ)), cheapPBV(3, uint64(len(msg)))...)
	head := append(cheapPBV(1, id), cheapPBB(2, info)...)
	return append(append(cheapVar(len(head)), head...), msg...)
}
func cheapIWAPack(plain []byte) []byte {
	var out []byte
	for len(plain) > 0 {
		n := min(len(plain), 1<<20)
		blk := cheapVar(n)
		blk = append(blk, 62<<2, byte(n-1), byte((n-1)>>8), byte((n-1)>>16))
		blk = append(blk, plain[:n]...)
		out = append(out, 0, byte(len(blk)), byte(len(blk)>>8), byte(len(blk)>>16))
		out = append(out, blk...)
		plain = plain[n:]
	}
	return out
}

func TestCheapCellsNumbers(t *testing.T) {
	const strLen, rows = 100_000, 3
	// string list 10: entry key 1
	list := cheapPBB(3, append(cheapPBV(1, 1), cheapPBB(3, []byte(strings.Repeat("a", strLen)))...))
	// one cell: version 5, type 3 (text), flags 8 (string id), sid 1
	cell := make([]byte, 16)
	cell[0], cell[1] = 5, 3
	binary.LittleEndian.PutUint32(cell[8:], 8)
	binary.LittleEndian.PutUint32(cell[12:], 1)
	offs := make([]byte, 2*1000) // every column points at offset 0
	var tile []byte
	for r := 0; r < rows; r++ {
		tile = append(tile, cheapPBB(5, append(append(cheapPBV(1, uint64(r)), cheapPBB(6, cell)...), cheapPBB(7, offs)...))...)
	}
	ref := func(id uint64) []byte { return cheapPBV(1, id) }
	store := append(cheapPBB(3, cheapPBB(1, cheapPBB(2, ref(20)))), cheapPBB(4, ref(10))...)
	table := append(cheapPBB(4, store), cheapPBB(8, []byte("T"))...)
	plain := append(append(cheapIWAObj(10, iwaDataList, list), cheapIWAObj(20, iwaTile, tile)...), cheapIWAObj(30, iwaTable, table)...)
	data := cheapZip(t, map[string][]byte{"Index/Tables/x.iwa": cheapIWAPack(plain)})
	var text string
	var err error
	alloc, d := cheapAlloc(func() { text, _, err = iworkText(data, "numbers") })
	t.Logf("IWORK: zip %d bytes, unpacked part %d bytes, %d rows -> allocated %d MB, returned text %d MB, %v err=%v", len(data), len(plain), rows, alloc>>20, len(text)>>20, d, err)
	if alloc > 64<<20 || len(text) > 4*maxDocText || len(text) < 1000 {
		t.Fatalf("allocated %d MB for %d bytes of text: want under 64 MB, and between 1,000 bytes and four documents of text", alloc>>20, len(text))
	}
}

// Rows that all give the same row number each cost their text again.
func TestCheapCellsNumbersOneRowNumber(t *testing.T) {
	const strLen, rows = 100_000, 2000
	// string list 10: entry key 1
	list := cheapPBB(3, append(cheapPBV(1, 1), cheapPBB(3, []byte(strings.Repeat("a", strLen)))...))
	// one cell: version 5, type 3 (text), flags 8 (string id), sid 1
	cell := make([]byte, 16)
	cell[0], cell[1] = 5, 3
	binary.LittleEndian.PutUint32(cell[8:], 8)
	binary.LittleEndian.PutUint32(cell[12:], 1)
	offs := make([]byte, 2*1000) // every column points at offset 0
	var tile []byte
	for r := 0; r < rows; r++ {
		tile = append(tile, cheapPBB(5, append(append(cheapPBV(1, 0), cheapPBB(6, cell)...), cheapPBB(7, offs)...))...)
	}
	ref := func(id uint64) []byte { return cheapPBV(1, id) }
	store := append(cheapPBB(3, cheapPBB(1, cheapPBB(2, ref(20)))), cheapPBB(4, ref(10))...)
	table := append(cheapPBB(4, store), cheapPBB(8, []byte("T"))...)
	plain := append(append(cheapIWAObj(10, iwaDataList, list), cheapIWAObj(20, iwaTile, tile)...), cheapIWAObj(30, iwaTable, table)...)
	data := cheapZip(t, map[string][]byte{"Index/Tables/x.iwa": cheapIWAPack(plain)})
	var text string
	var err error
	alloc, d := cheapAlloc(func() { text, _, err = iworkText(data, "numbers") })
	t.Logf("IWORK: zip %d bytes, unpacked part %d bytes, %d rows -> allocated %d MB, returned text %d MB, %v err=%v", len(data), len(plain), rows, alloc>>20, len(text)>>20, d, err)
	if alloc > 64<<20 || len(text) > 4*maxDocText || len(text) < 1000 {
		t.Fatalf("allocated %d MB for %d bytes of text: want under 64 MB, and between 1,000 bytes and four documents of text", alloc>>20, len(text))
	}
}

func TestMsgTimeReadsOneStreamOnce(t *testing.T) {
	for _, c := range []struct{ n, streamSect int }{{500, 4096}, {1000, 4096}, {1000, 8192}} {
		le := binary.LittleEndian
		const ss = 512
		dirSect := (c.n*128 + ss - 1) / ss
		total := c.streamSect + dirSect
		fatSect := (total + 200) / 127
		total += fatSect
		// layout: [fat sectors][stream][dir]
		file := make([]byte, ss*(1+total))
		copy(file, oleMagic)
		le.PutUint16(file[0x1E:], 9)
		le.PutUint32(file[0x38:], 4096)
		le.PutUint32(file[0x3C:], oleEndOfChain)
		le.PutUint32(file[0x44:], oleEndOfChain)
		for i := 0; i < 109; i++ {
			v := uint32(oleFreeSect)
			if i < fatSect {
				v = uint32(i)
			}
			le.PutUint32(file[0x4C+4*i:], v)
		}
		fat := make([]uint32, fatSect*128)
		for i := range fat {
			fat[i] = oleFreeSect
		}
		streamStart, dirStart := fatSect, fatSect+c.streamSect
		for i := 0; i < c.streamSect; i++ {
			fat[streamStart+i] = uint32(streamStart + i + 1)
		}
		fat[streamStart+c.streamSect-1] = oleEndOfChain
		for i := 0; i < dirSect; i++ {
			fat[dirStart+i] = uint32(dirStart + i + 1)
		}
		fat[dirStart+dirSect-1] = oleEndOfChain
		for i, v := range fat {
			le.PutUint32(file[ss+4*i:], v)
		}
		le.PutUint32(file[0x30:], uint32(dirStart))
		entry := func(i int, name string, typ byte, start uint32, size uint64, right, child uint32) {
			e := file[ss*(1+dirStart)+128*i:]
			u := utf16.Encode([]rune(name))
			for k, ch := range u {
				le.PutUint16(e[2*k:], ch)
			}
			le.PutUint16(e[64:], uint16(2*len(u)+2))
			e[66] = typ
			le.PutUint32(e[68:], oleFreeSect)
			le.PutUint32(e[72:], right)
			le.PutUint32(e[76:], child)
			le.PutUint32(e[116:], start)
			le.PutUint64(e[120:], size)
		}
		entry(0, "Root Entry", 5, oleEndOfChain, 0, oleFreeSect, 1)
		entry(1, "__substg1.0_0037001F", 2, oleEndOfChain, 0, 2, oleFreeSect)
		for i := 2; i < c.n; i++ {
			r := uint32(i + 1)
			if i == c.n-1 {
				r = oleFreeSect
			}
			entry(i, "__properties_version1.0", 2, uint32(streamStart), uint64(c.streamSect*ss), r, oleFreeSect)
		}
		t0 := time.Now()
		_, err := msgText(file)
		took := time.Since(t0)
		t.Logf("MSG: file %d KB, %d directory entries naming one %d KB stream -> %v (err=%v)", len(file)>>10, c.n, c.streamSect*ss>>10, time.Since(t0), err)
		if took > time.Second {
			t.Fatalf("%d entries naming one stream took %v: the stream is read once, so well under a second", c.n, took)
		}
	}
}

func TestLostLinesManyShort(t *testing.T) {
	const n = 40000
	before, after := make([]docLine, n), make([]docLine, n)
	for i := range before {
		before[i] = docLineOf(fmt.Sprintf("alpha%d", i))
		after[i] = docLineOf(fmt.Sprintf("omega%d one two three four five", i))
	}
	t0 := time.Now()
	lost, _ := lostLines(before, after)
	if took := time.Since(t0); took > 6*time.Second || len(lost) != n {
		t.Fatalf("%d short lines, none kept: %v and %d lost, want under 6 s and all lost", n, took, len(lost))
	}
}

// lostShortOld is the last step of lostLines as it was, walking to the nearest kept neighbours for every line.
func lostShortOld(before, after []docLine, lost []int, kept map[int]int) []int {
	taken := map[int]bool{}
	for _, j := range kept {
		taken[j] = true
	}
	return slices.DeleteFunc(lost, func(i int) bool {
		if l := before[i]; l.row || len(l.toks) > 4 {
			return false
		}
		from, to := -1, len(after)
		for p := i - 1; p >= 0; p-- {
			if j, ok := kept[p]; ok {
				from = j
				break
			}
		}
		for n := i + 1; n < len(before); n++ {
			if j, ok := kept[n]; ok {
				to = j
				break
			}
		}
		for j := from + 1; j < to; j++ {
			if !taken[j] && !after[j].row && len(after[j].toks) <= 4 {
				kept[i], taken[j] = j, true
				return true
			}
		}
		return false
	})
}

// The quick way of placing short lines gives what the slow one gave, on random documents.
func TestLostLinesShortSameAsBefore(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	line := func() docLine {
		words := make([]string, 1+rng.Intn(7))
		for i := range words {
			words[i] = fmt.Sprint("w", rng.Intn(60))
		}
		return docLineOf(strings.Join(words, " "))
	}
	for round := 0; round < 400; round++ {
		before := make([]docLine, rng.Intn(40))
		for i := range before {
			before[i] = line()
		}
		var after []docLine
		for _, l := range before { // some kept, some changed, some dropped, some moved
			switch rng.Intn(5) {
			case 0:
			case 1, 2:
				after = append(after, line())
			default:
				after = append(after, l)
			}
		}
		if len(after) > 1 && rng.Intn(3) == 0 {
			i, j := rng.Intn(len(after)), rng.Intn(len(after))
			after[i], after[j] = after[j], after[i]
		}
		lost, kept := lostNear(before, after)
		wantKept := maps.Clone(kept)
		wantLost := lostShortOld(before, after, slices.Clone(lost), wantKept)
		lost = placeShort(before, after, lost, kept)
		if !slices.Equal(lost, wantLost) || !maps.Equal(kept, wantKept) {
			t.Fatalf("round %d: lost %v kept %v, the slow way gave lost %v kept %v", round, lost, kept, wantLost, wantKept)
		}
	}
}
