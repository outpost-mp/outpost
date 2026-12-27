package pdf

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/ascii85"
	"io"
)

// unpack undoes one way of packing a stream.
func unpack(rd io.Reader, filter string, param Value) io.Reader {
	switch filter {
	case "FlateDecode", "Fl":
		return unpredict(&toEnd{newInflate(rd)}, param)
	case "LZWDecode", "LZW":
		early := param.Key("EarlyChange")
		return unpredict(&lzwReader{in: bufio.NewReader(rd), late: !early.IsNull() && early.Int64() == 0}, param)
	case "ASCII85Decode", "A85":
		return &toEnd{ascii85.NewDecoder(&ascii85Text{in: bufio.NewReader(rd)})}
	case "ASCIIHexDecode", "AHx":
		return &hexReader{in: bufio.NewReader(rd)}
	case "RunLengthDecode", "RL":
		return &runReader{in: bufio.NewReader(rd)}
	case "Crypt":
		return rd
	}
	return bytes.NewReader(nil) // a picture: DCTDecode, JPXDecode, CCITTFaxDecode, JBIG2Decode
}

// toEnd turns a fault in the packed data into its end: what came before it is still good.
type toEnd struct{ in io.Reader }

func (t *toEnd) Read(p []byte) (int, error) {
	n, err := t.in.Read(p)
	if err != nil {
		err = io.EOF
	}
	return n, err
}

// newInflate reads zlib data without its checksum. Some files have white space before it, or no zlib header at all.
func newInflate(rd io.Reader) io.Reader {
	in := bufio.NewReader(rd)
	for {
		head, err := in.Peek(2)
		if err != nil {
			return bytes.NewReader(nil)
		}
		if head[0]&0x0F == 8 && (int(head[0])<<8|int(head[1]))%31 == 0 {
			_, _ = in.Discard(2)
			break
		}
		if head[0] != '\r' && head[0] != '\n' {
			break
		}
		_, _ = in.Discard(1)
	}
	return flate.NewReader(in)
}

const maxPredictorColumns = 1 << 20

// unpredict undoes the prediction (each byte as a difference from its neighbours) that can come before the packing.
func unpredict(rd io.Reader, param Value) io.Reader {
	kind := param.Key("Predictor").Int64()
	if kind < 2 {
		return rd
	}
	number := func(key string, otherwise int64) int64 {
		if v := param.Key(key); !v.IsNull() {
			return v.Int64()
		}
		return otherwise
	}
	columns, colors, bits := number("Columns", 1), number("Colors", 1), number("BitsPerComponent", 8)
	if columns < 1 || columns > maxPredictorColumns || colors < 1 || colors > 32 || bits < 1 || bits > 16 {
		return bytes.NewReader(nil)
	}
	step := int(max(colors*bits/8, 1))
	row := int((columns*colors*bits + 7) / 8)
	p := &predictReader{in: rd, step: step, row: make([]byte, row), above: make([]byte, row)}
	if kind == 2 {
		p.tiff = true
		if bits != 8 { // only pictures have those
			return rd
		}
	}
	return p
}

type predictReader struct {
	in         io.Reader
	step       int
	tiff       bool
	row, above []byte
	rest       []byte
}

func (p *predictReader) Read(b []byte) (int, error) {
	if len(p.rest) == 0 {
		how := []byte{1}
		if !p.tiff {
			if _, err := io.ReadFull(p.in, how); err != nil {
				return 0, io.EOF
			}
		}
		p.row, p.above = p.above, p.row
		n, _ := io.ReadFull(p.in, p.row)
		if n == 0 {
			return 0, io.EOF
		}
		for i := n; i < len(p.row); i++ {
			p.row[i] = 0
		}
		for i := range p.row {
			var left, corner byte
			if i >= p.step {
				left, corner = p.row[i-p.step], p.above[i-p.step]
			}
			switch how[0] {
			case 1:
				p.row[i] += left
			case 2:
				p.row[i] += p.above[i]
			case 3:
				p.row[i] += byte((int(left) + int(p.above[i])) / 2)
			case 4:
				p.row[i] += paeth(left, p.above[i], corner)
			}
		}
		p.rest = p.row[:n]
	}
	n := copy(b, p.rest)
	p.rest = p.rest[n:]
	return n, nil
}

func paeth(a, b, c byte) byte {
	pa, pb := int(b)-int(c), int(a)-int(c)
	pc := pa + pb
	if pa < 0 {
		pa = -pa
	}
	if pb < 0 {
		pb = -pb
	}
	if pc < 0 {
		pc = -pc
	}
	if pa <= pb && pa <= pc {
		return a
	}
	if pb <= pc {
		return b
	}
	return c
}

