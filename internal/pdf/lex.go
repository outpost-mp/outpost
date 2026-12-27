// Copyright 2014 The Go Authors.  All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Reading of PDF tokens and objects from a raw byte stream.

package pdf

import (
	"fmt"
	"io"
	"strconv"
)

// A token is a PDF token in the input stream, one of the following Go types:
//
//	bool, a PDF boolean
//	int64, a PDF integer
//	float64, a PDF real
//	string, a PDF string literal
//	keyword, a PDF keyword
//	name, a PDF name without the leading slash
type token interface{}

// A name is a PDF name, without the leading slash.
type name string

// A keyword is a PDF keyword.
// Delimiter tokens used in higher-level syntax,
// such as "<<", ">>", "[", "]", "{", "}", are also treated as keywords.
type keyword string

// maxObjectDepth is the maximum nesting depth for PDF objects (dicts, arrays,
// and indirect object definitions). Malicious files can nest millions of
// "N N obj" tokens to exhaust the Go call stack; what is nested deeper reads as null.
const maxObjectDepth = 1000

// A buffer holds buffered input bytes from the PDF file.
type buffer struct {
	r           io.Reader // source of data
	buf         []byte    // buffered data
	pos         int       // read index in buf
	offset      int64     // offset at end of buf; aka offset of next read
	tmp         []byte    // scratch space for accumulating token
	unread      []token   // queue of read but then unread tokens
	allowEOF    bool      // the end of the data ends the reading; otherwise it is a fault
	allowObjptr bool
	allowStream bool
	eof         bool
	decrypt     func(ptr objptr, s string) string // nil when the strings are not encrypted
	objptr      objptr
	depth       int // current object nesting depth
}

// newBuffer returns a new buffer reading from r at the given offset.
func newBuffer(r io.Reader, offset int64) *buffer {
	return &buffer{
		r:           r,
		offset:      offset,
		buf:         make([]byte, 0, 4096),
		allowObjptr: true,
		allowStream: true,
	}
}

func (b *buffer) readByte() byte {
	if b.pos >= len(b.buf) {
		b.reload()
		if b.pos >= len(b.buf) {
			return '\n'
		}
	}
	c := b.buf[b.pos]
	b.pos++
	return c
}

func (b *buffer) reload() bool {
	n, err := b.r.Read(b.buf[:cap(b.buf)])
	if n == 0 && err != nil {
		b.buf = b.buf[:0]
		b.pos = 0
		b.eof = true
		if !b.allowEOF {
			panic(fmt.Errorf("the file ends at %d in the middle of something", b.offset))
		}
		return false
	}
	b.offset += int64(n)
	b.buf = b.buf[:n]
	b.pos = 0
	return true
}

func (b *buffer) readOffset() int64 {
	return b.offset - int64(len(b.buf)) + int64(b.pos)
}

func (b *buffer) unreadByte() {
	if b.pos > 0 {
		b.pos--
	}
}

func (b *buffer) unreadToken(t token) {
	b.unread = append(b.unread, t)
}

func (b *buffer) readToken() token {
	if n := len(b.unread); n > 0 {
		t := b.unread[n-1]
		b.unread = b.unread[:n-1]
		return t
	}

	// Find first non-space, non-comment byte.
	c := b.readByte()
	for {
		if isSpace(c) {
			if b.eof {
				return io.EOF
			}
			c = b.readByte()
		} else if c == '%' {
			for c != '\r' && c != '\n' {
				c = b.readByte()
			}
		} else {
			break
		}
	}

	switch c {
	case '<':
		if b.readByte() == '<' {
			return keyword("<<")
		}
		b.unreadByte()
		return b.readHexString()

	case '(':
		return b.readLiteralString()

	case '[', ']', '{', '}', ')':
		return keyword(string(c))

	case '/':
		return b.readName()

	case '>':
		if b.readByte() == '>' {
			return keyword(">>")
		}
		b.unreadByte()
		return keyword(">")

	case '+', '-', '.', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		b.unreadByte()
		return b.readNumber()

	default:
		b.unreadByte()
		return b.readKeyword()
	}
}

