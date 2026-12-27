// The text of a font whose codes are only the numbers of its glyphs, and that has no table from them to letters. Many
// Chinese, Japanese and Korean files are like this. Two things still tell the letters: the name of the collection the
// numbers are those of, for Adobe's four, and the font program itself, when it is a TrueType font that kept its table
// from letters to glyphs.

package pdf

import (
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/binary"
	"io"
	"sync"
)

//go:embed cidtables/*.gz
var cidFiles embed.FS

// cidTables holds the tables once read: what each glyph number of a collection stands for.
var cidTables = map[string]func() []rune{
	"CNS1":   sync.OnceValue(func() []rune { return readCIDTable("CNS1") }),
	"GB1":    sync.OnceValue(func() []rune { return readCIDTable("GB1") }),
	"Japan1": sync.OnceValue(func() []rune { return readCIDTable("Japan1") }),
	"Korea1": sync.OnceValue(func() []rune { return readCIDTable("Korea1") }),
}

// readCIDTable reads a table of scripts/gen_cid_tables.go.
func readCIDTable(ordering string) []rune {
	packed, err := cidFiles.ReadFile("cidtables/" + ordering + ".gz")
	if err != nil {
		return nil
	}
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil
	}
	data, err := io.ReadAll(z)
	if err != nil {
		return nil
	}
	var table []rune
	last := rune(0)
	for len(data) > 0 {
		d, n := binary.Varint(data)
		if n <= 0 {
			break
		}
		data = data[n:]
		last += rune(d) + 1
		table = append(table, last)
	}
	return table
}

// CIDLetters returns what tells the letter of a glyph number (CID) of a font of more than one byte per code, 0 where it
// does not. It gives nil when nothing is known, or when the font's codes are not glyph numbers: the caller has the number
// from the code itself (Identity) or from Charset.Next.
func CIDLetters(font Value) func(cid int) rune {
	enc := font.Key("Encoding")
	identity := func(n string) bool { return n == "Identity-H" || n == "Identity-V" }
	switch {
	case enc.Kind() != Stream:
		if !identity(enc.Name()) {
			return nil
		}
	case !identity(enc.Key("CMapName").Name()) && readCodeMap(enc) == nil: // the codes are not the numbers, and which are is not known
		return nil
	}
	d := font.Key("DescendantFonts").Index(0)
	info := d.Key("CIDSystemInfo")
	if load := cidTables[info.Key("Ordering").Text()]; load != nil && info.Key("Registry").Text() == "Adobe" {
		table := load()
		return func(cid int) rune {
			if cid < 0 || cid >= len(table) {
				return 0
			}
			return table[cid]
		}
	}
	program := d.Key("FontDescriptor").Key("FontFile2")
	if d.Key("Subtype").Name() != "CIDFontType2" || program.Kind() != Stream {
		return nil
	}
	letters := program.glyphLetters()
	if len(letters) == 0 {
		return nil
	}
	var gids []byte // two bytes for each CID; without it the two numbers are the same
	if m := d.Key("CIDToGIDMap"); m.Kind() == Stream {
		gids, _ = io.ReadAll(io.LimitReader(m.Reader(), 2<<16))
	}
	return func(cid int) rune {
		if gids != nil {
			if cid < 0 || cid >= len(gids)/2 {
				return 0
			}
			cid = int(binary.BigEndian.Uint16(gids[2*cid:]))
		}
		return letters[cid]
	}
}

const (
	maxFontProgram = 32 << 20 // of one font; whole Chinese fonts are about 20 MB
	maxGlyphBytes  = 96 << 20 // of font programs read for one document
	maxGlyphsKept  = 1 << 20  // letters kept for one document
	maxMapped      = 1 << 18  // letters looked at in one font's table
)

// glyphLetters reads which letter each glyph of a TrueType font program is, once for each program of the document.
func (v Value) glyphLetters() map[int]rune {
	r, id := v.r, v.ptr.id
	if m, ok := r.glyphMaps[id]; ok {
		return m
	}
	if r.glyphsKept >= maxGlyphsKept || r.glyphBytes >= maxGlyphBytes {
		return nil
	}
	data, _ := io.ReadAll(io.LimitReader(v.Reader(), int64(min(maxFontProgram, maxGlyphBytes-r.glyphBytes))))
	r.glyphBytes += len(data)
	m := trueTypeLetters(data)
	if r.glyphMaps == nil {
		r.glyphMaps = map[uint32]map[int]rune{}
	}
	r.glyphMaps[id] = m
	r.glyphsKept += len(m)
	return m
}

