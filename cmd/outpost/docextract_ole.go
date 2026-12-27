package main

// Old Microsoft Office files: Word 97-2003 (.doc), Excel 97-2003 (.xls) and PowerPoint 97-2003 (.ppt). All three
// are Compound File Binary containers (MS-CFB) holding streams; each reader takes only the text: Word's piece
// table, Excel's cell records, PowerPoint's text atoms. The files come from users and from links, so every
// offset, length and sector chain is checked, chains are bounded by the file's sector count, and the work is
// capped like the zip-based readers (maxDocText of text, maxOLEStream bytes per stream). Encrypted files are
// refused with a message. Word 6 and 95 documents are read in docextract_ole95.go, Excel 5 and 95 workbooks here.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode/utf16"
)

const (
	maxOLEStream  = 64 << 20 // one stream read from a compound file
	oleFreeSect   = 0xFFFFFFFF
	oleEndOfChain = 0xFFFFFFFE
)

var oleMagic = []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}

// oleFile is a parsed compound file: its sector table, the mini stream and the directory.
type oleFile struct {
	data       []byte
	sectSize   int
	fat        []uint32
	miniFAT    []uint32
	miniStream []byte
	cutoff     uint64
	entries    []oleEntry
	root       map[string]int // the file's own streams, by name in small letters (inRoot)
}

type oleEntry struct {
	name               string
	typ                byte // 1 storage, 2 stream, 5 root
	start              uint32
	size               uint64
	left, right, child uint32 // directory tree links (sibling tree of each storage); oleFreeSect when none
}

func openOLE(data []byte) (*oleFile, error) {
	if len(data) < 512 || !bytes.Equal(data[:8], oleMagic) {
		return nil, errors.New("not an Office 97-2003 file (no compound file header)")
	}
	le := binary.LittleEndian
	shift := le.Uint16(data[0x1E:])
	if shift != 9 && shift != 12 {
		return nil, fmt.Errorf("unsupported sector size 2^%d", shift)
	}
	f := &oleFile{data: data, sectSize: 1 << shift, cutoff: uint64(le.Uint32(data[0x38:]))}
	if f.cutoff == 0 || f.cutoff > 1<<20 {
		f.cutoff = 4096
	}
	nSect := (len(data) - 1) / f.sectSize
	if nSect <= 0 {
		return nil, errors.New("the compound file is empty")
	}
	// The sector numbers of the FAT itself: 109 in the header, the rest in a chain of DIFAT sectors.
	var fatSects []uint32
	for i := 0; i < 109; i++ {
		if s := le.Uint32(data[0x4C+4*i:]); s != oleFreeSect {
			fatSects = append(fatSects, s)
		}
	}
	per := f.sectSize/4 - 1
	for s, n := le.Uint32(data[0x44:]), 0; s < oleEndOfChain && n <= nSect; n++ {
		sec, err := f.sector(s)
		if err != nil {
			return nil, err
		}
		for i := 0; i < per; i++ {
			if v := le.Uint32(sec[4*i:]); v != oleFreeSect {
				fatSects = append(fatSects, v)
			}
		}
		s = le.Uint32(sec[4*per:])
	}
	if len(fatSects) > nSect {
		return nil, errors.New("the compound file's sector table is larger than the file")
	}
	for _, s := range fatSects {
		sec, err := f.sector(s)
		if err != nil {
			return nil, err
		}
		for i := 0; i < f.sectSize/4; i++ {
			f.fat = append(f.fat, le.Uint32(sec[4*i:]))
		}
	}
	dir, err := f.chain(le.Uint32(data[0x30:]), math.MaxInt)
	if err != nil {
		return nil, fmt.Errorf("directory: %w", err)
	}
	for off := 0; off+128 <= len(dir); off += 128 {
		e := dir[off : off+128]
		nlen := int(le.Uint16(e[64:]))
		if nlen > 64 || nlen%2 != 0 {
			nlen = 0
		}
		u := make([]uint16, 0, 32)
		for i := 0; i+1 < nlen-1; i += 2 { // the name ends in a NUL counted in nlen
			u = append(u, le.Uint16(e[i:]))
		}
		size := le.Uint64(e[120:])
		if shift == 9 {
			size &= 0xFFFFFFFF // version 3 files: the high half is undefined
		}
		f.entries = append(f.entries, oleEntry{name: string(utf16.Decode(u)), typ: e[66], start: le.Uint32(e[116:]), size: size,
			left: le.Uint32(e[68:]), right: le.Uint32(e[72:]), child: le.Uint32(e[76:])})
	}
	if len(f.entries) == 0 || f.entries[0].typ != 5 {
		return nil, errors.New("the compound file has no root entry")
	}
	if mf, err := f.chain(le.Uint32(data[0x3C:]), math.MaxInt); err == nil {
		for i := 0; i+4 <= len(mf); i += 4 {
			f.miniFAT = append(f.miniFAT, le.Uint32(mf[i:]))
		}
	}
	root := f.entries[0]
	if root.start < oleEndOfChain && root.size > 0 {
		f.miniStream, _ = f.chain(root.start, int(min(root.size, maxOLEStream)))
	}
	return f, nil
}

// sector returns sector n's bytes.
func (f *oleFile) sector(n uint32) ([]byte, error) {
	off := (int64(n) + 1) * int64(f.sectSize)
	if n >= oleEndOfChain || off >= int64(len(f.data)) {
		return nil, fmt.Errorf("sector %d is outside the file", n)
	}
	if off+int64(f.sectSize) > int64(len(f.data)) { // some programs do not fill up the last one
		sec := make([]byte, f.sectSize)
		copy(sec, f.data[off:])
		return sec, nil
	}
	return f.data[off : off+int64(f.sectSize)], nil
}

