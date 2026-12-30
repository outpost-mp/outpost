package main

// More document readers for chat and tasks: PowerPoint (.pptx, slide text and
// speaker notes), OpenDocument presentations (.odp), RTF, EPUB and .zip archives
// (a listing of the files, plus the text and documents inside). All pure Go with
// the standard library. These files come from people and from links, so every
// reader has limits on the work one file may cause: zip parts are read through
// LimitReaders (the sizes in a zip header are not trusted), the bytes unpacked
// from one file are counted against a budget, and the text kept stops at maxDocText.

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/text/encoding"
)

const (
	maxSlides          = 1000      // slides read from one presentation
	maxEPUBChapters    = 2000      // spine items read from one book
	maxPartsUnpacked   = 256 << 20 // unpacked bytes of slide or chapter parts read from one file
	maxZipListed       = 2000      // entries named in a zip's listing
	maxZipTextFiles    = 200       // text files read from one zip
	maxZipDocs         = 10        // documents (PDF, DOCX, ...) read from one zip
	maxZipTextFile     = 4 << 20   // one text file inside a zip
	maxZipReadUnpacked = 64 << 20  // all files read from one zip, unpacked
	maxRTFDepth        = 1000      // nested { } groups followed in an RTF file
	maxRTFBinarySkip   = 64 << 20  // a \binN may not jump further than this
	zipSkippedDirNames = "__MACOSX .git node_modules .svn .hg"
)

// partReader hands out zip parts while counting what was unpacked against a budget.
type partReader struct {
	zr       *zip.Reader
	budget   int
	unpacked int
}

func (p *partReader) read(name string) ([]byte, error) {
	if p.unpacked >= p.budget {
		return nil, errors.New("read limit reached")
	}
	b, err := zipPart(p.zr, name)
	p.unpacked += len(b)
	return b, err
}

// zipTarget resolves a relationship target (relative to base's folder, or absolute from the zip root).
func zipTarget(base, target string) string {
	if u, err := url.PathUnescape(target); err == nil {
		target = u
	}
	if i := strings.IndexByte(target, '#'); i >= 0 {
		target = target[:i]
	}
	if strings.HasPrefix(target, "/") {
		return strings.TrimPrefix(path.Clean(target), "/")
	}
	return strings.TrimPrefix(path.Join(path.Dir(base), target), "/")
}

type ooxmlRels struct {
	Rel []struct {
		ID     string `xml:"Id,attr"`
		Type   string `xml:"Type,attr"`
		Target string `xml:"Target,attr"`
	} `xml:"Relationship"`
}

// relsFor reads the relationships of an OOXML part (ppt/slides/slide1.xml -> ppt/slides/_rels/slide1.xml.rels).
func relsFor(p *partReader, part string) ooxmlRels {
	var r ooxmlRels
	if b, err := p.read(path.Join(path.Dir(part), "_rels", path.Base(part)+".rels")); err == nil {
		xmlSmall(b, &r)
	}
	return r
}

// ---- PowerPoint ----

var (
	reSlideNum   = regexp.MustCompile(`(\d+)\.xml$`)
	reEmptyNotes = regexp.MustCompile(`\[notes\]\s*(\n\[slide|\n\[notes|\z)`) // a slide whose notes page has no text
	reEPUBDRM    = regexp.MustCompile(`(?i)URI="[^"]+\.x?html?"`)
)