// trueTypeLetters turns round the "cmap" table of a TrueType font, which gives the glyph of each letter. A file that is
// cut short or wrong gives what could be read, or nothing.
func trueTypeLetters(font []byte) map[int]rune {
	u16 := func(b []byte, at int) int {
		if at < 0 || at > len(b)-2 {
			return 0
		}
		return int(binary.BigEndian.Uint16(b[at:]))
	}
	u32 := func(b []byte, at int) int {
		if at < 0 || at > len(b)-4 {
			return 0
		}
		return int(binary.BigEndian.Uint32(b[at:]))
	}
	var cmap []byte
	for i := range u16(font, 4) {
		at := 12 + 16*i
		if at+16 > len(font) {
			break
		}
		if string(font[at:at+4]) == "cmap" {
			if off := u32(font, at+8); off < len(font) {
				cmap = font[off:]
			}
			break
		}
	}
	// The table of all of Unicode, else the one of its first 65,536 letters. Tables of other orders, such as that of
	// symbol fonts, say nothing about letters.
	var best []byte
	rank := 0
	for i := range min(u16(cmap, 2), 64) {
		platform, encoding, off := u16(cmap, 4+8*i), u16(cmap, 6+8*i), u32(cmap, 8+8*i)
		if off >= len(cmap) || !(platform == 0 && encoding != 5 || platform == 3 && (encoding == 1 || encoding == 10)) {
			continue
		}
		sub := cmap[off:]
		n := 0
		switch u16(sub, 0) {
		case 12:
			n = 2
		case 4:
			n = 1
		}
		if n > rank {
			best, rank = sub, n
		}
	}
	m := map[int]rune{}
	looked := 0
	add := func(r rune, glyph int) {
		if glyph <= 0 || glyph > 0xFFFF || r < ' ' || r > 0x10FFFF || r >= 0xD800 && r < 0xE000 || r == 0xFFFF {
			return
		}
		if old, ok := m[glyph]; !ok || letterRank(r) < letterRank(old) {
			m[glyph] = r
		}
	}
	switch rank {
	case 2: // groups of letters in a row with glyphs in a row
		for i := 0; i < u32(best, 12) && 16+12*i+12 <= len(best) && looked < maxMapped; i++ {
			first, last, glyph := u32(best, 16+12*i), u32(best, 20+12*i), u32(best, 24+12*i)
			for c := first; c <= last && c <= 0x10FFFF && looked < maxMapped; c++ {
				looked++
				add(rune(c), glyph+c-first)
			}
		}
	case 1: // segments of letters, each with a shift or a list of glyphs
		n := u16(best, 6) / 2
		ends, starts := 14, 16+2*n
		deltas, offsets := starts+2*n, starts+4*n
		for i := 0; i < n && offsets+2*i+2 <= len(best) && looked < maxMapped; i++ {
			first, last := u16(best, starts+2*i), u16(best, ends+2*i)
			delta, offset := u16(best, deltas+2*i), u16(best, offsets+2*i)
			for c := first; c <= last && looked < maxMapped; c++ {
				looked++
				glyph := c
				if offset != 0 {
					if glyph = u16(best, offsets+2*i+offset+2*(c-first)); glyph == 0 {
						continue
					}
				}
				add(rune(c), (glyph+delta)&0xFFFF)
			}
		}
	}
	return m
}

// letterRank orders the letters that share a glyph, the best first: a font often draws an ideograph and the sign of the
// same shape among the radicals or compatibility forms with one glyph, and the text is the ideograph.
func letterRank(r rune) int {
	rank := 0
	switch {
	case r >= 0xE000 && r < 0xF900 || r >= 0xF0000: // private use
		rank = 2
	case r == 'µ' || r >= 0x2E80 && r < 0x2FE0 || r >= 0xF900 && r < 0xFB00 || r >= 0x2F800 && r < 0x2FA20:
		rank = 1
	}
	return rank<<24 | int(r)
}
