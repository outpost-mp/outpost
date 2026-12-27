package main

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"outpost/internal/pdf"
)

// What a person filled in on a PDF is not in the page's own instructions: a form keeps its answers in fields, and text typed
// over a page (as with Preview on a Mac) is a note. Without them a filled-in form read like an empty one.

const (
	pdfMaxNotes     = 20000 // fields and notes looked at in one document
	pdfMaxFieldText = 64 << 10
	pdfFilledIn     = "[filled in]"
)

// pdfFilled collects the answers of a document's form, page by page.
type pdfFilled struct {
	seen map[uint32]bool // fields already written: one can stand on several pages
	n    int
}

// text gives what was filled in on a page: a line for each field, "name: answer", and the notes typed onto the page.
func (f *pdfFilled) text(p pdf.Page) string {
	var lines []string
	notes := p.V.Key("Annots")
	for i := 0; i < notes.Len() && f.n < pdfMaxNotes; i++ {
		f.n++
		note := notes.Index(i)
		if note.Key("F").Int64()&2 != 0 { // hidden
			continue
		}
		line := ""
		switch note.Key("Subtype").Name() {
		case "FreeText":
			line = pdfClean(note.Key("Contents"))
		case "Widget":
			line = f.field(note)
		}
		if line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// field is the line of one field, "" for one that is empty, a button, a password or already written.
func (f *pdfFilled) field(v pdf.Value) string {
	// The parts of a field can stand in the ones above it, and its name is made of all of them.
	kind, answer, flags, label, id := pdf.Value{}, pdf.Value{}, int64(0), "", v.ID()
	state, options := v.Key("AS").Name(), pdf.Value{}
	flagged := false
	var name []string
	for up, depth := v, 0; up.Kind() == pdf.Dict && depth < 32; up, depth = up.Key("Parent"), depth+1 {
		if kind.IsNull() {
			kind = up.Key("FT")
		}
		if answer.IsNull() {
			if answer = up.Key("V"); !answer.IsNull() {
				id = up.ID()
			}
		}
		if options.IsNull() {
			options = up.Key("Opt")
		}
		if x := up.Key("Ff"); !flagged && !x.IsNull() {
			flags, flagged = x.Int64(), true
		}
		if label == "" {
			label = pdfClean(up.Key("TU"))
		}
		if t := pdfClean(up.Key("T")); t != "" {
			name = append(name, t)
		}
	}
	slices.Reverse(name)
	if label == "" {
		label = strings.Join(name, ".")
	}
	said := ""
	switch kind.Name() {
	case "Tx":
		if flags&(1<<13) != 0 { // a password
			return ""
		}
		said = pdfClean(answer)
	case "Ch":
		said = pdfChosen(answer, options)
	case "Btn":
		if flags&(1<<16) != 0 { // a button to press
			return ""
		}
		if said = answer.Name(); said == "" && answer.IsNull() {
			said = state
		}
		if said == "" || said == "Off" {
			return ""
		}
		if flags&(1<<15) == 0 { // a box, not one of several: its answer has a name like /Yes or /1
			said = "[x]"
		}
	default:
		return ""
	}
	if said == "" || id != 0 && f.seen[id] {
		return ""
	}
	f.seen[id] = true
	if label == "" {
		return said
	}
	return label + ": " + said
}

// pdfChosen is the answer of a list as it is shown: the options can be pairs of what is stored and what is shown.
func pdfChosen(answer, options pdf.Value) string {
	shown := func(v pdf.Value) string {
		s := pdfClean(v)
		for i := 0; i < min(options.Len(), 5000); i++ {
			if o := options.Index(i); o.Len() == 2 && pdfClean(o.Index(0)) == s {
				return pdfClean(o.Index(1))
			}
		}
		return s
	}
	if answer.Kind() != pdf.Array {
		return shown(answer)
	}
	var all []string
	for i := 0; i < min(answer.Len(), 200); i++ {
		if s := shown(answer.Index(i)); s != "" {
			all = append(all, s)
		}
	}
	return strings.Join(all, ", ")
}

// pdfClean is a text of the file, which can also be kept as a stream.
func pdfClean(v pdf.Value) string {
	s := v.Text()
	if v.Kind() == pdf.Stream {
		b, _ := io.ReadAll(io.LimitReader(v.Reader(), pdfMaxFieldText))
		s = string(b)
		if t, _, ok := decodeText(b, ""); ok {
			s = t
		}
	}
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\x00", "").Replace(s)
	return strings.TrimSpace(clipBytes(s, pdfMaxFieldText))
}

func pdfText(data []byte) (string, int, error) {
	r, err := pdf.NewReader(data)
	if err == pdf.ErrPassword {
		return "", 0, errPDFPassword
	} else if err != nil {
		return "", 0, fmt.Errorf("not a readable PDF: %v", err)
	}
	pages := r.Pages()
	if len(pages) == 0 {
		return "", 0, errPDFNoPages
	}
	var b strings.Builder
	fonts, filled := map[uint32]*pdfFont{}, pdfFilled{seen: map[uint32]bool{}}
	for i, p := range pages {
		if i >= maxDocPages {
			fmt.Fprintf(&b, "\n…(only the first %d of %d pages were read)\n", maxDocPages, len(pages))
			break
		}
		if b.Len() >= maxDocText {
			break
		}
		fmt.Fprintf(&b, "\n[page %d]\n", i+1)
		if text := pdfPageText(p, maxDocText, fonts); text != "" {
			b.WriteString(text + "\n")
		}
		if text := filled.text(p); text != "" {
			b.WriteString(pdfFilledIn + "\n" + text + "\n")
		}
	}
	return b.String(), len(pages), nil
}
