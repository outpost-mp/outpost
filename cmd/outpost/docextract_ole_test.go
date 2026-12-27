package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

// The fixtures were written by LibreOffice from plain text, CSV and a three-slide presentation (testdata/office97-*.gz).
func office97(t *testing.T, name string) []byte {
	t.Helper()
	f, err := os.Open("testdata/office97-" + name + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestOffice97Readers(t *testing.T) {
	for _, c := range []struct {
		name, kind string
		want       []string
		not        []string
	}{
		{"memo.doc", "doc", []string{"Quarterly memo", "The offsite is in Tromsø this year.", "Budget: 4 200 kroner."}, nil},
		{"table.doc", "doc", []string{"Before table\nName\tAge\nAnn\t41\nAfter bold table\nPage link text"}, []string{"HYPERLINK"}},
		{"stock.xls", "xls", []string{"[sheet ", "Part\tCount\tPrice", "Hinge\t37\t2.5", "Long text with ümlaut\t1\t0.125"}, nil},
		{"calc.xls", "xls", []string{"Bolts\t12\t0.5\t6", "Nuts\t30\t0.25\t7.5", "Sum\t\t\t13.5"}, []string{"=B2"}},
		{"deck.ppt", "ppt", []string{"[slide 1]\nRoadmap 2027", "[slide 2]\nThe launch city is LISBON", "[slide 3]\nWifi password is HERON-42"}, []string{"Click to edit"}},
	} {
		text, info, err := extractDocument(c.name, office97(t, c.name))
		if err != nil || info.Kind != c.kind {
			t.Fatalf("%s: %v %+v", c.name, err, info)
		}
		for _, w := range c.want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: missing %q in %q", c.name, w, text)
			}
		}
		for _, w := range c.not {
			if strings.Contains(text, w) {
				t.Errorf("%s: has %q in %q", c.name, w, text)
			}
		}
	}
}

// Damaged, truncated and hostile compound files fail with an error, never a panic or a hang.
func TestOffice97Damaged(t *testing.T) {
	for _, name := range []string{"memo.doc", "stock.xls", "deck.ppt"} {
		good := office97(t, name)
		for _, n := range []int{0, 8, 511, 512, 1024, len(good) / 2, len(good) - 1} {
			extractDocument(name, good[:n])
		}
		// Flip bytes all over the file, a few at a time.
		for i := 0; i < 400; i++ {
			b := bytes.Clone(good)
			for k := 0; k < 4; k++ {
				p := (i*7919 + k*104729) % len(b)
				b[p] ^= byte(0x5A + i + k)
			}
			extractDocument(name, b)
		}
	}
	// A sector chain that loops back on itself.
	b := office97(t, "memo.doc")
	fat := (int(b[0x4C]) | int(b[0x4D])<<8 | int(b[0x4E])<<16 | int(b[0x4F])<<24 + 1) * 512
	dirSect := int(b[0x30]) | int(b[0x31])<<8
	b[fat+4*dirSect], b[fat+4*dirSect+1], b[fat+4*dirSect+2], b[fat+4*dirSect+3] = byte(dirSect), byte(dirSect>>8), 0, 0
	if _, _, err := extractDocument("memo.doc", b); err == nil {
		t.Fatal("a looping directory chain was read")
	}
	if _, _, err := extractDocument("x.doc", []byte("not a compound file \x00\x01\x02\xff and not text")); err == nil {
		t.Fatal("noise read as .doc")
	}
}

func FuzzOffice97(f *testing.F) {
	for _, n := range []string{"memo.doc", "stock.xls", "calc.xls", "deck.ppt", "table.doc", "cells.doc"} {
		gz, _ := os.ReadFile("testdata/office97-" + n + ".gz")
		z, _ := gzip.NewReader(bytes.NewReader(gz))
		b, _ := io.ReadAll(z)
		f.Add(n[strings.LastIndex(n, "."):], b)
	}
	list := pptRec(0x0F, 0x03E8, pptRec(0x0F, 0x0FF0, pptEntry(1, "Title")))
	drawn := pptDrawn(pptSlide, "Text box")
	at := uint32(len(list))
	dir := pptRec(0, 0x1772, le32(1|1<<20, at))
	edit := pptRec(0, 0x0FF5, le32(0, 0, 0, at+uint32(len(drawn)), 1, 5, 0))
	f.Add(".ppt", pptFile(slices.Concat(list, drawn, dir, edit), pptRec(0, 0x0FF6, le32(20, 0xE391C05F, at+uint32(len(drawn)+len(dir))))))
	f.Add(".ppt", pptFile(slices.Concat(list, drawn), nil))
	f.Fuzz(func(t *testing.T, ext string, data []byte) {
		if ext != ".doc" && ext != ".xls" && ext != ".ppt" {
			ext = ".doc"
		}
		extractDocument("f"+ext, data)
	})
}