func pptxText(data []byte) (string, int, error) {
	zr, err := openZip(data, "PowerPoint (.pptx)")
	if err != nil {
		return "", 0, err
	}
	p := &partReader{zr: zr, budget: maxPartsUnpacked}
	// Slide order comes from presentation.xml's list and its relationships; without them, slideN.xml in number order.
	var slides []string
	if b, err := p.read("ppt/presentation.xml"); err == nil {
		var pres struct {
			IDs []struct {
				RID string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
			} `xml:"sldIdLst>sldId"`
		}
		xmlSmall(b, &pres)
		rels := map[string]string{}
		for _, r := range relsFor(p, "ppt/presentation.xml").Rel {
			rels[r.ID] = zipTarget("ppt/presentation.xml", r.Target)
		}
		for _, id := range pres.IDs {
			if t := rels[id.RID]; t != "" {
				slides = append(slides, t)
			}
		}
	} else {
		return "", 0, errors.New("not a PowerPoint presentation (ppt/presentation.xml is missing)")
	}
	if len(slides) == 0 {
		for _, f := range zr.File {
			if strings.HasPrefix(f.Name, "ppt/slides/slide") && strings.HasSuffix(f.Name, ".xml") {
				slides = append(slides, f.Name)
			}
		}
		num := func(s string) int {
			m := reSlideNum.FindStringSubmatch(s)
			if m == nil {
				return 0
			}
			n, _ := strconv.Atoi(m[1])
			return n
		}
		sort.Slice(slides, func(i, j int) bool { return num(slides[i]) < num(slides[j]) })
	}
	if len(slides) == 0 {
		return "", 0, errors.New("the presentation has no slides")
	}
	aText := func(n xml.Name) bool { return n.Local == "t" }
	breaks, tabs := map[string]bool{"p": true}, map[string]bool{"tab": true}
	var b strings.Builder
	for i, s := range slides {
		if i >= maxSlides || b.Len() > maxDocText || p.unpacked >= p.budget {
			fmt.Fprintf(&b, "\n…(only the first %d of %d slides were read)\n", i, len(slides))
			break
		}
		part, err := p.read(s)
		if err != nil {
			continue
		}
		mark := fmt.Sprintf("slide %d", i+1)
		if head := part[:min(len(part), 1024)]; strings.Contains(string(head), ` show="0"`) {
			mark += ", hidden"
		}
		rels := relsFor(p, s)
		graphics := officeGraphics(p, s, rels)
		text, _ := xmlTextWith(part, xmlTextOpts{isText: aText, breaks: breaks, tab: tabs, start: func(t xml.StartElement, b *strings.Builder) {
			switch t.Name.Local {
			case "relIds":
				b.WriteString(graphics(xmlAttr(t, "dm")))
			case "chart":
				b.WriteString(graphics(xmlAttr(t, "id")))
			}
		}})
		fmt.Fprintf(&b, "\n[%s]\n%s\n", mark, strings.TrimSpace(text))
		for _, r := range rels.Rel {
			if !strings.HasSuffix(r.Type, "/notesSlide") {
				continue
			}
			np, err := p.read(zipTarget(s, r.Target))
			if err != nil {
				break
			}
			notes, _ := xmlText(np, aText, breaks, tabs)
			var keep []string // the notes page repeats the slide number in a placeholder; drop bare numbers
			for _, ln := range strings.Split(notes, "\n") {
				if ln = strings.TrimSpace(ln); ln != "" {
					if _, err := strconv.Atoi(ln); err != nil {
						keep = append(keep, ln)
					}
				}
			}
			if len(keep) > 0 {
				b.WriteString("[notes]\n" + strings.Join(keep, "\n") + "\n")
			}
			break
		}
	}
	return b.String(), len(slides), nil
}

// odpText reads an OpenDocument presentation: each slide (draw:page) under a [slide N] mark.
func odpText(data []byte) (string, int, error) {
	zr, err := openZip(data, "OpenDocument presentation (.odp)")
	if err != nil {
		return "", 0, err
	}
	part, err := zipPart(zr, "content.xml")
	if err != nil {
		return "", 0, errors.New("not an OpenDocument presentation (content.xml is missing)")
	}
	dec := newXMLWalker(bytes.NewReader(part))
	dec.Strict = false
	var b strings.Builder
	depth, slides := 0, 0
	object := odfObjects(zr)
	for b.Len() < maxDocText {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "page":
				slides++
				fmt.Fprintf(&b, "\n[slide %d]\n", slides)
			case "notes":
				b.WriteString("\n[notes]\n")
			case "p", "h", "span":
				depth++
			case "tab":
				b.WriteByte('\t')
			case "line-break":
				b.WriteByte('\n')
			case "s": // spaces in a row
				if depth > 0 {
					n, _ := strconv.Atoi(xmlAttr(t, "c"))
					b.WriteString(strings.Repeat(" ", min(max(n, 1), 100)))
				}
			case "object": // a chart, a table
				b.WriteString(object(xmlAttr(t, "href")))
			case "annotation": // a comment
				_ = dec.Skip() // an error comes back from the next Token
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "p", "h":
				depth = max(0, depth-1)
				b.WriteByte('\n')
			case "span":
				depth = max(0, depth-1)
			}
		case xml.CharData:
			if depth > 0 {
				b.Write(t)
			}
		}
	}
	return reEmptyNotes.ReplaceAllString(b.String(), "$1"), slides, nil
}