// chain reads a sector chain from start, at most limit bytes. Each sector may appear once: a chain that comes
// back to a sector loops, and is refused, so no chain is longer than the file.
func (f *oleFile) chain(start uint32, limit int) ([]byte, error) {
	var out []byte
	seen := map[uint32]bool{}
	for s := start; s < oleEndOfChain && len(out) < limit; {
		if seen[s] {
			return nil, errors.New("a sector chain loops")
		}
		seen[s] = true
		sec, err := f.sector(s)
		if err != nil {
			return nil, err
		}
		out = append(out, sec...)
		if int(s) >= len(f.fat) {
			return nil, errors.New("a sector chain leaves the sector table")
		}
		s = f.fat[s]
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// inRoot returns the entry of the named stream among those that belong to the file itself, or -1: a document that is put
// into another one brings its own streams of the same names, in a storage below.
func (f *oleFile) inRoot(name string) int {
	if f.root == nil {
		f.rootAt(0)
	}
	if i, ok := f.root[strings.ToLower(name)]; ok {
		return i
	}
	return -1
}

// rootAt makes the streams in storage i those that inRoot finds.
func (f *oleFile) rootAt(i int) {
	f.root = map[string]int{}
	for _, i := range f.children(i) {
		if k := strings.ToLower(f.entries[i].name); f.entries[i].typ == 2 {
			if _, ok := f.root[k]; !ok {
				f.root[k] = i
			}
		}
	}
}

// stream returns the named stream (directory names compare without case), or nil. In a file whose directory is damaged
// so that the root holds nothing, the first of that name is taken.
func (f *oleFile) stream(name string) []byte {
	if i := f.inRoot(name); i >= 0 {
		return f.streamAt(i)
	}
	if len(f.root) > 0 {
		return nil
	}
	for i, e := range f.entries {
		if e.typ == 2 && strings.EqualFold(e.name, name) {
			return f.streamAt(i)
		}
	}
	return nil
}

// children returns the directory entries directly inside storage i (in tree order). Each entry is visited once,
// so a damaged tree that loops or shares a subtree cannot make the walk longer than the directory.
func (f *oleFile) children(i int) []int {
	if i < 0 || i >= len(f.entries) {
		return nil
	}
	var out, stack []int
	seen := map[uint32]bool{}
	n := f.entries[i].child
	for {
		for n < uint32(len(f.entries)) && !seen[n] { // go left as far as the tree goes
			seen[n] = true
			stack = append(stack, int(n))
			n = f.entries[n].left
		}
		if len(stack) == 0 {
			return out
		}
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		out = append(out, top)
		n = f.entries[top].right
	}
}

// streamAt returns the stream at directory entry i, or nil.
func (f *oleFile) streamAt(i int) []byte {
	return f.streamAtMax(i, maxOLEStream)
}

// streamAtMax returns at most the first limit bytes of the stream at directory entry i, or nil. Only that much is
// read: many directory entries may name the same large stream, so a caller that keeps what it reads asks for no
// more than it will keep.
func (f *oleFile) streamAtMax(i int, limit int) []byte {
	if i < 0 || i >= len(f.entries) || f.entries[i].typ != 2 {
		return nil
	}
	e := f.entries[i]
	size := int(min(e.size, maxOLEStream, uint64(max(limit, 0))))
	if e.size < f.cutoff {
		// A small stream lives in the mini stream, in 64-byte mini sectors chained by the mini FAT.
		var out []byte
		seen := map[uint32]bool{}
		for s := e.start; s < oleEndOfChain && len(out) < size; {
			off := int(s) * 64
			if seen[s] || int(s) >= len(f.miniFAT) || off+64 > len(f.miniStream) {
				return nil
			}
			seen[s] = true
			out = append(out, f.miniStream[off:off+64]...)
			s = f.miniFAT[s]
		}
		if len(out) < size {
			return nil
		}
		return out[:size]
	}
	b, err := f.chain(e.start, size)
	if err != nil || len(b) < size {
		return nil
	}
	return b[:size]
}

func decode1252(b []byte) string {
	var sb strings.Builder
	for _, c := range b {
		sb.WriteRune(cp1252Rune(c))
	}
	return sb.String()
}

func decodeUTF16LE(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}

// ---- Word 97-2003 ----

func docText(data []byte) (string, error) {
	f, err := openOLE(data)
	if err != nil {
		return "", err
	}
	wd := f.stream("WordDocument")
	le := binary.LittleEndian
	if len(wd) < 0x168 || le.Uint16(wd) != 0xA5EC && le.Uint16(wd) != 0xA5DC {
		return "", errors.New("not a Word document (no WordDocument stream)")
	}
	flags := le.Uint16(wd[0x0A:])
	if flags&0x0100 != 0 {
		return "", errors.New("the Word document is password protected: save a copy without the password and attach that")
	}
	if le.Uint16(wd[2:]) < 0xC0 { // nFib: Word 97 is 0xC1; Word 6 (101) and 95 (104) files have a different layout
		return word95Text(wd)
	}
	table := f.stream("0Table")
	if flags&0x0200 != 0 {
		table = f.stream("1Table")
	}
	// FibBase (32 bytes), csw and fibRgW, cslw and fibRgLw, cbRgFcLcb, then the fc/lcb pairs; fcClx is pair 33.
	p := 32
	csw := int(le.Uint16(wd[p:]))
	p += 2 + 2*csw
	if p+2 > len(wd) {
		return "", errors.New("the Word document is damaged: open it, save it as .docx and attach that")
	}
	cslw := int(le.Uint16(wd[p:]))
	p += 2 + 4*cslw
	if p+2 > len(wd) {
		return "", errors.New("the Word document is damaged: open it, save it as .docx and attach that")
	}
	if int(le.Uint16(wd[p:])) <= 33 {
		return "", errors.New("the Word document is damaged: open it, save it as .docx and attach that")
	}
	p += 2 + 33*8
	if p+8 > len(wd) {
		return "", errors.New("the Word document is damaged: open it, save it as .docx and attach that")
	}
	fcClx, lcbClx := int64(le.Uint32(wd[p:])), int64(le.Uint32(wd[p+4:]))
	if fcClx+lcbClx > int64(len(table)) || lcbClx < 5 {
		return "", errors.New("the Word document is damaged: open it, save it as .docx and attach that")
	}
	clx := table[fcClx : fcClx+lcbClx]
	rowEnds := wordRowEnds(f, wd, table, wd[p-20*8:]) // pair 13 of the same list
	plc, ok := wordPieces(clx)
	if !ok {
		return "", errors.New("the Word document is damaged: open it, save it as .docx and attach that")
	}
	n := (len(plc) - 4) / 12
	if n <= 0 {
		return "", nil
	}
	var raw strings.Builder
	for k := 0; k < n && raw.Len() < maxDocText*2; k++ {
		cpStart, cpEnd := le.Uint32(plc[4*k:]), le.Uint32(plc[4*k+4:])
		if cpEnd <= cpStart {
			continue
		}
		chars := min(int64(cpEnd-cpStart), int64(maxDocText*2-raw.Len()))
		pcd := plc[4*(n+1)+8*k:]
		fc := le.Uint32(pcd[2:])
		if fc&(1<<30) != 0 { // 8-bit text, at half the stored offset
			off := int64(fc&^(1<<30)) / 2
			if off+chars > int64(len(wd)) {
				continue
			}
			raw.WriteString(decode1252(markRowEnds(wd[off:off+chars], off, 1, rowEnds)))
		} else {
			off := int64(fc)
			if off+2*chars > int64(len(wd)) {
				continue
			}
			raw.WriteString(decodeUTF16LE(markRowEnds(wd[off:off+2*chars], off, 2, rowEnds)))
		}
	}
	text := cleanWordText(raw.String(), len(rowEnds) > 0)
	if raw.Len() >= maxDocText*2 || len(text) > maxDocText {
		text += docStopped
	}
	return text, nil
}

// wordPieces finds the table of the pieces of the text in a Clx: any number of Prc (0x01, int16 size, data), then one Pcdt
// (0x02, uint32 size, PlcPcd).
func wordPieces(clx []byte) ([]byte, bool) {
	le := binary.LittleEndian
	i := 0
	for i < len(clx) && clx[i] == 0x01 {
		if i+3 > len(clx) {
			return nil, false
		}
		size := int(int16(le.Uint16(clx[i+1:])))
		if size < 0 { // the format allows 0 to 0x3FA2; a negative size would walk backwards, or in place, forever
			return nil, false
		}
		i += 3 + size
	}
	if i+5 > len(clx) || clx[i] != 0x02 {
		return nil, false
	}
	plc := clx[i+5:]
	if n := int(le.Uint32(clx[i+1:])); n < len(plc) {
		plc = plc[:n]
	}
	return plc, true
}

// wordRowEnd stands for the mark that ends a table row, once markRowEnds has told it from the one that ends a cell.
const wordRowEnd = 0x1D

// markRowEnds returns b, characters of width bytes at offset off of the WordDocument stream, with each mark at the end of
// a table row replaced by wordRowEnd. ends is from wordRowEnds.
func markRowEnds(b []byte, off int64, width int, ends map[uint32]bool) []byte {
	if len(ends) == 0 || bytes.IndexByte(b, 0x07) < 0 {
		return b
	}
	b = bytes.Clone(b)
	for i := 0; i+width <= len(b); i += width {
		if b[i] == 0x07 && (width == 1 || b[i+1] == 0) && ends[uint32(off)+uint32(i+width)] {
			b[i] = wordRowEnd
		}
	}
	return b
}

const wordPage = 512 // a page of paragraph properties in the WordDocument stream

// wordRowEnds finds the paragraph marks that end a table row, by the offset just after them in the WordDocument stream. In
// the text such a mark is the same character as the one that ends a cell, so an empty cell cannot be told from the end of
// its row; only the paragraph's properties say it (sprmPFTtp). pair is where the file header names the list of the
// properties' pages (fcPlcfBtePapx, lcbPlcfBtePapx). Each page is read once and the properties walked are counted, so a
// damaged file costs no more than its size. None found gives nil.
func wordRowEnds(f *oleFile, wd, table, pair []byte) map[uint32]bool {
	le := binary.LittleEndian
	fc, lcb := int64(le.Uint32(pair)), int64(le.Uint32(pair[4:]))
	if lcb < 12 || fc+lcb > int64(len(table)) {
		return nil
	}
	plc := table[fc : fc+lcb]
	n := (len(plc) - 4) / 8
	var ends map[uint32]bool
	var data []byte // the Data stream, read when first needed: long properties are kept there
	dataRead := false
	seen := map[uint32]bool{}
	budget := maxOLEStream // bytes of properties walked
	for k := 0; k < n && budget > 0; k++ {
		pn := le.Uint32(plc[4*(n+1)+4*k:]) & 0x3FFFFF
		at := int64(pn) * wordPage
		if seen[pn] || at+wordPage > int64(len(wd)) {
			continue
		}
		seen[pn] = true
		page := wd[at : at+wordPage]
		paras := int(page[wordPage-1])
		if 4*(paras+1)+13*paras > wordPage-1 {
			continue
		}
		for i := 0; i < paras; i++ {
			// The paragraph's properties: a count of 2-byte words less a half, or 0 and then the count; the style; the list.
			o := 2 * int(page[4*(paras+1)+13*i])
			if o == 0 || o+2 > wordPage-1 {
				continue
			}
			size := 2*int(page[o]) - 1
			o++
			if size < 0 {
				size = 2 * int(page[o])
				o++
			}
			if size < 2 || o+size > wordPage-1 {
				continue
			}
			props := page[o+2 : o+size]
			budget -= len(props) + 1
			end, long := wordEndsRow(props)
			if !end && long >= 0 {
				if !dataRead {
					data, dataRead = f.stream("Data"), true
				}
				if long+2 <= int64(len(data)) {
					more := data[long+2:]
					more = more[:min(len(more), int(le.Uint16(data[long:])))]
					budget -= len(more)
					end, _ = wordEndsRow(more)
				}
			}
			if end && len(ends) < 2*maxDocText {
				if ends == nil {
					ends = map[uint32]bool{}
				}
				ends[le.Uint32(page[4*(i+1):])] = true
			}
		}
	}
	return ends
}

// wordEndsRow says whether a list of paragraph properties (sprms: a number whose top three bits give the length of its
// value, then the value) marks the end of a table row, and where in the Data stream the list goes on, or -1.
func wordEndsRow(props []byte) (end bool, long int64) {
	le := binary.LittleEndian
	long = -1
	for i := 0; i+2 < len(props); {
		op := le.Uint16(props[i:])
		i += 2
		size := 0
		switch op >> 13 {
		case 0, 1:
			size = 1
		case 2, 4, 5:
			size = 2
		case 3:
			size = 4
		case 7:
			size = 3
		case 6:
			switch {
			case op == 0xD608 && i+2 <= len(props): // a table's cells: a length of two bytes that counts one too many
				size = 1 + int(le.Uint16(props[i:]))
			case op == 0xC615 && props[i] == 255: // tab stops too many for a length of one byte: 4 bytes for each removed, 3 for each added
				if i+2 > len(props) {
					return end, long
				}
				size = 2 + 4*int(props[i+1])
				if i+size >= len(props) {
					return end, long
				}
				size += 1 + 3*int(props[i+size])
			default:
				size = 1 + int(props[i])
			}
		}
		if i+size > len(props) {
			break
		}
		switch op {
		case 0x2417: // sprmPFTtp
			end = props[i] != 0
		case 0x6646, 0x646B: // sprmPHugePapx, sprmPTableProps
			long = int64(le.Uint32(props[i:]))
		}
		i += size
	}
	return end, long
}

// cleanWordText turns Word's special characters into plain text: paragraph and cell marks into line ends and
// tabs, and fields into their shown result (the code between 0x13 and 0x14 is dropped). marked says that the ends of table
// rows are wordRowEnd; otherwise a second cell mark in a row is taken for one.
func cleanWordText(s string, marked bool) string {
	var b strings.Builder
	depth, inCode, prevCell := 0, []bool{}, false
	codes := 0 // open fields that are still in their code
	for _, r := range s {
		switch r {
		case 0x13: // field begin: its code follows
			depth++
			inCode = append(inCode, true)
			codes++
			continue
		case 0x14: // field separator: its result follows
			if depth > 0 && inCode[depth-1] {
				inCode[depth-1] = false
				codes--
			}
			continue
		case 0x15: // field end
			if depth > 0 {
				depth--
				if inCode[depth] {
					codes--
				}
				inCode = inCode[:depth]
			}
			continue
		}
		if codes > 0 { // also the result of a field that is part of another field's code
			continue
		}
		wasCell := prevCell
		prevCell = r == 0x07 && !wasCell && !marked
		switch {
		case r == wordRowEnd && marked:
			b.WriteByte('\n')
		case r == 0x07 && wasCell:
			b.WriteByte('\n')
			continue
		case r == '\r' || r == 0x0B || r == 0x0C || r == 0x0E:
			b.WriteByte('\n')
		case r == 0x07: // end of a table cell (a second mark right after it ends the row, above)
			b.WriteByte('\t')
		case r == '\t' || r == '\n':
			b.WriteRune(r)
		case r == 0x1E: // Ctrl+Shift+hyphen, as in phone numbers and ranges
			b.WriteByte('-')
		case r < 0x20 || r == 0xFFFC: // pictures, footnote marks and other anchors
		default:
			b.WriteRune(r)
		}
		if b.Len() > maxDocText {
			break
		}
	}
	return b.String()
}

// ---- Excel 97-2003 ----

var cellClean = strings.NewReplacer("\t", " ", "\n", " ", "\r", " ")

// biffReader walks BIFF8 records, gluing CONTINUE records to the record before them while remembering where each
// piece started (a string split across them starts the next piece with a new flags byte).
type biffRec struct {
	typ    uint16
	data   []byte
	breaks []int // offsets in data where a CONTINUE piece starts
}

func biffRecords(s []byte, from int, each func(off int, r biffRec) bool) {
	le := binary.LittleEndian
	for p := from; p+4 <= len(s); {
		r := biffRec{typ: le.Uint16(s[p:])}
		n := int(le.Uint16(s[p+2:]))
		start := p
		if p+4+n > len(s) {
			return
		}
		r.data = s[p+4 : p+4+n]
		p += 4 + n
		for p+4 <= len(s) && le.Uint16(s[p:]) == 0x003C && r.typ != 0x003C {
			m := int(le.Uint16(s[p+2:]))
			if p+4+m > len(s) {
				break
			}
			if r.breaks == nil {
				r.data = append(make([]byte, 0, 2*len(r.data)+m), r.data...) // a copy, so appending never writes into s
			}
			r.breaks = append(r.breaks, len(r.data))
			r.data = append(r.data, s[p+4:p+4+m]...)
			p += 4 + m
		}
		if !each(start, r) {
			return
		}
	}
}

// biffString reads an XLUnicodeRichExtendedString (SST) or, with rich=false, an XLUnicodeString at pos.
// It returns the string and the position after it.
func biffString(r biffRec, pos int, wide16 bool, rich bool) (string, int, bool) {
	d := r.data
	le := binary.LittleEndian
	var cch int
	if wide16 {
		if pos+2 > len(d) {
			return "", pos, false
		}
		cch, pos = int(le.Uint16(d[pos:])), pos+2
	} else {
		if pos+1 > len(d) {
			return "", pos, false
		}
		cch, pos = int(d[pos]), pos+1
	}
	if pos+1 > len(d) {
		return "", pos, false
	}
	fl := d[pos]
	pos++
	runs, ext := 0, 0
	if rich && fl&0x08 != 0 {
		if pos+2 > len(d) {
			return "", pos, false
		}
		runs, pos = int(le.Uint16(d[pos:])), pos+2
	}
	if rich && fl&0x04 != 0 {
		if pos+4 > len(d) {
			return "", pos, false
		}
		ext, pos = int(int32(le.Uint32(d[pos:]))), pos+4
		if ext < 0 {
			return "", pos, false
		}
	}
	high := fl&0x01 != 0
	var sb strings.Builder
	for got := 0; got < cch; {
		if k := sort.SearchInts(r.breaks, pos); got == 0 && k < len(r.breaks) && r.breaks[k] == pos && pos < len(d) {
			// The characters start exactly at a CONTINUE piece, which begins with its own flags byte.
			high = d[pos]&0x01 != 0
			pos++
			continue
		}
		// The characters may run into the next CONTINUE piece, which starts with its own flags byte.
		end := len(d)
		if k := sort.SearchInts(r.breaks, pos+1); k < len(r.breaks) {
			end = r.breaks[k]
		}
		w := 1
		if high {
			w = 2
		}
		take := min(cch-got, (end-pos)/w)
		if take <= 0 {
			if pos == end && end < len(d) {
				high = d[pos]&0x01 != 0
				pos++
				continue
			}
			return "", pos, false
		}
		if high {
			sb.WriteString(decodeUTF16LE(d[pos : pos+2*take]))
		} else {
			sb.WriteString(decode1252(d[pos : pos+take]))
		}
		pos += take * w
		got += take
		if got < cch && pos == end && end < len(d) {
			high = d[pos]&0x01 != 0
			pos++
		}
	}
	pos += 4*runs + ext
	return sb.String(), pos, true
}

func xlsText(data []byte) (string, int, error) {
	f, err := openOLE(data)
	if err != nil {
		return "", 0, err
	}
	wb := f.stream("Workbook")
	if wb == nil {
		if wb = f.stream("Book"); wb == nil { // Excel 5 and 95, and programs that still write as they did
			return "", 0, errors.New("not an Excel workbook (no Workbook stream)")
		}
	}
	le := binary.LittleEndian
	type sheet struct {
		name string
		pos  int
	}
	var sheets []sheet
	var sst []string
	var bad error
	var styled xlsxStyles
	formats := map[int]cellFormat{}
	old := false // Excel 5 or 95: letters of one byte, in page
	page := encNames["cp1252"]
	// str reads a string after a count of one byte or two.
	str := func(r biffRec, pos int, wide16 bool) (string, bool) {
		if !old {
			s, _, ok := biffString(r, pos, wide16, false)
			return s, ok
		}
		d, n := r.data, 0
		switch {
		case wide16 && pos+2 <= len(d):
			n, pos = int(le.Uint16(d[pos:])), pos+2
		case !wide16 && pos < len(d):
			n, pos = int(d[pos]), pos+1
		default:
			return "", false
		}
		if pos+n > len(d) {
			return "", false
		}
		s, _ := page.NewDecoder().Bytes(d[pos : pos+n])
		return string(s), true
	}
	open := false // decrypted
	var globals func(_ int, r biffRec) bool
	globals = func(_ int, r biffRec) bool {
		switch r.typ {
		case 0x002F: // FILEPASS
			if open {
				return true
			}
			if s := biffDecrypt(wb, r.data); s != nil {
				wb, open = s, true
				biffRecords(wb, 0, globals)
				return false
			}
			bad = errors.New("the Excel workbook is password protected: save a copy without the password and attach that")
			return false
		case 0x0042: // CODEPAGE
			if len(r.data) >= 2 {
				page = biffPage(le.Uint16(r.data))
			}
		case 0x0809: // BOF
			if len(r.data) >= 2 {
				old = le.Uint16(r.data) < 0x0600
			}
		case 0x0085: // BOUNDSHEET: stream position, flags, name
			if len(r.data) >= 8 && r.data[5] == 0 { // worksheets only (not charts or macro sheets)
				name, _ := str(r, 6, false)
				sheets = append(sheets, sheet{name, int(le.Uint32(r.data))})
			}
		case 0x0022: // DATEMODE
			styled.from0 = len(r.data) >= 2 && le.Uint16(r.data) == 1
		case 0x041E: // FORMAT: a number format of this file's own
			if len(r.data) >= 5 {
				code, _ := str(r, 2, !old)
				formats[int(le.Uint16(r.data))] = numberFormat(code)
			}
		case 0x00E0: // XF: a cell style; the formats come before them
			if len(r.data) >= 4 {
				styled.add(int(le.Uint16(r.data[2:])), formats)
			}
		case 0x00FC: // SST
			if len(r.data) < 8 {
				return true
			}
			n := int(le.Uint32(r.data[4:]))
			pos := 8
			for i := 0; i < n && i < maxXLSXShared; i++ {
				s, np, ok := biffString(r, pos, true, true)
				if !ok {
					break
				}
				sst, pos = append(sst, cellClean.Replace(s)), np
			}
		case 0x000A: // EOF of the globals
			return false
		}
		return true
	}
	biffRecords(wb, 0, globals)
	if bad != nil {
		return "", 0, bad
	}
	if len(sheets) == 0 {
		return "", 0, errors.New("the workbook has no sheets to read")
	}
	num := cellNumber
	shown := func(d []byte, v string) string { return styled.at(int(le.Uint16(d)), v) } // d begins with the cell's style
	rk := func(v uint32) string {
		var x float64
		if v&2 != 0 {
			x = float64(int32(v) >> 2)
		} else {
			x = math.Float64frombits(uint64(v&0xFFFFFFFC) << 32)
		}
		if v&1 != 0 {
			x /= 100
		}
		return num(x)
	}
	var b strings.Builder
	seenPos := map[int]bool{}
	cellBytes := 0 // text kept in cells, for all sheets together
	walked := 0    // bytes of records read for all sheets together: a sheet without its EOF reads on to the end of the stream
	for si, sh := range sheets {
		if si >= maxXLSXSheets || b.Len() > maxDocText || walked > maxXLSXUnpacked {
			break
		}
		if sh.pos < 0 || sh.pos >= len(wb) {
			continue
		}
		if seenPos[sh.pos] { // two sheet entries naming the same records are read once
			continue
		}
		seenPos[sh.pos] = true
		cells := map[[2]int]string{}
		set := func(row, col int, v string) {
			if v == "" || col >= 256 || row >= 1<<16 || cellBytes > 2*maxDocText {
				return
			}
			if len(v) > maxDocText/4 {
				v = clipBytes(v, maxDocText/4)
			}
			if old, ok := cells[[2]int{row, col}]; ok {
				cellBytes -= len(old)
			}
			cells[[2]int{row, col}] = v
			cellBytes += len(v) + 1
		}
		formulaAt := [2]int{-1, -1} // a string formula's value comes in the STRING record after it
		first := true
		biffRecords(wb, sh.pos, func(_ int, r biffRec) bool {
			d := r.data
			if walked += 4 + len(d); walked > maxXLSXUnpacked {
				return false
			}
			if first {
				first = false
				return r.typ == 0x0809 // a sheet starts with its BOF
			}
			row, col := 0, 0
			if len(d) >= 4 {
				row, col = int(le.Uint16(d)), int(le.Uint16(d[2:]))
			}
			switch r.typ {
			case 0x000A: // EOF of the sheet
				return false
			case 0x00FD: // LABELSST
				if len(d) >= 10 {
					if i := int(le.Uint32(d[6:])); i < len(sst) {
						set(row, col, sst[i])
					}
				}
			case 0x0204, 0x00D6: // LABEL, RSTRING
				if len(d) >= 8 {
					if s, ok := str(r, 6, true); ok {
						set(row, col, cellClean.Replace(s))
					}
				}
			case 0x0203: // NUMBER
				if len(d) >= 14 {
					set(row, col, shown(d[4:], num(math.Float64frombits(le.Uint64(d[6:])))))
				}
			case 0x027E: // RK
				if len(d) >= 10 {
					set(row, col, shown(d[4:], rk(le.Uint32(d[6:]))))
				}
			case 0x00BD: // MULRK: several RK cells in a row
				for k := 0; 4+6*k+6 <= len(d)-2; k++ {
					set(row, col+k, shown(d[4+6*k:], rk(le.Uint32(d[4+6*k+2:]))))
				}
			case 0x0205: // BOOLERR
				if len(d) >= 8 && d[7] == 0 {
					set(row, col, map[bool]string{true: "TRUE", false: "FALSE"}[d[6] != 0])
				} else if len(d) >= 8 {
					set(row, col, cellError(d[6]))
				}
			case 0x0006: // FORMULA: the last computed value
				if len(d) >= 14 {
					if le.Uint16(d[12:]) == 0xFFFF {
						switch d[6] {
						case 0:
							formulaAt = [2]int{row, col}
						case 1:
							set(row, col, map[bool]string{true: "TRUE", false: "FALSE"}[d[8] != 0])
						case 2:
							set(row, col, cellError(d[8]))
						}
					} else {
						set(row, col, shown(d[4:], num(math.Float64frombits(le.Uint64(d[6:])))))
					}
				}
			case 0x0207: // STRING: the value of the string formula before it
				if formulaAt[0] >= 0 {
					if s, ok := str(r, 0, true); ok {
						set(formulaAt[0], formulaAt[1], cellClean.Replace(s))
					}
					formulaAt = [2]int{-1, -1}
				}
			}
			return true
		})
		fmt.Fprintf(&b, "\n[sheet %s]\n", sh.name)
		// Only rows and cells that exist are visited (a lone cell far down the sheet costs nothing extra).
		keys := make([][2]int, 0, len(cells))
		for k := range cells {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i][0] != keys[j][0] {
				return keys[i][0] < keys[j][0]
			}
			return keys[i][1] < keys[j][1]
		})
		for i := 0; i < len(keys) && b.Len() <= maxDocText; {
			row, col := keys[i][0], 0
			var line strings.Builder
			for ; i < len(keys) && keys[i][0] == row; i++ {
				for ; col < keys[i][1]; col++ {
					line.WriteByte('\t')
				}
				line.WriteString(cells[keys[i]])
				if line.Len() > maxDocText {
					break
				}
			}
			for i < len(keys) && keys[i][0] == row { // the rest of a row cut short
				i++
			}
			if t := strings.TrimRight(line.String(), "\t"); t != "" {
				b.WriteString(t + "\n")
			}
		}
	}
	return b.String(), len(sheets), nil
}

