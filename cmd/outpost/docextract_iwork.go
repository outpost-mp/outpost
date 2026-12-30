package main

// Apple Numbers, Pages and Keynote files (.numbers, .pages, .key; the 2013 and later format): a zip of "IWA" parts under
// Index/. Each part is a run of Snappy-compressed chunks; unpacked, it is a list of objects, each an ArchiveInfo header
// (the object's id and the type and length of its message) followed by a protobuf message. Apple publishes no schema;
// the field numbers used here are the ones every open reader of these files uses. What is read: table cells (text,
// numbers, true or false, dates) under "[sheet S, table T]" one line per row with tabs between cells, and the text of
// the document body, text boxes, notes and slides. Formulas give their saved result. Styles and pictures are skipped.

import (
	"archive/zip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	iwaMaxPart  = 64 << 20  // one unpacked part
	iwaMaxTotal = 256 << 20 // all parts of one file
	iwaMaxCols  = 1000      // the most Numbers allows
)

// snappyBlock unpacks one raw Snappy block (no stream framing), giving up past max bytes.
func snappyBlock(src []byte, max int) ([]byte, error) {
	bad := errors.New("the file is damaged: open it, save it again and attach that")
	n, w := binary.Uvarint(src)
	if w <= 0 || n > uint64(max) {
		return nil, bad
	}
	src = src[w:]
	// The claimed size is only a limit: room is set aside in step with the input, so a few bytes cannot ask for 64 MB.
	dst := make([]byte, 0, min(n, uint64(64*len(src)+64)))
	for len(src) > 0 {
		tag := src[0]
		src = src[1:]
		var length, offset int
		switch tag & 3 {
		case 0: // literal
			length = int(tag>>2) + 1
			if extra := length - 60; extra > 0 { // 61..64: the length is in the next 1 to 4 bytes
				if len(src) < extra {
					return nil, bad
				}
				length = 0
				for i := extra - 1; i >= 0; i-- {
					length = length<<8 | int(src[i])
				}
				length++
				src = src[extra:]
			}
			if length < 0 || length > len(src) || len(dst)+length > int(n) {
				return nil, bad
			}
			dst = append(dst, src[:length]...)
			src = src[length:]
			continue
		case 1:
			if len(src) < 1 {
				return nil, bad
			}
			length, offset = int(tag>>2&7)+4, int(tag>>5)<<8|int(src[0])
			src = src[1:]
		case 2:
			if len(src) < 2 {
				return nil, bad
			}
			length, offset = int(tag>>2)+1, int(binary.LittleEndian.Uint16(src))
			src = src[2:]
		case 3:
			if len(src) < 4 {
				return nil, bad
			}
			length, offset = int(tag>>2)+1, int(binary.LittleEndian.Uint32(src))
			src = src[4:]
		}
		if offset <= 0 || offset > len(dst) || len(dst)+length > int(n) {
			return nil, bad
		}
		for i := 0; i < length; i++ { // byte by byte: a copy may overlap what it writes
			dst = append(dst, dst[len(dst)-offset])
		}
	}
	if uint64(len(dst)) != n {
		return nil, bad
	}
	return dst, nil
}

// iwaUnpack joins the chunks of one part: a zero byte, a 3-byte length, then a Snappy block. With an error it returns
// what it had unpacked, for the caller's budget.
func iwaUnpack(data []byte) ([]byte, error) {
	var out []byte
	for len(data) >= 4 {
		if data[0] != 0 {
			return out, errors.New("part of the file is damaged: open it, save it again and attach that")
		}
		n := int(data[1]) | int(data[2])<<8 | int(data[3])<<16
		if n > len(data)-4 {
			return out, errors.New("part of the file is damaged: open it, save it again and attach that")
		}
		chunk, err := snappyBlock(data[4:4+n], iwaMaxPart-len(out))
		if err != nil {
			return out, err // what was unpacked so far still counts against the file's budget
		}
		out = append(out, chunk...)
		data = data[4+n:]
	}
	return out, nil
}

