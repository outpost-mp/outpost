package main

// A structure check for the Word, Excel and PowerPoint files a chat's program writes to out/. Local models build
// these files by hand (zip plus XML) when the node has no library for it, and a file can hold the right words and
// still be one Word or Excel reports as damaged (live lab run 8, 2026-12-12: a paragraph after the end of the
// document body, a cell type Excel does not know). The run's result tells the model what is wrong, so it can
// write the file again; the file is still returned.

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
)

const (
	officeCheckPart  = 32 << 20 // one XML part, unpacked
	officeCheckTotal = 96 << 20 // all parts of one file, unpacked
)

// officeMainPart is the part each kind of file must hold.
var officeMainPart = map[string]string{".docx": "word/document.xml", ".xlsx": "xl/workbook.xml", ".pptx": "ppt/presentation.xml"}

// xlsxCellTypes are the values a cell's t attribute may have (ECMA-376 ST_CellType).
var xlsxCellTypes = map[string]bool{"b": true, "d": true, "e": true, "inlineStr": true, "n": true, "s": true, "str": true}

// officeFileProblem says what is wrong with the structure of a .docx, .xlsx or .pptx file, or "" when nothing was
// found (or the name is another kind of file). It reports the first problem only.
func officeFileProblem(name string, data []byte) string {
	main := officeMainPart[strings.ToLower(path.Ext(name))]
	if main == "" {
		return ""
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "it is not a zip archive, which every Office file is"
	}
	parts := map[string]*zip.File{}
	for _, f := range zr.File {
		if parts[f.Name] != nil { // a real model's program: it copied every part and then added the changed sheet beside the old one
			return "it holds the part " + f.Name + " twice (when copying the parts of a file, leave out the ones that are written new)"
		}
		parts[f.Name] = f
	}
	for _, need := range []string{"[Content_Types].xml", "_rels/.rels", main} {
		if parts[need] == nil {
			return "the part " + need + " is missing"
		}
	}
	total := 0
	shared := -1 // entries in xl/sharedStrings.xml; -1 when the workbook has none
	if f := parts["xl/sharedStrings.xml"]; f != nil && main == "xl/workbook.xml" {
		shared = 0
		if p := officeWalk(f, &total, func(stack []string, t xml.StartElement) string {
			if len(stack) == 2 && t.Name.Local == "si" {
				shared++
			}
			return ""
		}); p != "" {
			return p
		}
	}
	for _, f := range zr.File {
		lower := strings.ToLower(f.Name)
		if !strings.HasSuffix(lower, ".xml") && !strings.HasSuffix(lower, ".rels") || f.Name == "xl/sharedStrings.xml" {
			continue
		}
		var visit func(stack []string, t xml.StartElement) string
		switch {
		case f.Name == "word/document.xml":
			bodies := 0
			visit = func(stack []string, t xml.StartElement) string {
				switch {
				case len(stack) == 1 && t.Name.Local != "document":
					return "its root element is " + t.Name.Local + ", not document"
				case len(stack) == 2 && t.Name.Local == "body":
					if bodies++; bodies > 1 {
						return "it has more than one body"
					}
				case len(stack) == 2 && t.Name.Local != "background":
					return "a " + t.Name.Local + " element is outside the document body (text must be inside <w:body>, before its closing tag)"
				case len(stack) == 3 && bodies == 0 && stack[1] != "background": // a page background may hold a drawing
					return "text comes before the document body"
				}
				return ""
			}
		case strings.HasPrefix(f.Name, "xl/worksheets/") && path.Dir(f.Name) == "xl/worksheets":
			var cellType string
			var cellHas map[string]bool
			visit = func(stack []string, t xml.StartElement) string {
				n := len(stack)
				switch {
				case n == 1 && t.Name.Local != "worksheet":
					return "its root element is " + t.Name.Local + ", not worksheet"
				case t.Name.Local == "c" && n >= 2 && stack[n-2] == "row":
					cellType, cellHas = "", map[string]bool{}
					for _, a := range t.Attr {
						if a.Name.Local == "t" && a.Name.Space == "" {
							cellType = a.Value
						}
					}
					if cellType != "" && !xlsxCellTypes[cellType] {
						return fmt.Sprintf("a cell has t=%q, which Excel does not know (text typed into the cell is t=\"inlineStr\" with <is><t>…</t></is>, a formula's text result is t=\"str\")", cellType)
					}
				case n >= 2 && stack[n-2] == "c" && cellHas != nil:
					cellHas[t.Name.Local] = true
					if cellType == "inlineStr" && t.Name.Local == "v" {
						return "a cell with t=\"inlineStr\" holds <v>; its text belongs in <is><t>…</t></is>"
					}
				}
				return ""
			}
			if p := officeWalkText(f, &total, visit, func(stack []string, text string) string {
				n := len(stack)
				if n >= 2 && stack[n-1] == "v" && stack[n-2] == "c" && cellType == "s" {
					i, err := strconv.Atoi(strings.TrimSpace(text))
					if err != nil || i < 0 || i >= shared {
						if shared < 0 {
							return "a cell with t=\"s\" points into shared strings, but the workbook has no xl/sharedStrings.xml"
						}
						return fmt.Sprintf("a cell with t=\"s\" points at shared string %q, but the workbook has %d", strings.TrimSpace(text), shared)
					}
				}
				return ""
			}); p != "" {
				return p
			}
			continue
		}
		if p := officeWalk(f, &total, visit); p != "" {
			return p
		}
	}
	return ""
}