// ---- PowerPoint 97-2003 ----

const (
	pptSlide = 0x03EE // the container of a slide, with its drawing
	pptNotes = 0x03F0 // and of a notes page

	pptDocument = 0x03E8 // the container with the list of slides
)

// pptAtomText is the text of a TextCharsAtom (0x0FA0, UTF-16) or TextBytesAtom (8-bit), "" for the "*" that stands for
// the slide's number.
func pptAtomText(typ uint16, b []byte) string {
	t := ""
	if typ == 0x0FA0 {
		t = decodeUTF16LE(b)
	} else {
		t = decode1252(b)
	}
	t = strings.TrimSpace(strings.NewReplacer("\r", "\n", "\v", "\n").Replace(t))
	if t == "*" {
		return ""
	}
	return t
}

// pptDrawings finds the containers of slides and notes pages. The slide list names each by a number, which the persist
// directory turns into a place in the stream; without a directory they are taken in the order they are stored.
type pptDrawings struct {
	s        []byte
	at       map[uint32]uint32 // the persist directory, nil without one
	doc      int               // the newest version of the document, or -1
	unlisted []int             // without one: the slides the list has not named yet
	notes    []int             // and the notes pages
	budget   int               // bytes of containers still to be walked: the list can name one many times
}

func newPPTDrawings(f *oleFile, s []byte) *pptDrawings {
	d := &pptDrawings{s: s, budget: 4 * len(s)}
	d.at, d.doc = pptPersist(f, s)
	if d.at != nil {
		return d
	}
	for p := 0; p+8 <= len(s); {
		if n := d.size(p, pptSlide); n >= 0 {
			d.unlisted = append(d.unlisted, p)
		} else if n := d.size(p, pptNotes); n >= 0 {
			d.notes = append(d.notes, p)
		}
		n := int(binary.LittleEndian.Uint32(s[p+4:]))
		if n < 0 || n > len(s)-p-8 {
			break
		}
		p += 8 + n
	}
	return d
}

