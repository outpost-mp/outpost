// Copyright 2014 The Go Authors.  All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package pdf reads the objects of a PDF file: what its pages say and which fonts they use.
//
// It began as a copy of github.com/ledongthuc/pdf (itself a copy of rsc.io/pdf; see LICENSE), which gave up on many files
// that every viewer opens: one with a wrong or missing index, with a byte before its header, with an encryption that asks
// for no password, or packed in another way than most. The reading here is meant to do what viewers do: use the index
// while it is right, look for the objects themselves when it is not, and pass over what makes no sense.
//
// The files are untrusted. Everything counted or followed here has a limit, but the time and the memory a file may take
// are limited by the caller, which reads in a process of its own. A Reader is not safe for use by several goroutines.
package pdf

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
)

// A Reader is a single PDF file open for reading.
type Reader struct {
	data    []byte
	xref    map[uint32]xref
	trailer dict
	crypt   *crypt // nil when the file is not encrypted
	rebuilt bool   // the index was made by looking for the objects
	pages   []Page
	paged   bool

	packed     map[uint32]*objStm // unpacked object streams
	packedSize int

	glyphMaps  map[uint32]map[int]rune // read from TrueType fonts, by the number of the font program
	glyphBytes int                     // of font programs read for them
	glyphsKept int
}

// An xref says where an object is: at an offset of the file, or as part of an object stream.
type xref struct {
	gen    uint16
	stream uint32 // the object stream it is in, or 0
	offset int64
}

const (
	maxXrefEntries  = 1 << 23 // objects of one file; an index is compressed, so the size of the file is no limit
	maxObjStmDepth  = 8       // object streams that need another one to be read
	maxObjStmCached = 64 << 20
	maxPages        = 1 << 20
	maxPageDepth    = 256
	maxPagesAgain   = 100000 // pages that are there because their part of the tree is listed once more
)