// pbEach walks the fields of a protobuf message: v holds a varint or fixed value, b the bytes of a length-delimited
// field. It returns false when the message is damaged.
func pbEach(msg []byte, each func(num int, v uint64, b []byte)) bool {
	for len(msg) > 0 {
		key, w := binary.Uvarint(msg)
		if w <= 0 {
			return false
		}
		msg = msg[w:]
		num := int(key >> 3)
		switch key & 7 {
		case 0:
			v, w := binary.Uvarint(msg)
			if w <= 0 {
				return false
			}
			msg = msg[w:]
			each(num, v, nil)
		case 1:
			if len(msg) < 8 {
				return false
			}
			each(num, binary.LittleEndian.Uint64(msg), nil)
			msg = msg[8:]
		case 2:
			n, w := binary.Uvarint(msg)
			if w <= 0 || n > uint64(len(msg)-w) {
				return false
			}
			each(num, 0, msg[w:w+int(n)])
			msg = msg[w+int(n):]
		case 5:
			if len(msg) < 4 {
				return false
			}
			each(num, uint64(binary.LittleEndian.Uint32(msg)), nil)
			msg = msg[4:]
		default:
			return false
		}
	}
	return true
}

// pbRef reads a TSP.Reference: the id of another object.
func pbRef(b []byte) (id uint64) {
	pbEach(b, func(num int, v uint64, _ []byte) {
		if num == 1 {
			id = v
		}
	})
	return id
}

type iwaObj struct {
	id   uint64
	typ  int
	msg  []byte
	part string
}

// iwaObjects lists the objects of one unpacked part.
func iwaObjects(data []byte, part string, add func(iwaObj)) {
	for len(data) > 0 {
		n, w := binary.Uvarint(data)
		if w <= 0 || n > uint64(len(data)-w) {
			return
		}
		head := data[w : w+int(n)]
		data = data[w+int(n):]
		var id uint64
		type info struct{ typ, length int }
		var infos []info
		pbEach(head, func(num int, v uint64, b []byte) {
			switch num {
			case 1:
				id = v
			case 2:
				var in info
				pbEach(b, func(num int, v uint64, _ []byte) {
					switch num {
					case 1:
						in.typ = int(v)
					case 3:
						in.length = int(v)
					}
				})
				infos = append(infos, in)
			}
		})
		for i, in := range infos {
			if in.length < 0 || in.length > len(data) {
				return
			}
			if i == 0 { // the first message is the object; later ones are edits kept beside it
				add(iwaObj{id, in.typ, data[:in.length], part})
			}
			data = data[in.length:]
		}
	}
}

// Message types (the same numbers in all three programs, except 2 which is a sheet only in Numbers).
const (
	iwaSheet     = 2
	iwaStorage   = 2001
	iwaTableInfo = 6000
	iwaTable     = 6001
	iwaTile      = 6002
	iwaDataList  = 6005
	iwaRichText  = 6218
)

var iwaEpoch = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)

// iwaDecimal reads the 16-byte decimal number of a cell and prints it plainly.
func iwaDecimal(b []byte) string {
	exp := (int(b[15]&0x7F)<<7 | int(b[14]>>1)) - 0x1820
	m := new(big.Int).SetInt64(int64(b[14] & 1))
	for i := 13; i >= 0; i-- {
		m.Lsh(m, 8).Or(m, big.NewInt(int64(b[i])))
	}
	if exp > 40 || exp < -60 {
		return ""
	}
	r := new(big.Rat).SetInt(m)
	p := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(max(exp, -exp))), nil)
	if exp >= 0 {
		r.Mul(r, new(big.Rat).SetInt(p))
	} else {
		r.Quo(r, new(big.Rat).SetInt(p))
	}
	if b[15]&0x80 != 0 {
		r.Neg(r)
	}
	s := r.FloatString(max(0, -exp))
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
		if len(strings.Trim(s, "-0.")) > 16 { // more digits than the program shows, as after a division
			if v, err := strconv.ParseFloat(s, 64); err == nil {
				s = cellNumber(v)
			}
		}
	}
	return s
}

var iwaTextClean = strings.NewReplacer("￼", "", " ", "\n", " ", "\n", "\x04", "", "\x05", "\n", "\x0b", "\n")

type iwaDoc struct {
	objs  map[uint64]iwaObj
	order []uint64 // ids in the order read
	// A crafted file can point at one big object from a million places. Each text, list, tile and table frame is
	// therefore read once, and the text held for cells has a limit.
	texts    map[uint64]iwaText
	lists    map[uint64]map[uint64]string
	seen     map[uint64]bool // list segments, tiles and table frames already read
	listSize int
	titles   map[uint64]int // texts of placeholders, by slidePlace
}

type iwaText struct {
	s    string
	kind int
}

const iwaMaxListText = 4 * maxDocText // text kept from all string lists of one file