// size is the length of the container of type typ at off, or -1 when there is none.
func (d *pptDrawings) size(off int, typ uint16) int {
	if off < 0 || off > len(d.s)-8 {
		return -1
	}
	le := binary.LittleEndian
	n := int(le.Uint32(d.s[off+4:]))
	if le.Uint16(d.s[off:])&0x0F != 0x0F || le.Uint16(d.s[off+2:]) != typ || n < 0 || n > len(d.s)-off-8 {
		return -1
	}
	return n
}

// of returns where the container of type typ is that a SlidePersistAtom of the slide list names, or -1.
func (d *pptDrawings) of(atom []byte, typ uint16) int {
	if d.at != nil {
		if len(atom) >= 4 {
			if off, ok := d.at[binary.LittleEndian.Uint32(atom)]; ok && d.size(int(off), typ) >= 0 {
				return int(off)
			}
		}
		return -1
	}
	list := &d.unlisted
	if typ == pptNotes {
		list = &d.notes
	}
	if len(*list) == 0 {
		return -1
	}
	off := (*list)[0]
	*list = (*list)[1:]
	return off
}

// texts calls each for the texts inside the container at off, until it returns false.
func (d *pptDrawings) texts(off int, each func(t string) bool) {
	if off < 0 {
		return
	}
	le := binary.LittleEndian
	end := off + 8 + int(le.Uint32(d.s[off+4:])) // checked by size
	if d.budget -= end - off; d.budget < 0 {
		return
	}
	var walk func(p, end, depth int) bool
	walk = func(p, end, depth int) bool {
		for p+8 <= end {
			typ, n := le.Uint16(d.s[p+2:]), int(le.Uint32(d.s[p+4:]))
			body := p + 8
			if n < 0 || n > end-body {
				return true
			}
			switch {
			case le.Uint16(d.s[p:])&0x0F == 0x0F:
				if depth <= 16 && !walk(body, body+n, depth+1) {
					return false
				}
			case typ == 0x0FA0 || typ == 0x0FA8:
				if t := pptAtomText(typ, d.s[body:body+n]); t != "" && !each(t) {
					return false
				}
			}
			p = body + n
		}
		return true
	}
	walk(off+8, end, 0)
}

