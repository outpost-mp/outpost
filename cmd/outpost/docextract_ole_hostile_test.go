package main

import (
	"bytes"
	"encoding/binary"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// Hostile files found by the review of the Office 97-2003 readers (2026-12-12).

// mkCFB builds a minimal version 3 compound file with one stream of at least 4096 bytes.
func mkCFB(name string, stream []byte) []byte {
	le := binary.LittleEndian
	for len(stream)%512 != 0 || len(stream) < 4096 {
		stream = append(stream, 0)
	}
	ns := len(stream) / 512
	// sectors: 0 = FAT(s), then dir, then stream
	nfat := (ns + 2 + 127) / 128
	total := nfat + 1 + ns
	for (total+127)/128 > nfat {
		nfat++
		total = nfat + 1 + ns
	}
	h := make([]byte, 512)
	copy(h, oleMagic)
	le.PutUint16(h[0x1E:], 9)
	le.PutUint32(h[0x30:], uint32(nfat))
	le.PutUint32(h[0x38:], 4096)
	le.PutUint32(h[0x3C:], oleEndOfChain)
	le.PutUint32(h[0x44:], oleEndOfChain)
	for i := 0; i < 109; i++ {
		v := uint32(oleFreeSect)
		if i < nfat {
			v = uint32(i)
		}
		le.PutUint32(h[0x4C+4*i:], v)
	}
	fat := make([]byte, nfat*512)
	for i := range nfat * 128 {
		le.PutUint32(fat[4*i:], oleFreeSect)
	}
	for i := 0; i < nfat; i++ {
		le.PutUint32(fat[4*i:], 0xFFFFFFFD)
	}
	le.PutUint32(fat[4*nfat:], oleEndOfChain)
	for i := 0; i < ns; i++ {
		v := uint32(nfat + 2 + i)
		if i == ns-1 {
			v = oleEndOfChain
		}
		le.PutUint32(fat[4*(nfat+1+i):], v)
	}
	dir := make([]byte, 512)
	putName := func(e []byte, s string) {
		u := utf16.Encode([]rune(s))
		for i, c := range u {
			le.PutUint16(e[2*i:], c)
		}
		le.PutUint16(e[64:], uint16(2*len(u)+2))
	}
	putName(dir[0:], "Root Entry")
	dir[66] = 5
	le.PutUint32(dir[116:], oleEndOfChain)
	putName(dir[128:], name)
	dir[128+66] = 2
	le.PutUint32(dir[128+116:], uint32(nfat+1))
	le.PutUint32(dir[128+120:], uint32(len(stream)))
	out := append(h, fat...)
	out = append(out, dir...)
	return append(out, stream...)
}

func rec(typ uint16, d []byte) []byte {
	b := make([]byte, 4, 4+len(d))
	binary.LittleEndian.PutUint16(b, typ)
	binary.LittleEndian.PutUint16(b[2:], uint16(len(d)))
	return append(b, d...)
}

// A lone cell far down a sheet that 200 sheet entries all name must not cost a grid scan per sheet.
func TestOffice97HostileGrid(t *testing.T) {
	le := binary.LittleEndian
	bof := rec(0x0809, []byte{0, 6, 0x10, 0, 0, 0, 0, 0})
	var g bytes.Buffer
	g.Write(bof)
	nSheets := 200
	bsLen := 4 + 8 + 1
	sheetPos := len(bof) + nSheets*bsLen + 4
	for i := 0; i < nSheets; i++ {
		d := make([]byte, 9)
		le.PutUint32(d, uint32(sheetPos))
		d[6] = 1
		d[8] = 'A'
		g.Write(rec(0x0085, d))
	}
	g.Write(rec(0x000A, nil))
	if g.Len() != sheetPos {
		t.Fatal(g.Len(), sheetPos)
	}
	g.Write(bof)
	rk := make([]byte, 10)
	le.PutUint16(rk, 65535)
	le.PutUint16(rk[2:], 199)
	le.PutUint32(rk[6:], 2<<2|2)
	g.Write(rec(0x027E, rk))
	g.Write(rec(0x000A, nil))
	f := mkCFB("Workbook", g.Bytes())
	st := time.Now()
	s, _, err := xlsText(f)
	if err != nil || !strings.Contains(s, "2") || time.Since(st) > 2*time.Second {
		t.Fatalf("%v %v %q", time.Since(st), err, s[:min(len(s), 80)])
	}
}

// A Prc with a negative size must not walk in place forever.
func TestOffice97HostileClx(t *testing.T) {
	b := office97(t, "memo.doc")
	f, _ := openOLE(b)
	wd := f.stream("WordDocument")
	tbl := f.stream("0Table")
	if binary.LittleEndian.Uint16(wd[0x0A:])&0x200 != 0 {
		tbl = f.stream("1Table")
	}
	fc := binary.LittleEndian.Uint32(wd[0x1A2:])
	clx := tbl[fc : fc+12]
	i := bytes.Index(b, clx)
	b[i] = 0x01
	b[i+1], b[i+2] = 0xFD, 0xFF // cbGrpprl = -3
	done := make(chan struct{})
	go func() { docText(b); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Error("docText hangs on Prc with cbGrpprl = -3")
	}
}

// One long shared string named by 40,000 cells must not be copied per cell.
func TestOffice97HostileSST(t *testing.T) {
	le := binary.LittleEndian
	bof := rec(0x0809, []byte{0, 6, 0x10, 0, 0, 0, 0, 0})
	var g bytes.Buffer
	g.Write(bof)
	// SST with one 8000-char string containing a tab
	sst := make([]byte, 8+3+8000)
	le.PutUint32(sst[4:], 1)
	le.PutUint16(sst[8:], 8000)
	for i := 11; i < len(sst); i++ {
		sst[i] = 'x'
	}
	sst[11] = '\t'
	g.Write(rec(0x00FC, sst))
	bsPos := g.Len()
	d := make([]byte, 9)
	d[6] = 1
	d[8] = 'A'
	g.Write(rec(0x0085, d))
	g.Write(rec(0x000A, nil))
	le.PutUint32(g.Bytes()[bsPos+4:], uint32(g.Len()))
	g.Write(bof)
	cells := 40000
	for i := 0; i < cells; i++ {
		c := make([]byte, 10)
		le.PutUint16(c, uint16(i/200))
		le.PutUint16(c[2:], uint16(i%200))
		g.Write(rec(0x00FD, c))
	}
	g.Write(rec(0x000A, nil))
	f := mkCFB("Workbook", g.Bytes())
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	st := time.Now()
	s, _, err := xlsText(f)
	runtime.ReadMemStats(&m1)
	if err != nil || len(s) > maxDocText+maxDocText/2 || (m1.TotalAlloc-m0.TotalAlloc)>>20 > 200 || time.Since(st) > 5*time.Second {
		t.Fatalf("%v out=%d alloc=%dMB %v", err, len(s), (m1.TotalAlloc-m0.TotalAlloc)>>20, time.Since(st))
	}
}