// storageText is the text of a TSWP.StorageArchive and its kind (0 body, 1 header, 2 footnote, 3 text box, 4 note, 5 cell).
func (d *iwaDoc) storageText(id uint64) (string, int) {
	if t, ok := d.texts[id]; ok {
		return t.s, t.kind
	}
	o, ok := d.objs[id]
	if !ok || o.typ != iwaStorage {
		return "", -1
	}
	var parts []string
	kind := 3 // what it is when the file does not say
	pbEach(o.msg, func(num int, v uint64, b []byte) {
		switch num {
		case 1:
			kind = int(v)
		case 3:
			parts = append(parts, string(b))
		}
	})
	t := iwaText{strings.TrimSpace(iwaTextClean.Replace(strings.ToValidUTF8(strings.Join(parts, ""), ""))), kind}
	d.texts[id] = t
	return t.s, t.kind
}

// dataList reads a table's list of strings, or of rich text cells, by key.
func (d *iwaDoc) dataList(id uint64) map[uint64]string {
	if l, ok := d.lists[id]; ok {
		return l
	}
	out := map[uint64]string{}
	d.lists[id] = out
	var entries func(msg []byte, depth int)
	entries = func(msg []byte, depth int) {
		pbEach(msg, func(num int, _ uint64, b []byte) {
			switch num {
			case 3: // an entry
				var key, rich uint64
				var s string
				pbEach(b, func(num int, v uint64, b []byte) {
					switch num {
					case 1:
						key = v
					case 3:
						s = string(b)
					case 9:
						rich = pbRef(b)
					}
				})
				if rich != 0 {
					if p, ok := d.objs[rich]; ok && p.typ == iwaRichText {
						var st uint64
						pbEach(p.msg, func(num int, _ uint64, b []byte) {
							if num == 1 {
								st = pbRef(b)
							}
						})
						s, _ = d.storageText(st)
					}
				}
				if d.listSize += len(s) + 16; d.listSize > iwaMaxListText {
					return
				}
				out[key] = cellClean.Replace(strings.ToValidUTF8(s, ""))
			case 4: // a segment of a long list, kept as an object of its own
				ref := pbRef(b)
				if seg, ok := d.objs[ref]; ok && depth < 2 && !d.seen[ref] {
					d.seen[ref] = true
					entries(seg.msg, depth+1)
				}
			}
		})
	}
	if o, ok := d.objs[id]; ok {
		entries(o.msg, 0)
	}
	return out
}

// tableText writes the rows of one table (a TST.TableModelArchive).
func (d *iwaDoc) tableText(o iwaObj) (name string, text string) {
	var store []byte
	pbEach(o.msg, func(num int, _ uint64, f []byte) {
		switch num {
		case 4:
			store = f
		case 8:
			name = cellClean.Replace(strings.ToValidUTF8(string(f), ""))
		}
	})
	var tiles []uint64
	var strs, rich map[uint64]string
	pbEach(store, func(num int, _ uint64, f []byte) {
		switch num {
		case 3:
			pbEach(f, func(num int, _ uint64, f []byte) {
				if num == 1 {
					pbEach(f, func(num int, _ uint64, f []byte) {
						if num == 2 && len(tiles) < 10000 {
							tiles = append(tiles, pbRef(f))
						}
					})
				}
			})
		case 4:
			strs = d.dataList(pbRef(f))
		case 17:
			rich = d.dataList(pbRef(f))
		}
	})
	var out strings.Builder
	oldRows := 0 // rows kept only in the cell layout from before 2019
	for _, id := range tiles {
		t, ok := d.objs[id]
		if !ok || t.typ != iwaTile || d.seen[id] || out.Len() >= maxDocText {
			continue
		}
		d.seen[id] = true
		rows := map[int]string{}
		last, kept := -1, 0
		pbEach(t.msg, func(num int, v uint64, f []byte) {
			if num != 5 || kept > 2*maxDocText { // rows are kept until the tile ends: no more of them than can be written
				return
			}
			var idx int
			var buf, offs []byte
			wide := false
			pbEach(f, func(num int, v uint64, f []byte) {
				switch num {
				case 1:
					idx = int(v)
				case 3:
					if len(f) > 0 {
						oldRows++
					}
				case 6:
					buf = f
					oldRows--
				case 7:
					offs = f
				case 8:
					wide = v != 0
				}
			})
			if idx < 0 || idx > 1_000_000 {
				return
			}
			var cells []string
			rowBytes := 0 // every cell of a row can point at one long text
			for c := 0; c < len(offs)/2 && c < iwaMaxCols && rowBytes <= maxDocText; c++ {
				off := int(binary.LittleEndian.Uint16(offs[2*c:]))
				if off == 0xFFFF {
					continue
				}
				if wide {
					off *= 4
				}
				s := iwaCell(buf, off, strs, rich)
				if s == "" {
					continue
				}
				for len(cells) < c {
					cells = append(cells, "")
				}
				cells = append(cells, s)
				rowBytes += len(s) + 1
			}
			if len(cells) > 0 {
				kept += rowBytes // also for a row number given twice: each costs its join
				rows[idx] = strings.Join(cells, "\t")
				last = max(last, idx)
			}
		})
		for r := 0; r <= last && out.Len() < maxDocText; r++ {
			out.WriteString(rows[r])
			out.WriteByte('\n')
		}
	}
	if out.Len() == 0 && oldRows > 0 {
		return name, "(this table was saved by a version of the program from before 2019 and its cells are not read; open the file in the current version and save it again)\n"
	}
	return name, out.String()
}