// pptPersist reads the persist directory: where the newest version of each part is. A presentation that was saved many
// times still holds the old versions, which nothing in the parts themselves tells apart. It is nil when the file has no
// directory that leads to a slide.
//
// doc is where the newest version of the document itself is, with its list of slides, or -1.
func pptPersist(f *oleFile, s []byte) (at map[uint32]uint32, doc int) {
	le := binary.LittleEndian
	cu := f.stream("Current User")
	if len(cu) < 20 {
		return nil, -1
	}
	at = map[uint32]uint32{}
	doc = -1
	docID, newest := uint32(0), true
	slide, entries := false, 0
	// One UserEditAtom (0x0FF5) for each save, the newest first; each names the one before it, which is stored before it.
	for off, last := int64(le.Uint32(cu[16:])), int64(len(s)); off < last && off+32 <= int64(len(s)); {
		if le.Uint16(s[off+2:]) != 0x0FF5 {
			break
		}
		if newest {
			docID, newest = le.Uint32(s[off+24:]), false
		}
		last = off
		dir := int64(le.Uint32(s[off+20:]))
		off = int64(le.Uint32(s[off+16:]))
		if dir+8 > int64(len(s)) || le.Uint16(s[dir+2:]) != 0x1772 {
			continue
		}
		list := s[dir+8:]
		list = list[:min(int64(len(list)), int64(le.Uint32(s[dir+4:])))]
		for len(list) >= 4 { // a first number and a count, then that many places
			head := le.Uint32(list)
			list = list[4:]
			if entries++; entries > 1<<20 { // a head without places counts too: many saves can name one large list
				return nil, -1
			}
			for id, n := head&0xFFFFF, head>>20; n > 0 && len(list) >= 4; id, n = id+1, n-1 {
				if entries++; entries > 1<<20 {
					return nil, -1
				}
				place := le.Uint32(list)
				list = list[4:]
				if _, newer := at[id]; newer {
					continue
				}
				at[id] = place
				slide = slide || int64(place)+8 <= int64(len(s)) && le.Uint16(s[place+2:]) == pptSlide
			}
		}
	}
	if !slide {
		return nil, -1
	}
	if place, ok := at[docID]; ok && int64(place)+8 <= int64(len(s)) && le.Uint16(s[place+2:]) == pptDocument {
		doc = int(place)
	}
	return at, doc
}

