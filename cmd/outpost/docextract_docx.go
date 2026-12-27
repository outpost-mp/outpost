package main

// What a Word document shows besides the text of its paragraphs: the numbers of its clauses and lists, which Word counts
// and does not write into the text, its footnotes, headers and footers, and the text in its charts and SmartArt.
// "What does clause 4.2 say?" cannot be answered without the numbers.

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	maxDocxNotes = 5000 // footnotes and endnotes read from one document
	maxDocxParts = 60   // headers, footers, charts and drawings read from one document
	maxListLevel = 9
)

// docxLevel is one level of a numbered or bulleted list.
type docxLevel struct {
	start   int
	format  string // decimal, lowerLetter, bullet, none...
	text    string // "%1.%2." with the number of each level
	style   string // the paragraph style that stands for this level
	legal   bool   // all numbers in it as 1, 2, 3
	restart int    // the level after which it starts again; -1 for any before it
}

type docxList struct {
	levels [maxListLevel]docxLevel
	link   string // a list style that holds the levels
}

type docxNum struct {
	list  string             // the list whose levels and counters it uses
	start [maxListLevel]int  // where it starts anew, -1 for nowhere
	own   map[int]*docxLevel // levels it describes itself
	begun [maxListLevel]bool // start was used
}

// docxCount numbers the paragraphs of a document as Word does when it draws them.
type docxCount struct {
	lists  map[string]*docxList
	nums   map[string]*docxNum
	styles map[string]docxStyle
	at     map[string]*[maxListLevel]int // the counters of each list, -1 for not begun
}

type docxStyle struct {
	based, num string
	level      int
}

type xmlVal struct {
	Val string `xml:"val,attr"`
}

type docxLvlXML struct {
	Level   int     `xml:"ilvl,attr"`
	Start   *xmlVal `xml:"start"`
	Format  xmlVal  `xml:"numFmt"`
	Alt     *xmlVal `xml:"AlternateContent>Choice>numFmt"`
	Text    xmlVal  `xml:"lvlText"`
	Style   xmlVal  `xml:"pStyle"`
	Legal   *xmlVal `xml:"isLgl"`
	Restart *xmlVal `xml:"lvlRestart"`
}

func (x docxLvlXML) level() docxLevel {
	l := docxLevel{format: x.Format.Val, text: x.Text.Val, style: x.Style.Val, legal: x.Legal != nil && x.Legal.Val != "0" && x.Legal.Val != "false", restart: -1}
	if l.format == "" && x.Alt != nil {
		l.format = x.Alt.Val
	}
	if x.Start != nil {
		l.start, _ = strconv.Atoi(x.Start.Val)
	}
	if x.Restart != nil {
		l.restart, _ = strconv.Atoi(x.Restart.Val)
	}
	return l
}

// newDocxCount reads the parts that describe lists and styles; nil when the document has no lists.
func newDocxCount(numbering, styles []byte) *docxCount {
	var nx struct {
		Lists []struct {
			ID     string       `xml:"abstractNumId,attr"`
			Link   xmlVal       `xml:"numStyleLink"`
			Levels []docxLvlXML `xml:"lvl"`
		} `xml:"abstractNum"`
		Nums []struct {
			ID    string `xml:"numId,attr"`
			List  xmlVal `xml:"abstractNumId"`
			Overs []struct {
				Level int         `xml:"ilvl,attr"`
				Start *xmlVal     `xml:"startOverride"`
				Own   *docxLvlXML `xml:"lvl"`
			} `xml:"lvlOverride"`
		} `xml:"num"`
	}
	if xmlSmall(numbering, &nx) != nil || len(nx.Nums) == 0 {
		return nil
	}
	c := &docxCount{lists: map[string]*docxList{}, nums: map[string]*docxNum{}, styles: map[string]docxStyle{}, at: map[string]*[maxListLevel]int{}}
	for _, x := range nx.Lists {
		l := &docxList{link: x.Link.Val}
		for _, v := range x.Levels {
			if v.Level >= 0 && v.Level < maxListLevel {
				l.levels[v.Level] = v.level()
			}
		}
		c.lists[x.ID] = l
	}
	for _, x := range nx.Nums {
		n := &docxNum{list: x.List.Val}
		for i := range n.start {
			n.start[i] = -1
		}
		for _, o := range x.Overs {
			if o.Level < 0 || o.Level >= maxListLevel {
				continue
			}
			if o.Start != nil {
				n.start[o.Level], _ = strconv.Atoi(o.Start.Val)
			}
			if o.Own != nil {
				l := o.Own.level()
				if n.own == nil {
					n.own = map[int]*docxLevel{}
				}
				n.own[o.Level] = &l
			}
		}
		c.nums[x.ID] = n
	}
	var sx struct {
		Styles []struct {
			ID    string `xml:"styleId,attr"`
			Based xmlVal `xml:"basedOn"`
			Num   xmlVal `xml:"pPr>numPr>numId"`
			Level xmlVal `xml:"pPr>numPr>ilvl"`
		} `xml:"style"`
	}
	_ = xmlSmall(styles, &sx) // without it only the lists that paragraphs name themselves are numbered
	for _, s := range sx.Styles {
		level, _ := strconv.Atoi(s.Level.Val)
		c.styles[s.ID] = docxStyle{s.Based.Val, s.Num.Val, level}
	}
	return c
}

