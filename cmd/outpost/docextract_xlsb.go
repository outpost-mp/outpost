package main

// Excel binary workbooks (.xlsb): the same zip layout as .xlsx, but each part is a stream of BIFF12 records
// (a record id and a length, each a variable-length number, then the data) instead of XML. Read like the other
// spreadsheets: "[sheet name]" and one line per row with tab-separated cells, values as the file saved them.

import (
	"encoding/binary"
	"errors"
	"math"
	"path"
	"sort"
	"strings"
)

const (
	xlsbMaxCols = maxXLSXRowCells
	xlsbMaxWalk = 256 << 20 // sheet bytes read from one workbook
)

// biff12 walks the records of one part; each returns false to stop. A record that runs past the data ends the walk.
func biff12(data []byte, each func(id int, d []byte) bool) {
	for p := 0; p < len(data); {
		id := 0
		for i := 0; i < 2 && p < len(data); i++ { // 1 or 2 bytes, 7 bits each, low first
			c := data[p]
			p++
			id |= int(c&0x7F) << (7 * i)
			if c&0x80 == 0 {
				break
			}
		}
		n := 0
		for i := 0; i < 4 && p < len(data); i++ {
			c := data[p]
			p++
			n |= int(c&0x7F) << (7 * i)
			if c&0x80 == 0 {
				break
			}
		}
		if n < 0 || p+n > len(data) {
			return
		}
		if !each(id, data[p:p+n]) {
			return
		}
		p += n
	}
}

// xlsbString reads an XLWideString at d[off:]: a character count, then UTF-16. ok is false when it does not fit.
func xlsbString(d []byte, off int) (string, int, bool) {
	if off < 0 || off+4 > len(d) {
		return "", off, false
	}
	n := int(binary.LittleEndian.Uint32(d[off:]))
	if n < 0 || n > (len(d)-off-4)/2 {
		return "", off, false
	}
	end := off + 4 + 2*n
	return decodeUTF16LE(d[off+4 : end]), end, true
}

