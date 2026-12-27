package main

// The text of a PDF page, in the order the page draws it. A PDF has no words or lines: it has runs of glyphs at
// positions. The PDF library's own text functions ignore the relative moves (Td, TD, T*) and the widths of the
// glyphs, so words ran together at line ends and in tables, and a page whose vertical axis is turned over (Chrome
// prints all of them that way) came out bottom line first. pdfPageText follows the text position as a viewer does
// and puts a line break, a space or a tab where the page leaves room for one.

import (
	"encoding/hex"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"outpost/internal/pdf"
)

const (
	pdfSpaceGap     = 0.13 // of the letters' height: a gap this wide is a space that the file does not write
	pdfMaxForms     = 2000 // forms (drawings used inside a page) read per page: one can draw another, many times over
	pdfMaxFormDepth = 8
	pdfMaxFonts     = 1000    // fonts kept for the pages after
	pdfMaxWidths    = 1 << 16 // glyph widths read per font
	pdfMaxCodeHex   = 1024    // hex digits of the text one code stands for; the format allows 512 bytes
	pdfMaxFontCodes = 1 << 18 // codes the ranges in each of a font's tables may cover together: a short file can repeat a range of 65,535
)

// pdfMatrix is [a b c d e f] of the PDF specification: x' = ax + cy + e, y' = bx + dy + f.
type pdfMatrix [6]float64

var pdfIdentity = pdfMatrix{1, 0, 0, 1, 0, 0}