// label is the number or mark in front of the next paragraph, which names the list num and the level itself, or has
// them from its style; "" for none.
func (c *docxCount) label(style, num, level string) string {
	lv, err := strconv.Atoi(level)
	byStyle := ""
	for s, k := style, 0; num == "" && k < 20; k++ { // the style, or the one it is based on
		st, ok := c.styles[s]
		if !ok {
			return ""
		}
		if num = st.num; num != "" {
			byStyle = s
			if err != nil {
				lv = st.level
			}
		}
		s = st.based
	}
	n := c.nums[num]
	if n == nil || lv < 0 || lv >= maxListLevel {
		return ""
	}
	list := n.list
	l := c.lists[list]
	for k := 0; l != nil && l.link != "" && k < 5; k++ {
		to := c.nums[c.styles[l.link].num]
		if to == nil || to.list == list {
			break
		}
		list = to.list
		l = c.lists[list]
	}
	if l == nil {
		return ""
	}
	if byStyle != "" && err != nil {
		for i := range l.levels {
			if l.levels[i].style == byStyle {
				lv = i
			}
		}
	}
	at := c.at[list]
	if at == nil {
		at = &[maxListLevel]int{}
		for i := range at {
			at[i] = -1
		}
		c.at[list] = at
	}
	get := func(i int) docxLevel {
		if o := n.own[i]; o != nil {
			return *o
		}
		return l.levels[i]
	}
	switch {
	case n.start[lv] >= 0 && !n.begun[lv]:
		at[lv] = n.start[lv]
	case at[lv] < 0:
		at[lv] = get(lv).start
	default:
		at[lv]++
	}
	n.begun[lv] = true
	for i := range lv { // a level that was left out counts as begun
		if at[i] < 0 {
			at[i] = get(i).start
		}
	}
	for i := lv + 1; i < maxListLevel; i++ {
		if r := get(i).restart; r < 0 || r > 0 && lv < r {
			at[i] = -1
		}
	}
	cur := get(lv)
	if cur.format == "bullet" {
		return "•"
	}
	if cur.format == "none" && !strings.Contains(cur.text, "%") {
		return strings.TrimSpace(cur.text)
	}
	var b strings.Builder
	for i := 0; i < len(cur.text) && b.Len() < 200; i++ {
		if ch := cur.text[i]; ch != '%' || i+1 >= len(cur.text) || cur.text[i+1] < '1' || cur.text[i+1] > '9' {
			b.WriteByte(ch)
			continue
		}
		i++
		k := int(cur.text[i] - '1')
		v, f := at[k], get(k).format
		if v < 0 {
			v = get(k).start
		}
		if cur.legal && f != "none" {
			f = "decimal"
		}
		b.WriteString(listNumber(v, f))
	}
	return strings.TrimSpace(b.String())
}