// readHexString reads up to the closing >. What is no digit is passed over, and a last single digit counts as if a 0 followed.
func (b *buffer) readHexString() token {
	tmp := b.tmp[:0]
	high := -1
	// At the end of the input readByte returns '\n' for ever: b.eof ends the string.
	for c := b.readByte(); c != '>' && !b.eof; c = b.readByte() {
		x := unhex(c)
		switch {
		case x < 0:
		case high < 0:
			high = x
		default:
			tmp = append(tmp, byte(high<<4|x))
			high = -1
		}
	}
	if high >= 0 {
		tmp = append(tmp, byte(high<<4))
	}
	b.tmp = tmp
	return string(tmp)
}

func unhex(b byte) int {
	switch {
	case '0' <= b && b <= '9':
		return int(b) - '0'
	case 'a' <= b && b <= 'f':
		return int(b) - 'a' + 10
	case 'A' <= b && b <= 'F':
		return int(b) - 'A' + 10
	}
	return -1
}

func (b *buffer) readLiteralString() token {
	tmp := b.tmp[:0]
	depth := 1
Loop:
	for !b.eof {
		c := b.readByte()
		switch c {
		default:
			tmp = append(tmp, c)
		case '(':
			depth++
			tmp = append(tmp, c)
		case ')':
			if depth--; depth == 0 {
				break Loop
			}
			tmp = append(tmp, c)
		case '\\':
			switch c = b.readByte(); c {
			default: // the format says: a backslash before any other character is passed over
				tmp = append(tmp, c)
			case 'n':
				tmp = append(tmp, '\n')
			case 'r':
				tmp = append(tmp, '\r')
			case 'b':
				tmp = append(tmp, '\b')
			case 't':
				tmp = append(tmp, '\t')
			case 'f':
				tmp = append(tmp, '\f')
			case '\r':
				if b.readByte() != '\n' {
					b.unreadByte()
				}
			case '\n':
				// no append
			case '0', '1', '2', '3', '4', '5', '6', '7':
				x := int(c - '0')
				for i := 0; i < 2; i++ {
					c = b.readByte()
					if c < '0' || c > '7' {
						b.unreadByte()
						break
					}
					x = x*8 + int(c-'0')
				}
				tmp = append(tmp, byte(x)) // the format says: what does not fit into a byte is dropped
			}
		}
	}
	b.tmp = tmp
	return string(tmp)
}

func (b *buffer) readName() token {
	tmp := b.tmp[:0]
	for {
		c := b.readByte()
		if isDelim(c) || isSpace(c) {
			b.unreadByte()
			break
		}
		if c == '#' {
			c1 := b.readByte()
			hi := unhex(c1)
			if hi < 0 { // a # that stands for itself
				b.unreadByte()
				tmp = append(tmp, c)
				continue
			}
			c2 := b.readByte()
			lo := unhex(c2)
			if lo < 0 {
				b.unreadByte()
				tmp = append(tmp, c, c1)
				continue
			}
			tmp = append(tmp, byte(hi<<4|lo))
			continue
		}
		tmp = append(tmp, c)
	}
	b.tmp = tmp
	return name(string(tmp))
}

// readNumber reads the digits, signs and points there are. "1 0 0 1 72 720cm" and "--5" are written by real programs.
func (b *buffer) readNumber() token {
	tmp := b.tmp[:0]
	minus, point := false, false
	digits := 0
	for {
		c := b.readByte()
		switch {
		case c >= '0' && c <= '9':
			tmp = append(tmp, c)
			digits++
			continue
		case c == '-' && digits == 0 && !point:
			minus = true
			continue
		case c == '+' && digits == 0 && !point:
			continue
		case c == '.' && !point:
			point = true
			tmp = append(tmp, c)
			continue
		case c == '-' || c == '.': // "12-34", "0.1.2": the number before it counts
			for c == '-' || c == '.' || c >= '0' && c <= '9' {
				c = b.readByte()
			}
		}
		if !b.eof {
			b.unreadByte()
		}
		break
	}
	b.tmp = tmp
	s := string(tmp)
	if !point {
		if x, err := strconv.ParseInt(s, 10, 64); err == nil {
			if minus {
				x = -x
			}
			return x
		}
	}
	x, _ := strconv.ParseFloat(s, 64) // no digits at all count as 0
	if minus {
		x = -x
	}
	return x
}

func (b *buffer) readKeyword() token {
	tmp := b.tmp[:0]
	for {
		c := b.readByte()
		if isDelim(c) || isSpace(c) {
			b.unreadByte()
			break
		}
		tmp = append(tmp, c)
	}
	b.tmp = tmp
	switch s := string(tmp); s {
	case "true":
		return true
	case "false":
		return false
	default:
		return keyword(s)
	}
}