// iwaCell prints the cell stored at buf[off:] (storage version 5), or "" for an empty or unknown one.
func iwaCell(buf []byte, off int, strs, rich map[uint64]string) string {
	if off < 0 || off+12 > len(buf) || buf[off] != 5 {
		return ""
	}
	c := buf[off:]
	flags := binary.LittleEndian.Uint32(c[8:])
	p := 12
	var dec []byte
	var dbl, secs float64
	var sid, rid uint64
	var hasS, hasR bool
	if flags&1 != 0 {
		if p+16 > len(c) {
			return ""
		}
		dec, p = c[p:p+16], p+16
	}
	for _, bit := range []uint32{2, 4} {
		if flags&bit != 0 {
			if p+8 > len(c) {
				return ""
			}
			v := math.Float64frombits(binary.LittleEndian.Uint64(c[p:]))
			if bit == 2 {
				dbl = v
			} else {
				secs = v
			}
			p += 8
		}
	}
	for _, bit := range []uint32{8, 16} {
		if flags&bit != 0 {
			if p+4 > len(c) {
				return ""
			}
			v := uint64(binary.LittleEndian.Uint32(c[p:]))
			if bit == 8 {
				sid, hasS = v, true
			} else {
				rid, hasR = v, true
			}
			p += 4
		}
	}
	switch c[1] {
	case 2, 10: // number, currency
		if dec != nil {
			return iwaDecimal(dec)
		}
		if flags&2 != 0 && !math.IsNaN(dbl) && !math.IsInf(dbl, 0) { // files from before the decimal numbers, and other programs
			return cellNumber(dbl)
		}
	case 3:
		if hasS {
			return strs[sid]
		}
	case 5:
		if math.IsNaN(secs) || math.Abs(secs) > 9e9 { // about 285 years either side of 2001: what a time.Duration holds
			return ""
		}
		t := iwaEpoch.Add(time.Duration(secs * float64(time.Second)))
		if t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 {
			return t.Format("2006-01-02")
		}
		return t.Format("2006-01-02 15:04:05")
	case 6:
		if dbl > 0 {
			return "TRUE"
		}
		return "FALSE"
	case 7: // a length of time, in seconds
		return strconv.FormatFloat(dbl, 'f', -1, 64) + " s"
	case 8:
		return "(error)" // a formula that failed: the program shows a red triangle
	case 9:
		if hasR {
			return rich[rid]
		}
	}
	return ""
}

// iwaFiles returns the files under Index/. A document that was a folder on a Mac is zipped as one by a browser or by the
// Finder: the folder is there again with its name, and the parts are in an Index.zip of their own. old says that the file
// is in the format from before 2013.
func iwaFiles(zr *zip.Reader) (files []*zip.File, old bool) {
	inner := false // only the first is unpacked: a small file can list one a thousand times
	for _, f := range zr.File {
		name := f.Name
		if first, rest, ok := strings.Cut(name, "/"); ok && first != "Index" {
			name = rest
		}
		switch {
		case name == "index.apxl" || name == "index.xml" || strings.HasSuffix(name, ".apxl.gz"):
			old = true
		case strings.HasPrefix(name, "Index/"):
			f.Name = name
			files = append(files, f)
		case name == "Index.zip" && len(files) == 0 && !inner:
			inner = true
			body, whole, err := readZipEntry(f, maxDocBytes)
			if err != nil || !whole {
				continue
			}
			in, err := openZip(body, "")
			if err != nil {
				continue
			}
			for _, f := range in.File {
				if strings.HasPrefix(f.Name, "Index/") {
					files = append(files, f)
				}
			}
		}
	}
	return files, old
}

