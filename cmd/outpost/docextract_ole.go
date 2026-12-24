package main

// Old Microsoft Office files: Word 97-2003 (.doc), Excel 97-2003 (.xls) and PowerPoint 97-2003 (.ppt). All three
// are Compound File Binary containers (MS-CFB) holding streams; each reader takes only the text: Word's piece
// table, Excel's cell records, PowerPoint's text atoms. The files come from users and from links, so every
// offset, length and sector chain is checked, chains are bounded by the file's sector count, and the work is
// capped like the zip-based readers (maxDocText of text, maxOLEStream bytes per stream). Encrypted files and
// files older than Office 97 are refused with a message.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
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
	nSect := (len(data) - f.sectSize) / f.sectSize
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
	if n >= oleEndOfChain || off+int64(f.sectSize) > int64(len(f.data)) {
		return nil, fmt.Errorf("sector %d is outside the file", n)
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

// stream returns the named stream (directory names compare without case), or nil.
func (f *oleFile) stream(name string) []byte {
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
	if len(wd) < 0x200 || le.Uint16(wd) != 0xA5EC {
		return "", errors.New("not a Word 97-2003 document (no WordDocument stream)")
	}
	flags := le.Uint16(wd[0x0A:])
	if flags&0x0100 != 0 {
		return "", errors.New("the Word document is password protected: save a copy without the password and attach that")
	}
	if le.Uint16(wd[2:]) < 0xC0 { // nFib: Word 97 is 0xC1; Word 6 (101) and 95 (104) files have a different layout
		return "", errors.New("Word documents older than Word 97 are not read; save it as .docx")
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
	// Clx: any number of Prc (0x01, int16 size, data), then one Pcdt (0x02, uint32 size, PlcPcd).
	i := 0
	for i < len(clx) && clx[i] == 0x01 {
		if i+3 > len(clx) {
			return "", errors.New("the Word document is damaged: open it, save it as .docx and attach that")
		}
		size := int(int16(le.Uint16(clx[i+1:])))
		if size < 0 { // the format allows 0 to 0x3FA2; a negative size would walk backwards, or in place, forever
			return "", errors.New("the Word document is damaged: open it, save it as .docx and attach that")
		}
		i += 3 + size
	}
	if i+5 > len(clx) || clx[i] != 0x02 {
		return "", errors.New("the Word document is damaged: open it, save it as .docx and attach that")
	}
	plc := clx[i+5:]
	if n := int(le.Uint32(clx[i+1:])); n < len(plc) {
		plc = plc[:n]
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
			raw.WriteString(decode1252(wd[off : off+chars]))
		} else {
			off := int64(fc)
			if off+2*chars > int64(len(wd)) {
				continue
			}
			raw.WriteString(decodeUTF16LE(wd[off : off+2*chars]))
		}
	}
	return cleanWordText(raw.String()), nil
}

// cleanWordText turns Word's special characters into plain text: paragraph and cell marks into line ends and
// tabs, and fields into their shown result (the code between 0x13 and 0x14 is dropped).
func cleanWordText(s string) string {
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
		prevCell = r == 0x07 && !wasCell
		switch {
		case r == 0x07 && wasCell:
			b.WriteByte('\n')
			continue
		case r == '\r' || r == 0x0B || r == 0x0C || r == 0x0E:
			b.WriteByte('\n')
		case r == 0x07: // end of a table cell (a second mark right after it ends the row, above)
			b.WriteByte('\t')
		case r == '\t' || r == '\n':
			b.WriteRune(r)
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
		if f.stream("Book") != nil {
			return "", 0, errors.New("Excel files older than Excel 97 are not read; save it as .xlsx")
		}
		return "", 0, errors.New("not an Excel 97-2003 workbook (no Workbook stream)")
	}
	le := binary.LittleEndian
	type sheet struct {
		name string
		pos  int
	}
	var sheets []sheet
	var sst []string
	var bad error
	biffRecords(wb, 0, func(_ int, r biffRec) bool {
		switch r.typ {
		case 0x002F: // FILEPASS
			bad = errors.New("the Excel workbook is password protected: save a copy without the password and attach that")
			return false
		case 0x0809: // BOF
			if len(r.data) >= 2 && le.Uint16(r.data) != 0x0600 {
				bad = errors.New("Excel files older than Excel 97 are not read; save it as .xlsx")
				return false
			}
		case 0x0085: // BOUNDSHEET: stream position, flags, name
			if len(r.data) >= 8 && r.data[5] == 0 { // worksheets only (not charts or macro sheets)
				name, _, _ := biffString(r, 6, false, false)
				sheets = append(sheets, sheet{name, int(le.Uint32(r.data))})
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
	})
	if bad != nil {
		return "", 0, bad
	}
	if len(sheets) == 0 {
		return "", 0, errors.New("the workbook has no sheets to read")
	}
	num := func(v float64) string {
		if v == math.Trunc(v) && math.Abs(v) < 1e15 {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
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
			if col >= 200 || row >= 1<<16 || cellBytes > 2*maxDocText {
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
			case 0x0204: // LABEL
				if len(d) >= 8 {
					if s, _, ok := biffString(r, 6, true, false); ok {
						set(row, col, cellClean.Replace(s))
					}
				}
			case 0x0203: // NUMBER
				if len(d) >= 14 {
					set(row, col, num(math.Float64frombits(le.Uint64(d[6:]))))
				}
			case 0x027E: // RK
				if len(d) >= 10 {
					set(row, col, rk(le.Uint32(d[6:])))
				}
			case 0x00BD: // MULRK: several RK cells in a row
				for k := 0; 4+6*k+6 <= len(d)-2; k++ {
					set(row, col+k, rk(le.Uint32(d[4+6*k+2:])))
				}
			case 0x0205: // BOOLERR
				if len(d) >= 8 && d[7] == 0 {
					set(row, col, map[bool]string{true: "TRUE", false: "FALSE"}[d[6] != 0])
				}
			case 0x0006: // FORMULA: the last computed value
				if len(d) >= 14 {
					if le.Uint16(d[12:]) == 0xFFFF {
						switch d[6] {
						case 0:
							formulaAt = [2]int{row, col}
						case 1:
							set(row, col, map[bool]string{true: "TRUE", false: "FALSE"}[d[8] != 0])
						}
					} else {
						set(row, col, num(math.Float64frombits(le.Uint64(d[6:]))))
					}
				}
			case 0x0207: // STRING: the value of the string formula before it
				if formulaAt[0] >= 0 {
					if s, _, ok := biffString(r, 0, true, false); ok {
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

func pptText(data []byte) (string, int, error) {
	f, err := openOLE(data)
	if err != nil {
		return "", 0, err
	}
	s := f.stream("PowerPoint Document")
	if s == nil {
		return "", 0, errors.New("not a PowerPoint 97-2003 file (no PowerPoint Document stream)")
	}
	if f.stream("EncryptedSummary") != nil {
		return "", 0, errors.New("the PowerPoint file is password protected: save a copy without the password and attach that")
	}
	le := binary.LittleEndian
	var b strings.Builder
	slides := 0
	last := ""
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
			case typ == 0x03F3 && inList == 1: // SlidePersistAtom: a new slide's text follows
				slides++
				fmt.Fprintf(&b, "\n[slide %d]\n", slides)
				last = ""
			case typ == 0x03F3 && inList == 3:
				b.WriteString("\n[notes]\n")
				last = ""
			case (typ == 0x0FA0 || typ == 0x0FA8) && (inList == 1 || inList == 3): // TextCharsAtom (UTF-16), TextBytesAtom (8-bit)
				t := ""
				if typ == 0x0FA0 {
					t = decodeUTF16LE(s[body : body+n])
				} else {
					t = decode1252(s[body : body+n])
				}
				t = strings.TrimSpace(strings.NewReplacer("\r", "\n", "\v", "\n").Replace(t))
				if t != "" && t != last && !strings.HasPrefix(t, "*") { // "*" is a placeholder for the slide number
					b.WriteString(t + "\n")
					last = t
				}
			}
			p = body + n
		}
	}
	walk(0, len(s), 0, 0)
	text := b.String()
	if strings.TrimSpace(docMarks.ReplaceAllString(text, "")) == "" {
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
					t := decode1252(s[body : body+n])
					if typ == 0x0FA0 {
						t = decodeUTF16LE(s[body : body+n])
					}
					t = strings.TrimSpace(strings.NewReplacer("\r", "\n", "\v", "\n").Replace(t))
					if t != "" && !strings.HasPrefix(t, "*") {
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