// ascii85Text hands on the digits up to the "~>" that ends them, without a "<~" before them.
type ascii85Text struct {
	in    *bufio.Reader
	begun bool
	done  bool
}

func (a *ascii85Text) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) && !a.done {
		c, err := a.in.ReadByte()
		switch {
		case err != nil || c == '~':
			a.done = true
		case c >= '!' && c <= 'u' || c == 'z':
			if next, _ := a.in.Peek(1); !a.begun && c == '<' && len(next) == 1 && next[0] == '~' {
				a.begun = true // later a < is a digit, also just before the end
				_, _ = a.in.Discard(1)
				continue
			}
			a.begun = true
			p[n] = c
			n++
		}
	}
	if n == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

type hexReader struct {
	in   *bufio.Reader
	done bool
}

func (h *hexReader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) && !h.done {
		high := -1
		for {
			c, err := h.in.ReadByte()
			if err != nil || c == '>' {
				h.done = true
				if high >= 0 {
					p[n] = byte(high << 4)
					n++
				}
				break
			}
			x := unhex(c)
			if x < 0 {
				continue
			}
			if high < 0 {
				high = x
				continue
			}
			p[n] = byte(high<<4 | x)
			n++
			break
		}
	}
	if n == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

type runReader struct {
	in    *bufio.Reader
	done  bool
	left  int
	again bool // the bytes left are all the same one
	c     byte
}

func (r *runReader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) && !r.done {
		if r.left == 0 {
			k, err := r.in.ReadByte()
			if err != nil || k == 128 {
				r.done = true
				break
			}
			if r.again = k > 128; r.again {
				r.left = 257 - int(k)
				if r.c, err = r.in.ReadByte(); err != nil {
					r.done = true
					break
				}
			} else {
				r.left = int(k) + 1
			}
		}
		if !r.again {
			c, err := r.in.ReadByte()
			if err != nil {
				r.done = true
				break
			}
			r.c = c
		}
		p[n] = r.c
		n++
		r.left--
	}
	if n == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

// lzwReader is the LZW of PDF and TIFF: codes of 9 to 12 bits, the highest bit first, one bit more a code early.
type lzwReader struct {
	in   *bufio.Reader
	late bool // the width grows when it must, not one code before

	bits  uint32
	nbits uint
	width uint
	// Each code above 257 is an earlier one and one byte more.
	before [4096]uint16
	last   [4096]byte
	length [4096]uint16
	next   int
	prev   int // the code before, or -1
	rest   []byte
	buf    [4097]byte
	done   bool
}

func (l *lzwReader) Read(p []byte) (int, error) {
	for len(l.rest) == 0 {
		if l.done || !l.code() {
			l.done = true
			return 0, io.EOF
		}
	}
	n := copy(p, l.rest)
	l.rest = l.rest[n:]
	return n, nil
}

// code reads one code and leaves its bytes in rest; false at the end or at a fault.
func (l *lzwReader) code() bool {
	if l.width == 0 {
		l.width, l.next, l.prev = 9, 258, -1
	}
	for l.nbits < l.width {
		c, err := l.in.ReadByte()
		if err != nil {
			return false
		}
		l.bits = l.bits<<8 | uint32(c)
		l.nbits += 8
	}
	l.nbits -= l.width
	code := int(l.bits >> l.nbits & (1<<l.width - 1))
	switch {
	case code == 256:
		l.width, l.next, l.prev = 9, 258, -1
		return true
	case code == 257:
		return false
	}
	size := func(c int) int {
		if c < 256 {
			return 1
		}
		return int(l.length[c])
	}
	// spell writes the bytes of a code to the start of buf and returns the first.
	spell := func(c int) {
		for i := size(c) - 1; ; i-- {
			if c < 256 {
				l.buf[i] = byte(c)
				return
			}
			l.buf[i] = l.last[c]
			c = int(l.before[c])
		}
	}
	n := 0
	switch {
	case code < l.next && (code < 256 || code > 257):
		spell(code)
		n = size(code)
	case code == l.next && l.prev >= 0 && l.next < 4096: // the code being made just now
		spell(l.prev)
		n = size(l.prev)
		l.buf[n] = l.buf[0]
		n++
	default:
		return false
	}
	if l.prev >= 0 && l.next < 4096 {
		l.before[l.next], l.last[l.next], l.length[l.next] = uint16(l.prev), l.buf[0], uint16(size(l.prev)+1)
		l.next++
	}
	early := 1
	if l.late {
		early = 0
	}
	for l.width < 12 && l.next+early >= 1<<l.width {
		l.width++
	}
	l.prev = code
	l.rest = l.buf[:n]
	return true
}