// ---- EPUB ----

func epubText(data []byte) (string, int, error) {
	zr, err := openZip(data, "EPUB")
	if err != nil {
		return "", 0, err
	}
	p := &partReader{zr: zr, budget: maxPartsUnpacked}
	var container struct {
		Rootfiles []struct {
			Path string `xml:"full-path,attr"`
		} `xml:"rootfiles>rootfile"`
	}
	if b, err := p.read("META-INF/container.xml"); err != nil {
		return "", 0, errors.New("not an EPUB book (META-INF/container.xml is missing)")
	} else {
		xmlSmall(b, &container)
	}
	if len(container.Rootfiles) == 0 {
		return "", 0, errors.New("not an EPUB book (no package file is named)")
	}
	opfPath := strings.TrimPrefix(container.Rootfiles[0].Path, "/")
	opf, err := p.read(opfPath)
	if err != nil {
		return "", 0, errors.New("not an EPUB book (" + opfPath + " is missing)")
	}
	var pkg struct {
		Title    []string `xml:"metadata>title"`
		Creator  []string `xml:"metadata>creator"`
		Manifest []struct {
			ID   string `xml:"id,attr"`
			Href string `xml:"href,attr"`
			Type string `xml:"media-type,attr"`
		} `xml:"manifest>item"`
		Spine []struct {
			IDRef  string `xml:"idref,attr"`
			Linear string `xml:"linear,attr"`
		} `xml:"spine>itemref"`
	}
	if err := xmlSmall(opf, &pkg); err != nil {
		return "", 0, errors.New("the EPUB's package file could not be read")
	}
	// DRM: the chapters themselves are encrypted (fonts may be obfuscated in any book, that is fine).
	if enc, err := zipPart(zr, "META-INF/encryption.xml"); err == nil {
		if reEPUBDRM.Match(enc) {
			return "", 0, errors.New("the EPUB is DRM-protected; its chapters cannot be read")
		}
	}
	href := map[string]string{}
	for _, it := range pkg.Manifest {
		href[it.ID] = zipTarget(opfPath, it.Href)
	}
	var chapters []string
	for _, s := range pkg.Spine {
		if f := href[s.IDRef]; f != "" {
			chapters = append(chapters, f)
		}
	}
	if len(chapters) == 0 { // no spine: every page in the book, in name order
		for _, f := range zr.File {
			if n := strings.ToLower(f.Name); strings.HasSuffix(n, ".xhtml") || strings.HasSuffix(n, ".html") || strings.HasSuffix(n, ".htm") {
				chapters = append(chapters, f.Name)
			}
		}
		sort.Strings(chapters)
	}
	if len(chapters) == 0 {
		return "", 0, errors.New("the EPUB has no chapters")
	}
	var b strings.Builder
	if len(pkg.Title) > 0 && strings.TrimSpace(pkg.Title[0]) != "" {
		b.WriteString(strings.TrimSpace(pkg.Title[0]))
		if len(pkg.Creator) > 0 && strings.TrimSpace(pkg.Creator[0]) != "" {
			b.WriteString(" by " + strings.TrimSpace(pkg.Creator[0]))
		}
		b.WriteString("\n")
	}
	n := 0
	seen := map[string]bool{}
	for i, c := range chapters {
		if i >= maxEPUBChapters || b.Len() > maxDocText || p.unpacked >= p.budget {
			fmt.Fprintf(&b, "\n…(only the first %d of %d chapters were read)\n", n, len(chapters))
			break
		}
		if seen[c] {
			continue
		}
		seen[c] = true
		part, err := p.read(c)
		if err != nil {
			continue
		}
		text := strings.TrimSpace(htmlToText(string(part)))
		if text == "" { // a cover picture or an empty page: not counted
			continue
		}
		n++
		fmt.Fprintf(&b, "\n[chapter %d]\n%s\n", n, text)
	}
	return b.String(), n, nil
}

// ---- RTF ----

