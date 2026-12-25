package main

// Small pictures inside a PDF page's own instructions (inline images: BI, its settings, ID, raw bytes, EI). The PDF
// library does not know them and reads their bytes as instructions: a "(" among them opens a string that runs to the end
// of the page, a ")" ends the reading. pdfWithoutImages gives it the instructions without the pictures.

import (
	"bytes"
	"fmt"
	"io"

	"github.com/ledongthuc/pdf"
)

const (
	pdfMaxImageScan = 32 << 20 // instructions of one page or form looked through; longer ones are read as they are
	pdfMaxImageHead = 16 << 10 // from BI to ID
)

// pdfWithoutImages returns strm, or when it holds inline images the same instructions without them.
func pdfWithoutImages(strm pdf.Value) pdf.Value {
	var parts []io.Reader // as pdf.Interpret joins them
	if strm.Kind() == pdf.Array {
		for i := 0; i < strm.Len(); i++ {
			parts = append(parts, strm.Index(i).Reader())
		}
	} else {
		parts = append(parts, strm.Reader())
	}
	// A stream that is damaged further on gives what came before, as it does to pdf.Interpret.
	data, _ := io.ReadAll(io.LimitReader(io.MultiReader(parts...), pdfMaxImageScan+1))
	if len(data) > pdfMaxImageScan {
		return strm
	}
	cut, found := cutInlineImages(data)
	if !found {
		return strm
	}
	// The library takes instructions only from a stream of a PDF, so they are put into one.
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	at := b.Len()
	fmt.Fprintf(&b, "1 0 obj\n<< /Length %d >>\nstream\n", len(cut))
	b.Write(cut)
	b.WriteString("\nendstream\nendobj\n")
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 2\n0000000000 65535 f \n%010d 00000 n \ntrailer\n<< /Size 2 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", at, xref)
	r, err := pdf.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	if err != nil {
		return strm
	}
	if v := r.Trailer().Key("Root"); v.Kind() == pdf.Stream {
		return v
	}
	return strm
}

func pdfSpace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\r' || c == '\t' || c == '\f' || c == 0
}

func pdfDelim(c byte) bool { return bytes.IndexByte([]byte("()<>[]{}/%"), c) >= 0 }

// cutInlineImages returns page instructions without their inline images, and whether there were any. It goes over the
// bytes once, and at most twice more for ends of images.
func cutInlineImages(s []byte) (out []byte, found bool) {
	if !bytes.Contains(s, []byte("BI")) || !bytes.Contains(s, []byte("ID")) {
		return s, false
	}
	kept := 0      // s up to here is in out, or was cut
	image := -1    // where the last BI is
	strict := true // an EI after white space may still be found
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == '%':
			for i < len(s) && s[i] != '\n' && s[i] != '\r' {
				i++
			}
		case c == '(':
			depth := 0
			for ; i < len(s); i++ {
				if s[i] == '\\' {
					i++
				} else if s[i] == '(' {
					depth++
				} else if s[i] == ')' {
					if depth--; depth == 0 {
						break
					}
				}
			}
			i++
		case c == '<' && i+1 < len(s) && s[i+1] == '<':
			i += 2
		case c == '<':
			for i < len(s) && s[i] != '>' {
				i++
			}
			i++
		case c == '/':
			for i++; i < len(s) && !pdfSpace(s[i]) && !pdfDelim(s[i]); i++ {
			}
		case pdfSpace(c) || pdfDelim(c):
			i++
		default:
			from := i
			for i < len(s) && !pdfSpace(s[i]) && !pdfDelim(s[i]) {
				i++
			}
			switch word := string(s[from:min(i, from+3)]); {
			case word == "BI":
				image = from
			case word == "ID" && image >= 0 && from-image <= pdfMaxImageHead:
				end := -1
				if strict {
					end = inlineImageEnd(s, i+1, true)
					strict = end >= 0
				}
				if end < 0 {
					end = inlineImageEnd(s, i+1, false)
				}
				if end < 0 { // no end: nothing after it can be told from the picture
					return append(out, s[kept:]...), found
				}
				out = append(append(out, s[kept:image]...), ' ')
				kept, i, image, found = end, end, -1, true
			}
		}
	}
	return append(out, s[kept:]...), found
}

// inlineImageEnd returns the place after the EI that ends an image whose bytes begin at from, or -1. The bytes can hold
// "EI" too, so what follows must look like instructions; spaced asks for white space before it, as most programs write.
func inlineImageEnd(s []byte, from int, spaced bool) int {
	for i := from; i+2 <= len(s); i++ {
		n := bytes.Index(s[i:], []byte("EI"))
		if n < 0 {
			return -1
		}
		i += n
		if spaced && !pdfSpace(s[i-1]) {
			continue
		}
		after := s[i+2 : min(i+2+12, len(s))]
		if len(after) > 0 && !pdfSpace(after[0]) {
			continue
		}
		if bytes.ContainsFunc(after, func(r rune) bool { return r > '~' || r < ' ' && r != '\n' && r != '\r' && r != '\t' }) {
			continue
		}
		return i + 2
	}
	return -1
}
