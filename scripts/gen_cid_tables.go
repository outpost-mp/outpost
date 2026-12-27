//go:build ignore

// Writes internal/pdf/cidtables from Adobe's CMaps "Adobe-<ordering>-UCS2", which give the Unicode text of each glyph
// number (CID) of its four Chinese, Japanese and Korean character collections. They are in the Debian and Ubuntu package
// poppler-data, and at https://github.com/adobe-type-tools/mapping-resources-pdf (BSD-3-Clause).
//
//	go run scripts/gen_cid_tables.go /usr/share/poppler/cMap
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

var (
	section = regexp.MustCompile(`(?s)beginbf(char|range)(.*?)endbf`)
	hexWord = regexp.MustCompile(`<([0-9A-Fa-f]+)>`)
)

// text is the first character of a value written as UTF-16, 0 for "unknown".
func text(s string) rune {
	var u []uint16
	for ; len(s) >= 4; s = s[4:] {
		n, err := strconv.ParseUint(s[:4], 16, 16)
		if err != nil {
			log.Fatal(err)
		}
		u = append(u, uint16(n))
	}
	r := utf16.Decode(u)
	// Unknown, or nothing to show: a control character, or one of private use, which no other program can read.
	if len(r) == 0 || r[0] == 0xFFFD || r[0] < ' ' || r[0] >= 0xE000 && r[0] < 0xF900 {
		return 0
	}
	return r[0]
}

func number(s string) int {
	n, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		log.Fatal(err)
	}
	return int(n)
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("give the folder of the CMaps")
	}
	for _, ordering := range []string{"CNS1", "GB1", "Japan1", "Korea1"} {
		name := "Adobe-" + ordering + "-UCS2"
		data, err := os.ReadFile(filepath.Join(os.Args[1], "Adobe-"+ordering, name))
		if err != nil {
			log.Fatal(err)
		}
		var table []rune
		set := func(cid int, r rune) {
			for len(table) <= cid {
				table = append(table, 0)
			}
			table[cid] = r
		}
		for _, m := range section.FindAllStringSubmatch(string(data), -1) {
			if strings.Contains(m[2], "[") {
				log.Fatal("a list of values: not expected in " + name)
			}
			words := hexWord.FindAllStringSubmatch(m[2], -1)
			size := 2
			if m[1] == "range" {
				size = 3
			}
			for ; len(words) >= size; words = words[size:] {
				low, high := number(words[0][1]), number(words[0][1])
				if size == 3 {
					high = number(words[1][1])
				}
				for c := low; c <= high; c++ {
					r := text(words[size-1][1])
					if r != 0 {
						r += rune(c - low)
					}
					set(c, r)
				}
			}
		}
		// Each value is written as its distance from one more than the value before: long runs become zeros.
		var raw []byte
		last := rune(0)
		for _, r := range table {
			raw = binary.AppendVarint(raw, int64(r-last-1))
			last = r
		}
		var out bytes.Buffer
		z, _ := gzip.NewWriterLevel(&out, gzip.BestCompression)
		z.Write(raw)
		z.Close()
		path := filepath.Join("internal/pdf/cidtables", ordering+".gz")
		if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
			log.Fatal(err)
		}
		log.Printf("%s: %d glyph numbers, %d bytes", path, len(table), out.Len())
	}
}
