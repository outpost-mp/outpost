package main

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Word paragraph, table row and file for these tests.
func wPara(s string) string { return `<w:p><w:r><w:t>` + s + `</w:t></w:r></w:p>` }

func wRow(cells ...string) string {
	return `<w:tr><w:tc>` + strings.Join(cells, `</w:tc><w:tc>`) + `</w:tc></w:tr>`
}

func wFile(body string, more map[string]string) []byte {
	parts := map[string]string{"word/document.xml": `<w:document ` + wNS + `><w:body>` + body + `</w:body></w:document>`}
	for k, v := range more {
		parts[k] = v
	}
	return probeZip(parts)
}

func rowsOf(name string, sheets ...string) docContent {
	d := docContent{kind: "xlsx"}
	for _, s := range sheets {
		sheet, rows, _ := strings.Cut(s, ":")
		d.sheets = append(d.sheets, sheet)
		for r := range strings.SplitSeq(rows, ";") {
			if r == "" {
				continue
			}
			l := rowLine(strings.Split(r, ","))
			l.sheet = sheet
			d.lines = append(d.lines, l)
		}
	}
	return d
}

func textsOf(lines ...string) docContent {
	d := docContent{kind: "docx"}
	for _, s := range lines {
		d.lines = append(d.lines, docLineOf(s))
	}
	return d
}

// Every kind of document an edit can change is compared: a line that went is named, one that stayed is not.
func TestLostLineInEveryKind(t *testing.T) {
	odf := func(tag, text string) string {
		return `<office:document-content xmlns:office="o" xmlns:text="t" xmlns:table="table" xmlns:draw="d"><office:body>` + tag + text + `</office:body></office:document-content>`
	}
	kinds := map[string]func(lines ...string) []byte{
		"a.odt": func(lines ...string) []byte {
			b := ""
			for _, l := range lines {
				b += `<text:p>` + l + `</text:p>`
			}
			return probeZip(map[string]string{"content.xml": odf("", b)})
		},
		"a.odp": func(lines ...string) []byte {
			b := ""
			for _, l := range lines {
				b += `<text:p>` + l + `</text:p>`
			}
			return probeZip(map[string]string{"content.xml": odf("", `<draw:page>`+b+`</draw:page>`)})
		},
		"a.ods": func(lines ...string) []byte {
			b := ""
			for _, l := range lines {
				b += `<table:table-row><table:table-cell><text:p>` + l + `</text:p></table:table-cell></table:table-row>`
			}
			return probeZip(map[string]string{"content.xml": odf("", `<table:table table:name="S">`+b+`</table:table>`)})
		},
		"a.pptx": func(lines ...string) []byte {
			b := ""
			for _, l := range lines {
				b += `<a:p><a:r><a:t>` + l + `</a:t></a:r></a:p>`
			}
			return probeZip(map[string]string{
				"ppt/presentation.xml":            `<p:presentation xmlns:p="p" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><p:sldIdLst><p:sldId r:id="rId1"/></p:sldIdLst></p:presentation>`,
				"ppt/_rels/presentation.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="x/slide" Target="slides/slide1.xml"/></Relationships>`,
				"ppt/slides/slide1.xml":           `<p:sld xmlns:p="p" xmlns:a="a"><p:cSld><p:spTree><p:sp><p:txBody>` + b + `</p:txBody></p:sp></p:spTree></p:cSld></p:sld>`,
			})
		},
	}
	for name, file := range kinds {
		word := "text"
		if name == "a.ods" {
			word = "row"
		}
		whole := file("The first thing to know", "Bring five warm blankets", "See you on Sunday")
		if got := lostBetween(t, name, whole, whole); got != nil {
			t.Errorf("%s: the same file lost %q", name, got)
		}
		got := lostBetween(t, name, whole, file("The first thing to know", "See you on Sunday"))
		if want := []string{word + ` "Bring five warm blankets"`}; len(got) != 1 || got[0] != "the "+want[0] {
			t.Errorf("%s: %q", name, got)
		}
		if _, ok := readDocContent(name, []byte("not a zip")); ok {
			t.Errorf("%s: a broken file was compared", name)
		}
	}
}