// Message types of Keynote.
const (
	keyShow      = 2
	keySlideNode = 4
	keySlide     = 5
)

// slides finds the order of the slides: the parts of the file are not in it. It gives the number of each slide by the part
// it is in, and those the presenter chose to skip.
func (d *iwaDoc) slides() (at map[string]int, hidden map[string]bool) {
	at, hidden = map[string]int{}, map[string]bool{}
	var nodes []uint64
	for _, id := range d.order {
		if o := d.objs[id]; o.typ == keyShow && len(nodes) == 0 {
			pbEach(o.msg, func(num int, _ uint64, b []byte) {
				if num == 3 {
					pbEach(b, func(num int, _ uint64, b []byte) {
						if num == 2 {
							nodes = append(nodes, pbRef(b))
						}
					})
				}
			})
		}
	}
	for _, id := range nodes {
		o, ok := d.objs[id]
		if !ok || o.typ != keySlideNode {
			continue
		}
		part, skip := "", false
		pbEach(o.msg, func(num int, v uint64, b []byte) {
			switch num {
			case 2:
				part = d.objs[pbRef(b)].part
			case 4:
				skip = v != 0
			}
		})
		if _, seen := at[part]; part != "" && !seen {
			at[part], hidden[part] = len(at)+1, skip
		}
	}
	return at, hidden
}

// slidePlace is where a text goes among those of its slide: the title, the main text, the rest, the notes.
func (d *iwaDoc) slidePlace(id uint64, kind int) int {
	if kind == 4 {
		return 3
	}
	if d.titles == nil {
		d.titles = map[uint64]int{}
		for _, id := range d.order {
			if o := d.objs[id]; o.typ == keySlide {
				pbEach(o.msg, func(num int, _ uint64, b []byte) {
					if num == 5 || num == 6 {
						if ph := pbRef(b); !d.seen[ph] {
							d.seen[ph] = true
							d.textRefs(d.objs[ph].msg, 0, num-5)
						}
					}
				})
			}
		}
	}
	if n, ok := d.titles[id]; ok {
		return n
	}
	return 2
}

// textRefs notes the texts that a placeholder names, somewhere inside it, as being the title (0) or the main text (1).
func (d *iwaDoc) textRefs(msg []byte, depth, place int) {
	pbEach(msg, func(_ int, _ uint64, b []byte) {
		if len(b) == 0 || depth > 4 {
			return
		}
		if len(b) <= 11 {
			if id := pbRef(b); d.objs[id].typ == iwaStorage {
				if _, ok := d.titles[id]; !ok {
					d.titles[id] = place
				}
				return
			}
		}
		d.textRefs(b, depth+1, place)
	})
}

