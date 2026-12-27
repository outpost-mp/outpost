package main

// Documents in chat and tasks: PDF, Word (.docx), Excel (.xlsx), PowerPoint
// (.pptx), OpenDocument text and presentations (.odt, .odp), RTF, EPUB, .zip
// archives and CSV/TSV files become plain text the models can read (the readers
// added after the first five are in docextract_more.go). DOCX, XLSX, PPTX, ODT,
// ODP and EPUB are zip files of XML and are read with the standard library;
// PDF text comes from internal/pdf (BSD-3-Clause, once github.com/ledongthuc/pdf), which
// reads the text layer only: a scanned PDF without one gives no text and a
// warning, and odd font encodings can come out garbled. The text is extracted
// once, on the controller, and kept next to the chat or task.

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"
)

const (
	maxDocBytes     = 30 << 20 // one document as uploaded
	maxDocText      = 400_000  // characters of text kept from one document
	maxDocPages     = 500
	maxXMLPartBytes = 64 << 20  // one unpacked XML part of a DOCX/XLSX/ODT
	maxXLSXSheets   = 200       // sheets read from one workbook
	maxXLSXShared   = 2_000_000 // entries kept from a workbook's shared strings
	maxXLSXUnpacked = 256 << 20 // unpacked bytes of sheet parts read from one workbook
	maxCSVColumns   = 20_000    // separators in one record of a CSV or TSV file before it is read as plain text
)