// listNumber writes a number as a list shows it.
func listNumber(n int, format string) string {
	switch format {
	case "none":
		return ""
	case "lowerLetter", "upperLetter":
		if n < 1 || n > 26*20 {
			break
		}
		s := strings.Repeat(string(rune('a'+(n-1)%26)), (n-1)/26+1)
		if format == "upperLetter" {
			s = strings.ToUpper(s)
		}
		return s
	case "lowerRoman", "upperRoman":
		if n < 1 || n > 3999 {
			break
		}
		var b strings.Builder
		for i, v := range []int{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1} {
			for ; n >= v; n -= v {
				b.WriteString([]string{"m", "cm", "d", "cd", "c", "xc", "l", "xl", "x", "ix", "v", "iv", "i"}[i])
			}
		}
		if format == "upperRoman" {
			return strings.ToUpper(b.String())
		}
		return b.String()
	case "decimalZero", "01, 02, 03, ...":
		if n >= 0 && n < 10 {
			return "0" + strconv.Itoa(n)
		}
	case "ordinal":
		end := "th"
		if n%100 < 11 || n%100 > 13 {
			switch n % 10 {
			case 1:
				end = "st"
			case 2:
				end = "nd"
			case 3:
				end = "rd"
			}
		}
		return strconv.Itoa(n) + end
	case "russianLower", "russianUpper":
		letters := []rune("абвгдежзиклмнопрстуфхцчшщыэюя")
		if n < 1 || n > len(letters) {
			break
		}
		if format == "russianUpper" {
			return strings.ToUpper(string(letters[n-1]))
		}
		return string(letters[n-1])
	}
	return strconv.Itoa(n)
}

func xmlAttr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func isWordText(n xml.Name) bool { return n.Local == "t" }

// wingdings are the characters of the picture fonts that carry a meaning in a form: boxes, ticks and crosses.
var wingdings = map[string]string{"A8": "☐", "6F": "☐", "71": "☐", "72": "☐", "FE": "☑", "FD": "☒", "FC": "✓", "FB": "✗", "54": "☒", "52": "☑", "53": "☒", "50": "✓", "4F": "✗", "E0": "→", "B7": "•", "A7": "•"}

func docxText(data []byte) (string, error) {
	zr, err := openZip(data, "Word (.docx)")
	if err != nil {
		return "", err
	}
	main := officeMain(zr, "word/document.xml")
	part, err := zipPart(zr, main)
	if err != nil {
		return "", errors.New("not a Word document (word/document.xml is missing)")
	}
	p := &partReader{zr: zr, budget: maxPartsUnpacked}
	rels := relsFor(p, main)
	near := func(kind string) (out []string) { // the parts of a kind that belong to the document
		for _, r := range rels.Rel {
			if strings.HasSuffix(r.Type, "/"+kind) && len(out) < maxDocxParts {
				out = append(out, zipTarget(main, r.Target))
			}
		}
		return out
	}
	one := func(kind string) []byte {
		if at := near(kind); len(at) > 0 {
			b, _ := p.read(at[0])
			return b
		}
		return nil
	}
	d := &docxWalk{count: newDocxCount(one("numbering"), one("styles")), graphics: officeGraphics(p, main, rels)}
	text, err := d.text(part)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(strings.TrimSuffix(text, docStopped))
	if len(d.notes) > 0 {
		notes := map[string]string{}
		docxNotes(d, "foot", one("footnotes"), notes)
		docxNotes(d, "end", one("endnotes"), notes)
		b.WriteString("\n[footnotes]\n")
		for i, id := range d.notes {
			if b.Len() > maxDocText { // a damaged file can name one long note many times
				break
			}
			fmt.Fprintf(&b, "[^%d] %s\n", i+1, notes[id])
		}
	}
	seen := map[string]bool{"": true}
	for _, kind := range []string{"header", "footer"} {
		mark := "\n[" + kind + "]\n"
		for _, at := range near(kind) { // one for the first page, one for the others, and so on: often the same
			hf, err := p.read(at)
			if err != nil {
				continue
			}
			t, _ := (&docxWalk{}).text(hf)
			t = strings.TrimSpace(t)
			if key := strings.Join(strings.Fields(t), " "); !seen[key] {
				seen[key] = true
				b.WriteString(mark + t + "\n")
				mark = ""
			}
		}
	}
	if strings.HasSuffix(text, docStopped) {
		b.WriteString(docStopped)
	}
	return b.String(), nil
}

// docxWalk reads a part with Word text in it.
type docxWalk struct {
	count    *docxCount
	graphics func(id string) string
	notes    []string // "foot2", "end1": the notes in the order the text names them
}