// rtfSkip are destinations whose text is not part of the document (tables of fonts and colours,
// pictures, embedded objects, field codes, metadata). Headers and footers are left out too: they
// repeat on every page.
var rtfSkip = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`fonttbl colortbl stylesheet info pict object objdata fldinst listtable listoverridetable
		rsidtbl generator xmlnstbl themedata colorschememapping latentstyles datastore filetbl revtbl pgdsctbl
		header headerl headerr headerf footer footerl footerr footerf bkmkstart bkmkend mmathPr docvar pnseclvl
		pntext pntxta pntxtb listpicture shppict nonshppict blipuid wgrffmtfilter fchars lchars author operator
		title subject keywords comment doccomm creatim revtim printim buptim company hlinkbase passwordhash
		protusertbl userprops atnid atnauthor annotation atrfstart atrfend nonesttables`) {
		rtfSkip[w] = true
	}
}

// cp1252 maps bytes 0x80 to 0x9F of Windows code page 1252 (the usual RTF code page); the rest of
// the high half is the same as Latin-1.
var cp1252 = [32]rune{'€', 0x81, '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', 0x8D, 'Ž', 0x8F,
	0x90, '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', 0x9D, 'ž', 'Ÿ'}

func cp1252Rune(c byte) rune {
	if c >= 0x80 && c < 0xA0 {
		return cp1252[c-0x80]
	}
	return rune(c)
}

func rtfText(data []byte) (string, error) {
	start := strings.TrimLeft(string(data[:min(len(data), 64)]), "\ufeff \t\r\n")
	if !strings.HasPrefix(start, `{\rtf`) {
		return "", errors.New("not an RTF file")
	}
	type state struct {
		skip bool
		uc   int // characters that stand in for each \u character
		font int // its code page is in fonts
	}
	st := state{uc: 1}
	var stack []state
	overflow := 0 // groups past maxRTFDepth: counted, not followed
	var b strings.Builder
	pendingSkip := 0 // fallback characters still to drop after a \u
	var high rune    // first half of a surrogate pair
	// Letters outside ASCII can come as bytes in the code page of their font, two for one letter in Chinese or Japanese.
	// They are collected in old and turned into text once something else follows.
	var old []byte
	page, fontAt := encNames["cp1252"], 0
	fonts := map[int]encoding.Encoding{}
	endOld := func() {
		if len(old) == 0 {
			return
		}
		e := page
		if f := fonts[st.font]; f != nil {
			e = f
		}
		text, _ := e.NewDecoder().Bytes(old)
		b.Write(text)
		old = old[:0]
	}
	putByte := func(c byte) {
		if pendingSkip > 0 {
			pendingSkip--
		} else if !st.skip {
			old = append(old, c)
		}
	}
	put := func(r rune) {
		endOld()
		if pendingSkip > 0 {
			pendingSkip--
			return
		}
		if !st.skip {
			b.WriteRune(r)
		}
	}
	putText := func(s string) {
		endOld()
		if !st.skip {
			b.WriteString(s)
		}
	}
	isLetter := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
	lastPar := bytes.LastIndex(data, []byte(`\par`)) // looked for once: a file can be all closing braces
	i := 0
	for i < len(data) && b.Len() < maxDocText {
		c := data[i]
		switch c {
		case '{':
			endOld()
			if len(stack) >= maxRTFDepth {
				overflow++
			} else {
				stack = append(stack, st)
			}
			pendingSkip = 0
			i++
		case '}':
			endOld()
			if overflow > 0 {
				overflow--
			} else if len(stack) > 0 {
				st = stack[len(stack)-1]
				stack = stack[:len(stack)-1]
			}
			pendingSkip = 0
			i++
			if len(stack) == 0 && overflow == 0 && lastPar < i {
				return b.String(), nil // the document ends here, whatever follows
			}
		case '\r', '\n':
			i++
		case '\\':
			i++
			if i >= len(data) {
				break
			}
			c2 := data[i]
			switch {
			case isLetter(c2):
				j := i
				for j < len(data) && isLetter(data[j]) && j-i < 32 {
					j++
				}
				word := string(data[i:j])
				param, hasParam := 0, false
				k := j
				if k < len(data) && data[k] == '-' {
					k++
				}
				d := k
				for d < len(data) && data[d] >= '0' && data[d] <= '9' && d-k < 10 {
					d++
				}
				if d > k {
					param, _ = strconv.Atoi(string(data[j:d]))
					hasParam = true
					j = d
				}
				if j < len(data) && data[j] == ' ' {
					j++ // the space that ends a control word is not text
				}
				i = j
				switch {
				case rtfSkip[word]:
					st.skip = true
				case word == "nesttableprops": // {\*\nesttableprops ...\nestrow} ends a row of a table in a table
					if n := len(stack); n > 0 && overflow == 0 && !stack[n-1].skip {
						b.WriteByte('\n')
					}
				case word == "par" || word == "line" || word == "sect" || word == "page" || word == "row":
					putText("\n")
				case word == "tab" || word == "cell" || word == "nestcell":
					putText("\t")
				case word == "emdash":
					putText("—")
				case word == "endash":
					putText("–")
				case word == "bullet":
					putText("•")
				case word == "lquote":
					putText("‘")
				case word == "rquote":
					putText("’")
				case word == "ldblquote":
					putText("“")
				case word == "rdblquote":
					putText("”")
				case word == "ansicpg" && hasParam:
					if e := encNames["cp"+strconv.Itoa(param)]; e != nil {
						page = e
					}
				case word == "f" && hasParam:
					endOld()
					st.font, fontAt = param, param
				case word == "fcharset" && hasParam:
					if e := encNames[rtfCharsets[param]]; e != nil && len(fonts) < 4096 {
						fonts[fontAt] = e
					}
				case word == "uc" && hasParam:
					st.uc = max(0, min(param, 8))
				case word == "u" && hasParam:
					r := rune(param)
					if r < 0 {
						r += 65536
					}
					switch {
					case r >= 0xD800 && r < 0xDC00:
						high = r
					case r >= 0xDC00 && r < 0xE000 && high != 0:
						putText(string(utf16Pair(high, r)))
						high = 0
					default:
						high = 0
						putText(string(r))
					}
					pendingSkip = st.uc
				case word == "bin" && hasParam:
					if param < 0 || param > maxRTFBinarySkip {
						param = len(data)
					}
					i = min(len(data), i+param)
				}
			case c2 == '\'':
				if i+2 < len(data) {
					if v, err := strconv.ParseUint(string(data[i+1:i+3]), 16, 8); err == nil {
						putByte(byte(v))
					}
				}
				i += 3
			case c2 == '*':
				if bytes.HasSuffix(bytes.TrimRight(data[:i-1], "\r\n"), []byte("{")) { // anywhere else it means nothing, and Word reads on
					st.skip = true // an optional destination this reader does not know
				}
				i++
			case c2 == '~':
				put(' ')
				i++
			case c2 == '_':
				put('-')
				i++
			case c2 == '\r' || c2 == '\n':
				putText("\n")
				i++
			case c2 == '\\' || c2 == '{' || c2 == '}':
				put(rune(c2))
				i++
			default: // \- (optional hyphen), \: and other symbols: nothing to show
				i++
			}
		default:
			if c == '\t' {
				putText("\t")
			} else {
				putByte(c)
			}
			i++
		}
	}
	endOld()
	if i < len(data) && len(bytes.Trim(data[i:], "} \r\n\x00")) > 0 {
		b.WriteString(docStopped)
	}
	return b.String(), nil
}