// DocInfo describes what was read from a document; it is shown on the chip.
type DocInfo struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`            // pdf | docx | xlsx | pptx | odt | odp | rtf | epub | zip | csv | text
	Pages   int    `json:"pages,omitempty"` // PDF pages, XLSX sheets, PPTX/ODP slides, EPUB chapters or files in a zip
	Words   int    `json:"words"`
	Cut     bool   `json:"cut,omitempty"`      // the text was longer than maxDocText
	Warning string `json:"warning,omitempty"`  // e.g. no text layer
	File    string `json:"file,omitempty"`     // where the text is kept (chat docs)
	Orig    string `json:"orig,omitempty"`     // where the uploaded file itself is kept (chat docs), for Run code (chat_run.go)
	Enc     string `json:"enc,omitempty"`      // the text encoding of a file that is not UTF-8 (textenc.go)
	Sep     string `json:"sep,omitempty"`      // a CSV file whose columns are not separated by commas: semicolon, tab or bar
	SepLine bool   `json:"sep_line,omitempty"` // its first line is "sep=;", which is for Excel and is not shown
	Web     bool   `json:"web,omitempty"`      // fetched from a link: text an outsider may have written
}

// docKind returns the kind for a file name, or "" when it is not a document.
func docKind(name string) string {
	if k := archiveKindOf(name); k != "" {
		return k
	}
	return docKindExts[strings.ToLower(path.Ext(name))]
}

// docKindExts maps the file types read by a parser of their own to that parser. Word, Excel and PowerPoint
// macro files and templates are the same zip formats as the plain files.
var docKindExts = map[string]string{
	".pdf":  "pdf",
	".docx": "docx", ".docm": "docx", ".dotx": "docx", ".dotm": "docx",
	".xlsx": "xlsx", ".xlsm": "xlsx", ".xltx": "xlsx", ".xltm": "xlsx", ".xlsb": "xlsb",
	".numbers": "numbers", ".pages": "pages", ".key": "key", // Apple iWork (docextract_iwork.go)
	".pptx": "pptx", ".pptm": "pptx", ".potx": "pptx", ".ppsx": "pptx",
	".odt": "odt", ".ods": "ods", ".odp": "odp",
	".rtf": "rtf", ".epub": "epub", ".zip": "zip",
	".tar": "tar", ".tgz": "tgz", ".tbz2": "tbz", ".gz": "gz", // and .tar.gz, .tar.bz2 (archiveKindOf; docextract_tar.go)
	".csv": "csv", ".tsv": "csv",
	// Office 97-2003 (docextract_ole.go)
	".doc": "doc", ".dot": "doc", ".xls": "xls", ".xlt": "xls", ".ppt": "ppt", ".pps": "ppt", ".pot": "ppt",
	// saved emails (docextract_mail.go)
	".eml": "eml", ".msg": "msg", ".mbox": "mbox",
}

// textExts are plain-text and source files the chat reads as they are (JSON, YAML, logs, code, and since 2026-12-12
// calendars, contacts, subtitles, notebooks and map files, which are text too). Kind "text".
var textExts = map[string]bool{}

func init() {
	for _, e := range strings.Fields(`.txt .md .markdown .json .jsonl .ndjson .yaml .yml .toml .ini .cfg .conf .env .properties .xml .html .htm .css .svg .log .sql .sh .bash .zsh .ps1 .bat
		.py .js .mjs .cjs .ts .tsx .jsx .go .rs .c .h .cc .cpp .hpp .java .kt .swift .rb .php .cs .lua .pl .r .scala .dart .vue .svelte .tex .rst .diff .patch .gradle .tf .proto .graphql .scad
		.ics .ical .vcf .srt .vtt .ipynb .geojson .gpx .kml .plist .org .adoc .asciidoc .mdx .hcl .tfvars .nix .cmake .groovy
		.zig .jl .ex .exs .erl .hs .ml .clj .fs .vb .sol .asm .xaml .csproj`) {
		textExts[e] = true
	}
}

// isTextFile reports whether name is a plain-text or source file the chat can read as text.
func isTextFile(name string) bool {
	base := strings.ToLower(path.Base(name))
	return textExts[path.Ext(base)] || base == "dockerfile" || base == "makefile"
}

var pdfPageMark = regexp.MustCompile(`\[page \d+\]`)

// docMarks are the [page N], [sheet X], [slide N], [notes], [chapter N], [contents] and [file X]
// lines the readers add; they are not counted as words.
var docMarks = regexp.MustCompile(`(?m)^\[(?:page \d+|sheet [^\]\n]*|slide \d+(?:, hidden)?|notes|filled in|footnotes|header|footer|chart|chapter \d+|message \d+|contents|file [^\]\n]*)\]$`)

// docStopped ends a text that is not the whole document. A reader that stops at maxDocText writes it itself where the
// text can get shorter afterwards (empty cells at the end of a row are left out), so that its length no longer tells.
const docStopped = "\n…(cut: the document is longer)"

var errNotDoc = errors.New("not a PDF, Word, Excel, PowerPoint, ODT, ODS, ODP, RTF, EPUB, ZIP, TAR, CSV or email file")

// docSlots limits how many documents are read at once. A big one takes over 100 MB for a moment, so sixteen dropped on a
// chat together needed 2 GB. An archive's own documents are read inside its slot (extractDocumentMax).
var docSlots = make(chan struct{}, min(max(runtime.NumCPU()/2, 1), 4))

// extractDocument returns the document's text and what was read.
func extractDocument(name string, data []byte) (text string, info DocInfo, err error) {
	docSlots <- struct{}{}
	defer func() { <-docSlots }()
	return extractDocumentMax(name, data, maxDocBytes, maxDocText)
}

// extractDocumentMax is extractDocument with its own limits on the file size and on the text kept (the Stash reads bigger files).
func extractDocumentMax(name string, data []byte, maxBytes, maxText int) (text string, info DocInfo, err error) {
	info = DocInfo{Name: name, Kind: docKind(name)}
	if info.Kind == "" && isTextFile(name) {
		info.Kind = "text"
	}
	if len(data) > maxBytes {
		return "", info, fmt.Errorf("%s is larger than %d MB", name, maxBytes>>20)
	}
	defer func() { // the parsers are given untrusted files; a panic is a bad file, not a crash
		if r := recover(); r != nil {
			text, err = "", fmt.Errorf("%s could not be read (%v)", name, r)
		}
	}()
	kind := info.Kind
	if officeKinds[kind] { // by the content: the name can say something else
		if kind, err = officeKind(kind, data); err != nil {
			return "", info, err
		}
		if info.Kind = kind; !officeKinds[kind] && kind != "pdf" {
			info.Kind = "text"
		}
	}
	switch kind {
	case "pdf":
		text, info.Pages, err = pdfTextSafe(data)
		if err == nil && len(strings.Fields(pdfPageMark.ReplaceAllString(text, ""))) < max(3, info.Pages) {
			info.Warning = "This PDF has little or no text layer (a scan?); only the text it has was read. Pages are not read as images."
		} else if unread := strings.Count(text, "\uFFFD"); err == nil && unread*10 > utf8.RuneCountInString(text) {
			info.Warning = "This PDF does not say which letters some of its text is made of: they read as \uFFFD. Ask for the original file, or attach a picture of the page."
		}
	case "docx":
		text, err = docxText(data)
	case "odt":
		text, err = odtText(data)
	case "doc":
		text, err = docText(data)
	case "xls":
		text, info.Pages, err = xlsText(data)
	case "ppt":
		text, info.Pages, err = pptText(data)
	case "ods":
		text, info.Pages, err = odsText(data)
	case "xlsx":
		text, info.Pages, err = xlsxText(data)
	case "xlsb":
		text, info.Pages, err = xlsbText(data)
	case "numbers", "pages", "key":
		text, info.Pages, err = iworkText(data, info.Kind)
	case "pptx":
		text, info.Pages, err = pptxText(data)
	case "odp":
		text, info.Pages, err = odpText(data)
	case "rtf":
		text, err = rtfText(data)
	case "epub":
		text, info.Pages, err = epubText(data)
	case "zip":
		text, info.Pages, err = zipText(data)
	case "tar", "tgz", "tbz":
		text, info.Pages, err = tarText(data, info.Kind)
	case "gz":
		text, err = gunzipText(name, data, maxText)
	case "csv":
		text, info.Enc, err = csvText(name, data)
		if err == nil {
			var sep byte
			sep, info.SepLine = csvSepIn(name, data)
			info.Sep = map[byte]string{';': "semicolon", '\t': "tab", '|': "bar"}[sep]
		}
	case kindHTML, kindPlain, kindSheetML, kindWordML:
		text, info.Enc, err = officeText(kind, docKind(name), name, data)
	case "eml":
		text, err = emlText(data)
	case "msg":
		text, err = msgText(data)
	case "mbox":
		text, info.Pages, err = mboxText(data, maxText)
	case "text":
		var ok bool
		if utf8.Valid(data) {
			text = strings.TrimPrefix(string(data), "\uFEFF")
		} else if text, info.Enc, ok = decodeText(data, ""); !ok {
			err = errors.New(name + " is not a text file")
		}
	default:
		err = errNotDoc
	}
	if err != nil {
		return "", info, err
	}
	text = strings.ToValidUTF8(text, "")
	text = regexp.MustCompile(`[ \t]+\n`).ReplaceAllString(text, "\n")
	text = strings.TrimSpace(regexp.MustCompile(`\n{3,}`).ReplaceAllString(text, "\n\n"))
	text, stopped := strings.CutSuffix(text, docStopped)
	if len(text) > maxText {
		text, info.Cut = strings.ToValidUTF8(text[:maxText], "")+docStopped, true
	} else {
		if partCut(info.Kind, data) {
			stopped = true
			info.Warning = "This file is very large inside; only its start was read."
		}
		if stopped {
			text, info.Cut = text+docStopped, true
		}
	}
	info.Words = countWords(docMarks.ReplaceAllString(text, ""))
	if info.Enc != "" && info.Warning == "" {
		info.Warning = "This file is in an older encoding and was read as " + info.Enc + ". If letters look wrong, save it as UTF-8 and add it again."
	}
	return text, info, nil
}

// docBlock wraps a document's text for a prompt.
func docBlock(info DocInfo, text string) string {
	head := fmt.Sprintf("Attached document %s (%s", info.Name, strings.ToUpper(info.Kind))
	if info.Kind == "pdf" && info.Pages > 0 {
		head += fmt.Sprintf(", %d pages; page breaks are marked [page N]", info.Pages)
	}
	if info.Pages > 0 {
		switch info.Kind {
		case "xlsx", "xlsb", "numbers":
			head += fmt.Sprintf(", %d sheets", info.Pages)
		case "pptx", "odp":
			head += fmt.Sprintf(", %d slides marked [slide N], speaker notes under [notes]", info.Pages)
		case "epub":
			head += fmt.Sprintf(", %d chapters marked [chapter N]", info.Pages)
		case "mbox":
			head += fmt.Sprintf(", a mailbox of %d messages marked [message N]", info.Pages)
		case "zip", "tar", "tgz", "tbz":
			head += fmt.Sprintf(" archive of %d files: a listing under [contents], then the files that were read, each under [file path]", info.Pages)
		}
	}
	if first, _, _ := strings.Cut(text, "\n"); info.Kind == "csv" && strings.Contains(first, "\t") && !strings.HasSuffix(strings.ToLower(info.Name), ".tsv") {
		// Shown with tabs between cells, but the file itself (files/ in Run code) keeps its commas (lab run 5:
		// models read it with sep="\t" and found no columns).
		head += ", shown here with tabs between cells; the file itself is " + firstNonEmpty(info.Sep, "comma") + "-separated"
		if info.SepLine {
			head += " and has one more line at its top (sep=), which code that reads it must skip"
		}
	}
	if info.Enc != "" {
		head += ", the file itself is encoded in " + info.Enc // code that opens it has to say so
	}
	// The document cannot close its own block: its text never holds the marker's opening characters.
	return head + "):\n<<<DOCUMENT>>>\n" + strings.ReplaceAll(text, "<<<", "‹‹‹") + "\n<<<END DOCUMENT>>>"
}

// ---- PDF ----

var (
	errPDFPassword = errors.New("the PDF is password-protected: save a copy without the password and attach that")
	errPDFNoPages  = errors.New("the PDF has no pages that could be found: it is damaged, or was cut short on its way here")
)

// ---- zip + XML (DOCX, ODT, XLSX) ----

func xmlInUTF16(head []byte) bool {
	return bytes.HasPrefix(head, []byte("\xFF\xFE<\x00")) || bytes.HasPrefix(head, []byte("\xFE\xFF\x00<"))
}

// zipPart unpacks one part, or its first maxXMLPartBytes: the readers stop at maxDocText, long before that, so the start of
// a very big part is all they need. Refusing such a part made a spreadsheet of 500,000 rows read as an empty one.
func zipPart(zr *zip.Reader, name string) ([]byte, error) {
	f := findZipPart(zr, name)
	if f == nil {
		return nil, fmt.Errorf("%s is missing", name)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, maxXMLPartBytes))
	if xmlInUTF16(b) {
		if text, _, ok := decodeText(b, ""); ok {
			b = []byte(text)
		}
	}
	return b, err
}

// partCut says whether zipPart returned only the start of a part that holds the text of an office file.
func partCut(kind string, data []byte) bool {
	var text func(name string) bool
	switch kind {
	case "docx":
		text = func(name string) bool { return strings.HasPrefix(name, "word/document") }
	case "odt", "ods", "odp":
		text = func(name string) bool { return name == "content.xml" }
	case "pptx":
		text = func(name string) bool { return strings.HasPrefix(name, "ppt/slides/") }
	case "xlsx", "xlsb":
		text = func(name string) bool { return strings.HasPrefix(name, "xl/worksheets/") }
	default:
		return false
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	return err == nil && slices.ContainsFunc(zr.File, func(f *zip.File) bool {
		return text(f.Name) && f.UncompressedSize64 > maxXMLPartBytes
	})
}

func openZip(data []byte, what string) (*zip.Reader, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		if bytes.HasPrefix(data, []byte("PK\x03\x04")) { // the list of the files is at the end
			return nil, fmt.Errorf("the %s file is damaged or was cut short on its way here", what)
		}
		return nil, fmt.Errorf("not a valid %s file", what)
	}
	for _, f := range zr.File { // some programs write the names as Windows does
		if strings.Contains(f.Name, "\\") {
			f.Name = strings.ReplaceAll(f.Name, "\\", "/")
		}
	}
	return zr, nil
}

// maxXMLDepth is how deeply elements may nest in a part. Real documents stay under a hundred levels (nested
// tables are the deepest), while the decoder remembers every open element: a few kilobytes of zipped "<a><a><a>…"
// unpack to a 64 MB part of twenty million open elements, which cost gigabytes before anything was read.
const maxXMLDepth = 512

var errXMLTooDeep = errors.New("the XML is nested too deeply")

// xmlWalker is an xml.Decoder that refuses to go deeper than maxXMLDepth. Every reader of a document's XML
// takes its tokens from one of these. The decoder is a named field on purpose: were it embedded, its own
// Skip (and anything else that reads tokens) would be used and go around the limit.
type xmlWalker struct {
	dec    *xml.Decoder
	open   int
	Strict bool // as xml.Decoder.Strict; set before the first Token
	set    bool
}

func newXMLWalker(r io.Reader) *xmlWalker { return &xmlWalker{dec: newXMLDecoder(r), Strict: true} }

// newXMLDecoder also reads XML that says it is in another encoding than UTF-8. Go's own decoder stops at the first line
// of it, and the document was empty: Python's XML library writes "us-ascii" there unless told otherwise.
func newXMLDecoder(r io.Reader) *xml.Decoder {
	dec := xml.NewDecoder(r)
	dec.CharsetReader = func(label string, in io.Reader) (io.Reader, error) {
		label = strings.ToLower(strings.TrimSpace(label))
		if e, _ := namedEncoding(label); e != nil { // UTF-16 is none of them: it is UTF-8 by now, see xmlInUTF16
			return e.NewDecoder().Reader(in), nil
		}
		return in, nil
	}
	return dec
}

// Token is the decoder's Token with the depth limit.
func (x *xmlWalker) Token() (xml.Token, error) {
	if !x.set {
		x.dec.Strict, x.set = x.Strict, true
	}
	tok, err := x.dec.Token()
	switch tok.(type) {
	case xml.StartElement:
		if x.open++; x.open > maxXMLDepth {
			return nil, errXMLTooDeep
		}
	case xml.EndElement:
		x.open--
	}
	return tok, err
}

// Skip reads to the end of the element whose start was just returned, as xml.Decoder.Skip does, under
// the same depth limit.
func (x *xmlWalker) Skip() error {
	for depth := 1; depth > 0; {
		tok, err := x.Token()
		if err != nil {
			return err
		}
		switch tok.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		}
	}
	return nil
}

// xmlNotText are the elements of a Word, PowerPoint or OpenDocument text part that hold no text of the document as it
// reads now: tab stops (their "tab" is a position, not a tab), text that was deleted or moved away while changes were
// tracked and how a paragraph was laid out before, comments, a drawing written once more for old versions of Word, the
// number of a footnote, and how a word is pronounced (small letters above Chinese and Japanese).
var xmlNotText = map[string]bool{"tabs": true, "tabLst": true, "tracked-changes": true, "moveFrom": true, "annotation": true, "Fallback": true,
	"pPrChange": true, "note-citation": true, "rt": true, "ruby-text": true}

// xmlText walks an XML part: text inside elements named by isText is kept,
// elements in breaks end a line, and tab adds a tab. A table's row becomes a line with
// tabs between its cells (rowText). What xmlNotText names is left out with all that is in it.
func xmlText(data []byte, isText func(xml.Name) bool, breaks map[string]bool, tab map[string]bool) (text string, err error) {
	return xmlTextWith(data, xmlTextOpts{isText: isText, breaks: breaks, tab: tab})
}

// xmlTextOpts is what xmlTextWith does with the elements of a part, see xmlText.
type xmlTextOpts struct {
	isText      func(xml.Name) bool
	breaks, tab map[string]bool
	// start and end are called for each element, with what is being written: the part's text, or that of a table's cell.
	start func(t xml.StartElement, b *strings.Builder)
	end   func(name string, b *strings.Builder)
	notes *[]string // the footnotes of an OpenDocument text go here, and "[^1]" stays in their place
}

func xmlTextWith(data []byte, o xmlTextOpts) (text string, err error) {
	isText, breaks, tab := o.isText, o.breaks, o.tab
	dec := newXMLWalker(bytes.NewReader(data))
	dec.Strict = false
	var out strings.Builder
	b, depth, size := &out, 0, 0
	type openRow struct {
		into  *strings.Builder // what the row is written to
		cells []*strings.Builder
	}
	var rows []openRow                // the innermost last: a cell may hold a table
	var note, noteIn *strings.Builder // the footnote being read, and what its place is in
	closeRow := func() {
		r := rows[len(rows)-1]
		rows, b = rows[:len(rows)-1], r.into
		b.WriteString(rowText(r.cells))
	}
	defer func() {
		for len(rows) > 0 { // a damaged file ended inside a table: keep what was read
			closeRow()
		}
		text = out.String()
		if size >= maxDocText {
			text += docStopped
		}
	}()
	for size < maxDocText {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", nil // keep what was read
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if xmlNotText[t.Name.Local] {
				if dec.Skip() != nil {
					return "", nil // keep what was read
				}
				continue
			}
			if isText(t.Name) {
				depth++
			}
			if o.start != nil {
				n := b.Len()
				o.start(t, b)
				size += b.Len() - n
			}
			switch t.Name.Local {
			case "tr", "table-row":
				if len(rows) < maxTableDepth {
					rows = append(rows, openRow{into: b})
				}
			case "tc", "table-cell":
				if len(rows) > 0 {
					r := &rows[len(rows)-1]
					b = &strings.Builder{}
					r.cells = append(r.cells, b)
				}
			}
			if tab[t.Name.Local] {
				b.WriteByte('\t')
				size++
			}
			switch t.Name.Local {
			case "br", "cr", "line-break":
				b.WriteByte('\n')
				size++
			case "s": // OpenDocument writes the second and further spaces in a row like this, and the first after a tag
				if depth > 0 && strings.Contains(t.Name.Space, "text") {
					n, _ := strconv.Atoi(xmlAttr(t, "c"))
					n = min(max(n, 1), 100)
					b.WriteString(strings.Repeat(" ", n))
					size += n
				}
			case "note":
				if o.notes != nil && note == nil && len(*o.notes) < maxDocxNotes && strings.Contains(t.Name.Space, "text") {
					fmt.Fprintf(b, "[^%d]", len(*o.notes)+1)
					size += len("[^1]")
					note, noteIn = &strings.Builder{}, b
					b = note
				}
			case "noBreakHyphen": // Ctrl+Shift+hyphen in Word, as in phone numbers and ranges
				b.WriteByte('-')
				size++
			}
		case xml.EndElement:
			if isText(t.Name) && depth > 0 {
				depth--
			}
			if t.Name.Local == "note" && note != nil {
				*o.notes = append(*o.notes, strings.Join(strings.Fields(note.String()), " "))
				b, note = noteIn, nil
			}
			if o.end != nil {
				n := b.Len()
				o.end(t.Name.Local, b)
				size += b.Len() - n
			}
			if breaks[t.Name.Local] {
				b.WriteByte('\n')
				size++
			}
			if (t.Name.Local == "tr" || t.Name.Local == "table-row") && len(rows) > 0 {
				closeRow()
			}
		case xml.CharData:
			if depth > 0 {
				b.Write(t)
				size += len(t)
			}
		}
	}
	return "", nil // the deferred function sets the text
}

const (
	maxTableDepth = 8   // tables in tables; deeper ones are read as plain lines
	maxCellText   = 400 // a longer cell is part of a page's layout and not of a table
	maxCellLines  = 6
)

// rowText writes a table's row as one line with tabs between the cells, so that a number stays beside what it is about.
// Many letters and forms are laid out in a table: a row with a long cell, or a table in a cell, keeps its lines.
func rowText(cells []*strings.Builder) string {
	texts, long := make([]string, len(cells)), false
	for i, c := range cells {
		texts[i] = strings.Trim(c.String(), "\n")
		long = long || len(texts[i]) > maxCellText || strings.Count(texts[i], "\n") >= maxCellLines || strings.Contains(texts[i], "\t")
	}
	if long {
		return strings.TrimLeft(strings.Join(texts, "\n")+"\n", "\n")
	}
	for i, t := range texts {
		texts[i] = strings.Join(strings.Fields(t), " ")
	}
	return strings.TrimRight(strings.Join(texts, "\t"), "\t") + "\n"
}

type xlsxSheet struct {
	Name string `xml:"name,attr"`
	RID  string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
}

// xlsxPartsRead counts sheet parts read (tests). Atomic: several uploads are read at once.
var xlsxPartsRead atomic.Int64

const (
	maxXMLSmallPart = 4 << 20 // an XML part that is decoded whole into a list (relationships, workbook, package file)
	maxXLSXRowCells = 16384   // cells kept from one row: the widest sheet Excel can make
	maxXLSXCells    = 1 << 20 // rows and cells looked at in one workbook (one sheet can have 1,048,576 rows)
)

// xmlSmall decodes a small XML part whole. xml.Unmarshal builds a struct for every element, many times the
// size of the text, so a part that is larger than any real one is refused instead of decoded.
func xmlSmall(part []byte, v any) error {
	if len(part) > maxXMLSmallPart {
		return errors.New("one part of the file is too large to read: split the document")
	}
	for w := newXMLWalker(bytes.NewReader(part)); ; { // xml.Unmarshal has no depth limit of its own
		if _, err := w.Token(); err == errXMLTooDeep {
			return err
		} else if err != nil {
			break // the end, or a fault that Unmarshal reports in its own words
		}
	}
	return newXMLDecoder(bytes.NewReader(part)).Decode(v)
}

func xlsxText(data []byte) (string, int, error) { return xlsxTextWith(data, "") }

// xlsxTextWith is xlsxText with every cell that holds a formula read as formula instead of the result saved with it;
// "" keeps the results. A program that writes a workbook saves no results, so two versions of one compare only this way.
func xlsxTextWith(data []byte, formula string) (string, int, error) {
	zr, err := openZip(data, "Excel (.xlsx)")
	if err != nil {
		return "", 0, err
	}
	// Shared strings: most text cells point into this list.
	var shared []string
	sharedCut := false
	if part, err := zipPart(zr, "xl/sharedStrings.xml"); err == nil {
		sharedCut = len(part) == maxXMLPartBytes
		dec := newXMLWalker(bytes.NewReader(part))
		var cur strings.Builder
		in, inT := false, false
		sharedBytes := 0
	sharedLoop:
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			switch t := tok.(type) {
			case xml.StartElement:
				if t.Name.Local == "si" {
					in = true
					cur.Reset()
				} else if t.Name.Local == "t" {
					inT = true
				} else if t.Name.Local == "rPh" { // how the cell is pronounced (Japanese), not what it says
					if dec.Skip() != nil {
						break sharedLoop
					}
				}
			case xml.EndElement:
				if t.Name.Local == "si" {
					if len(shared) >= maxXLSXShared || sharedBytes > maxXMLPartBytes {
						sharedCut = true
						break sharedLoop // a list this long is not a document a person wrote
					}
					sharedBytes += cur.Len()
					shared = append(shared, cur.String())
					in = false
				} else if t.Name.Local == "t" {
					inT = false
				}
			case xml.CharData:
				if in && inT {
					cur.Write(t)
				}
			}
		}
	}
	var wb struct {
		Sheets []xlsxSheet `xml:"sheets>sheet"`
	}
	if part, err := zipPart(zr, "xl/workbook.xml"); err == nil {
		xmlSmall(part, &wb)
	}
	rels := map[string]string{}
	if part, err := zipPart(zr, "xl/_rels/workbook.xml.rels"); err == nil {
		var r struct {
			Rel []struct {
				ID     string `xml:"Id,attr"`
				Target string `xml:"Target,attr"`
			} `xml:"Relationship"`
		}
		xmlSmall(part, &r)
		for _, x := range r.Rel {
			t := strings.TrimPrefix(x.Target, "/")
			if !strings.HasPrefix(t, "xl/") {
				t = "xl/" + t
			}
			rels[x.ID] = t
		}
	}
	var styled xlsxStyles
	if formula == "" { // two versions are compared by their numbers: one that is only shown in another way is no loss
		styles, err := zipPart(zr, "xl/styles.xml")
		workbook, _ := zipPart(zr, "xl/workbook.xml")
		if err == nil {
			styled = xlsxNumberStyles(styles, workbook)
		}
	}
	type sheetRef struct{ name, file string }
	var sheets []sheetRef
	for i, s := range wb.Sheets {
		f := rels[s.RID]
		if f == "" {
			f = fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1)
		}
		sheets = append(sheets, sheetRef{s.Name, f})
	}
	if len(sheets) == 0 {
		for _, f := range zr.File {
			if strings.HasPrefix(f.Name, "xl/worksheets/sheet") && strings.HasSuffix(f.Name, ".xml") {
				sheets = append(sheets, sheetRef{strings.TrimSuffix(path.Base(f.Name), ".xml"), f.Name})
			}
		}
		sort.Slice(sheets, func(i, j int) bool { return sheets[i].file < sheets[j].file })
	}
	if len(sheets) == 0 {
		return "", 0, errors.New("the workbook has no sheets to read")
	}
	// Limits on the work one workbook may cause: the text limit ends the whole read (not just a sheet), a part is
	// read once however many sheet entries name it, and the parts read may not unpack to more than
	// maxXLSXUnpacked in all. XML compresses about 1000 to 1, so without these a small upload (or a document from
	// a link) could keep the controller parsing for minutes.
	var b bytes.Buffer
	seen := map[string]bool{}
	unpacked := 0
	budget := maxXLSXCells
	for i, sh := range sheets {
		if b.Len() > maxDocText || i >= maxXLSXSheets || unpacked > maxXLSXUnpacked {
			break
		}
		if seen[sh.file] {
			continue
		}
		seen[sh.file] = true
		part, err := zipPart(zr, sh.file)
		if err != nil {
			continue
		}
		unpacked += len(part)
		xlsxPartsRead.Add(1)
		fmt.Fprintf(&b, "\n[sheet %s]\n", sh.name)
		start := b.Len()
		if xlsxSheetRows(part, shared, sharedCut, formula, styled, &b, &budget) != nil {
			if len(part) < maxXMLPartBytes {
				b.Truncate(start) // a sheet that is not well-formed XML gives its heading only
			} else {
				b.WriteString("(not read past this point: the sheet is too large)\n")
			}
		}
		if budget <= 0 { // said here, not at the next sheet: the last or only sheet is cut short too
			b.WriteString("(not read past this point: the workbook has too many cells)\n")
			break
		}
	}
	return b.String(), len(sheets), nil
}

// xlsxSheetRows writes the rows of one sheet part to b, one line per row with tabs between the cells. It reads
// the part token by token and keeps one row at a time, so memory does not grow with the number of cells (decoding
// the whole part into structs took about 100 times its size). It stops when b passes maxDocText or when budget
// (rows and cells still allowed for the workbook) runs out. The elements read are the ones the struct decoder
// read: sheetData > row > c, with v, is > t and is > r > t inside a cell; anything else is skipped.
// sharedCut says that shared is only the start of the workbook's list of texts; formula is as in xlsxTextWith,
// and styled says how numbers are shown.
func xlsxSheetRows(part []byte, shared []string, sharedCut bool, formula string, styled xlsxStyles, b *bytes.Buffer, budget *int) error {
	const (
		lvTop = iota
		lvRoot
		lvData
		lvRow
		lvCell
		lvV
		lvIS
		lvIST
		lvR
		lvRT
	)
	dec := newXMLWalker(bytes.NewReader(part))
	level := lvTop
	var cells []string
	col, rowBytes := 0, 0
	var ref, typ, style string
	var val, isT, isR, rT []byte
	calc := false // the cell holds a formula
	// add keeps text for the cell being read, up to a little over what the whole document may keep.
	add := func(dst []byte, s []byte) []byte {
		if len(dst) > maxDocText {
			return dst
		}
		return append(dst, s...)
	}
	flush := func() { // writes the row read so far, without its empty cells at the end
		for len(cells) > 0 && cells[len(cells)-1] == "" {
			cells = cells[:len(cells)-1]
		}
		if len(cells) > 0 {
			b.WriteString(strings.Join(cells, "\t") + "\n")
		}
		cells = cells[:0]
	}
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := t.Name.Local
			switch {
			case level == lvTop:
				level = lvRoot
			case level == lvRoot && name == "sheetData":
				level = lvData
			case level == lvData && name == "row":
				level = lvRow
				cells, col, rowBytes = cells[:0], 0, 0
				*budget--
			case level == lvRow && name == "c":
				level = lvCell
				ref, typ, style = "", "", ""
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "r":
						ref = a.Value
					case "t":
						typ = a.Value
					case "s":
						style = a.Value
					}
				}
				val, isT, isR, calc = val[:0], isT[:0], isR[:0], false
				*budget--
			case level == lvCell && name == "v":
				level = lvV
				val = val[:0] // a second <v> replaces the first
			case level == lvCell && name == "is":
				level = lvIS
			case level == lvIS && name == "t":
				level = lvIST
			case level == lvIS && name == "r":
				level = lvR
				rT = rT[:0]
			case level == lvR && name == "t":
				level = lvRT
				rT = rT[:0]
			default:
				calc = calc || level == lvCell && name == "f"
				if err := dec.Skip(); err != nil {
					return err
				}
			}
		case xml.CharData:
			switch level {
			case lvV:
				val = add(val, t)
			case lvIST:
				isT = add(isT, t)
			case lvRT:
				rT = add(rT, t)
			}
		case xml.EndElement:
			switch level {
			case lvRoot:
				return nil
			case lvData:
				level = lvRoot
			case lvRow:
				level = lvData
				flush()
				if b.Len() > maxDocText || *budget <= 0 {
					return nil
				}
			case lvCell:
				level = lvRow
				if *budget <= 0 { // one row of millions of cells: keep what was read and stop
					flush()
					return nil
				}
				if want := xlsxCol(ref); want > col {
					col = want
				}
				if col >= maxXLSXRowCells || rowBytes > maxDocText {
					break // the row is already wider or longer than anything that is kept
				}
				v := ""
				switch typ {
				case "s":
					if i, err := strconv.Atoi(string(val)); err == nil && i >= 0 && i < len(shared) {
						v = shared[i]
					} else if err == nil && i >= len(shared) && sharedCut {
						v = "(text not read)" // the list of texts was longer than what is kept of it; its number would look like a value
					} else {
						v = string(val)
					}
				case "inlineStr":
					v = string(isT) + string(isR)
				case "b":
					v = map[string]string{"1": "TRUE", "0": "FALSE"}[string(val)]
				case "", "n":
					v = string(val)
					if formula == "" {
						v = styled.show(style, savedNumber(v))
					}
				default:
					v = string(val)
				}
				if calc && formula != "" {
					v = formula
				}
				if v != "" {
					for len(cells) < col { // the empty cells before it, so that columns line up
						cells = append(cells, "")
					}
					cells = append(cells, strings.ReplaceAll(strings.ReplaceAll(v, "\t", " "), "\n", " "))
					rowBytes += len(v)
				}
				col++
			case lvV:
				level = lvCell
			case lvIS:
				level = lvCell
			case lvIST:
				level = lvIS
			case lvR:
				level = lvIS
				isR = add(isR, rT)
			case lvRT:
				level = lvR
			}
		}
	}
}

// xlsxCol turns a cell reference like "C7" into a 0-based column (2).
func xlsxCol(ref string) int {
	n := 0
	for _, r := range ref {
		if r < 'A' || r > 'Z' {
			break
		}
		n = n*26 + int(r-'A'+1)
	}
	return n - 1
}

// ---- CSV ----

// csvSource hands a CSV file to the reader in small pieces and counts the separators handed over while one
// record is being read (csvText sets seps to 0 before each). More than maxCSVColumns, plus the one piece the
// reader may hold ahead, means a record wider than any real table, and the read fails.
type csvSource struct {
	data []byte
	sep  byte
	seps int
}

const csvPiece = 4096

var errCSVWide = errors.New("a record has too many columns")

func (s *csvSource) Read(p []byte) (int, error) {
	if len(s.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), csvPiece)], s.data)
	if s.seps += bytes.Count(s.data[:n], []byte{s.sep}); s.seps > maxCSVColumns+csvPiece {
		return 0, errCSVWide
	}
	s.data = s.data[n:]
	return n, nil
}

func csvText(name string, data []byte) (text, enc string, err error) {
	text, enc, ok := decodeText(data, "")
	if !ok && utf8.Valid(data) { // with a zero byte in it
		text, ok = string(data), true
	}
	if !ok {
		return "", "", errors.New("the file is not a text file")
	}
	if len(text) != len(data) || enc != "" { // otherwise it is the same text and needs no second copy
		data = []byte(text)
	}
	// A record's fields are all held at once, at some thirty bytes each beyond their text: 20 MB of bare
	// commas on one line took over 3 GB. No real table has tens of thousands of columns, so a file with such
	// a record is handed over as plain text. The limit is kept by the source the reader pulls from, because
	// only the reader knows where a record ends (quoted fields span lines).
	sep, skip := csvSepOf(name, data)
	src := &csvSource{data: data[skip:], sep: sep}
	r := csv.NewReader(src)
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	r.Comma = rune(sep)
	r.ReuseRecord = true
	var b strings.Builder
	for {
		src.seps = 0
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return text, enc, nil // not well-formed: hand over the text as it is
		}
		if b.Len() >= maxDocText {
			b.WriteString(docStopped)
			break
		}
		b.WriteString(strings.TrimRight(strings.Join(rec, "\t"), " \t") + "\n") // empty columns at the end would use up the limit
	}
	return b.String(), enc, nil
}