// iworkText reads a Numbers, Pages or Keynote file. kind is "numbers", "pages" or "key"; the count is of sheets or slides.
func iworkText(data []byte, kind string) (string, int, error) {
	what := map[string]string{"numbers": "Numbers", "pages": "Pages", "key": "Keynote"}[kind]
	zr, err := openZip(data, what)
	if err != nil {
		return "", 0, err
	}
	d := &iwaDoc{objs: map[uint64]iwaObj{}, texts: map[uint64]iwaText{}, lists: map[uint64]map[uint64]string{}, seen: map[uint64]bool{}}
	total, parts := 0, 0
	files, old := iwaFiles(zr)
	for _, f := range files {
		if !strings.HasSuffix(f.Name, ".iwa") || f.UncompressedSize64 > iwaMaxPart {
			continue
		}
		if parts++; parts > 20000 || total > iwaMaxTotal {
			break
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(rc, iwaMaxPart))
		rc.Close()
		if err != nil {
			continue
		}
		plain, err := iwaUnpack(raw)
		total += len(plain) // a part that fails late was unpacked all the same
		if err != nil {
			continue
		}
		iwaObjects(plain, f.Name, func(o iwaObj) {
			if _, dup := d.objs[o.id]; !dup {
				d.objs[o.id] = o
				d.order = append(d.order, o.id)
			}
		})
	}
	if len(d.objs) == 0 {
		if old {
			return "", 0, fmt.Errorf("this %s file is in the format from before 2013, which is not read; open it in %s and save it again, or export it as PDF", what, what)
		}
		return "", 0, fmt.Errorf("not a %s file (a folder-style document must be zipped by %s itself: use File, Export or send a copy)", what, what)
	}
	var b strings.Builder
	count := 0
	done := map[uint64]bool{} // tables already written
	table := func(label string, id uint64) {
		o, ok := d.objs[id]
		if !ok || o.typ != iwaTable || done[id] || b.Len() >= maxDocText {
			return
		}
		done[id] = true
		name, text := d.tableText(o)
		if text == "" {
			return
		}
		b.WriteString("\n[" + label + "table " + name + "]\n" + text)
	}
	if kind == "numbers" {
		for _, id := range d.order {
			o := d.objs[id]
			if o.typ != iwaSheet || o.part != "Index/Document.iwa" && !strings.HasPrefix(o.part, "Index/Sheet") {
				continue
			}
			var name string
			var infos []uint64
			pbEach(o.msg, func(num int, _ uint64, f []byte) {
				switch num {
				case 1:
					name = cellClean.Replace(strings.ToValidUTF8(string(f), ""))
				case 2:
					infos = append(infos, pbRef(f))
				}
			})
			count++
			for _, in := range infos {
				if ti, ok := d.objs[in]; ok && ti.typ == iwaTableInfo && !d.seen[in] {
					d.seen[in] = true
					pbEach(ti.msg, func(num int, _ uint64, f []byte) {
						if num == 2 {
							table("sheet "+name+", ", pbRef(f))
						}
					})
				}
			}
		}
	}
	// Tables no sheet led to (Pages and Keynote, or a Numbers file laid out differently), in file order.
	for _, id := range d.order {
		if d.objs[id].typ == iwaTable {
			table("", id)
		}
	}
	// Text: the body first, then the rest in file order. Keynote keeps each slide in a part of its own.
	type piece struct {
		part, text  string
		kind, order int
	}
	var texts []piece
	// Placeholder text ("Title Text", a table's "Caption") lives in the master slides and the stylesheet, and an unused
	// placeholder on a slide repeats it: text that also stands there is left out, whatever the language.
	stock := map[string]bool{"Caption": true}
	isStock := func(part string) bool {
		return strings.Contains(part, "Template") || strings.Contains(part, "Master") || strings.Contains(part, "Stylesheet")
	}
	for _, id := range d.order {
		if o := d.objs[id]; o.typ == iwaStorage && isStock(o.part) {
			s, _ := d.storageText(id)
			stock[s] = true
		}
	}
	for _, id := range d.order {
		o := d.objs[id]
		if o.typ != iwaStorage || isStock(o.part) {
			continue
		}
		if s, k := d.storageText(id); s != "" && k != 5 && !stock[s] {
			texts = append(texts, piece{o.part, s, k, d.slidePlace(id, k)})
		}
	}
	slides, hidden := map[string]int{}, map[string]bool{}
	if kind == "key" {
		slides, hidden = d.slides()
	}
	sort.SliceStable(texts, func(i, j int) bool {
		a, b := texts[i], texts[j]
		if kind != "key" {
			return a.kind == 0 && b.kind != 0
		}
		if x, y := slides[a.part], slides[b.part]; x != y || a.part != b.part {
			return x < y
		}
		return a.order < b.order
	})
	lastPart := ""
	var t strings.Builder
	for _, p := range texts {
		if t.Len()+b.Len() >= maxDocText {
			break
		}
		if kind == "key" && p.part != lastPart && strings.HasPrefix(p.part, "Index/Slide") {
			count++
			mark := ""
			if hidden[p.part] {
				mark = ", hidden"
			}
			fmt.Fprintf(&t, "\n[slide %d%s]\n", max(count, slides[p.part]), mark)
		}
		lastPart = p.part
		if p.kind == 4 {
			t.WriteString("[notes] ")
		}
		t.WriteString(p.text + "\n")
	}
	if kind == "numbers" && t.Len() > 0 {
		b.WriteString("\n[text]\n")
	}
	out := t.String() + b.String()
	if kind == "numbers" {
		out = b.String() + t.String()
	}
	if strings.TrimSpace(out) == "" {
		return "", 0, fmt.Errorf("no text or table cells were found in this %s file", what)
	}
	return out, count, nil
}