// rtfCharsets are the code pages of the numbers an RTF font table gives (\fcharset); others use the document's.
var rtfCharsets = map[int]string{0: "cp1252", 128: "cp932", 129: "cp949", 134: "cp936", 136: "cp950", 161: "cp1253", 162: "cp1254",
	163: "cp1258", 177: "cp1255", 178: "cp1256", 186: "cp1257", 204: "cp1251", 222: "cp874", 238: "cp1250"}

func utf16Pair(hi, lo rune) rune {
	return (hi-0xD800)<<10 + (lo - 0xDC00) + 0x10000
}

// ---- zip archives ----

// zipSkippedDir reports whether a zip entry lies under a folder that is never read (git data,
// dependencies, macOS resource forks: also the "._name" file that a tar made on a Mac has before each file); such entries still appear in the listing.
func zipSkippedDir(name string) bool {
	if strings.HasPrefix(path.Base(name), "._") {
		return true
	}
	for _, part := range strings.Split(name, "/") {
		for _, d := range strings.Fields(zipSkippedDirNames) {
			if part == d {
				return true
			}
		}
	}
	return false
}

var errZipLocked = errors.New("password protected")

// readZipEntry reads at most limit bytes of one entry; ok is false when the entry is larger.
func readZipEntry(f *zip.File, limit int) ([]byte, bool, error) {
	if f.Flags&1 != 0 {
		return nil, false, errZipLocked
	}
	rc, err := f.Open()
	if err != nil {
		return nil, false, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, int64(limit)+1))
	if err != nil {
		return nil, false, err
	}
	if len(b) > limit {
		return b[:limit], false, nil
	}
	return b, true, nil
}