// NewReader opens a file. The error is ErrPassword when it can only be read with a password.
func NewReader(data []byte) (r *Reader, err error) {
	head := bytes.Index(data[:min(len(data), 1024)], []byte("%PDF-"))
	if head < 0 {
		return nil, errors.New("it does not begin like a PDF")
	}
	// Places are counted from the header. Files that count from the first byte all the same are found by their objects.
	r = &Reader{data: data[head:], xref: map[uint32]xref{}, packed: map[uint32]*objStm{}}
	defer func() {
		if x := recover(); x != nil {
			r, err = nil, fmt.Errorf("it is damaged (%v)", x)
		}
	}()
	if !r.readIndex() {
		if err := r.rebuild(); err != nil {
			return nil, err
		}
		return r, nil
	}
	if err := r.decryption(); err != nil {
		return nil, err
	}
	if len(r.Pages()) == 0 && !r.rebuilt {
		if err := r.rebuild(); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Trailer returns the file's Trailer value.
func (r *Reader) Trailer() Value {
	return Value{r: r, data: r.trailer}
}

// at returns a buffer that reads the file from off on.
func (r *Reader) at(off int64) *buffer {
	if off < 0 || off >= int64(len(r.data)) {
		panic(fmt.Errorf("place %d is outside the file", off))
	}
	return newBuffer(bytes.NewReader(r.data[off:]), off)
}

// ---- the index ----

// readIndex follows the index from the end of the file. It returns false when it is damaged.
func (r *Reader) readIndex() (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	i := bytes.LastIndex(r.data, []byte("startxref"))
	if i < 0 {
		return false
	}
	b := r.at(int64(i) + int64(len("startxref")))
	b.allowEOF = true
	off, isInt := b.readToken().(int64)
	if !isInt {
		return false
	}
	next, seen := []int64{off}, map[int64]bool{} // the newest first
	for len(next) > 0 {
		off, next = next[0], next[1:]
		if seen[off] {
			continue
		}
		seen[off] = true
		b := r.at(off)
		var hdr dict
		switch tok := b.readToken(); tok {
		case keyword("xref"):
			var free []uint32
			if hdr, free = r.readTable(b); hdr == nil {
				return false
			}
			// A table can name a stream with more objects, for programs that know those; the table calls them deleted.
			if extra, ok := hdr["XRefStm"].(int64); ok {
				def, _ := r.at(extra).readObject().(objdef)
				if strm, ok := def.obj.(stream); !ok || !r.readIndexStream(strm) {
					return false
				}
			}
			for _, id := range free { // an older index may still name them
				r.put(id, xref{})
			}
		default:
			b.unreadToken(tok)
			def, _ := b.readObject().(objdef)
			strm, ok := def.obj.(stream)
			if !ok || !r.readIndexStream(strm) {
				return false
			}
			hdr = strm.hdr
		}
		if r.trailer == nil {
			r.trailer = hdr
		}
		switch prev := hdr["Prev"].(type) {
		case int64:
			next = append(next, prev)
		case float64:
			next = append(next, int64(prev))
		}
	}
	return r.trailer != nil && r.trailer["Root"] != nil
}

func (r *Reader) put(id uint32, x xref) {
	if _, known := r.xref[id]; !known && len(r.xref) < maxXrefEntries {
		r.xref[id] = x
	}
}

// readTable reads the classic index: "xref", then for each run of objects its first number and their count, then their lines.
// It gives the last part, "trailer", and the numbers of the deleted objects.
func (r *Reader) readTable(b *buffer) (hdr dict, free []uint32) {
	for {
		tok := b.readToken()
		if tok == keyword("trailer") {
			hdr, _ = b.readObject().(dict)
			return hdr, free
		}
		start, ok1 := tok.(int64)
		n, ok2 := b.readToken().(int64)
		if !ok1 || !ok2 || start < 0 || n < 0 || start+n > math.MaxUint32 {
			return nil, nil
		}
		for i := range n {
			off, ok1 := b.readToken().(int64)
			gen, ok2 := b.readToken().(int64)
			kind, ok3 := b.readToken().(keyword)
			if !ok1 || !ok2 || !ok3 {
				return nil, nil
			}
			switch kind {
			case "n":
				if off > 0 {
					r.put(uint32(start+i), xref{gen: uint16(gen), offset: off})
				}
			case "f":
				free = append(free, uint32(start+i))
			default:
				return nil, nil
			}
		}
	}
}

// readIndexStream reads the newer index: a stream of numbers.
func (r *Reader) readIndexStream(strm stream) bool {
	if strm.hdr["Type"] != name("XRef") {
		return false
	}
	size, _ := strm.hdr["Size"].(int64)
	index, _ := strm.hdr["Index"].(array)
	if index == nil {
		index = array{int64(0), size}
	}
	ww, _ := strm.hdr["W"].(array)
	if len(ww) < 3 {
		return false
	}
	var w [3]int
	total := 0
	for i, x := range ww {
		n, ok := x.(int64)
		if !ok || n < 0 || n > 64 {
			return false
		}
		if i < 3 {
			w[i] = int(n)
		}
		total += int(n)
	}
	if total == 0 {
		return false
	}
	buf := make([]byte, total)
	data := Value{r: r, data: strm}.Reader()
	number := func(b []byte) (n uint64) {
		for _, c := range b {
			n = n<<8 | uint64(c)
		}
		return n
	}
	for ; len(index) >= 2; index = index[2:] {
		start, ok1 := index[0].(int64)
		n, ok2 := index[1].(int64)
		if !ok1 || !ok2 || start < 0 || n < 0 || start+n > math.MaxUint32 {
			return false
		}
		for i := range n {
			if _, err := io.ReadFull(data, buf); err != nil {
				return i > 0 // one that is a little short names what it names
			}
			kind := uint64(1)
			if w[0] > 0 {
				kind = number(buf[:w[0]])
			}
			a, c := number(buf[w[0]:w[0]+w[1]]), number(buf[w[0]+w[1]:w[0]+w[1]+w[2]])
			id := uint32(start + i)
			switch kind {
			case 0:
				r.put(id, xref{})
			case 1:
				if a > 0 && a < math.MaxInt64 {
					r.put(id, xref{gen: uint16(c), offset: int64(a)})
				}
			case 2:
				if a > 0 && a <= math.MaxUint32 {
					r.put(id, xref{stream: uint32(a)})
				}
			}
		}
	}
	return true
}

// rebuild makes the index anew from the objects in the file. The last of a number is the one that counts, as when a program
// adds its changes at the end.
func (r *Reader) rebuild() error {
	r.rebuilt, r.paged, r.pages = true, false, nil
	r.packed, r.packedSize = map[uint32]*objStm{}, 0
	r.xref = map[uint32]xref{}
	old := r.trailer
	r.trailer = nil
	place := map[uint32]int64{}
	var bundles []uint32 // object streams
	take := func(hdr dict) {
		if hdr["Root"] == nil {
			return
		}
		merged := dict{}
		for k, v := range r.trailer {
			merged[k] = v
		}
		for k, v := range hdr {
			merged[k] = v
		}
		r.trailer = merged
	}
	d := r.data
	for i := 0; i < len(d); {
		n := bytes.IndexAny(d[i:], "ot") // of "obj" and "trailer"
		if n < 0 {
			break
		}
		i += n
		if d[i] == 't' {
			if bytes.HasPrefix(d[i:], []byte("trailer")) {
				if hdr, ok := r.tryObject(int64(i) + 7).(dict); ok {
					take(hdr)
				}
				i += 7
			} else {
				i++
			}
			continue
		}
		if !bytes.HasPrefix(d[i:], []byte("obj")) {
			i++
			continue
		}
		start, id, gen := objectHead(d, i)
		i += 3
		if start < 0 || len(r.xref) >= maxXrefEntries {
			continue
		}
		r.xref[id], place[id] = xref{gen: gen, offset: int64(start)}, int64(start)
		def, _ := r.tryObject(int64(start)).(objdef)
		strm, ok := def.obj.(stream)
		if !ok {
			continue
		}
		switch strm.hdr["Type"] {
		case name("ObjStm"):
			bundles = append(bundles, id)
		case name("XRef"):
			take(strm.hdr)
		}
		// On after the stream: what looks like an object in it is part of a file inside the file.
		if end := r.streamEnd(strm); end > i {
			i = end
		}
	}
	if r.trailer == nil {
		r.trailer = old
	}
	if r.trailer == nil {
		r.trailer = dict{}
	}
	if len(r.xref) == 0 {
		return errors.New("no pages or other parts of a PDF were found in it")
	}
	if err := r.decryption(); err != nil {
		return err
	}
	for _, id := range bundles {
		at := r.xref[id].offset
		s := r.objStmOf(id, 0)
		if s == nil {
			continue
		}
		for _, e := range s.list {
			if at >= place[e.id] && len(r.xref) < maxXrefEntries {
				r.xref[e.id], place[e.id] = xref{stream: id}, at
			}
		}
	}
	if root := r.Trailer().Key("Root"); root.Key("Pages").Kind() != Dict { // no trailer, or one that is wrong
		for _, id := range r.ids() {
			if v := r.resolve(objptr{id, r.xref[id].gen}, 0); v.Key("Type").Name() == "Catalog" {
				r.trailer["Root"] = v.ptr
			}
		}
	}
	return nil
}

func (r *Reader) ids() []uint32 {
	ids := make([]uint32, 0, len(r.xref))
	for id := range r.xref {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// objectHead reads the numbers before the "obj" at i, as in "12 0 obj". start is -1 when there are none.
func objectHead(d []byte, i int) (start int, id uint32, gen uint16) {
	var num [2]uint64
	for k := range num {
		j := i
		for j > 0 && isSpace(d[j-1]) {
			j--
		}
		if j == i && k == 1 {
			return -1, 0, 0
		}
		i = j
		unit := uint64(1)
		for j > 0 && d[j-1] >= '0' && d[j-1] <= '9' && i-j < 10 {
			j--
			num[k] += uint64(d[j]-'0') * unit
			unit *= 10
		}
		if j == i {
			return -1, 0, 0
		}
		i = j
	}
	if num[0] > math.MaxUint16 || num[1] > math.MaxUint32 || num[1] == 0 {
		return -1, 0, 0
	}
	return i, uint32(num[1]), uint16(num[0])
}

// tryObject reads the object at off, or gives nil. Strings in it stay encrypted.
func (r *Reader) tryObject(off int64) (obj object) {
	defer func() {
		if recover() != nil {
			obj = nil
		}
	}()
	b := r.at(off)
	b.allowEOF = true
	return b.readObject()
}

// ---- pages ----

// A Page is a single page: V is its dictionary.
type Page struct {
	V         Value
	resources Value
}

// Resources returns the fonts and forms the page uses, its own or those it has from the pages' tree.
func (p Page) Resources() Value { return p.resources }

// Pages lists the pages in their order.
func (r *Reader) Pages() []Page {
	for !r.paged { // a page that is not where the index says can make the index new, and the walk begin again
		r.paged, r.pages = true, nil
		r.walkPages()
	}
	return r.pages
}

func (r *Reader) walkPages() {
	// A page, or a part of the tree, can be listed twice, and viewers show it twice: left out, the pages after it would have
	// the wrong numbers. Each is read once; the next time, the pages it gave then are added again. Parts that name others
	// twice, and those the next, would never end: there is a limit.
	type span struct{ from, to int }
	gave := map[objptr]span{} // by reference; nothing yet for one that is being read, so a part of itself ends there
	again := 0
	repeat := func(s span) {
		if s.to > len(r.pages) { // the index was made new meanwhile, and the walk begins again
			return
		}
		n := min(s.to-s.from, maxPagesAgain-again, maxPages-len(r.pages))
		if n > 0 {
			again += n
			r.pages = append(r.pages, r.pages[s.from:s.from+n]...)
		}
	}
	var walk func(v, res Value, depth int)
	walk = func(v, res Value, depth int) {
		if v.Kind() != Dict || depth > maxPageDepth || len(r.pages) >= maxPages {
			return
		}
		if v.ptr.id != 0 {
			if s, ok := gave[v.ptr]; ok {
				repeat(s)
				return
			}
			from := len(r.pages)
			gave[v.ptr] = span{}
			defer func() { gave[v.ptr] = span{from, len(r.pages)} }()
		}
		if own := v.Key("Resources"); own.Kind() == Dict {
			res = own
		}
		kids := v.Key("Kids")
		if kids.Kind() != Array {
			if v.Key("Type").Name() != "Pages" {
				r.pages = append(r.pages, Page{v, res})
			}
			return
		}
		for i := 0; i < kids.Len(); i++ {
			if ref, ok := kids.data.(array)[i].(objptr); ok {
				if s, ok := gave[ref]; ok {
					repeat(s)
					continue
				}
				from := len(r.pages)
				walk(r.resolve(ref, 0), res, depth+1)
				gave[ref] = span{from, len(r.pages)} // also of what is no page, which would be read again and again
			} else if kid := kids.Index(i); kid.Kind() == Dict { // a page given in place has no number, and all would look the same
				kid.ptr = objptr{}
				walk(kid, res, depth+1)
			}
		}
	}
	walk(r.Trailer().Key("Root").Key("Pages"), Value{}, 0)
	if len(r.pages) == 0 && r.rebuilt { // the tree is lost: the pages in the order of their numbers
		for _, id := range r.ids() {
			if v := r.resolve(objptr{id, r.xref[id].gen}, 0); v.Key("Type").Name() == "Page" && len(r.pages) < maxPages {
				r.pages = append(r.pages, Page{v, v.Key("Resources")})
			}
		}
	}
}

// ---- values ----

// A Value is a single PDF value, such as an integer, dictionary, or array.
// The zero Value is a PDF null (Kind() == Null, IsNull() = true).
type Value struct {
	r    *Reader
	ptr  objptr // the object it is, or is part of
	data interface{}
}

// IsNull reports whether the value is a null. It is equivalent to Kind() == Null.
func (v Value) IsNull() bool {
	return v.data == nil
}

// ID is the number of the object that the value is, or is a part of, and 0 for none.
func (v Value) ID() uint32 { return v.ptr.id }

// A ValueKind specifies the kind of data underlying a Value.
type ValueKind int

// The PDF value kinds.
const (
	Null ValueKind = iota
	Bool
	Integer
	Real
	String
	Name
	Dict
	Array
	Stream
)

// Kind reports the kind of value underlying v.
func (v Value) Kind() ValueKind {
	switch v.data.(type) {
	default:
		return Null
	case bool:
		return Bool
	case int64:
		return Integer
	case float64:
		return Real
	case string:
		return String
	case name:
		return Name
	case dict:
		return Dict
	case array:
		return Array
	case stream:
		return Stream
	}
}

// Int64 returns v's int64 value.
// If v.Kind() != Int64, Int64 returns 0.
func (v Value) Int64() int64 {
	switch x := v.data.(type) {
	case int64:
		return x
	case float64: // "12.0" for a whole number
		if x == math.Trunc(x) && math.Abs(x) < 1<<52 {
			return int64(x)
		}
	}
	return 0
}

// Float64 returns v's float64 value, converting from integer if necessary.
// If v.Kind() != Float64 and v.Kind() != Int64, Float64 returns 0.
func (v Value) Float64() float64 {
	switch x := v.data.(type) {
	case int64:
		return float64(x)
	case float64:
		return x
	}
	return 0
}

// RawString returns v's string value.
// If v.Kind() != String, RawString returns the empty string.
func (v Value) RawString() string {
	x, _ := v.data.(string)
	return x
}

// Text returns v's string value interpreted as a “text string” (defined in the PDF spec)
// and converted to UTF-8.
// If v.Kind() != String, Text returns the empty string.
func (v Value) Text() string {
	x, ok := v.data.(string)
	switch {
	case !ok:
		return ""
	case len(x) >= 2 && x[:2] == "\xfe\xff":
		return utf16Decode(x[2:])
	case len(x) >= 2 && x[:2] == "\xff\xfe": // the wrong way round, as some programs write it
		b := []byte(x[2 : len(x)&^1])
		for i := 0; i+1 < len(b); i += 2 {
			b[i], b[i+1] = b[i+1], b[i]
		}
		return utf16Decode(string(b))
	case len(x) >= 3 && x[:3] == "\xef\xbb\xbf": // PDF 2.0
		return x[3:]
	}
	return pdfDocDecode(x)
}

// Name returns v's name value.
// If v.Kind() != Name, Name returns the empty string.
// The returned name does not include the leading slash:
// if v corresponds to the name written using the syntax /Helvetica,
// Name() == "Helvetica".
func (v Value) Name() string {
	x, _ := v.data.(name)
	return string(x)
}

func (v Value) dict() dict {
	switch x := v.data.(type) {
	case dict:
		return x
	case stream:
		return x.hdr
	}
	return nil
}

// Key returns the value associated with the given name key in the dictionary v.
// Like the result of the Name method, the key should not include a leading slash.
// If v is a stream, Key applies to the stream's header dictionary.
// If v.Kind() != Dict and v.Kind() != Stream, Key returns a null Value.
func (v Value) Key(key string) Value {
	return v.part(v.dict()[name(key)])
}

// Index returns the i'th element in the array v.
// If v.Kind() != Array or if i is outside the array bounds,
// Index returns a null Value.
func (v Value) Index(i int) Value {
	x, ok := v.data.(array)
	if !ok || i < 0 || i >= len(x) {
		return Value{}
	}
	return v.part(x[i])
}

// Len returns the length of the array v.
// If v.Kind() != Array, Len returns 0.
func (v Value) Len() int {
	x, _ := v.data.(array)
	return len(x)
}

// part is what stands in v: x itself, or the object it refers to.
func (v Value) part(x object) Value {
	if ptr, ok := x.(objptr); ok {
		if v.r == nil {
			return Value{}
		}
		return v.r.resolve(ptr, 0)
	}
	return Value{v.r, v.ptr, x}
}

// resolve reads an object. One that is not there, or cannot be read, is null.
func (r *Reader) resolve(ptr objptr, depth int) Value {
	for range 16 { // an object that is only a reference to another
		x, ok := r.xref[ptr.id]
		if !ok || x.offset == 0 && x.stream == 0 {
			return Value{}
		}
		var obj object
		if x.stream != 0 {
			obj = r.fromStream(x.stream, ptr.id, depth)
		} else {
			def, _ := r.readAt(x.offset).(objdef)
			if def.ptr.id != ptr.id {
				if r.rebuilt {
					return Value{}
				}
				// The index is wrong here, so it is not to be trusted elsewhere.
				if r.rebuild() != nil {
					return Value{}
				}
				continue
			}
			obj = def.obj
		}
		next, ok := obj.(objptr)
		if !ok {
			return Value{r, ptr, obj}
		}
		ptr = next
	}
	return Value{}
}

// readAt reads the object at off, with its strings decrypted, or gives nil.
func (r *Reader) readAt(off int64) (obj object) {
	defer func() {
		if recover() != nil {
			obj = nil
		}
	}()
	b := r.at(off)
	b.allowEOF = true
	if r.crypt != nil {
		b.decrypt = r.crypt.text
	}
	return b.readObject()
}

// ---- object streams ----

// An objStm is an unpacked stream of objects.
type objStm struct {
	list []objStmEntry
	at   map[uint32]int
	data []byte
}

type objStmEntry struct {
	id  uint32
	off int64
}

func (r *Reader) objStmOf(id uint32, depth int) *objStm {
	if s, ok := r.packed[id]; ok {
		return s
	}
	if depth > maxObjStmDepth || r.xref[id].stream != 0 { // an object stream is never inside another
		return nil
	}
	r.packed[id] = nil // while it is read: one that needs itself is none
	v := r.resolve(objptr{id, 0}, depth+1)
	if v.Kind() != Stream || v.Key("Type").Name() != "ObjStm" {
		return nil
	}
	data, _ := io.ReadAll(v.Reader())
	first := v.Key("First").Int64()
	if first <= 0 || first > int64(len(data)) {
		return nil
	}
	s := &objStm{data: data, at: map[uint32]int{}}
	b := newBuffer(bytes.NewReader(data[:first]), 0)
	b.allowEOF = true
	for range v.Key("N").Int64() {
		num, ok1 := b.readToken().(int64)
		off, ok2 := b.readToken().(int64)
		if !ok1 || !ok2 { // the count is only what the file says
			break
		}
		if off < 0 || first+off >= int64(len(data)) || num <= 0 || num > math.MaxUint32 {
			continue
		}
		s.at[uint32(num)] = len(s.list)
		s.list = append(s.list, objStmEntry{uint32(num), first + off})
	}
	if r.packedSize += len(data); r.packedSize > maxObjStmCached {
		r.packed, r.packedSize = map[uint32]*objStm{}, len(data)
	}
	r.packed[id] = s
	return s
}

func (r *Reader) fromStream(strm, id uint32, depth int) (obj object) {
	s := r.objStmOf(strm, depth)
	if s == nil {
		return nil
	}
	i, ok := s.at[id]
	if !ok {
		return nil
	}
	defer func() {
		if recover() != nil {
			obj = nil
		}
	}()
	b := newBuffer(bytes.NewReader(s.data[s.list[i].off:]), 0)
	b.allowEOF = true
	b.allowStream = false // none may be kept in here, and its place would count inside the unpacked data, not the file
	return b.readObject()
}

// ---- streams ----

// streamEnd is where the bytes of a stream end. Its header says how many there are, and is wrong in many files.
func (r *Reader) streamEnd(x stream) int {
	from := int(x.offset)
	if from > len(r.data) {
		return len(r.data)
	}
	length := int64(-1)
	switch n := x.hdr["Length"].(type) {
	case int64:
		length = n
	case objptr:
		if at := r.xref[n.id]; at.offset != 0 { // read by hand: resolve could begin to rebuild the index
			if def, ok := r.tryObject(at.offset).(objdef); ok && def.ptr.id == n.id {
				if v, ok := def.obj.(int64); ok {
					length = v
				}
			}
		} else if at.stream != 0 {
			if v, ok := r.fromStream(at.stream, n.id, 1).(int64); ok {
				length = v
			}
		}
	}
	if length >= 0 && length <= int64(len(r.data)-from) {
		end := from + int(length)
		rest := r.data[end:min(end+32, len(r.data))]
		if bytes.HasPrefix(bytes.TrimLeft(rest, "\r\n\t \x00"), []byte("endstream")) {
			return end
		}
	}
	n := bytes.Index(r.data[from:], []byte("endstream"))
	if n < 0 {
		if n = bytes.Index(r.data[from:], []byte("endobj")); n < 0 {
			return len(r.data)
		}
	}
	end := from + n
	if end > from && r.data[end-1] == '\n' {
		end--
	}
	if end > from && r.data[end-1] == '\r' {
		end--
	}
	return end
}

// Reader returns the unpacked data of the stream v, or of a stream that is damaged what comes before the damage. A picture
// format, or v that is no stream, gives nothing.
func (v Value) Reader() io.Reader {
	x, ok := v.data.(stream)
	if !ok || v.r == nil {
		return bytes.NewReader(nil)
	}
	raw := v.r.data[min(int(x.offset), len(v.r.data)):v.r.streamEnd(x)]
	filter, param := v.Key("Filter"), v.Key("DecodeParms")
	if filter.IsNull() {
		filter = v.Key("F")
	}
	if param.IsNull() {
		param = v.Key("DP")
	}
	names, params := []string{}, []Value{}
	switch filter.Kind() {
	case Name:
		if param.Kind() == Array {
			param = param.Index(0)
		}
		names, params = append(names, filter.Name()), append(params, param)
	case Array:
		for i := 0; i < min(filter.Len(), 16); i++ {
			p := param.Index(i)
			if param.Kind() == Dict && filter.Len() == 1 {
				p = param
			}
			names, params = append(names, filter.Index(i).Name()), append(params, p)
		}
	}
	if v.r.crypt != nil && x.hdr["Type"] != name("XRef") && !(len(names) > 0 && names[0] == "Crypt" && params[0].Key("Name").Name() != "StdCF") {
		raw = v.r.crypt.stream(x.ptr, raw)
	}
	var rd io.Reader = bytes.NewReader(raw)
	for i, n := range names {
		rd = unpack(rd, n, params[i])
	}
	return rd
}
