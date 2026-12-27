package main

// Office files whose ending says something else than what is in them. Banks and web shops send a web page or a list with
// tabs as "report.xls", Word opens an RTF file named .doc without a word, and a protected .docx is not a zip file at all.
// The programs people use go by the content, so the readers do too.

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// officeKinds are the kinds whose content is looked at before a reader is chosen.
var officeKinds = map[string]bool{"doc": true, "docx": true, "xls": true, "xlsx": true, "xlsb": true, "ppt": true, "pptx": true,
	"odt": true, "ods": true, "odp": true, "rtf": true}

// The kinds of content that have no ending of their own among the documents.
const (
	kindHTML    = "html"
	kindSheetML = "sheetml" // Excel 2003's XML
	kindWordML  = "wordml"  // Word 2003's XML
	kindPlain   = "plain"
)

// officeKind is the kind of what is in data, a file whose name says kind: kind itself when nothing else is recognised.
func officeKind(kind string, data []byte) (string, error) {
	head := bytes.TrimLeft(bytes.TrimPrefix(data[:min(len(data), 4096)], []byte("\uFEFF")), " \t\r\n")
	switch {
	case bytes.HasPrefix(data, oleMagic):
		f, err := openOLE(data)
		if err != nil {
			return kind, nil // the reader says what is wrong with it
		}
		if f.stream("EncryptedPackage") != nil {
			return kind, errors.New("the file is password protected: save a copy without the password and attach that")
		}
		for _, s := range []struct{ stream, kind string }{{"WordDocument", "doc"}, {"Workbook", "xls"}, {"Book", "xls"}, {"PowerPoint Document", "ppt"}} {
			if f.inRoot(s.stream) >= 0 {
				return s.kind, nil
			}
		}
	case bytes.HasPrefix(data, []byte("PK\x03\x04")):
		zr, err := openZip(data, "")
		if err != nil {
			return kind, nil
		}
		if mime, err := zipPart(zr, "mimetype"); err == nil {
			for k, name := range map[string]string{"odt": "text", "ods": "spreadsheet", "odp": "presentation"} {
				if strings.HasPrefix(string(mime), "application/vnd.oasis.opendocument."+name) {
					return k, nil
				}
			}
		}
		main := officeMain(zr, "")
		for _, f := range zr.File {
			switch name := strings.ToLower(f.Name); {
			case name == "word/document.xml" || strings.HasPrefix(main, "word/"):
				return "docx", nil
			case name == "xl/workbook.bin":
				return "xlsb", nil
			case name == "xl/workbook.xml":
				return "xlsx", nil
			case name == "ppt/presentation.xml":
				return "pptx", nil
			}
		}
	case bytes.HasPrefix(head, []byte(`{\rtf`)):
		return "rtf", nil
	case bytes.HasPrefix(head, []byte("%PDF-")):
		return "pdf", nil
	case kind == "doc" || kind == "xls" || kind == "docx" || kind == "xlsx": // the two programs that open text under their ending
		text, _, ok := decodeText(data[:min(len(data), 4096)&^3], "")
		if !ok || strings.TrimSpace(text) == "" {
			return kind, nil
		}
		low := strings.ToLower(text)
		switch {
		case strings.Contains(low, "urn:schemas-microsoft-com:office:spreadsheet") && !strings.Contains(low, "<html"):
			return kindSheetML, nil
		case strings.Contains(low, "schemas.microsoft.com/office/word/2003/wordml") || strings.Contains(low, "schemas.microsoft.com/office/2006/xmlpackage"):
			return kindWordML, nil
		case strings.Contains(low, "<html") || strings.Contains(low, "<table") || strings.Contains(low, "<!doctype html") || strings.Contains(low, "<body"):
			return kindHTML, nil
		case (kind == "doc" || kind == "xls") && !strings.HasPrefix(strings.TrimSpace(low), "<?xml"):
			return kindPlain, nil
		}
	}
	return kind, nil
}

