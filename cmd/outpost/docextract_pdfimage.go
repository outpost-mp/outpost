package main

// Small pictures inside a PDF page's own instructions (inline images: BI, its settings, ID, raw bytes, EI). The PDF
// library does not know them and reads their bytes as instructions: a "(" among them opens a string that runs to the end
// of the page, a ")" ends the reading. pdfWithoutImages gives it the instructions without the pictures.

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"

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
// bytes once, and at most a few times more for ends of images.
func cutInlineImages(s []byte) (out []byte, found bool) {
	if !bytes.Contains(s, []byte("BI")) || !bytes.Contains(s, []byte("ID")) {
		return s, false
	}
	kept := 0   // s up to here is in out, or was cut
	image := -1 // where the last BI is
	spaced := 0 // the last end found with white space before its EI; -1 when there is none further on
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
				end := inlineImageExact(s, i, string(s[image+2:from]))
				if end < 0 {
					if spaced >= 0 && spaced < i+3 { // it is behind; any other is still the next one
						spaced = inlineImageEnd(s, i+1, true)
					}
					end = spaced
					// Some programs write no white space. The spaced EI is then that of a later image, and what stands between is text.
					if near := inlineImageEnd(s[:max(end, 0)], i+1, false); end < 0 {
						end = inlineImageEnd(s, i+1, false)
					} else if near >= 0 && near < end && hasInlineImage(s[near:end]) {
						end = near
					}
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

// inlineImageExact returns the place after the EI of an image whose settings (head, from BI to ID) say how long its bytes
// are, or -1 when they do not, or when no EI stands there. at is just after the ID.
func inlineImageExact(s []byte, at int, head string) int {
	size := inlineImageSize(head)
	if size < 0 || at >= len(s) {
		return -1
	}
	starts := []int{at + 1}
	if s[at] == '\r' && at+1 < len(s) && s[at+1] == '\n' {
		starts = []int{at + 2, at + 1}
	}
	for _, i := range starts {
		i += size
		for n := 0; n < 2 && i < len(s) && pdfSpace(s[i]); n++ {
			i++
		}
		if i+2 <= len(s) && s[i] == 'E' && s[i+1] == 'I' && (i+2 == len(s) || pdfSpace(s[i+2]) || pdfDelim(s[i+2])) {
			return i + 2
		}
	}
	return -1
}

var pdfApart = strings.NewReplacer("/", " /", "[", " [ ", "]", " ] ")

// inlineImageSize is how many bytes an inline image has, or -1 when its settings do not say: it is compressed and gives no
// length, or its colours are described elsewhere.
func inlineImageSize(head string) int {
	words := strings.Fields(pdfApart.Replace(head))
	wide, high, bits, parts := -1, -1, -1, -1
	packed := false
	for i := 0; i+1 < len(words); i++ {
		v := words[i+1]
		if v == "[" && i+2 < len(words) { // of a list the first tells enough
			v = words[i+2]
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 1<<20 {
			n = -1
		}
		switch words[i] {
		case "/L", "/Length":
			if n >= 0 {
				return n
			}
		case "/W", "/Width":
			wide = n
		case "/H", "/Height":
			high = n
		case "/BPC", "/BitsPerComponent":
			bits = n
		case "/IM", "/ImageMask":
			if v == "true" {
				bits, parts = 1, 1
			}
		case "/F", "/Filter":
			packed = v != "]" && v != "null"
		case "/CS", "/ColorSpace":
			switch v {
			case "/G", "/DeviceGray", "/I", "/Indexed":
				parts = 1
			case "/RGB", "/DeviceRGB":
				parts = 3
			case "/CMYK", "/DeviceCMYK":
				parts = 4
			}
		}
	}
	if packed || wide < 0 || high < 0 || bits < 0 || bits > 16 || parts < 0 {
		return -1
	}
	return high * ((wide*parts*bits + 7) / 8)
}

// hasInlineImage says whether page instructions hold a BI and its ID.
func hasInlineImage(s []byte) bool {
	image := -1
	for i := 0; i < len(s); {
		if pdfSpace(s[i]) || pdfDelim(s[i]) {
			i++
			continue
		}
		from := i
		for i < len(s) && !pdfSpace(s[i]) && !pdfDelim(s[i]) {
			i++
		}
		switch string(s[from:min(i, from+3)]) {
		case "BI":
			image = from
		case "ID":
			if image >= 0 && from-image <= pdfMaxImageHead {
				return true
			}
		}
	}
	return false
}