func (d *docxWalk) text(part []byte) (string, error) {
	type para struct{ style, num, level string }
	var open []para // the paragraphs being read: a text box in one holds others
	return xmlTextWith(part, xmlTextOpts{isText: isWordText, breaks: map[string]bool{"p": true}, tab: map[string]bool{"tab": true},
		start: func(t xml.StartElement, b *strings.Builder) {
			var p *para
			if len(open) > 0 {
				p = &open[len(open)-1]
			}
			switch t.Name.Local {
			case "p":
				open = append(open, para{})
			case "pStyle":
				if p != nil {
					p.style = xmlAttr(t, "val")
				}
			case "numId":
				if p != nil {
					p.num = xmlAttr(t, "val")
				}
			case "ilvl":
				if p != nil {
					p.level = xmlAttr(t, "val")
				}
			case "footnoteReference", "endnoteReference":
				if len(d.notes) < maxDocxNotes {
					d.notes = append(d.notes, strings.TrimSuffix(t.Name.Local, "noteReference")+xmlAttr(t, "id"))
					fmt.Fprintf(b, "[^%d]", len(d.notes))
				}
			case "sym":
				if c := strings.ToUpper(xmlAttr(t, "char")); len(c) == 4 && c[:2] == "F0" && strings.HasPrefix(xmlAttr(t, "font"), "Wingdings") {
					b.WriteString(wingdings[c[2:]])
				}
			case "relIds", "chart": // SmartArt, a chart
				if d.graphics != nil {
					b.WriteString(d.graphics(xmlAttr(t, map[bool]string{true: "dm", false: "id"}[t.Name.Local == "relIds"])))
				}
			}
		},
		end: func(name string, b *strings.Builder) {
			switch name {
			case "pPr":
				if len(open) == 0 || d.count == nil {
					return
				}
				p := open[len(open)-1]
				if l := d.count.label(p.style, p.num, p.level); l != "" {
					b.WriteString(l + " ")
				}
			case "p":
				if len(open) > 0 {
					open = open[:len(open)-1]
				}
			}
		}})
}

// docxNotes reads the footnotes or endnotes that the text names.
func docxNotes(d *docxWalk, kind string, part []byte, into map[string]string) {
	want := map[string]bool{}
	for _, id := range d.notes {
		want[id] = true
	}
	var at string
	from := 0
	_, _ = xmlTextWith(part, xmlTextOpts{isText: isWordText, breaks: map[string]bool{"p": true}, tab: map[string]bool{"tab": true},
		start: func(t xml.StartElement, b *strings.Builder) {
			if t.Name.Local == kind+"note" {
				at, from = kind+xmlAttr(t, "id"), b.Len()
			}
		},
		end: func(name string, b *strings.Builder) {
			if name == kind+"note" && want[at] && from <= b.Len() {
				into[at] = strings.Join(strings.Fields(b.String()[from:]), " ")
			}
		}})
}

// officeGraphics returns what a chart or a piece of SmartArt says, by the id its document or slide has for it.
func officeGraphics(p *partReader, base string, rels ooxmlRels) func(id string) string {
	type graphic struct {
		target string
		chart  bool
	}
	known := map[string]graphic{} // a file can have thousands of both, relations and places that name one
	for _, r := range rels.Rel {
		chart := strings.HasSuffix(r.Type, "/chart")
		if _, twice := known[r.ID]; !twice && r.ID != "" && (chart || strings.HasSuffix(r.Type, "/diagramData")) {
			known[r.ID] = graphic{r.Target, chart}
		}
	}
	read := 0
	return func(id string) string {
		g, ok := known[id]
		if !ok || read >= maxDocxParts {
			return ""
		}
		read++
		part, err := p.read(zipTarget(base, g.target))
		if err != nil {
			return ""
		}
		text := ""
		if g.chart {
			text = chartText(part)
		} else {
			text, _ = xmlText(part, isWordText, map[string]bool{"p": true}, nil)
		}
		if text = strings.TrimSpace(text); text != "" {
			return "\n" + text + "\n"
		}
		return ""
	}
}

const (
	maxChartSeries = 50
	maxChartPoints = 400 // of one series
)