// What a Word file holds outside its plain paragraphs: notes, headers, tables with more than one paragraph or another
// table in a cell, tabs and line breaks, the second copy of a drawing's text.
func TestWordLinesReadForComparing(t *testing.T) {
	texts := func(data []byte) (out []string) {
		t.Helper()
		lines, short, err := docxLines(data)
		if err != nil || short {
			t.Fatalf("short %v, %v", short, err)
		}
		for _, l := range lines {
			if s := l.text; l.row {
				out = append(out, "row:"+s)
			} else {
				out = append(out, s)
			}
		}
		slices.Sort(out)
		return out
	}
	side := func(tag, s string) string { return `<w:` + tag + ` ` + wNS + `>` + wPara(s) + `</w:` + tag + `>` }
	got := texts(wFile(wPara("Body"), map[string]string{
		"word/header1.xml": side("hdr", "Top"), "word/footer12.xml": side("ftr", "Bottom"), "word/footnotes.xml": side("footnotes", "Note"),
		"word/endnotes.xml": side("endnotes", "End"), "word/comments.xml": side("comments", "Remark"), "word/styles.xml": side("styles", "Not text"),
	}))
	if want := []string{"Body", "Bottom", "End", "Note", "Remark", "Top"}; !reflect.DeepEqual(got, want) {
		t.Errorf("parts: %q", got)
	}
	inner := `<w:tbl>` + wRow(wPara("in"), wPara("ner")) + `</w:tbl>`
	got = texts(wFile(wPara("Before")+`<w:tbl>`+wRow(wPara("One")+wPara("two"), wPara("240"))+wRow(wPara("With")+inner, wPara("x"))+wRow(wPara(""), wPara(""))+wRow(wPara("Last"), "")+`</w:tbl>`+wPara("")+wPara("After"), nil))
	if want := []string{"After", "Before", "row:Last", "row:One two | 240", "row:With in ner | x"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tables: %q", got)
	}
	got = texts(wFile(`<w:p><w:r><w:t>one</w:t><w:tab/><w:t>two</w:t><w:br/><w:t>three</w:t><w:cr/><w:t>four</w:t><w:instrText>PAGE</w:instrText></w:r></w:p>`+
		`<w:p><w:r><w:t>Box</w:t><mc:Fallback xmlns:mc="m"><w:t>again</w:t></mc:Fallback></w:r></w:p>`, nil))
	if want := []string{"Box", "one two three four"}; !reflect.DeepEqual(got, want) {
		t.Errorf("text: %q", got)
	}
	if _, _, err := docxLines(probeZip(map[string]string{"word/header1.xml": side("hdr", "Top")})); err == nil {
		t.Error("a Word file without its document was read")
	}
	long := strings.Repeat("word ", maxDocText/5)
	if _, short, err := docxLines(wFile(wPara(long[:maxDocText-1]), nil)); short || err != nil {
		t.Errorf("a text just under the limit: short %v, %v", short, err)
	}
	if _, short, err := docxLines(wFile(wPara(long+"more"), nil)); !short || err != nil {
		t.Errorf("a text over the limit: short %v, %v", short, err)
	}
}