// officeText reads the kinds that officeKind adds. as is the kind the name says.
func officeText(kind, as, name string, data []byte) (text, enc string, err error) {
	switch kind {
	case kindHTML:
		return htmlToText(pageText(data[:min(len(data), 8<<20)], "")), "", nil
	case kindWordML:
		text, err = xmlText(xmlUTF8(data), func(n xml.Name) bool { return n.Local == "t" }, map[string]bool{"p": true}, map[string]bool{"tab": true})
		return text, "", err
	case kindSheetML:
		return sheetMLText(xmlUTF8(data)), "", nil
	}
	if as == "xls" || as == "xlsx" {
		return csvText(name, data)
	}
	text, enc, ok := decodeText(data, "")
	if !ok {
		return "", "", errNotDoc
	}
	return text, enc, nil
}

// xmlUTF8 is an XML file that may be in UTF-16 as UTF-8, without the first line that names the encoding.
func xmlUTF8(data []byte) []byte {
	text, _, ok := decodeText(data, "")
	if !ok {
		return data
	}
	text = strings.TrimSpace(strings.TrimPrefix(text, "\uFEFF"))
	if strings.HasPrefix(text, "<?xml") {
		if i := strings.Index(text, "?>"); i >= 0 {
			text = text[i+2:]
		}
	}
	return []byte(text)
}

// sheetMLText reads a workbook in the XML of Excel 2003, which many programs write as .xls.
func sheetMLText(data []byte) string {
	dec := newXMLWalker(bytes.NewReader(data))
	dec.Strict = false
	attr := func(t xml.StartElement, name string) string {
		for _, a := range t.Attr {
			if a.Name.Local == name {
				return a.Value
			}
		}
		return ""
	}
	var b, cell strings.Builder
	var row []string
	col, across, inData, isDate := 0, 0, false, false
	for b.Len() < maxDocText {
		tok, err := dec.Token()
		if err != nil {
			return b.String()
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "Worksheet":
				fmt.Fprintf(&b, "\n[sheet %s]\n", cellClean.Replace(attr(t, "Name")))
			case "Row":
				row, col = row[:0], 0
			case "Cell":
				if n, err := strconv.Atoi(attr(t, "Index")); err == nil && n > col { // cells left out before this one
					col = n - 1
				}
				across = 0
				if n, err := strconv.Atoi(attr(t, "MergeAcross")); err == nil && n > 0 { // the columns a merged cell covers
					across = min(n, xlsbMaxCols)
				}
				isDate = false
				cell.Reset()
			case "Data":
				inData, isDate = true, attr(t, "Type") == "DateTime"
			case "Comment":
				_ = dec.Skip() // an error comes back from the next Token
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "Data":
				inData = false
			case "Cell":
				if v := cellClean.Replace(strings.TrimSpace(cell.String())); v != "" && col < xlsbMaxCols {
					for len(row) < col {
						row = append(row, "")
					}
					if isDate {
						v = strings.TrimSuffix(strings.TrimSuffix(v, "T00:00:00.000"), ".000")
					}
					row = append(row, v)
				}
				col = min(col+1+across, xlsbMaxCols)
			case "Row":
				if len(row) > 0 {
					b.WriteString(strings.Join(row, "\t") + "\n")
				}
				row = row[:0]
			}
		case xml.CharData:
			if inData && cell.Len() < maxDocText/4 {
				cell.Write(t)
			}
		}
	}
	return b.String() + docStopped
}

// officeMain is the part that an Office file names as its document, or usual when it names none. Word for the web writes
// word/document2.xml.
func officeMain(zr *zip.Reader, usual string) string {
	part, err := zipPart(zr, "_rels/.rels")
	if err != nil {
		return usual
	}
	var r ooxmlRels
	if xmlSmall(part, &r) != nil {
		return usual
	}
	for _, x := range r.Rel {
		if strings.HasSuffix(x.Type, "/officeDocument") {
			if t := zipTarget("", x.Target); hasZipPart(zr, t) {
				return t
			}
		}
	}
	return usual
}

func hasZipPart(zr *zip.Reader, name string) bool { return findZipPart(zr, name) != nil }

// findZipPart finds a part by its name. Some programs write the names in small letters only, as Windows does not mind.
func findZipPart(zr *zip.Reader, name string) *zip.File {
	var other *zip.File
	for _, f := range zr.File {
		if f.Name == name {
			return f
		}
		if other == nil && len(f.Name) == len(name) && strings.EqualFold(f.Name, name) {
			other = f
		}
	}
	return other
}