// An object is a PDF syntax object, one of the following Go types:
//
//	bool, a PDF boolean
//	int64, a PDF integer
//	float64, a PDF real
//	string, a PDF string literal
//	name, a PDF name without the leading slash
//	dict, a PDF dictionary
//	array, a PDF array
//	stream, a PDF stream
//	objptr, a PDF object reference
//	objdef, a PDF object definition
//
// An object may also be nil, to represent the PDF null.
type object interface{}

type dict map[name]object

type array []object

type stream struct {
	hdr    dict
	ptr    objptr
	offset int64
}

type objptr struct {
	id  uint32
	gen uint16
}

type objdef struct {
	ptr objptr
	obj object
}

// readObject reads the next object. What is no object reads as null, except for the keywords that end one, which are left
// for the caller.
func (b *buffer) readObject() object {
	b.depth++
	defer func() { b.depth-- }()

	tok := b.readToken()
	if b.depth > maxObjectDepth {
		return nil
	}
	if tok == io.EOF {
		return nil
	}
	if kw, ok := tok.(keyword); ok {
		switch kw {
		case "<<":
			return b.readDict()
		case "[":
			return b.readArray()
		case ">>", "]", "endobj", "stream", "endstream":
			if b.depth > 1 {
				b.unreadToken(tok)
			}
		}
		return nil
	}

	if str, ok := tok.(string); ok && b.decrypt != nil && b.objptr.id != 0 {
		return b.decrypt(b.objptr, str)
	}

	if !b.allowObjptr {
		return tok
	}

	if t1, ok := tok.(int64); ok && int64(uint32(t1)) == t1 {
		tok2 := b.readToken()
		if t2, ok := tok2.(int64); ok && int64(uint16(t2)) == t2 {
			tok3 := b.readToken()
			switch tok3 {
			case keyword("R"):
				return objptr{uint32(t1), uint16(t2)}
			case keyword("obj"):
				if b.depth > 1 { // the next object begins: this one was never closed
					b.unreadToken(keyword("endobj"))
					return nil
				}
				old := b.objptr
				b.objptr = objptr{uint32(t1), uint16(t2)}
				obj := b.readObject() // an "endobj" after it is not looked for: some files have none
				b.objptr = old
				return objdef{objptr{uint32(t1), uint16(t2)}, obj}
			}
			b.unreadToken(tok3)
		}
		b.unreadToken(tok2)
	}
	return tok
}

func (b *buffer) readArray() object {
	x := array{}
	for {
		tok := b.readToken()
		if tok == io.EOF || tok == keyword("]") {
			break
		}
		b.unreadToken(tok)
		if tok == keyword("endobj") || tok == keyword("stream") || tok == keyword("endstream") || tok == keyword(">>") { // never closed
			break
		}
		x = append(x, b.readObject())
	}
	return x
}

func (b *buffer) readDict() object {
	x := make(dict)
	for {
		tok := b.readToken()
		if tok == io.EOF || tok == keyword(">>") {
			break
		}
		if tok == keyword("endobj") || tok == keyword("stream") || tok == keyword("obj") { // never closed
			if tok == keyword("obj") {
				tok = keyword("endobj")
			}
			b.unreadToken(tok)
			break
		}
		n, ok := tok.(name)
		if !ok { // no key: passed over
			continue
		}
		tok = b.readToken()
		b.unreadToken(tok)
		if tok == keyword(">>") { // a key without a value
			continue
		}
		x[n] = b.readObject()
	}

	if !b.allowStream {
		return x
	}

	tok := b.readToken()
	if tok != keyword("stream") {
		b.unreadToken(tok)
		return x
	}

	c := b.readByte()
	for c == ' ' || c == '\t' {
		c = b.readByte()
	}
	switch c {
	case '\r':
		if b.readByte() != '\n' {
			b.unreadByte()
		}
	case '\n':
		// ok
	default:
		b.unreadByte()
	}

	return stream{x, b.objptr, b.readOffset()}
}

func isSpace(b byte) bool {
	switch b {
	case '\x00', '\t', '\n', '\f', '\r', ' ':
		return true
	}
	return false
}

func isDelim(b byte) bool {
	switch b {
	case '<', '>', '(', ')', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}