// chartText writes the numbers a chart was drawn from as a table: a row for each category, a column for each series.
// The file keeps them beside the drawing.
func chartText(part []byte) string {
	type series struct {
		name      string
		cats, val map[int]string
	}
	var all []*series
	var cur *series
	var title strings.Builder
	in := map[string]int{}
	idx, format := 0, ""
	var v strings.Builder
	dec := newXMLWalker(strings.NewReader(string(part)))
	dec.Strict = false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			in[t.Name.Local]++
			switch t.Name.Local {
			case "ser":
				cur = &series{cats: map[int]string{}, val: map[int]string{}}
				if len(all) < maxChartSeries {
					all = append(all, cur)
				}
			case "pt":
				idx, _ = strconv.Atoi(xmlAttr(t, "idx"))
			case "v", "formatCode":
				v.Reset()
			case "numCache":
				format = ""
			}
		case xml.EndElement:
			in[t.Name.Local]--
			switch t.Name.Local {
			case "p":
				if in["title"] > 0 && title.Len() > 0 {
					title.WriteByte(' ')
				}
			case "formatCode":
				format = v.String()
			case "v":
				s := cellClean.Replace(strings.TrimSpace(v.String()))
				if cur == nil || idx < 0 || idx >= maxChartPoints || s == "" {
					break
				}
				if in["numCache"] > 0 {
					if dateFormat(format) != 0 {
						s = xlsxDates{kind: []byte{dateFormat(format)}}.at(0, s)
					} else {
						s = savedNumber(s)
					}
				}
				switch {
				case in["tx"] > 0:
					cur.name = s
				case in["cat"] > 0 || in["xVal"] > 0:
					cur.cats[idx] = s
				case in["val"] > 0 || in["yVal"] > 0:
					cur.val[idx] = s
				}
			}
		case xml.CharData:
			switch {
			case in["v"] > 0 || in["formatCode"] > 0:
				if v.Len() < maxCellText*4 {
					v.Write(t)
				}
			case in["title"] > 0 && in["t"] > 0 && title.Len() < maxCellText*4:
				title.Write(t)
			}
		}
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace("[chart] "+strings.TrimSpace(title.String())) + "\n")
	head, points := false, 0
	for _, s := range all {
		head = head || s.name != ""
		for i := range s.val {
			points = max(points, i+1)
		}
	}
	if points == 0 {
		return strings.TrimSuffix(strings.TrimSpace(b.String()), "[chart]")
	}
	if head {
		for _, s := range all {
			b.WriteString("\t" + s.name)
		}
		b.WriteByte('\n')
	}
	for i := range points {
		line := ""
		for _, s := range all { // the categories are the same in each series, and may be given with the first only
			if line = s.cats[i]; line != "" {
				break
			}
		}
		for _, s := range all {
			line += "\t" + s.val[i]
		}
		if line = strings.TrimRight(line, "\t"); line != "" {
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

// odfObjects returns what an object in an OpenDocument text or presentation says, by the address its frame has for it: the
// numbers of a chart as in chartText, or the cells of a table from a spreadsheet. The frame itself holds only a picture.
func odfObjects(zr *zip.Reader) func(href string) string {
	p := &partReader{zr: zr, budget: maxPartsUnpacked}
	read := 0
	return func(href string) string {
		if href = strings.Trim(strings.TrimPrefix(href, "./"), "/"); href == "" || read >= maxDocxParts {
			return ""
		}
		read++
		part, err := p.read(href + "/content.xml")
		if err != nil {
			return ""
		}
		if text := odfObjectText(part); text != "" {
			return "\n" + text + "\n"
		}
		return ""
	}
}

func odfObjectText(part []byte) string {
	var titles, lines, row []string
	var text strings.Builder
	chart, inTitle, inCell, inText, repeat, size := false, 0, 0, 0, 1, 0
	dec := newXMLWalker(strings.NewReader(string(part)))
	dec.Strict = false
	for len(lines) <= maxChartPoints && size < maxDocText {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "chart":
				chart = true
			case "title", "subtitle":
				inTitle++
				text.Reset()
			case "table-row":
				row = nil
			case "table-cell", "covered-table-cell":
				inCell++
				text.Reset()
				n, _ := strconv.Atoi(xmlAttr(t, "number-columns-repeated"))
				repeat = max(n, 1)
			case "p":
				inText++
				if text.Len() > 0 {
					text.WriteByte(' ')
				}
			case "annotation":
				_ = dec.Skip() // an error comes back from the next Token
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "title", "subtitle":
				inTitle--
				if s := strings.TrimSpace(cellClean.Replace(text.String())); s != "" && chart {
					titles = append(titles, s)
					size += len(s)
				}
				text.Reset()
			case "table-row":
				if line := strings.TrimRight(strings.Join(row, "\t"), "\t"); line != "" {
					lines = append(lines, line)
					size += len(line)
				}
			case "table-cell", "covered-table-cell":
				inCell--
				s := strings.TrimSpace(cellClean.Replace(text.String()))
				for i := 0; i < repeat && len(row) <= maxChartSeries; i++ {
					row = append(row, s)
				}
			case "p":
				inText--
			}
		case xml.CharData:
			if inText > 0 && (inTitle > 0 || inCell > 0) { // one cell can be the whole part, and be repeated in its row
				text.Write(t[:min(len(t), max(0, maxCellText*4-text.Len()))])
			}
		}
	}
	if head := strings.TrimSpace("[chart] " + strings.Join(titles, " ")); chart && (len(lines) > 0 || len(titles) > 0) {
		lines = append([]string{head}, lines...)
	}
	return strings.Join(lines, "\n")
}