var errOldPPT = errors.New("PowerPoint files older than PowerPoint 97 are not read; save it as .pptx and attach that")

// drawnBefore97: the stream of PowerPoint 95 has the same name and holds something else. That of 97 starts with the
// document or another container.
func drawnBefore97(s []byte) bool {
	typ := binary.LittleEndian.Uint16(s[2:])
	return typ < 0x03E8 || typ > 0x2000
}

func pptText(data []byte) (string, int, error) {
	f, err := openOLE(data)
	if err != nil {
		return "", 0, err
	}
	for _, i := range f.children(0) { // saved for PowerPoint 95 and 97 at once: the newer one is in a folder of its own
		if strings.EqualFold(f.entries[i].name, "PP97_DUALSTORAGE") {
			f.rootAt(i)
			break
		}
	}
	s := f.stream("PowerPoint Document")
	if s == nil {
		if f.stream("PP40") != nil {
			return "", 0, errOldPPT
		}
		return "", 0, errors.New("not a PowerPoint 97-2003 file (no PowerPoint Document stream)")
	}
	if cu := f.stream("Current User"); f.stream("EncryptedSummary") != nil || len(cu) >= 16 && binary.LittleEndian.Uint32(cu[12:]) == 0xF3D1C4DF {
		return "", 0, errors.New("the PowerPoint file is password protected: save a copy without the password and attach that")
	}
	if len(s) >= 8 && drawnBefore97(s) {
		return "", 0, errOldPPT
	}
	le := binary.LittleEndian
	var b strings.Builder
	slides := 0
	last := ""
	listed := false // the slide list holds text
	drawings := newPPTDrawings(f, s)
	drawing, inDrawing := -1, map[string]int{} // of the slide or notes page being read: its container, and the texts the list has for it
	begin := func(atom []byte, typ uint16) {
		drawing, inDrawing, last = drawings.of(atom, typ), map[string]int{}, ""
	}
	// rest writes what the list lacks of a slide: the text of its text boxes, shapes and tables.
	rest := func() {
		drawings.texts(drawing, func(t string) bool {
			if inDrawing[t] > 0 { // placeholders have theirs in the list only; were it in both, it is written once
				inDrawing[t]--
			} else {
				b.WriteString(t + "\n")
			}
			return b.Len() < maxDocText
		})
		drawing = -1
	}
	// Text atoms in the order they are stored. Master slides (0x03F8) hold the template's placeholder text, and
	// are skipped; a slide's text in the slide list follows its SlidePersistAtom (0x03F3); notes lists use
	// the same atoms under instance 2.
	var walk func(p, end, depth int, inList int)
	walk = func(p, end, depth, inList int) {
		for p+8 <= end && b.Len() < maxDocText {
			verInst, typ, n := le.Uint16(s[p:]), le.Uint16(s[p+2:]), int(le.Uint32(s[p+4:]))
			body := p + 8
			if n < 0 || body+n > end {
				return
			}
			switch {
			case verInst&0x0F == 0x0F: // a container
				if typ == 0x03F8 || depth > 16 { // main master, or too deep
					break
				}
				list := inList
				if typ == 0x0FF0 { // SlideListWithText: instance 0 slides, 2 notes
					list = 1 + int(verInst>>4)
				}
				walk(body, body+n, depth+1, list)
				if typ == 0x0FF0 {
					rest()
				}
			case typ == 0x03F3 && inList == 1: // SlidePersistAtom: a new slide's text follows
				rest()
				slides++
				fmt.Fprintf(&b, "\n[slide %d]\n", slides)
				begin(s[body:body+n], pptSlide)
			case typ == 0x03F3 && inList == 3:
				rest()
				b.WriteString("\n[notes]\n")
				begin(s[body:body+n], pptNotes)
			case (typ == 0x0FA0 || typ == 0x0FA8) && (inList == 1 || inList == 3): // TextCharsAtom (UTF-16), TextBytesAtom (8-bit)
				if t := pptAtomText(typ, s[body:body+n]); t != "" {
					listed = true
					inDrawing[t]++
					if t != last {
						b.WriteString(t + "\n")
						last = t
					}
				}
			}
			p = body + n
		}
	}
	if n := drawings.size(drawings.doc, pptDocument); n >= 0 { // a file saved many times still holds the lists of before
		walk(drawings.doc, drawings.doc+8+n, 0, 0)
	} else {
		walk(0, len(s), 0, 0)
	}
	for _, off := range drawings.unlisted { // only when the file does not say which slide is which
		mark := fmt.Sprintf("\n[slide %d]\n", slides+1)
		drawings.texts(off, func(t string) bool {
			if mark != "" {
				slides++
			}
			b.WriteString(mark + t + "\n")
			mark = ""
			return b.Len() < maxDocText
		})
	}
	text := b.String()
	if !listed && drawings.doc < 0 {
		// The slide list holds no text (LibreOffice and others keep it in each slide's drawing): one "[slide N]"
		// per Slide container (0x03EE) and "[notes]" per Notes container (0x03F0), with the text atoms inside.
		b.Reset()
		slides = 0
		var all func(p, end, depth int, on bool)
		all = func(p, end, depth int, on bool) {
			for p+8 <= end && b.Len() < maxDocText {
				verInst, typ, n := le.Uint16(s[p:]), le.Uint16(s[p+2:]), int(le.Uint32(s[p+4:]))
				body := p + 8
				if n < 0 || body+n > end {
					return
				}
				switch {
				case verInst&0x0F == 0x0F:
					if typ == 0x03F8 || depth > 16 {
						break
					}
					in := on
					if typ == 0x03EE {
						slides++
						fmt.Fprintf(&b, "\n[slide %d]\n", slides)
						in = true
					} else if typ == 0x03F0 {
						b.WriteString("\n[notes]\n")
						in = true
					}
					all(body, body+n, depth+1, in)
				case on && (typ == 0x0FA0 || typ == 0x0FA8):
					if t := pptAtomText(typ, s[body:body+n]); t != "" {
						b.WriteString(t + "\n")
					}
				}
				p = body + n
			}
		}
		all(0, len(s), 0, false)
		text = b.String()
	}
	return reEmptyNotes.ReplaceAllString(text, "$1"), slides, nil
}