func xlsbText(data []byte) (string, int, error) {
	zr, err := openZip(data, "Excel binary workbook (.xlsb)")
	if err != nil {
		return "", 0, err
	}
	wb, err := zipPart(zr, "xl/workbook.bin")
	if err != nil {
		return "", 0, errors.New("not an Excel binary workbook (xl/workbook.bin is missing)")
	}
	// Relationship ids to sheet parts.
	targets := map[string]string{}
	if rels, err := zipPart(zr, "xl/_rels/workbook.bin.rels"); err == nil {
		var doc struct {
			R []struct {
				ID     string `xml:"Id,attr"`
				Target string `xml:"Target,attr"`
			} `xml:"Relationship"`
		}
		if xmlSmall(rels, &doc) == nil {
			for _, r := range doc.R {
				targets[r.ID] = path.Join("xl", strings.TrimPrefix(r.Target, "/xl/"))
			}
		}
	}
	type sheet struct{ name, part string }
	var sheets []sheet
	var styled xlsxStyles
	biff12(wb, func(id int, d []byte) bool {
		if id == 153 && len(d) >= 4 { // BrtWbProp: the first flag says that days count from 1904
			styled.from0 = d[0]&1 != 0
		}
		if id == 156 && len(d) >= 12 { // BrtBundleSh: state, tab id, relationship id, name
			rel, off, ok := xlsbString(d, 8)
			if !ok {
				return true
			}
			name, _, ok := xlsbString(d, off)
			if ok && len(sheets) < 1000 {
				sheets = append(sheets, sheet{cellClean.Replace(name), targets[rel]})
			}
		}
		return true
	})
	if len(sheets) == 0 {
		return "", 0, errors.New("the workbook has no sheets to read")
	}
	var shared []string
	sharedCut := false
	if part, err := zipPart(zr, "xl/sharedStrings.bin"); err == nil {
		kept := 0
		biff12(part, func(id int, d []byte) bool {
			if id == 19 { // BrtSSTItem: a flags byte, then the string
				s, _, _ := xlsbString(d, 1)
				if kept += len(s) + 16; kept > maxXMLPartBytes {
					sharedCut = true
					return false
				}
				shared = append(shared, cellClean.Replace(s))
			}
			return true
		})
	}
	if part, err := zipPart(zr, "xl/styles.bin"); err == nil {
		formats, cellXfs := map[int]cellFormat{}, false
		biff12(part, func(id int, d []byte) bool {
			switch {
			case id == 44 && len(d) >= 6: // BrtFmt: a number format of this file's own
				code, _, _ := xlsbString(d, 2)
				formats[int(binary.LittleEndian.Uint16(d))] = numberFormat(code)
			case id == 617, id == 618: // BrtBeginCellXFs, BrtEndCellXFs
				cellXfs = id == 617
			case id == 47 && cellXfs && len(d) >= 4: // BrtXF: a cell style
				styled.add(int(binary.LittleEndian.Uint16(d[2:])), formats)
			}
			return true
		})
	}
	num := cellNumber
	le := binary.LittleEndian
	var b strings.Builder
	read, walked := map[string]bool{}, 0 // each sheet part once, and a limit on all of them together
	for _, sh := range sheets {
		if b.Len() >= maxDocText {
			break
		}
		b.WriteString("\n[sheet " + sh.name + "]\n")
		if sh.part == "" || read[sh.part] || walked > xlsbMaxWalk {
			continue
		}
		read[sh.part] = true
		part, err := zipPart(zr, sh.part)
		if err != nil {
			continue
		}
		walked += len(part)
		row, rowBytes := map[int]string{}, 0
		flush := func() {
			rowBytes = 0
			if len(row) == 0 {
				return
			}
			cols := make([]int, 0, len(row))
			for c := range row {
				cols = append(cols, c)
			}
			sort.Ints(cols)
			last := 0
			for _, c := range cols {
				if b.Len() > maxDocText+2 { // past what is kept, so that the text is marked as cut
					break
				}
				b.WriteString(strings.Repeat("\t", c-last))
				b.WriteString(row[c])
				last = c
			}
			b.WriteByte('\n')
			row = map[int]string{}
		}
		biff12(part, func(id int, d []byte) bool {
			if b.Len() >= maxDocText {
				return false
			}
			if id == 0 { // BrtRowHdr
				flush()
				return true
			}
			if id < 1 || id > 11 && id != 62 || len(d) < 8 {
				return true
			}
			col := int(le.Uint32(d))
			if col < 0 || col >= xlsbMaxCols {
				return true
			}
			v := d[8:] // after the column and the style
			style := int(le.Uint32(d[4:]) & 0xFFFFFF)
			var s string
			switch id {
			case 2: // BrtCellRk
				if len(v) >= 4 {
					rk := le.Uint32(v)
					var x float64
					if rk&2 != 0 {
						x = float64(int32(rk) >> 2)
					} else {
						x = math.Float64frombits(uint64(rk&0xFFFFFFFC) << 32)
					}
					if rk&1 != 0 {
						x /= 100
					}
					s = styled.at(style, num(x))
				}
			case 3, 11: // BrtCellError, BrtFmlaError
				if len(v) >= 1 {
					s = cellError(v[0])
				}
			case 4, 10: // BrtCellBool, BrtFmlaBool
				if len(v) >= 1 {
					s = map[bool]string{true: "TRUE", false: "FALSE"}[v[0] != 0]
				}
			case 5, 9: // BrtCellReal, BrtFmlaNum
				if len(v) >= 8 {
					s = styled.at(style, num(math.Float64frombits(le.Uint64(v))))
				}
			case 6, 8: // BrtCellSt, BrtFmlaString: the text (a formula's saved result)
				s, _, _ = xlsbString(v, 0)
				s = cellClean.Replace(s)
			case 7: // BrtCellIsst: an index into the shared strings
				if len(v) >= 4 {
					if i := int(le.Uint32(v)); i >= 0 && i < len(shared) {
						s = shared[i]
					} else if sharedCut {
						s = "(text not read)" // as in an .xlsx
					}
				}
			case 62: // BrtCellRString: a flags byte, then the text
				s, _, _ = xlsbString(v, 1)
				s = cellClean.Replace(s)
			}
			// A cell is 12 bytes in the file and may name a shared text of megabytes: a row is held to the text of a document.
			if s != "" && rowBytes <= maxDocText {
				row[col] = s
				rowBytes += len(s) + 1
			}
			return true
		})
		flush()
	}
	return b.String(), len(sheets), nil
}