// odfNotes writes the footnotes that xmlText took out of an OpenDocument text.
func odfNotes(notes []string) string {
	if len(notes) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n[footnotes]\n")
	for i, n := range notes {
		fmt.Fprintf(&b, "[^%d] %s\n", i+1, n)
	}
	return b.String()
}

func isODFText(n xml.Name) bool { return n.Local == "p" || n.Local == "h" || n.Local == "span" }

func odtText(data []byte) (string, error) {
	zr, err := openZip(data, "OpenDocument (.odt)")
	if err != nil {
		return "", err
	}
	part, err := zipPart(zr, "content.xml")
	if err != nil {
		return "", errors.New("not an OpenDocument text (content.xml is missing)")
	}
	object := odfObjects(zr)
	opts := func(notes *[]string) xmlTextOpts {
		return xmlTextOpts{start: func(t xml.StartElement, b *strings.Builder) {
			if t.Name.Local == "object" {
				b.WriteString(object(xmlAttr(t, "href")))
			}
		}, isText: isODFText, breaks: map[string]bool{"p": true, "h": true}, tab: map[string]bool{"tab": true}, notes: notes}
	}
	var notes []string
	text, err := xmlTextWith(part, opts(&notes))
	if err != nil {
		return "", err
	}
	text, stopped := strings.CutSuffix(text, docStopped)
	text += odfNotes(notes) + odfHeaders(zr, opts(nil))
	if stopped {
		text += docStopped
	}
	return text, nil
}

// odfHeaders reads the headers and footers of a text document, which are part of its page styles.
func odfHeaders(zr *zip.Reader, o xmlTextOpts) string {
	part, err := zipPart(zr, "styles.xml")
	if err != nil {
		return ""
	}
	at, from := "", 0
	found := map[string][]string{}
	seen := map[string]bool{"": true}
	kind := func(name string) string {
		for _, k := range []string{"header", "footer"} {
			if name == k || name == k+"-left" || name == k+"-first" {
				return k
			}
		}
		return ""
	}
	o.start = func(t xml.StartElement, b *strings.Builder) {
		if k := kind(t.Name.Local); k != "" && at == "" {
			at, from = k, b.Len()
		}
	}
	o.end = func(name string, b *strings.Builder) {
		if k := kind(name); k == "" || k != at || from > b.Len() {
			return
		}
		text := strings.TrimSpace(b.String()[from:])
		if key := strings.Join(strings.Fields(text), " "); !seen[key] {
			seen[key] = true
			found[at] = append(found[at], text)
		}
		at = ""
	}
	_, _ = xmlTextWith(part, o)
	var b strings.Builder
	for _, k := range []string{"header", "footer"} {
		if len(found[k]) > 0 {
			b.WriteString("\n[" + k + "]\n" + strings.Join(found[k], "\n") + "\n")
		}
	}
	return b.String()
}
