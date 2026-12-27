package main

import (
	"bytes"
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSnappyBlock(t *testing.T) {
	// "abcabcabcabcX": a 3-byte literal, a copy of 9 from 3 back (it overlaps itself), a 1-byte literal.
	src := []byte{13, 2 << 2, 'a', 'b', 'c', 1 | (9-4)<<2, 3, 0 << 2, 'X'}
	got, err := snappyBlock(src, 100)
	if err != nil || string(got) != "abcabcabcabcX" {
		t.Fatalf("got %q, %v", got, err)
	}
	// A 2-byte offset copy, and a literal with its length in the next byte.
	long := bytes.Repeat([]byte("z"), 70)
	src = append([]byte{74, 60 << 2, 69}, long...)
	src = append(src, 2|(4-1)<<2, 70, 0)
	if got, err = snappyBlock(src, 100); err != nil || len(got) != 74 {
		t.Fatalf("got %d bytes, %v", len(got), err)
	}
	for name, bad := range map[string][]byte{
		"too big":           {200, 1, 0},
		"copy before start": {4, 1 | 0<<2, 9},
		"past the length":   {2, 2 << 2, 'a', 'b', 'c'},
		"cut literal":       {5, 4 << 2, 'a'},
	} {
		if _, err := snappyBlock(bad, 100); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// testdata/iwork-stock.numbers.gz: a Numbers file written by the numbers-parser package from its blank document (saved by
// Numbers itself), cut down to the document, calculation and table parts. The lab's live.read-apple check sends the same file.
func TestNumbersFixture(t *testing.T) {
	data := gunzipTestdata(t, "testdata/iwork-stock.numbers.gz")
	text, info, err := extractDocument("stock.numbers", data)
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != "numbers" || info.Pages != 2 {
		t.Fatalf("info = %+v", info)
	}
	for _, want := range []string{
		"[sheet Stock, table Parts]\nPart\tCount\tPrice\tIn stock\tChecked\nHinge\t37\t2.75\tTRUE\t2026-03-09 14:30:00\nLatch\t12\t0.125\tFALSE\nTromsø & co\t-4\t1000000\n",
		"[sheet Notes, table Remarks]\nThe offsite is in Bergen",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Caption") {
		t.Fatalf("placeholder text was kept:\n%s", text)
	}
	if block := docBlock(info, text); !strings.Contains(block, "2 sheets") {
		t.Fatalf("block header: %.200s", block)
	}
	for i := 0; i < len(data); i += 13 { // cut or damaged anywhere, the reader must not panic
		_, _, _ = extractDocument("cut.numbers", data[:i])
		bad := append([]byte(nil), data...)
		bad[i] ^= 0x5A
		_, _, _ = extractDocument("bad.numbers", bad)
	}
}

// iwaPart packs objects as one uncompressed-literal Snappy chunk, for tests.
func iwaPart(objs ...[]byte) string {
	plain := bytes.Join(objs, nil)
	block := pbVar(nil, uint64(len(plain)))
	for len(plain) > 0 {
		n := min(len(plain), 60)
		block = append(append(block, byte(n-1)<<2), plain[:n]...)
		plain = plain[n:]
	}
	return string(append([]byte{0, byte(len(block)), byte(len(block) >> 8), byte(len(block) >> 16)}, block...))
}

func pbVar(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func pbBytes(num int, d []byte) []byte {
	return append(pbVar(pbVar(nil, uint64(num)<<3|2), uint64(len(d))), d...)
}

func pbInt(num int, v uint64) []byte { return pbVar(pbVar(nil, uint64(num)<<3), v) }

func iwaObject(id uint64, typ int, msg []byte) []byte {
	info := append(pbInt(1, uint64(typ)), pbInt(3, uint64(len(msg)))...)
	head := append(pbInt(1, id), pbBytes(2, info)...)
	return append(append(pbVar(nil, uint64(len(head))), head...), msg...)
}

func iwaStorageMsg(kind int, text string) []byte {
	return append(pbInt(1, uint64(kind)), pbBytes(3, []byte(text))...)
}

func TestPagesAndKeynoteText(t *testing.T) {
	pages := testZip(map[string]string{"Index/Document.iwa": iwaPart(
		iwaObject(10, iwaStorage, iwaStorageMsg(3, "A side box")),
		iwaObject(11, iwaStorage, iwaStorageMsg(0, "The offsite is in Tromsø. Second line￼")),
		iwaObject(12, iwaStorage, iwaStorageMsg(5, "a table cell")),
	)})
	text, info, err := extractDocument("memo.pages", pages)
	if err != nil || info.Kind != "pages" {
		t.Fatalf("%v %+v", err, info)
	}
	if text != "The offsite is in Tromsø.\nSecond line\nA side box" {
		t.Fatalf("pages text = %q", text)
	}
	key := testZip(map[string]string{
		"Index/MasterSlide-1.iwa": iwaPart(iwaObject(1, iwaStorage, iwaStorageMsg(3, "Title Text"))),
		"Index/Slide-7.iwa": iwaPart(
			iwaObject(20, iwaStorage, iwaStorageMsg(3, "Wifi password is HERON-42")),
			iwaObject(21, iwaStorage, iwaStorageMsg(3, "Title Text")),
			iwaObject(22, iwaStorage, iwaStorageMsg(4, "say hello")),
		),
	})
	text, info, err = extractDocument("deck.key", key)
	if err != nil || info.Pages != 1 {
		t.Fatalf("%v %+v", err, info)
	}
	if text != "[slide 1]\nWifi password is HERON-42\n[notes] say hello" {
		t.Fatalf("keynote text = %q", text)
	}
	for name, files := range map[string]map[string]string{
		"before 2013": {"index.apxl": "<x/>"},
		"not a":       {"a.txt": "x"},
	} {
		if _, _, err := extractDocument("x.key", testZip(files)); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestIwaDecimal(t *testing.T) {
	enc := func(m uint64, exp int, neg bool) []byte {
		b := make([]byte, 16)
		for i := 0; i < 8; i++ {
			b[i] = byte(m >> (8 * i))
		}
		e := exp + 0x1820
		b[14], b[15] = byte(e<<1), byte(e>>7)
		if neg {
			b[15] |= 0x80
		}
		return b
	}
	for want, b := range map[string][]byte{"37": enc(37, 0, false), "-4.5": enc(45, -1, true), "0.125": enc(125, -3, false), "1200": enc(12, 2, false), "0": enc(0, 0, false)} {
		if got := iwaDecimal(b); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestHEICIsNamed(t *testing.T) {
	heic := append([]byte{0, 0, 0, 0x18}, []byte("ftypheic\x00\x00\x00\x00mif1heic")...)
	_, err := decodeImages([]imageUpload{{Name: "IMG_1.HEIC", Data: base64.StdEncoding.EncodeToString(heic)}})
	if err == nil || !strings.Contains(err.Error(), "HEIC photo") || !strings.Contains(err.Error(), "JPEG") {
		t.Fatalf("err = %v", err)
	}
	if isHEIC([]byte("\x00\x00\x00\x18ftypmp42____")) {
		t.Fatal("an MP4 is not a HEIC photo")
	}
}

// Real files from a folder given by OUTPOST_IWORK_SAMPLES (not in the repo): each is read and logged; a file in the
// format from before 2013 must say so.
func TestIworkSamples(t *testing.T) {
	dir := os.Getenv("OUTPOST_IWORK_SAMPLES")
	if dir == "" {
		t.Skip("OUTPOST_IWORK_SAMPLES not set")
	}
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		data, err := os.ReadFile(dir + "/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		text, info, err := extractDocumentMax(f.Name(), data, 64<<20, maxDocText)
		if err != nil {
			if !strings.Contains(err.Error(), "before 2013") {
				t.Errorf("%s: %v", f.Name(), err)
			}
			continue
		}
		t.Logf("%s (%d):\n%.1500s", f.Name(), info.Pages, text)
	}
}

func FuzzIwork(f *testing.F) {
	f.Add([]byte(iwaPart(iwaObject(11, iwaStorage, iwaStorageMsg(0, "hello")))))
	f.Fuzz(func(t *testing.T, part []byte) {
		_, _, _ = extractDocument("f.numbers", testZip(map[string]string{"Index/Document.iwa": string(part)}))
	})
}

// A crafted file must not buy much work with few bytes: chunks that claim 64 MB and give one byte, and a table whose
// tile list names one tile thousands of times.
func TestIworkCraftedIsCheap(t *testing.T) {
	var part []byte
	for i := 0; i < 2000; i++ { // each chunk: claims 64 MB, holds a 1-byte literal
		block := append(pbVar(nil, 64<<20), 0, 'x')
		part = append(part, 0, byte(len(block)), 0, 0)
		part = append(part, block...)
	}
	start := time.Now()
	if _, _, err := extractDocument("bomb.numbers", testZip(map[string]string{"Index/Document.iwa": string(part)})); err == nil {
		t.Fatal("no error")
	}
	var refs []byte
	for i := 0; i < 5000; i++ {
		refs = append(refs, pbBytes(1, pbBytes(2, pbInt(1, 50)))...)
	}
	rowInfo := append(pbInt(1, 0), pbBytes(6, make([]byte, 64))...)
	rowInfo = append(rowInfo, pbBytes(7, bytes.Repeat([]byte{0xFF, 0xFF}, 255))...)
	tile := bytes.Repeat(pbBytes(5, rowInfo), 2000)
	table := append(pbBytes(8, []byte("T")), pbBytes(4, pbBytes(3, refs))...)
	doc := testZip(map[string]string{"Index/Document.iwa": iwaPart(iwaObject(50, iwaTile, tile), iwaObject(51, iwaTable, table),
		iwaObject(52, iwaStorage, iwaStorageMsg(0, "kept")))})
	text, _, err := extractDocument("refs.numbers", doc)
	if err != nil || !strings.Contains(text, "kept") {
		t.Fatalf("%v %q", err, text)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("crafted files took %v", d)
	}
}