// zipText lists a .zip's files and reads the text files and documents inside it (not archives inside
// archives). It returns the text and the number of files.
func zipText(data []byte) (string, int, error) {
	zr, err := openZip(data, "zip")
	if err != nil {
		return "", 0, err
	}
	readZipNames(zr)
	return archiveText("zip", func(each archiveEach) { walkZip(zr, each) })
}

// archiveEach is told one file of an archive; read may be called once, during that call. It returns false
// to stop the walk.
type archiveEach = func(name string, size int64, read func(limit int) ([]byte, bool, error)) bool

// walkZip calls each for every file of a zip until each returns false.
func walkZip(zr *zip.Reader, each archiveEach) {
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || f.Mode()&fs.ModeSymlink != 0 { // folders and symlinks are not files
			continue
		}
		if !each(f.Name, int64(f.UncompressedSize64), func(limit int) ([]byte, bool, error) { return readZipEntry(f, limit) }) {
			return
		}
	}
}

func notUnpacked(err error, why string) string {
	if err == errZipLocked {
		return " (password protected)"
	}
	return why
}

// archiveText lists an archive's files and reads the text files and documents inside it, in archive order
// (archives inside it are listed only). walk calls each for every file until each returns false; read may be
// called once, during that call. It returns the text and the number of files.
func archiveText(what string, walk func(each archiveEach)) (string, int, error) {
	var list, b strings.Builder
	unpacked, textFiles, docs, n := 0, 0, 0, 0
	textBudget := maxDocText - 8192 // room left for the "Not read" line, so the final cut does not take it
	var skipped []string
	moreDocs := 0 // documents past the limit after the first: counted, or their names would push out the text
	moreTexts := 0
	full := false
	walk(func(name string, size int64, read func(limit int) ([]byte, bool, error)) bool {
		n++
		if n <= maxZipListed {
			fmt.Fprintf(&list, "%s (%s)\n", name, humanBytes(size))
		}
		if full || zipSkippedDir(name) {
			return true
		}
		if list.Len()+b.Len() >= textBudget || unpacked >= maxZipReadUnpacked {
			skipped = append(skipped, "the rest (read limit reached)")
			full = true
			return true
		}
		switch kind := docKind(name); {
		case archiveKinds[kind] || kind == "":
			if !isTextFile(name) {
				return true
			}
			if textFiles >= maxZipTextFiles {
				moreTexts++
				return true
			}
			textFiles++
			body, whole, err := read(max(0, min(maxZipTextFile, maxZipReadUnpacked-unpacked, textBudget-list.Len()-b.Len())))
			unpacked += len(body)
			if err != nil {
				skipped = append(skipped, name+notUnpacked(err, " (could not be unpacked)"))
				return true
			}
			if !whole { // it can end in the middle of a character
				body = body[:len(body)-halfRune(body)]
			}
			text, _, ok := decodeText(body, "")
			if !ok {
				skipped = append(skipped, name+" (not a text file)")
				return true
			}
			if !whole {
				text += "\n…(cut: the file is longer)"
			}
			fmt.Fprintf(&b, "\n[file %s]\n%s\n", name, strings.TrimSpace(text))
		default:
			if docs > maxZipDocs {
				moreDocs++
				return true
			}
			if docs == maxZipDocs {
				docs++
				skipped = append(skipped, name+fmt.Sprintf(" (only %d documents are read from one %s)", maxZipDocs, what))
				return true
			}
			docs++
			body, whole, err := read(min(maxDocBytes, maxZipReadUnpacked-unpacked))
			unpacked += len(body)
			if err != nil || !whole {
				skipped = append(skipped, name+notUnpacked(err, " (too large or could not be unpacked)"))
				return true
			}
			text, _, err := extractDocumentMax(name, body, maxDocBytes, max(1, textBudget-list.Len()-b.Len()))
			if err != nil {
				skipped = append(skipped, name+" ("+err.Error()+")")
				return true
			}
			fmt.Fprintf(&b, "\n[file %s]\n%s\n", name, text)
		}
		return true
	})
	if n > maxZipListed {
		fmt.Fprintf(&list, "…(and %d more files)\n", n-maxZipListed)
	}
	out := "[contents]\n" + list.String() + b.String()
	if moreDocs > 0 {
		skipped = append(skipped, fmt.Sprintf("and %d more documents", moreDocs))
	}
	if moreTexts > 0 {
		skipped = append(skipped, fmt.Sprintf("%d more text files (only %d are read from one %s)", moreTexts, maxZipTextFiles, what))
	}
	if len(skipped) > 0 {
		out += "\nNot read: " + strings.Join(skipped, "; ") + "\n"
	}
	return out, n, nil
}