func officeWalk(f *zip.File, total *int, visit func(stack []string, t xml.StartElement) string) string {
	return officeWalkText(f, total, visit, nil)
}

// officeWalkText reads one XML part to its end: it must be well-formed, and visit (each start element, with the
// names of the open elements ending in its own) and text (character data) may report a problem.
func officeWalkText(f *zip.File, total *int, visit func(stack []string, t xml.StartElement) string, text func(stack []string, s string) string) string {
	rc, err := f.Open()
	if err != nil {
		return "the part " + f.Name + " cannot be unpacked"
	}
	defer rc.Close()
	budget := int64(max(0, min(officeCheckPart, officeCheckTotal-*total)))
	lr := &io.LimitedReader{R: rc, N: budget + 1}
	defer func() { *total += int(budget + 1 - lr.N) }()
	in := bufio.NewReader(lr)
	dec := newXMLWalker(in)
	if head, _ := in.Peek(4); xmlInUTF16(head) {
		data, _ := io.ReadAll(in)
		if s, _, ok := decodeText(data, ""); ok {
			dec = newXMLWalker(strings.NewReader(s))
		}
	}
	dec.Strict = true
	unread := false // in an encoding that is not read here; Office reads more of them
	dec.dec.CharsetReader = func(charset string, in io.Reader) (io.Reader, error) {
		if strings.EqualFold(charset, "us-ascii") || strings.EqualFold(charset, "ascii") { // what Python's ElementTree writes
			return in, nil
		}
		unread = true
		return nil, errors.New(charset)
	}
	var stack []string
	roots := 0
	for {
		tok, err := dec.Token()
		if lr.N <= 0 || unread {
			return "" // too large, or not readable here: say nothing
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Sprintf("the part %s is not well-formed XML (%v)", f.Name, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if len(stack) == 0 {
				if roots++; roots > 1 {
					return "the part " + f.Name + " has content after its root element ends"
				}
			}
			stack = append(stack, t.Name.Local)
			if visit != nil {
				if p := visit(stack, t); p != "" {
					return "in " + f.Name + ", " + p
				}
			}
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) == 0 && strings.TrimSpace(strings.TrimPrefix(string(t), "\ufeff")) != "" { // .NET starts a part with this mark
				return "the part " + f.Name + " has text outside its root element"
			}
			if text != nil && len(stack) > 0 {
				if p := text(stack, string(t)); p != "" {
					return "in " + f.Name + ", " + p
				}
			}
		}
	}
	if roots == 0 {
		return "the part " + f.Name + " is empty"
	}
	return ""
}