// mul applies m first and n after it.
func (m pdfMatrix) mul(n pdfMatrix) pdfMatrix {
	return pdfMatrix{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

func pdfMatrixOf(at func(int) float64) pdfMatrix {
	var m pdfMatrix
	for i := range m {
		m[i] = at(i)
	}
	return m
}

// pdfFont is what the walker needs of a font: what each code says and how far it moves the position, in parts of the
// font size.
type pdfFont struct {
	letters   [256]string    // of a font of single-byte codes
	charset   *pdf.Charset   // of a font of longer codes, when they are in a known order
	font      pdf.Value      // of a composite font, until cids is asked for
	cids      func(int) rune // letters of glyph numbers, where the tables above say nothing
	unicode   map[int]string // from the font's ToUnicode table, which wins over all
	composite bool           // two bytes per code
	widths    map[int]float64
	missing   float64
}

func newPDFFont(v pdf.Value) *pdfFont {
	f := &pdfFont{widths: map[int]float64{}, missing: 0.5}
	if tu := v.Key("ToUnicode"); tu.Kind() == pdf.Stream {
		f.unicode = pdfToUnicode(tu)
	}
	if v.Key("Subtype").Name() == "Type0" {
		f.composite, f.missing, f.charset = true, 1, pdf.CharsetOf(v)
		f.font = v
		d := v.Key("DescendantFonts").Index(0)
		if dw := d.Key("DW"); !dw.IsNull() {
			f.missing = dw.Float64() / 1000
		}
		// W is a list of "first [w1 w2 ...]" and "first last w".
		w := d.Key("W")
		for i, named := 0, 0; i+1 < w.Len() && len(f.widths) < pdfMaxWidths && named < pdfMaxFontCodes; {
			first := int(w.Index(i).Int64())
			if list := w.Index(i + 1); list.Kind() == pdf.Array {
				for j := 0; j < min(list.Len(), pdfMaxWidths); j++ {
					f.widths[first+j] = list.Index(j).Float64() / 1000
					named++
				}
				i += 2
				continue
			}
			last, width := int(w.Index(i+1).Int64()), w.Index(i+2).Float64()/1000
			for c := max(first, 0); c <= min(last, pdfMaxWidths-1); c++ {
				f.widths[c] = width
				named++
			}
			i += 3
		}
		return f
	}
	f.letters = pdf.Letters(v)
	unit := 1.0 / 1000
	if v.Key("Subtype").Name() == "Type3" { // its widths are in the font's own units
		if u := v.Key("FontMatrix").Index(0).Float64(); u != 0 {
			unit = math.Abs(u)
		}
	}
	if w := v.Key("Widths"); w.Len() > 0 {
		first := int(v.Key("FirstChar").Int64())
		for i := 0; i < min(w.Len(), 256); i++ {
			f.widths[first+i] = w.Index(i).Float64() * unit
		}
		if mw := v.Key("FontDescriptor").Key("MissingWidth"); !mw.IsNull() {
			f.missing = mw.Float64() * unit
		}
		return f
	}
	// One of the 14 fonts every viewer has: the file does not repeat their widths. Courier's are all the same.
	if strings.Contains(v.Key("BaseFont").Name(), "Courier") {
		f.missing = 0.6
		return f
	}
	widths := standardWidths(v.Key("BaseFont").Name())
	for code, s := range f.letters {
		r, _ := utf8.DecodeRuneInString(norm.NFD.String(s)) // the first: an é is as wide as an e
		if r >= ' ' && r <= '~' {
			f.widths[code] = float64(widths[r-' ']) / 1000
		}
	}
	return f
}

// pdfToUnicode reads a font's table from codes to text. The library reads it only for fonts without an encoding of
// their own; the fonts Chrome makes of web fonts have an encoding of made-up glyph names, so all their text was
// garbage. A table that cannot be read gives none.
func pdfToUnicode(strm pdf.Value) map[int]string {
	data, _ := io.ReadAll(io.LimitReader(strm.Reader(), 4<<20))
	m := map[int]string{}
	named := 0
	s := string(data)
	for {
		_, rest, ok := strings.Cut(s, "beginbf")
		if !ok {
			return m
		}
		section, after, _ := strings.Cut(rest, "endbf")
		s = after
		isRange := strings.HasPrefix(section, "range")
		var args []string // the hex strings so far, "[" for the start of a list
		inList := false
		for section != "" && len(m) < pdfMaxWidths && named < pdfMaxFontCodes {
			i := strings.IndexAny(section, "<[]")
			if i < 0 {
				break
			}
			c := section[i]
			section = section[i+1:]
			switch c {
			case '[':
				inList, args = true, append(args, "[")
				continue
			case ']':
				inList = false
			case '<':
				code, more, ok := strings.Cut(section, ">")
				if !ok {
					return m
				}
				if len(code) > pdfMaxCodeHex { // a range reads it once for each of its codes
					code = ""
				}
				section, args = more, append(args, code)
			}
			switch {
			case inList:
			case !isRange && len(args) == 2:
				m[pdfHexCode(args[0])] = pdfHexText(args[1], 0)
				args = nil
			case isRange && len(args) >= 3:
				lo, hi := pdfHexCode(args[0]), pdfHexCode(args[1])
				for c := lo; c <= hi && c-lo < pdfMaxWidths; c++ {
					named++
					if args[2] != "[" {
						m[c] = pdfHexText(args[2], c-lo)
					} else if n := 3 + c - lo; n < len(args) {
						m[c] = pdfHexText(args[n], 0)
					} else {
						break
					}
				}
				args = nil
			}
		}
	}
}

func pdfHexCode(s string) int {
	n, err := strconv.ParseUint(strings.TrimSpace(s), 16, 32)
	if err != nil {
		return -1
	}
	return int(n)
}

// pdfHexText is UTF-16 text written in hex, with its last unit raised by add.
func pdfHexText(s string, add int) string {
	b, err := hex.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil || len(b) == 0 {
		return ""
	}
	if len(b) == 1 {
		b = []byte{0, b[0]}
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
	}
	u[len(u)-1] += uint16(add)
	text := strings.ReplaceAll(string(utf16.Decode(u)), "\x00", "")
	if len(u) > 1 && hasRTL(text) {
		return reversed(text) // one sign for two letters, such as Arabic lam-alef: from left to right, as the letters around it
	}
	return text
}

// pdfGlyph is one code of a string: its number, its text and its width.
type pdfGlyph struct {
	code  int
	text  string
	width float64
}

// glyphs splits a string into the font's codes. Those that nothing in the file explains read as U+FFFD.
func (f *pdfFont) glyphs(raw string) []pdfGlyph {
	out := make([]pdfGlyph, 0, len(raw))
	for len(raw) > 0 {
		n, g := 1, pdfGlyph{code: int(raw[0])}
		switch {
		case !f.composite:
			g.text, g.width = f.letters[raw[0]], f.width(g.code)
		case f.charset != nil:
			glyph := 0
			n, g.text, glyph = f.charset.Next(raw)
			for _, c := range []byte(raw[1:n]) {
				g.code = g.code<<8 | int(c)
			}
			if g.text == string(utf8.RuneError) && f.unicode[g.code] == "" {
				g.text = f.cidText(glyph, g.text)
			}
			if glyph >= 0 {
				g.width = f.width(glyph)
			} else if g.width = f.missing; len(g.text) == 1 { // the widths are by glyph: a Latin letter is about half as wide
				g.width /= 2
			}
		case len(raw) == 1:
			return out
		default:
			n = 2
			g.code = g.code<<8 | int(raw[1])
			g.text, g.width = string(utf8.RuneError), f.width(g.code)
			if f.unicode[g.code] == "" {
				g.text = f.cidText(g.code, g.text)
			}
		}
		if s := f.unicode[g.code]; s != "" {
			g.text = s
		}
		out, raw = append(out, g), raw[n:]
	}
	return out
}

// cidText is the letter of a glyph number, or other when the font does not tell.
func (f *pdfFont) cidText(cid int, other string) string {
	if !f.font.IsNull() { // only now: it may mean reading the whole font program
		f.cids, f.font = pdf.CIDLetters(f.font), pdf.Value{}
	}
	if f.cids != nil {
		if r := f.cids(cid); r != 0 {
			return string(r)
		}
	}
	return other
}

// standardWidths are the widths of the characters from space to ~ in one of the fonts every viewer has, in thousandths of
// the font size. With those of Helvetica for all, a line in Times counted as longer than it is, and the word placed after
// it had no gap before it.
func standardWidths(font string) *[95]int {
	bold := strings.Contains(font, "Bold")
	switch {
	case !strings.Contains(font, "Times") && bold:
		return &helveticaBoldWidths
	case !strings.Contains(font, "Times"):
		return &helveticaWidths
	case bold:
		return &timesBoldWidths
	case strings.Contains(font, "Italic"):
		return &timesItalicWidths
	}
	return &timesWidths
}

var (
	helveticaWidths = [95]int{
		278, 278, 355, 556, 556, 889, 667, 191, 333, 333, 389, 584, 278, 333, 278, 278,
		556, 556, 556, 556, 556, 556, 556, 556, 556, 556, 278, 278, 584, 584, 584, 556,
		1015, 667, 667, 722, 722, 667, 611, 778, 722, 278, 500, 667, 556, 833, 722, 778,
		667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 278, 278, 278, 469, 556,
		333, 556, 556, 500, 556, 556, 278, 556, 556, 222, 222, 500, 222, 833, 556, 556,
		556, 556, 333, 500, 278, 556, 500, 722, 500, 500, 500, 334, 260, 334, 584,
	}
	helveticaBoldWidths = [95]int{
		278, 333, 474, 556, 556, 889, 722, 238, 333, 333, 389, 584, 278, 333, 278, 278,
		556, 556, 556, 556, 556, 556, 556, 556, 556, 556, 333, 333, 584, 584, 584, 611,
		975, 722, 722, 722, 722, 667, 611, 778, 722, 278, 556, 722, 611, 833, 722, 778,
		667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 333, 278, 333, 584, 556,
		333, 556, 611, 556, 611, 556, 333, 611, 611, 278, 278, 556, 278, 889, 611, 611,
		611, 611, 389, 556, 333, 611, 556, 778, 556, 556, 500, 389, 280, 389, 584,
	}
	timesWidths = [95]int{
		250, 333, 408, 500, 500, 833, 778, 180, 333, 333, 500, 564, 250, 333, 250, 278,
		500, 500, 500, 500, 500, 500, 500, 500, 500, 500, 278, 278, 564, 564, 564, 444,
		921, 722, 667, 667, 722, 611, 556, 722, 722, 333, 389, 722, 611, 889, 722, 722,
		556, 722, 667, 556, 611, 722, 722, 944, 722, 722, 611, 333, 278, 333, 469, 500,
		333, 444, 500, 444, 500, 444, 333, 500, 500, 278, 278, 500, 278, 778, 500, 500,
		500, 500, 333, 389, 278, 500, 500, 722, 500, 500, 444, 480, 200, 480, 541,
	}
	timesBoldWidths = [95]int{
		250, 333, 555, 500, 500, 1000, 833, 278, 333, 333, 500, 570, 250, 333, 250, 278,
		500, 500, 500, 500, 500, 500, 500, 500, 500, 500, 333, 333, 570, 570, 570, 500,
		930, 722, 667, 722, 722, 667, 611, 778, 778, 389, 500, 778, 667, 944, 722, 778,
		611, 778, 722, 556, 667, 722, 722, 1000, 722, 722, 667, 333, 278, 333, 581, 500,
		333, 500, 556, 444, 556, 444, 333, 500, 556, 278, 333, 556, 278, 833, 556, 500,
		556, 556, 444, 389, 333, 556, 500, 722, 500, 500, 444, 394, 220, 394, 520,
	}
	timesItalicWidths = [95]int{
		250, 333, 420, 500, 500, 833, 778, 214, 333, 333, 500, 675, 250, 333, 250, 278,
		500, 500, 500, 500, 500, 500, 500, 500, 500, 500, 333, 333, 675, 675, 675, 500,
		920, 611, 611, 667, 722, 611, 611, 722, 722, 333, 444, 667, 556, 833, 667, 722,
		611, 722, 611, 500, 556, 722, 611, 833, 611, 556, 556, 389, 278, 389, 422, 500,
		333, 500, 500, 444, 500, 444, 278, 500, 500, 278, 278, 444, 278, 722, 500, 500,
		500, 500, 389, 389, 278, 500, 444, 667, 444, 444, 389, 400, 275, 400, 541,
	}
)

func (f *pdfFont) width(code int) float64 {
	if w, ok := f.widths[code]; ok {
		return w
	}
	return f.missing
}

// pdfState is the part of the graphics state that places text (saved by q, restored by Q).
type pdfState struct {
	ctm                    pdfMatrix
	font                   *pdfFont
	size, charGap, wordGap float64
	scale, leading, rise   float64
}

type pdfWalk struct {
	done     strings.Builder // the lines written so far
	out      strings.Builder // the line being written
	max      int             // stop adding text at this length
	forms    int
	fonts    map[uint32]*pdfFont // of the whole document, by the number of the object
	st       pdfState
	tm, line pdfMatrix // where the next glyph goes, and where the line began

	marks  []bool  // the marked content open now: true for one with a text of its own
	actual *string // that text, until it is written; then empty, so that the glyphs it stands for are left out

	started    bool
	endX, endY float64 // where the last run ended, on the page
	dirX, dirY float64 // which way it ran
	height     float64 // its letters' height on the page

	runs           []pdfRun // the pieces of the line being written
	rtl, asWritten bool     // it holds right-to-left text; and that is in reading order as it stands
}

var errPDFEnough = errors.New("enough text")

// pdfPageText is the text of one page, at most about limit bytes. A page that is damaged half way gives what came before.
// fonts are those read for the pages before it.
func pdfPageText(p pdf.Page, limit int, fonts map[uint32]*pdfFont) string {
	w := &pdfWalk{max: limit, fonts: fonts}
	w.st = pdfState{ctm: pdfIdentity, scale: 1}
	func() {
		defer func() { _ = recover() }() // errPDFEnough, or a fault in the reader: what came before it is kept
		w.stream(p.V.Key("Contents"), p.Resources(), 0)
	}()
	w.endLine()
	var lines []string
	for ln := range strings.SplitSeq(w.done.String(), "\n") {
		if ln = strings.TrimSpace(ln); ln != "" {
			lines = append(lines, ln)
		}
	}
	return strings.Join(lines, "\n")
}

// stream follows the operators of one content stream.
func (w *pdfWalk) stream(strm, res pdf.Value, depth int) {
	if strm.Kind() != pdf.Stream && strm.Kind() != pdf.Array {
		return
	}
	fonts := map[string]*pdfFont{} // read when first used
	var saved []pdfState
	w.tm, w.line = pdfIdentity, pdfIdentity
	pdf.Interpret(pdfWithoutImages(pdf.Contents(strm)), func(stk *pdf.Stack, op string) {
		args := make([]pdf.Value, stk.Len())
		for i := len(args) - 1; i >= 0; i-- {
			args[i] = stk.Pop()
		}
		num := func(i int) float64 { // a missing operand counts as 0, as in most viewers
			if i < len(args) {
				return args[i].Float64()
			}
			return 0
		}
		last := func() pdf.Value { // the operand of an operator that takes one
			if len(args) == 0 {
				return pdf.Value{}
			}
			return args[len(args)-1]
		}
		switch op {
		case "q":
			saved = append(saved, w.st)
		case "Q":
			if n := len(saved); n > 0 {
				w.st, saved = saved[n-1], saved[:n-1]
			}
		case "cm":
			w.st.ctm = pdfMatrixOf(num).mul(w.st.ctm)
		case "BT":
			w.tm, w.line = pdfIdentity, pdfIdentity
		case "Tf":
			if len(args) < 2 {
				return
			}
			name := args[0].Name()
			f, ok := fonts[name]
			if !ok {
				f = w.font(res.Key("Font"), name)
				fonts[name] = f
			}
			w.st.font, w.st.size = f, num(1)
		case "Tc":
			w.st.charGap = num(0)
		case "Tw":
			w.st.wordGap = num(0)
		case "Tz":
			w.st.scale = num(0) / 100
		case "TL":
			w.st.leading = num(0)
		case "Ts":
			w.st.rise = num(0)
		case "Td":
			w.move(num(0), num(1))
		case "TD":
			w.st.leading = -num(1)
			w.move(num(0), num(1))
		case "Tm":
			w.tm = pdfMatrixOf(num)
			w.line = w.tm
		case "T*":
			w.move(0, -w.st.leading)
		case "'":
			w.move(0, -w.st.leading)
			w.show(last().RawString())
		case `"`:
			w.st.wordGap, w.st.charGap = num(0), num(1)
			w.move(0, -w.st.leading)
			w.show(last().RawString())
		case "Tj":
			w.show(last().RawString())
		case "TJ":
			v := last()
			for i := 0; i < v.Len(); i++ {
				switch x := v.Index(i); x.Kind() {
				case pdf.String:
					w.show(x.RawString())
				case pdf.Integer, pdf.Real:
					w.advance(-x.Float64() / 1000 * w.st.size * w.st.scale)
				}
			}
		case "BDC": // /Span << /ActualText (...) >>: glyphs that the font's tables cannot name
			t := last().Key("ActualText")
			own := t.Kind() == pdf.String && w.actual == nil
			if own {
				text := t.Text()
				w.actual = &text
			}
			w.marks = append(w.marks, own)
		case "BMC":
			w.marks = append(w.marks, false)
		case "EMC":
			if n := len(w.marks); n > 0 {
				if w.marks[n-1] {
					w.actual = nil
				}
				w.marks = w.marks[:n-1]
			}
		case "Do":
			form := res.Key("XObject").Key(last().Name())
			if form.Key("Subtype").Name() != "Form" || depth >= pdfMaxFormDepth || w.forms >= pdfMaxForms {
				return
			}
			w.forms++
			st, tm, line := w.st, w.tm, w.line
			if m := form.Key("Matrix"); m.Len() == 6 {
				w.st.ctm = pdfMatrixOf(func(i int) float64 { return m.Index(i).Float64() }).mul(w.st.ctm)
			}
			own := form.Key("Resources")
			if own.IsNull() {
				own = res
			}
			w.stream(form, own, depth+1)
			w.st, w.tm, w.line = st, tm, line
		}
	})
}

// font reads the font of a name, once for all the pages that use it.
func (w *pdfWalk) font(list pdf.Value, name string) *pdfFont {
	v := list.Key(name)
	own := v.ID() != 0 && v.ID() != list.ID() // an object of its own, not part of the list
	if f := w.fonts[v.ID()]; own && f != nil {
		return f
	}
	f := newPDFFont(v)
	if own && w.fonts != nil && len(w.fonts) < pdfMaxFonts {
		w.fonts[v.ID()] = f
	}
	return f
}

// move starts a new line at an offset from the start of this one.
func (w *pdfWalk) move(x, y float64) {
	w.line = pdfMatrix{1, 0, 0, 1, x, y}.mul(w.line)
	w.tm = w.line
}

func (w *pdfWalk) advance(x float64) { w.tm = pdfMatrix{1, 0, 0, 1, x, 0}.mul(w.tm) }

// show adds one run of glyphs, after whatever the space between it and the last run stands for.
func (w *pdfWalk) show(raw string) {
	f := w.st.font
	if f == nil || raw == "" {
		return
	}
	if w.done.Len()+w.out.Len() >= w.max {
		panic(errPDFEnough) // the only way out of pdf.Interpret; caught in pdfPageText
	}
	glyphs := f.glyphs(raw)
	var said strings.Builder
	for _, g := range glyphs {
		said.WriteString(g.text)
	}
	text := said.String()
	if w.actual != nil {
		text, *w.actual = *w.actual, ""
	}
	at := pdfMatrix{1, 0, 0, 1, 0, w.st.rise}.mul(w.tm).mul(w.st.ctm)
	dirX, dirY := at[0], at[1]
	if n := math.Hypot(dirX, dirY); n > 0 {
		dirX, dirY = dirX/n, dirY/n
	}
	height := math.Abs(w.st.size) * math.Hypot(at[2], at[3])
	if text != "" {
		if w.started {
			w.gap(text, at[4]-w.endX, at[5]-w.endY, dirX, dirY, height)
		}
		w.out.WriteString(text)
	}
	begin := at

	move := 0.0
	for _, g := range glyphs {
		move += g.width*w.st.size + w.st.charGap
		if !f.composite && g.code == ' ' {
			move += w.st.wordGap
		}
	}
	w.advance(move * w.st.scale)
	if text != "" || w.actual != nil {
		end := pdfMatrix{1, 0, 0, 1, 0, w.st.rise}.mul(w.tm).mul(w.st.ctm)
		w.started, w.endX, w.endY, w.dirX, w.dirY, w.height = true, end[4], end[5], dirX, dirY, height
		if text != "" {
			w.keepRun(text, begin, end, dirX, dirY, height)
		}
	}
}

// keepRun remembers a piece of the line being written, for a line that turns out to hold right-to-left text.
func (w *pdfWalk) keepRun(text string, begin, end pdfMatrix, dirX, dirY, height float64) {
	if len(w.runs) >= pdfMaxRuns {
		w.asWritten = true
		return
	}
	if hasRTL(text) {
		w.rtl = true
		if w.actual != nil { // given beside the signs, in reading order
			text = string(rightToLeft([]rune(text)))
		}
		if begin[0]*begin[3]-begin[1]*begin[2] < 0 { // mirrored, as the hidden text of a scan: in reading order already
			w.asWritten = true
		}
	}
	w.runs = append(w.runs, pdfRun{text, begin[4]*dirX + begin[5]*dirY, end[4]*dirX + end[5]*dirY, height})
}

// endLine puts the line just written in reading order if it holds right-to-left text.
func (w *pdfWalk) endLine() {
	if w.rtl && !w.asWritten {
		w.done.WriteString(pdfLineText(w.runs))
	} else {
		w.done.WriteString(w.out.String())
	}
	w.out.Reset()
	w.runs, w.rtl, w.asWritten = w.runs[:0], false, false
}

// gap writes the separator between the last run and text, which begins dx, dy away from its end.
func (w *pdfWalk) gap(text string, dx, dy, dirX, dirY, height float64) {
	along, across := dx*dirX+dy*dirY, math.Abs(dy*dirX-dx*dirY)
	h := max(height, w.height)
	switch {
	case across > h/2 || dirX*w.dirX+dirY*w.dirY < 0.9: // more than a raised or lowered number, or turned text
		w.endLine()
		w.done.WriteByte('\n')
	case along > 1.5*h: // the next cell of a table
		w.out.WriteByte('\t')
	case along > pdfSpaceGap*h || along < -h:
		if s := w.out.String(); !strings.HasSuffix(s, " ") && !strings.HasPrefix(text, " ") {
			w.out.WriteByte(' ')
		}
	}
}