// Pictures, charts and macros are counted wherever each kind of file keeps them, and nothing else is.
func TestPartsOfAnOfficeFile(t *testing.T) {
	x := "x"
	got := officeParts(probeZip(map[string]string{
		"word/media/image1.png": x, "xl/media/image2.png": x, "Pictures/a.png": x, "Thumbnails/thumbnail.png": x,
		"xl/charts/chart1.xml": x, "word/charts/chart2.xml": x, "xl/charts/style1.xml": x, "xl/charts/colors1.xml": x, "xl/charts/_rels/chart1.xml.rels": x, "xl/chartsheets/chart9.xml": x, "xl/charts/chart1.bin": x,
		"xl/vbaProject.bin": x, "xl/vbaData.xml": x,
	}))
	if want := map[string]int{"picture": 3, "chart": 2, "set of macros": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if got := officeParts([]byte("a,b\n")); got != nil {
		t.Errorf("a file that is no zip holds %v", got)
	}
	a, b := docContent{kind: "xlsx", parts: map[string]int{"picture": 3, "set of macros": 2, "chart": 1}}, docContent{kind: "xlsx", parts: map[string]int{"picture": 5}}
	if got, want := docLost(a, docContent{kind: "xlsx"}), []string{"3 pictures", "1 chart", "2 sets of macros"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	if got := docLost(docContent{kind: "xlsx", parts: map[string]int{"picture": 3}}, b); got != nil {
		t.Errorf("more pictures than before: %q", got)
	}
	b.kind = "docx"
	if got := docLost(a, b); got != nil {
		t.Errorf("a workbook was compared with a Word file: %q", got)
	}
	b.kind, a.short = "xlsx", true
	if got := docLost(a, b); got != nil {
		t.Errorf("a file read in part was compared: %q", got)
	}
}

// Cells are compared as people see them: numbers by their value, texts without their case and spacing.
func TestRowsCompareByValue(t *testing.T) {
	l := rowLine([]string{" Rent  May ", "", "1200.0", "=", "1e3"})
	if want := []string{foldText("Rent May"), "1200", "=", "1000"}; !reflect.DeepEqual(l.toks, want) || !l.row {
		t.Errorf("cells %q", l.toks)
	}
	if l.text != "Rent May | 1200.0 | (formula) | 1e3" {
		t.Errorf("shown as %q", l.text)
	}
	if got := docLost(rowsOf("", "S:Rent,1200.0;Power,5"), rowsOf("", "S:rent,1200;Power,5.00")); got != nil {
		t.Errorf("the same cells written otherwise: %q", got)
	}
}

func TestLostSheets(t *testing.T) {
	for _, c := range []struct {
		what          string
		before, after docContent
		want          []string
	}{
		{"a sheet and its rows", rowsOf("", "A:x,1;y,2", "B:p,3;q,4"), rowsOf("", "A:x,1;y,2"), []string{`the sheet "B"`}},
		{"a sheet renamed", rowsOf("", "A:x,1;y,2", "B:p,3;q,4"), rowsOf("", "A:x,1;y,2", "C:p,3;q,4"), nil},
		{"one row of a sheet that stays", rowsOf("", "A:x,1;y,2", "B:p,3;q,4"), rowsOf("", "A:x,1;y,2", "B:p,3"), []string{`the row "q | 4"`}},
		{"every row of a sheet that stays", rowsOf("", "A:x,1;y,2", "B:p,3"), rowsOf("", "A:x,1;y,2", "B:"), []string{`the row "p | 3"`}},
		{"a renamed sheet with half of its rows", rowsOf("", "A:x,1;y,2", "B:p,3;q,4"), rowsOf("", "A:x,1;y,2", "C:p,3"), []string{`the row "q | 4"`}},
		{"two sheets of one name", rowsOf("", "A:x,1;y,2;z,5;w,6", "B:p,3", "B:q,4"), rowsOf("", "A:x,1;y,2;z,5;w,6"), []string{`the sheet "B"`}},
		{"an empty sheet", rowsOf("", "A:x,1", "B:"), rowsOf("", "A:x,1"), nil},
	} {
		if got := docLost(c.before, c.after); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}

// How many things are named one by one, and when a text counts as written anew instead of lost.
func TestHowMuchLostIsNamed(t *testing.T) {
	words := strings.Fields("apple birch cedar dune ember fjord grove heath inlet jetty kiosk")
	lines := func(from, to int) (out []string) {
		for _, w := range words[from:to] {
			out = append(out, w+" "+w+"a "+w+"b "+w+"c "+w+"d")
		}
		return out
	}
	other := func(n int) (out []string) {
		for i := range n {
			out = append(out, fmt.Sprintf("n%da n%db n%dc n%dd n%de", i, i, i, i, i))
		}
		return out
	}
	cat := func(l ...[]string) docContent { return textsOf(slices.Concat(l...)...) }
	lost := func(before, after docContent) int { idx, _ := lostLines(before.lines, after.lines); return len(idx) }
	if got := docLost(cat(lines(0, 10)), cat(lines(4, 10))); len(got) != 4 || strings.Contains(got[3], "more") {
		t.Errorf("four lost: %q", got)
	}
	if got := docLost(cat(lines(0, 10)), cat(lines(5, 10))); len(got) != 4 || got[3] != "2 more paragraphs" {
		t.Errorf("five lost: %q", got)
	}
	if n := lost(cat(lines(0, 10)), cat(lines(4, 10), other(4))); n != 4 {
		t.Fatalf("%d lost, want 4: the made-up lines are too much alike", n)
	}
	for _, c := range []struct {
		what          string
		before, after docContent
		named         bool
	}{
		{"a short text, all new", cat(lines(0, 3)), cat(other(3)), false},
		{"a short text, all gone", cat(lines(0, 3)), cat(), true},
		{"a short text, all gone and little new", cat(lines(0, 3)), cat(other(2)), true},
		{"a short text, most new", cat(lines(0, 3)), cat(lines(2, 3), other(2)), true},
		{"ten lines, seven new", cat(lines(0, 10)), cat(other(7)), false},
		{"ten lines, six new", cat(lines(0, 10)), cat(other(6)), true},
		{"eight lines, five anew", cat(lines(0, 8)), cat(lines(5, 8), other(5)), false},
		{"eight lines, half anew", cat(lines(0, 8)), cat(lines(4, 8), other(4)), true},
		{"seven lines, five anew", cat(lines(0, 7)), cat(lines(5, 7), other(5)), true},
		{"eight lines, five gone, three new", cat(lines(0, 8)), cat(lines(5, 8), other(3)), true},
		{"nothing before", cat(), cat(other(3)), false},
	} {
		if got := docLost(c.before, c.after); (got != nil) != c.named {
			t.Errorf("%s: %q", c.what, got)
		}
	}
}

// A short text that changed whole is a change when another short text stands where it stood; otherwise it is lost.
func TestShortTextsThatChange(t *testing.T) {
	const a, b, c = "The first long paragraph of this text", "Another rather long paragraph follows here", "Finally some closing words for everybody"
	for _, x := range []struct {
		what          string
		before, after []string
		want          []string
	}{
		{"a new one in its place", []string{a, "Draft", b}, []string{a, "Final", b}, nil},
		{"at the beginning", []string{"Draft", a, b}, []string{"Final", a, b}, nil},
		{"at the end", []string{a, b, "Draft"}, []string{a, b, "Final"}, nil},
		{"elsewhere further down", []string{a, "Draft", b, c}, []string{a, b, "Final", c}, []string{`the text "Draft"`}},
		{"elsewhere further up", []string{a, b, "Draft", c}, []string{a, "Final", b, c}, []string{`the text "Draft"`}},
		{"one new for two old", []string{a, "Draft", "Secret", b}, []string{a, "Final", b}, []string{`the text "Secret"`}},
		{"two new for two old", []string{a, "Draft", "Secret", b}, []string{a, "Final", "Open", b}, nil},
		{"a long one in its place", []string{a, "Draft", b}, []string{a, "one two three four five", b}, []string{`the text "Draft"`}},
		{"one of four words", []string{a, "aa bb cc dd", b}, []string{a, "ee ff gg hh", b}, nil},
		{"one of five words", []string{a, "aa bb cc dd ee", b}, []string{a, "Final", b}, []string{`the text "aa bb cc dd ee"`}},
	} {
		if got := docLost(textsOf(x.before...), textsOf(x.after...)); !reflect.DeepEqual(got, x.want) {
			t.Errorf("%s: %q, want %q", x.what, got, x.want)
		}
	}
	// A row in the place of a text does not stand for it, and a new row never stands for an old one.
	after := textsOf(a, "", b)
	after.lines[1] = rowLine([]string{"Final"})
	if got := docLost(textsOf(a, "Draft", b), after); len(got) != 1 {
		t.Errorf("a row took the place of a text: %q", got)
	}
	if got := docLost(rowsOf("", "S:Tea,1;Rent,5;Gas,2"), rowsOf("", "S:Tea,1;Food,9;Gas,2")); !reflect.DeepEqual(got, []string{`the row "Rent | 5"`}) {
		t.Errorf("a new row in the place of an old one: %q", got)
	}
}

// Which row of the new file stands for an old one, by what names it and what is in it.
func TestWhichRowStandsForAnother(t *testing.T) {
	free := func(l docLine) map[string]int {
		m := map[string]int{}
		for _, tok := range l.toks {
			m[tok]++
		}
		return m
	}
	for _, c := range []struct {
		old, now string
		stands   bool
	}{
		{"Power,150", "Power,300", true},
		{"Power,150", "Total,150", false},
		{"Power,May,150", "Power,June,300", true},
		{"Power,May,150", "Gas,May,150", false},
		{"7,8,9", "7,1,2", true}, // the first cell names the row
		{"7,8,9", "1,8,2", false},
		{"=,8", "=,3", true}, // the formula weighs as the first cell does
		{"=,8,9,10", "=,1,2,3", false},
	} {
		o, n := rowLine(strings.Split(c.old, ",")), rowLine(strings.Split(c.now, ","))
		if s := lineScore(o, n, free(n)); (s >= 0.5) != c.stands {
			t.Errorf("%s for %s: %v", c.now, c.old, s)
		}
	}
	text := docLineOf("Power 150")
	if s := lineScore(rowLine([]string{"Power", "150"}), text, free(text)); s != 0 {
		t.Errorf("a text stands for a row: %v", s)
	}
	used := rowLine([]string{"Power", "150"})
	if s := lineScore(used, used, map[string]int{"150": 1}); s >= 0.5 {
		t.Errorf("a row whose name stands for another row already: %v", s)
	}
}

func TestCellsLostFromRowsThatStay(t *testing.T) {
	for _, c := range []struct {
		what, before, after string
		want                []string
	}{
		{"one cell", "S:Rent,May,5", "S:Rent,May", []string{`1 cell from rows that are still there, such as "5"`}},
		{"a changed cell is not lost", "S:Rent,May,5", "S:Rent,May,6", nil},
		{"one of two changed cells", "S:Rent,May,5,7", "S:Rent,May,6", []string{`1 cell from rows that are still there, such as "5"`}},
		{"a formula is told as such", "S:Rent,May,=", "S:Rent,May", []string{"the formulas in 1 row"}},
		{"a longer row", "S:Rent,May", "S:Rent,May,5", nil},
		{"one of two equal cells", "S:Rent,5,5", "S:Rent,5", []string{`1 cell from rows that are still there, such as "5"`}},
	} {
		if got := docLost(rowsOf("", c.before), rowsOf("", c.after)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
	if got := docLost(textsOf("The team met twice last week"), textsOf("The team met last week")); got != nil {
		t.Errorf("a word less in a sentence: %q", got)
	}
}

// Totals are looked for table by table: another sheet, a heading or a formula in the column begins a new one.
func TestTotalsOfSeveralTables(t *testing.T) {
	book := func(sheets ...string) docContent {
		d := rowsOf("", sheets...)
		i := 0
		for _, s := range sheets {
			_, rows, _ := strings.Cut(s, ":")
			for r := range strings.SplitSeq(rows, ";") {
				if r != "" {
					d.lines[i].cells = strings.Split(r, ",")
					i++
				}
			}
		}
		return d
	}
	for _, c := range []struct {
		what          string
		before, after docContent
		want          int
	}{
		{"on the second sheet", book("A:x,1;y,2", "B:p,3;q,4"), book("A:x,1;y,2", "B:p,3;q,4;r,5;Total,7"), 1},
		{"the sum of another sheet", book("A:p,1;y,2", "B:p,3;q,4"), book("A:p,1;y,2;z,9;Total,7", "B:p,3;q,4"), 0},
		{"an only sheet with a new name", book("A:x,1;y,2"), book("B:x,1;y,2;z,9;Total,3"), 1},
		{"a second table below", book("A:x,1;y,2;h,Cost;p,3;q,4"), book("A:x,1;y,2;h,Cost;p,3;q,4;r,5;Total,7"), 1},
		{"in the third column", book("A:x,,1;y,,2"), book("A:x,,1;y,,2;z,,9;Total,,3"), 1},
		{"a marked label", book("A:x,1;y,2"), book("A:x,1;y,2;z,9;**Total**,3"), 1},
		{"a grand total", book("A:x,1;y,2"), book("A:x,1;y,2;z,9;Grand total,3"), 1},
		{"one row above it", book("A:x,1;y,2"), book("A:x,1;Total,3"), 0},
		{"off by a cent", book("A:x,1.10;y,2.20"), book("A:x,1.10;y,2.20;Total,3.31"), 0},
		{"off by rounding, in tenths", book("A:x,1;y,2;z,3.1"), book("A:x,1;y,2;z,3.2;Total,6.1"), 0},
		{"off by more than rounding", book("A:x,1;y,2;z,3.1"), book("A:x,1;y,2;z,3.4;Total,6.1"), 1},
		{"kinds that differ", docContent{kind: "csv"}, book("A:x,1;y,2;z,9;Total,3"), 0},
	} {
		if got := staleTotals(c.before, c.after); len(got) != c.want {
			t.Errorf("%s: %q, want %d", c.what, got, c.want)
		}
	}
	whole := book("A:x,1;y,2;z,9;Total,3")
	was := book("A:x,1;y,2")
	was.short = true
	if got := staleTotals(was, whole); got != nil {
		t.Errorf("a file read in part: %q", got)
	}
	was.short, whole.short = false, true
	if got := staleTotals(was, whole); got != nil {
		t.Errorf("a new file read in part: %q", got)
	}
	var before, after []string
	for i := range lostNamed + 2 {
		before = append(before, fmt.Sprintf("S%d:x,1;y,2", i))
		after = append(after, fmt.Sprintf("S%d:x,1;y,2;z,9;Total,3", i))
	}
	if got := staleTotals(book(before...), book(after...)); len(got) != lostNamed {
		t.Errorf("%d totals named, want %d", len(got), lostNamed)
	}
}