// archiveKinds are the archives an archive lists but does not open.
var archiveKinds = map[string]bool{"zip": true, "tar": true, "tgz": true, "tbz": true, "gz": true}

// ---- OpenDocument spreadsheet ----

// odsText reads an OpenDocument spreadsheet (.ods) like an Excel workbook: "[sheet name]" and one line per row with
// tab-separated cells. Repeated rows and cells (number-rows-repeated, number-columns-repeated: a sheet often ends in a
// million repeated empty rows) are written out only while they hold text, and at most odsMaxRepeat times.
func odsText(data []byte) (string, int, error) {
	const odsMaxRepeat = 100
	zr, err := openZip(data, "OpenDocument spreadsheet (.ods)")
	if err != nil {
		return "", 0, err
	}
	part, err := zipPart(zr, "content.xml")
	if err != nil {
		return "", 0, errors.New("not an OpenDocument spreadsheet (content.xml is missing)")
	}
	attr := func(t xml.StartElement, name string) string {
		for _, a := range t.Attr {
			if a.Name.Local == name {
				return a.Value
			}
		}
		return ""
	}
	repeat := func(t xml.StartElement, name string) int {
		n, err := strconv.Atoi(attr(t, name))
		if err != nil || n < 1 {
			return 1
		}
		return n
	}
	dec := newXMLWalker(bytes.NewReader(part))
	dec.Strict = false
	var b strings.Builder
	var row []string
	var cell strings.Builder
	sheets, rowRep, cellRep, inCell, paras, col, rowBytes := 0, 1, 1, false, 0, 0, 0
	for b.Len() < maxDocText && sheets <= maxXLSXSheets {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "table":
				if t.Name.Space != "" && !strings.Contains(t.Name.Space, "table") {
					continue
				}
				sheets++
				fmt.Fprintf(&b, "\n[sheet %s]\n", firstNonEmpty(attr(t, "name"), fmt.Sprint("Sheet", sheets)))
			case "table-row":
				row, col, rowRep = row[:0], 0, repeat(t, "number-rows-repeated")
				rowBytes = 0
			case "table-cell", "covered-table-cell":
				inCell, paras, cellRep = true, 0, repeat(t, "number-columns-repeated")
				cell.Reset()
			case "p":
				if inCell && paras > 0 {
					cell.WriteByte(' ')
				}
				paras++
			case "annotation": // a comment, which comes before the value
				_ = dec.Skip() // an error comes back from the next Token
			case "s", "tab", "line-break":
				if inCell {
					cell.WriteByte(' ')
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "table-cell", "covered-table-cell":
				v := strings.TrimSpace(strings.NewReplacer("\t", " ", "\n", " ").Replace(cell.String()))
				if v != "" && col < maxXLSXRowCells {
					for len(row) < col {
						row = append(row, "")
					}
					// One long text repeated over a row costs nothing in the file: the row is held to the text of a document.
					for range min(cellRep, odsMaxRepeat, maxXLSXRowCells-col) {
						if rowBytes > maxDocText {
							break
						}
						row = append(row, v)
						rowBytes += len(v) + 1
					}
				}
				col += min(cellRep, maxXLSXRowCells)
				inCell = false
			case "table-row":
				if len(row) > 0 {
					line := strings.Join(row, "\t") + "\n"
					for i := 0; i < min(rowRep, odsMaxRepeat) && b.Len() < maxDocText; i++ {
						b.WriteString(line)
					}
				}
			}
		case xml.CharData:
			if inCell && paras > 0 && cell.Len() < maxDocText { // capped at the write: no cell is kept longer than a document
				cell.Write(t)
			}
		}
	}
	if sheets == 0 {
		return "", 0, errors.New("the spreadsheet has no sheets")
	}
	return b.String(), sheets, nil
}
