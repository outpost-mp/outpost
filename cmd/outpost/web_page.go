package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Reading a web page so that a model gets the facts right (graded by web_grade_test.go): table cells stay apart, a crossed-out
// price is not taken for the current one, the page's date comes along, a page that is only a robot check or a sign-in says so,
// and of a long page the model is given the parts that match the question, not just the start.

const (
	webPageAtOnce  = 4        // pages turned into text at the same time; a heavy one takes 100 MB for a moment
	webDocMaxBytes = 15 << 20 // of a PDF or office file
	webPageMaxText = 400_000  // characters kept of one page; read_page gives them a part at a time
	webWallText    = 1500     // a robot check, a sign-in or a "not found" page holds less text than this
)

// webPage is what was read from one address.
type webPage struct {
	Title    string
	Text     string
	Date     time.Time // when it was written or, if the page says so, last changed
	Changed  bool      // Date is the last change
	Walled   bool      // only the start is there: the rest is for subscribers
	Overlong bool      // the page went on after what was read of it
	Partial  bool      // and read_page may read more of it than was read here
}

// fetchWebPage downloads one address and returns its readable text and what the page says about itself.
func fetchWebPage(ctx context.Context, raw string, allowPrivate bool) (webPage, error) {
	return fetchWebPageMax(ctx, raw, allowPrivate, webPageMaxBytes, webDocMaxBytes)
}

var webPageSlots = make(chan struct{}, webPageAtOnce)

// takeSlot waits for a place in slots, but not longer than ctx.
func takeSlot(ctx context.Context, slots chan struct{}) error {
	select {
	case slots <- struct{}{}:
		if ctx.Err() == nil {
			return nil
		}
		<-slots
	case <-ctx.Done():
	}
	return ctx.Err()
}

// webPageMaxBytes is how much of a page is read: a long one is mostly scripts and markup. Variable for tests.
var webPageMaxBytes int64 = 4 << 20

// fetchWebPageMax is fetchWebPage with its own limits for a page and for a PDF or office file.
func fetchWebPageMax(ctx context.Context, raw string, allowPrivate bool, pageMax, docMax int64) (webPage, error) {
	var p webPage
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return p, errors.New("not a web link: it must start with http:// or https://")
	}
	ctx, cancel := context.WithTimeout(ctx, webTimeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	req.Header.Set("User-Agent", "Outpost/"+Version+" (+planner web lookup)")
	req.Header.Set("Accept", "text/html,text/plain,text/markdown,application/json;q=0.8,application/pdf;q=0.8,*/*;q=0.1")
	resp, err := webClient(allowPrivate).Do(req)
	if err != nil {
		if errors.Is(err, errBlockedAddr) || strings.Contains(err.Error(), errBlockedAddr.Error()) {
			return p, errBlockedAddr
		}
		return p, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return p, fmt.Errorf("%s", httpSays(resp.StatusCode))
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if name := webDocName(ct, resp.Request.URL); name != "" {
		return readWebDoc(ctx, resp.Body, name, docMax)
	}
	if ct != "" && !strings.HasPrefix(ct, "text/") && !strings.Contains(ct, "json") && !strings.Contains(ct, "xml") {
		return p, fmt.Errorf("not a text page (%s)", ct)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, pageMax+1))
	if err != nil {
		return p, err
	}
	if int64(len(body)) > pageMax {
		body = body[:pageMax]
		p.Overlong, p.Partial = true, pageMax < webPageMaxBytes
	}
	if isZip(body) { // "xml" is in the types of many zipped formats
		return p, fmt.Errorf("not a text page (%s)", firstNonEmpty(ct, "a zip file"))
	}
	if err := takeSlot(ctx, webPageSlots); err != nil {
		return p, err
	}
	defer func() { <-webPageSlots }()
	text := pageText(body, ct)
	if strings.Contains(ct, "html") || (ct == "" && strings.Contains(text[:min(len(text), 512)], "<html")) {
		src := text
		p.Title = htmlTitle(src)
		p.Date, p.Changed = htmlDate(src)
		text = strings.TrimSpace(htmlToText(src))
		if err := webWall(src, p.Title, text); err != nil {
			return webPage{}, err
		}
		p.Walled = len(text) < 6000 && rePaywall.MatchString(text)
	}
	p.setText(text)
	return p, nil
}

func (p *webPage) setText(s string) {
	p.Text = strings.TrimSpace(s)
	if len(p.Text) > webPageMaxText {
		p.Text, p.Overlong = clipBytes(p.Text, webPageMaxText), true
	}
}

// webDocName is the file name for a PDF or office file behind an address, "" for anything read as a page.
func webDocName(ct string, u *url.URL) string {
	kind, _, _ := mime.ParseMediaType(ct)
	name := path.Base(u.Path)
	switch {
	case kind == "application/pdf":
		return "page.pdf"
	case strings.HasPrefix(kind, "text/"):
		return "" // a page about report.pdf
	}
	switch k := docKind(name); k {
	case "pdf", "docx", "xlsx", "xlsb", "pptx", "odt", "ods", "odp", "doc", "xls", "ppt":
		return "page." + k
	}
	if k := officeTypes[kind]; k != "" { // an address without a file name: /download?id=7
		return "page." + k
	}
	return ""
}

// officeTypes are the content types of the office files that have a reader, by kind (docKindExts).
var officeTypes = map[string]string{
	"application/msword":            "doc",
	"application/vnd.ms-excel":      "xls",
	"application/vnd.ms-powerpoint": "ppt",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   "docx",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.template":   "docx",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         "xlsx",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.template":      "xlsx",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": "pptx",
	"application/vnd.openxmlformats-officedocument.presentationml.slideshow":    "pptx",
	"application/vnd.openxmlformats-officedocument.presentationml.template":     "pptx",
	"application/vnd.ms-word.document.macroenabled.12":                          "docx",
	"application/vnd.ms-excel.sheet.macroenabled.12":                            "xlsx",
	"application/vnd.ms-excel.sheet.binary.macroenabled.12":                     "xlsb",
	"application/vnd.ms-powerpoint.presentation.macroenabled.12":                "pptx",
	"application/vnd.oasis.opendocument.text":                                   "odt",
	"application/vnd.oasis.opendocument.spreadsheet":                            "ods",
	"application/vnd.oasis.opendocument.presentation":                           "odp",
}

func isZip(data []byte) bool { return bytes.HasPrefix(data, []byte("PK\x03\x04")) }

// officeName corrects a name that says Office 97-2003 when the file is of the newer, zipped kind: many servers give both
// the older content type.
func officeName(name string, data []byte) string {
	switch path.Ext(name) {
	case ".doc", ".xls", ".ppt":
		if isZip(data) {
			return name + "x"
		}
	}
	return name
}

func readWebDoc(ctx context.Context, r io.Reader, name string, most int64) (webPage, error) {
	var p webPage
	data, err := io.ReadAll(io.LimitReader(r, most+1))
	if err != nil {
		return p, err
	}
	if int64(len(data)) > most {
		return p, fmt.Errorf("the file is larger than %d MB", most>>20)
	}
	if err := takeSlot(ctx, docSlots); err != nil { // shared with uploads; nobody waits for a page after Stop
		return p, err
	}
	defer func() { <-docSlots }()
	text, info, err := extractDocumentMax(officeName(name, data), data, maxDocBytes, maxDocText)
	if err != nil {
		return p, err
	}
	if len(strings.Fields(docMarks.ReplaceAllString(text, ""))) == 0 {
		return p, errors.New(firstNonEmpty(info.Warning, "the file holds no text"))
	}
	p.setText(text)
	return p, nil
}

// ---- pages that are not the page ----

var (
	reRobotWall = regexp.MustCompile(`(?i)verify(ing)? (that )?you are (a )?human|checking (if the site connection is secure|your browser before)|needs to review the security of your connection|(enable|turn on) javascript and cookies to continue|(complete|solve) the captcha|unusual traffic from your|you have been blocked|(prove|confirm) (that )?you are not a robot|(prove|confirm) (that )?you'?re not a robot|ddos protection by|^client challenge$|a required part of this site couldn.t load`)
	reGoneTitle = regexp.MustCompile(`(?i)^\W*(error\s*)?404\s*($|[|:·•–—-]|error|not|page|file)|\b(page|document|article) (was |could |can )?(not|cannot|can't) (be )?found\b|^\W*not found\W*$`)
	reGoneText  = regexp.MustCompile(`(?i)\b(page|document|article)( that)?( you)?( are| were|'re)?( looking for| requested)? ?(could not|cannot|can't|was not) be found|\b(page|document|article)( that)?( you)?( are| were|'re)?( looking for| requested)? ?(no longer exists|does not exist|doesn't exist|was not found)`)
	rePassword  = regexp.MustCompile(`(?i)<input[^>]*type=["']?password`)
	reSignIn    = regexp.MustCompile(`(?i)\b(log ?in|sign ?in)\b[^.\n]{0,40}\b(to (continue|view|read|see|access)|required)|must (log|sign) in|please (log|sign) in`)
	reNeedsJS   = regexp.MustCompile(`(?i)<script`)
	rePaywall   = regexp.MustCompile(`(?i)subscribe (now )?to (continue|keep|read|unlock)|(article|story|content) is (only )?(for|available to|reserved for) (our )?(paying )?(subscribers|members)|for subscribers only|already a (subscriber|member)\?|(sign up|register|log in) to (continue|keep) reading|to continue reading,? (subscribe|log in|sign|register)`)
)

// webWall says what is in the way when an address answers with a page, but not with the one that was asked for. Only short
// pages count, so that an article about robot checks is still an article.
func webWall(src, title, text string) error {
	switch {
	case len(text) > webWallText:
	case reRobotWall.MatchString(text) || reRobotWall.MatchString(title):
		return errors.New("the site only shows a check for robots")
	case reGoneTitle.MatchString(title) || reGoneText.MatchString(text):
		return errors.New("the site says that there is no such page")
	case len(text) < 600 && rePassword.MatchString(src) && (reSignIn.MatchString(text) || reSignIn.MatchString(title)):
		return errors.New("the site wants a sign-in first")
	case len(strings.Fields(text)) < 5 && utf8.RuneCountInString(text) < 40 && reNeedsJS.MatchString(src):
		return errors.New("the page shows nothing without JavaScript, which is not run here")
	}
	return nil
}

// ---- what the page says about itself ----

var (
	reMeta     = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
	reMetaName = regexp.MustCompile(`(?is)\b(?:property|name|itemprop)\s*=\s*["']?([\w:.\-]+)`)
	reMetaText = regexp.MustCompile(`(?is)\bcontent\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	reLDDate   = regexp.MustCompile(`"(datePublished|dateModified)"\s*:\s*"([^"]{8,40})"`)
)

func htmlTitle(src string) string {
	m := reTitle.FindStringSubmatch(src)
	if m == nil {
		return ""
	}
	return clipRunes(oneLine(html.UnescapeString(reTag.ReplaceAllString(m[1], " "))), 150)
}

// htmlDate is the date in a page's head: the last change if it names one, else when it was published. Dates in the text are
// left to the model; this one it could not see.
func htmlDate(src string) (at time.Time, changed bool) {
	var published, modified time.Time
	take := func(name, value string) {
		d := pageDay(value)
		if d.IsZero() {
			return
		}
		switch strings.ToLower(name) {
		case "article:published_time", "datepublished", "date", "dc.date", "dcterms.created", "pubdate", "publishdate":
			if published.IsZero() {
				published = d
			}
		case "article:modified_time", "og:updated_time", "datemodified", "last-modified", "dcterms.modified":
			if modified.IsZero() {
				modified = d
			}
		}
	}
	for _, tag := range reMeta.FindAllString(src, 200) {
		n, v := reMetaName.FindStringSubmatch(tag), reMetaText.FindStringSubmatch(tag)
		if n != nil && v != nil {
			take(n[1], v[1]+v[2])
		}
	}
	for _, m := range reLDDate.FindAllStringSubmatch(src, 4) {
		take(m[1], m[2])
	}
	if modified.After(published) {
		return modified, true
	}
	return published, false
}

// pageDay reads the day of a date as pages write it for machines; anything odd, or in the future, is no date.
func pageDay(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, f := range []string{"2006-01-02", "2006/01/02", "20060102", time.RFC1123, time.RFC1123Z} {
		v := s
		if len(f) <= 10 && len(v) > len(f) {
			v = v[:len(f)]
		}
		if d, err := time.Parse(f, v); err == nil && d.Year() > 1990 && d.Before(chatNow().Add(48*time.Hour)) {
			return d
		}
	}
	return time.Time{}
}

// head is the line above the page's text: its title and date, as the page gives them.
func (p webPage) head() string {
	var parts []string
	if p.Title != "" {
		parts = append(parts, "Title: "+p.Title)
	}
	if !p.Date.IsZero() {
		word := "Published: "
		if p.Changed {
			word = "Last changed: "
		}
		parts = append(parts, word+p.Date.Format("2 January 2006"))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n") + "\n"
}

const paywallNote = "\n[The rest of this article is for subscribers and could not be read. Do not guess what it says.]"

// ---- of a long page, the parts that match ----

const partSize = 700 // characters of one part of a long page, about a paragraph or a few table rows

type pagePart struct {
	from, to int
	score    float64
}

// pageParts cuts text into parts at line ends, a heading staying with what follows it as far as that can be told.
func pageParts(text string, size int) []pagePart {
	var out []pagePart
	from := 0
	for from < len(text) {
		to := len(text)
		if to-from > size {
			to = from + size
			// An empty line in the second half is best, then any line, then a space.
			half := text[from+size/2 : to]
			if i := strings.LastIndex(half, "\n\n"); i >= 0 {
				to = from + size/2 + i + 2
			} else if i := strings.LastIndexByte(half, '\n'); i >= 0 {
				to = from + size/2 + i + 1
			} else if i := strings.LastIndexByte(half, ' '); i >= 0 {
				to = from + size/2 + i + 1
			} else {
				to = max(cutRune(text, to), from+1)
			}
		}
		out = append(out, pagePart{from: from, to: to})
		from = to
	}
	return out
}

// matchingParts picks the parts of text, of about size characters, that share the rarest words with ask, at most room characters, in the order of the
// page. nil when nothing matches well enough to be worth more than the start of the page.
func matchingParts(text, ask string, size, room int) []pagePart {
	want := map[string]bool{}
	splitWords(ask, func(w textWord) {
		if len(w.text) > 1 && !tellsNothing(w.text) && !askWords[w.text] {
			want[wordStem(w.text)] = true
		}
	})
	if len(want) == 0 {
		return nil
	}
	parts := pageParts(text, size)
	has, df := make([]map[string]int, len(parts)), map[string]int{}
	for i, p := range parts {
		has[i] = map[string]int{}
		splitWords(text[p.from:p.to], func(w textWord) {
			if s := wordStem(w.text); want[s] {
				if has[i][s]++; has[i][s] == 1 {
					df[s]++
				}
			}
		})
	}
	for i := range parts {
		for w, n := range has[i] {
			parts[i].score += math.Log(1+float64(len(parts))/float64(df[w])) * (1 + 0.2*float64(min(n, 4)-1))
		}
	}
	best := slices.Clone(parts)
	slices.SortStableFunc(best, func(a, b pagePart) int { return cmp.Compare(b.score, a.score) })
	var out []pagePart
	for _, p := range best {
		if p.score == 0 || p.score < best[0].score/3 || p.to-p.from > room {
			break
		}
		room -= p.to - p.from
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b pagePart) int { return a.from - b.from })
	// Neighbours become one.
	var joined []pagePart
	for _, p := range out {
		if n := len(joined); n > 0 && joined[n-1].to == p.from {
			joined[n-1].to = p.to
			continue
		}
		joined = append(joined, p)
	}
	return joined
}

// askWords are words of a question that say nothing about where its answer is.
var askWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`the and for are was were what when where which who whom whose why how many much does did do is it its in on of to a an at by from with
		this that these those there their has have had can could will would should i me my we our you your about tell please find give show say says latest current`) {
		m[w] = true
	}
	return m
}()

// wordStem lets "toilets" find "toilet": the plural s of words in Latin letters goes.
func wordStem(w string) string {
	if len(w) > 3 && w[len(w)-1] == 's' && w[len(w)-2] != 's' && w[len(w)-2] < 0x80 && unicode.IsLetter(rune(w[len(w)-2])) {
		return w[:len(w)-1]
	}
	return w
}

// forModel is what read_page answers: the title and date, then the page. Of a page that does not fit, the parts that match
// ask come first and the start of the page after them, each with its place, so that start= can read on from any of them.
func (p webPage) forModel(ask string, start, room int) string {
	tail := ""
	if p.Walled {
		tail = paywallNote
	}
	if p.Overlong {
		tail += "\n[The page goes on after character " + commaInt(len(p.Text)) + ", which is as far as it was read.]"
	}
	// The date again, next to the page: far from the system message a model took a date that had passed for the next one.
	head := p.head() + "(Read on " + chatNow().Format("Monday, 2 January 2006") + ". A date before that has passed.)\n\n"
	room = max(room-len(head)-len(tail), chatToolKeepMin)
	if start > 0 || len(p.Text) <= room {
		return head + clipPage(p.Text, start, room) + tail
	}
	parts := matchingParts(p.Text, ask, partSize, room*6/10)
	var b strings.Builder
	for _, m := range parts {
		if m.from >= room*3/10 { // the start is shown anyway
			fmt.Fprintf(&b, "[From character %d:]\n%s\n\n", m.from, strings.TrimSpace(p.Text[m.from:m.to]))
		}
	}
	if b.Len() == 0 {
		return head + clipPage(p.Text, 0, room) + tail
	}
	return head + "[This page is long. The parts that match the question:]\n" + b.String() + "[The start of the page:]\n" +
		clipPage(p.Text, 0, max(room-b.Len()-120, chatToolKeepMin)) + tail
}

// ---- HTML to text ----

// dropTags are the elements whose content is not the page's text, one pattern each: with one pattern for all, a menu with a
// drawing in it ended at the end of the drawing.
var dropTags = func() (out []*regexp.Regexp) {
	for _, t := range strings.Fields("script style noscript template svg head title nav footer") {
		out = append(out, regexp.MustCompile(`(?is)<`+t+`\b[^>]*>.*?</`+t+`\s*>`))
	}
	return out
}()

var (
	reComment  = regexp.MustCompile(`(?s)<!--.*?-->`)
	reCell     = regexp.MustCompile(`(?is)<(t[dh])\b[^>]*>(.*?)</t[dh]\s*>\s*`)
	reCellTag  = regexp.MustCompile(`(?i)<t[dhr]\b|<table\b`)
	reCutOff   = regexp.MustCompile(`(?is)<(script|style)\b[^>]*>.*$|</?[a-z][^<>]*$`)
	reQuotedGT = regexp.MustCompile(`=\s*(?:"[^"<]*>[^"<]*"|'[^'<]*>[^'<]*')`)
	reStruck   = regexp.MustCompile(`(?is)<(?:del|strike|s)(?:\s[^>]*)?>(.*?)</(?:del|strike|s)\s*>`)
	rePower    = regexp.MustCompile(`(?is)(\b(?:\d{1,2}|[cdkm]?m|ft|in|yd|mi|s|[a-z]))<sup\b[^>]*>\s*([-+\x{2212}]?\d{1,3})\s*</sup>`)
	reFootnote = regexp.MustCompile(`(?is)([\p{L}\p{N}])<sup\b[^>]*>\s*(\d{1,3})\s*</sup>`)
	reTermEnd  = regexp.MustCompile(`(?i)</dt\s*>\s*(<dd\b[^>]*>)?`)
	reApart    = regexp.MustCompile(`(?i)</?(td|th|button|option|label|select|figcaption|caption|summary|legend|input|img)\b[^>]*>`)
	reLonePipe = regexp.MustCompile(`(?m)^[ |]+$|[ |]+$`)
)

// htmlToText strips markup from a page, keeping line breaks between blocks and table cells apart.
func htmlToText(s string) string {
	s = reComment.ReplaceAllString(s, "")
	// A tag does not end inside a quoted value: data-action="click->menu#open".
	s = reQuotedGT.ReplaceAllStringFunc(s, func(m string) string { return strings.ReplaceAll(m, ">", " ") })
	for _, re := range dropTags {
		s = re.ReplaceAllString(s, " ")
	}
	s = reCutOff.ReplaceAllString(s, "")          // a big page was read up to somewhere in a script
	s = rePower.ReplaceAllString(s, "$1^$2")      // 10<sup>6</sup> is not 106
	s = reFootnote.ReplaceAllString(s, "$1 [$2]") // and 5,000<sup>3</sup> is not 50003
	s = reStruck.ReplaceAllStringFunc(s, func(m string) string {
		in := strings.TrimSpace(reStruck.FindStringSubmatch(m)[1])
		if strings.TrimSpace(reTag.ReplaceAllString(in, "")) == "" {
			return " "
		}
		return " [crossed out: " + in + "] "
	})
	s = reCell.ReplaceAllStringFunc(s, func(m string) string {
		in := reCell.FindStringSubmatch(m)[2]
		if len(in) < 2000 && !reCellTag.MatchString(in) { // a cell of data, not one that holds half a page
			in = oneLine(reBreak.ReplaceAllString(in, " "))
		}
		return in + " | "
	})
	s = reTermEnd.ReplaceAllString(s, ": ")
	s = reBreak.ReplaceAllString(s, "\n")
	s = reApart.ReplaceAllString(s, " ")
	s = reTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = reSpace.ReplaceAllString(s, " ")
	s = reLonePipe.ReplaceAllString(s, "")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return reLines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
}

// ---- the addresses in an answer ----

// looseKey is pageKey without what people and models leave out or add: http or https, "www.", Markdown's stars.
func looseKey(raw string) string {
	k := pageKey(strings.TrimRight(raw, "*_"))
	_, k, _ = strings.Cut(k, "://")
	return strings.TrimPrefix(k, "www.")
}

// invented lists the addresses in an answer that were in nothing it read: not in the search results, the pages, or the
// person's own messages. The front page of a site that was among them is not counted.
func (s *webStats) invented(answer string) []string {
	if s == nil || s.searches+s.pages == 0 {
		return nil
	}
	known := map[string]bool{}
	add := func(k string) {
		host, _, _ := strings.Cut(k, "/")
		known[k], known[host] = true, true
	}
	for k := range s.linkedURLs {
		add(k)
	}
	for _, m := range []map[string]bool{s.userURLs, s.foundURLs} {
		for k := range m {
			add(looseKey(k))
		}
	}
	var out []string
	for _, m := range pageURLRe.FindAllString(answer, -1) {
		if k := looseKey(m); k != "" && !known[k] && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

var (
	reAnswerNumber = regexp.MustCompile(`\d+(?:[.,:]\d+)*`)
	reAnswerName   = regexp.MustCompile(`\p{Lu}[\p{L}\p{N}'’-]{2,}`)
)

// answerFacts are the figures and names an answer states that were not in the question: what a source must hold.
func answerFacts(answer, ask string) []string {
	asked := " " + foldText(ask) + " "
	var out []string
	add := func(w string) {
		if w = foldText(w); !strings.Contains(asked, w) && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	for _, at := range reAnswerNumber.FindAllStringIndex(answer, -1) {
		before, _ := utf8.DecodeLastRuneInString(answer[:at[0]])
		if at[1]-at[0] > 1 && !unicode.IsLetter(before) { // a lone digit is on every page, and the 12 of T12 is a name
			add(answer[at[0]:at[1]])
		}
	}
	for _, at := range reAnswerName.FindAllStringIndex(answer, -1) {
		// Not the first word of a sentence or a line, which is written large whatever it is.
		before := strings.TrimRight(answer[:at[0]], " *_\"'“(")
		if before != "" && !strings.ContainsAny(before[len(before)-1:], ".!?:\n|-#>") && !strings.HasSuffix(answer[:at[0]], "\n") {
			add(answer[at[0]:at[1]])
		}
	}
	return out
}

// holdsWord says whether text (folded) has w as a word or number of its own: 21 is not in 218 or 21.5.
func holdsWord(text, w string) bool {
	for at := 0; ; {
		i := strings.Index(text[at:], w)
		if i < 0 {
			return false
		}
		i += at
		end := i + len(w)
		before, _ := utf8.DecodeLastRuneInString(text[:i])
		after, n := utf8.DecodeRuneInString(text[end:])
		next, _ := utf8.DecodeRuneInString(text[end+n:])
		inNumber := (after == '.' || after == ',' || after == ':') && unicode.IsDigit(next) && w[len(w)-1] <= '9'
		if !isWordRune(before) && !isWordRune(after) && !inNumber {
			return true
		}
		at = end
	}
}

// sources are the pages read that hold the figures and names of an answer: the fewest that hold most of them, at most three.
// nil when they hold too few to say that the answer came from there.
func (s *webStats) sources(answer string) []string {
	facts := answerFacts(answer, s.ask)
	if len(facts) == 0 {
		return nil
	}
	type page struct {
		url    string
		holds  map[string]bool
		onTask int // words of the question on the page: of two that hold the same, the one that is about it
	}
	var pages []page
	for _, u := range s.openedList {
		p, ok := s.read[pageKey(u)]
		if !ok {
			continue
		}
		text := foldText(p.Title + "\n" + p.Text)
		one := page{url: u, holds: map[string]bool{}}
		for _, f := range facts {
			if holdsWord(text, f) {
				one.holds[f] = true
			}
		}
		splitWords(s.ask, func(w textWord) {
			if len(w.text) > 2 && !askWords[w.text] && strings.Contains(text, wordStem(w.text)) {
				one.onTask++
			}
		})
		pages = append(pages, one)
	}
	covered := map[string]bool{}
	var out []string
	for len(out) < 3 {
		best, gain := -1, 0
		for i, p := range pages {
			n := 0
			for f := range p.holds {
				if !covered[f] {
					n++
				}
			}
			if n > gain || n == gain && n > 0 && p.onTask > pages[best].onTask {
				best, gain = i, n
			}
		}
		if best < 0 {
			break
		}
		for f := range pages[best].holds {
			covered[f] = true
		}
		out = append(out, pages[best].url)
	}
	if len(covered)*10 < len(facts)*6 {
		return nil
	}
	if len(covered) == 1 { // one figure alone may stand on any page: it must stand near the words of the question
		for f := range covered {
			if !s.nearQuestion(out[0], f) {
				return nil
			}
		}
	}
	return out
}

// nearQuestion says whether some part of a page that was read holds fact and at least two words of the question, or its only one.
func (s *webStats) nearQuestion(address, fact string) bool {
	var words []string
	splitWords(s.ask, func(w textWord) {
		if len(w.text) > 2 && !askWords[w.text] && !slices.Contains(words, wordStem(w.text)) {
			words = append(words, wordStem(w.text))
		}
	})
	p := s.read[pageKey(address)]
	text := foldText(p.Text)
	title := foldText(p.Title)
	for _, part := range pageParts(text, partSize) {
		in := text[part.from:part.to]
		if !holdsWord(in, fact) {
			continue
		}
		n := 0
		for _, w := range words {
			if strings.Contains(in, w) || strings.Contains(title, w) {
				n++
			}
		}
		if n >= min(2, len(words)) {
			return true
		}
	}
	return false
}

// withSource adds the pages that hold an answer's facts to an answer that names no page. Small models leave the address out
// of about half their answers, however they are asked.
func (s *webStats) withSource(answer string) string {
	if s == nil || len(s.openedList) == 0 || pageURLRe.MatchString(answer) {
		return answer
	}
	from := s.sources(answer)
	switch len(from) {
	case 0:
		return answer
	case 1:
		return strings.TrimRight(answer, " \n") + "\n\nSource: " + from[0]
	}
	return strings.TrimRight(answer, " \n") + "\n\nSources:\n- " + strings.Join(from, "\n- ")
}

// checkAddresses looks at the addresses and figures in the finished answer, for the note under it.
func (s *webStats) checkAddresses(answer string) {
	s.cited, s.madeUp, s.strange = pageURLRe.MatchString(answer), nil, nil
	if !s.otherTools {
		s.madeUp = s.invented(answer)
	}
	if !s.otherText && !s.otherTools {
		s.strange = s.strangeFigures(answer)
	}
}

// strangeFigures are the figures in an answer from the web that are in none of the pages and search results it had, nor in the
// question. The model worked them out, knew them, or made them up: a small one gave "founded in 2016" for a club whose page
// names no year. nil when some page is no longer at hand to look in.
func (s *webStats) strangeFigures(answer string) []string {
	if len(s.openedList) == 0 || len(s.read) < len(s.openedList) {
		return nil
	}
	var all strings.Builder
	all.WriteString(chatNow().Format("Monday, 2 January 2006") + "\n" + s.ask + "\n" + s.given + "\n" + s.shown + "\n")
	for _, p := range s.read {
		all.WriteString(p.head() + p.Text + "\n")
	}
	plain := func(t string) string { return strings.NewReplacer(",", "", "\u00a0", " ", "\u202f", " ").Replace(t) }
	text := plain(foldText(all.String()))
	var out []string
	var known []float64 // the answer's figures that are on a page
	for _, f := range reAnswerNumber.FindAllString(answer, -1) {
		if n, err := strconv.ParseFloat(plain(f), 64); err == nil && holdsWord(text, plain(f)) {
			known = append(known, n)
		}
	}
	for _, f := range answerFacts(pageURLRe.ReplaceAllString(answer, " "), "") {
		if f[0] < '0' || f[0] > '9' || holdsWord(text, plain(f)) || slices.Contains(out, f) || addsUp(plain(f), known) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// addsUp says whether figure is the sum or the difference of two that the answer names beside it: 23 and 6.2 metres deep, so
// 16.8 metres deeper.
func addsUp(figure string, known []float64) bool {
	n, err := strconv.ParseFloat(figure, 64)
	if err != nil {
		return false
	}
	for i, a := range known {
		for _, b := range known[i+1:] {
			if a != b && (math.Abs(math.Abs(a-b)-n) < 1e-6 || math.Abs(a+b-n) < 1e-6) {
				return true
			}
		}
	}
	return false
}

// ---- a second look at the answer ----

var (
	reAsksNext  = regexp.MustCompile(`(?i)\b(next|upcoming|soonest)\b`)
	reDayMonth  = regexp.MustCompile(`(?i)\b(\d{1,2})(?:st|nd|rd|th)? (?:of )?(january|february|march|april|may|june|july|august|september|october|november|december),? (\d{4})\b`)
	reMonthDay  = regexp.MustCompile(`(?i)\b(january|february|march|april|may|june|july|august|september|october|november|december) (\d{1,2})(?:st|nd|rd|th)?,? (\d{4})\b`)
	reMachineDt = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
)

// passedDate is the first date in the answer to "when is the next …?" if that date has passed.
func (s *webStats) passedDate(answer string) string {
	if !reAsksNext.MatchString(s.ask) {
		return ""
	}
	now := chatNow()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	passed, first := "", len(answer)
	for _, x := range []struct {
		re   *regexp.Regexp
		form string // how the parts, in this order, read as a date
	}{{reDayMonth, "2 January 2006"}, {reMonthDay, "January 2 2006"}, {reMachineDt, "2006 01 02"}} {
		at := x.re.FindStringSubmatchIndex(answer)
		if at == nil || at[0] >= first {
			continue
		}
		m := x.re.FindStringSubmatch(answer)
		if d, err := time.Parse(x.form, strings.Join(m[1:], " ")); err == nil {
			passed, first = "", at[0]
			if d.Before(today) {
				passed = m[0]
			}
		}
	}
	return passed
}

// secondLook is what to ask a model about its answer when that answer cannot be right as it stands, or "".
func (s *webStats) secondLook(answer string) string {
	about := ""
	if d := s.passedDate(answer); d != "" {
		about = "Today is " + chatNow().Format("2 January 2006") + ", so " + d + " has passed. The next one is the first date after today that the pages give."
	} else if odd := s.strangeFigures(answer); len(odd) > 0 && !s.otherText {
		about = "These figures are on none of the pages you were given: " + strings.Join(odd[:min(len(odd), 6)], ", ") + ". Keep one only if you worked it out from figures that are on the pages, and say how. " +
			"Never guess a figure from a pattern or from memory: if the pages do not give what was asked, say that they do not."
	}
	if about == "" {
		return ""
	}
	return "[Outpost: check your answer. " + about + " Then write the whole answer again for the person, with its source, without mentioning this check.]"
}

// lookAgain has the model correct an answer that cannot be right as it stands, once. The first answer stays when the second is
// none, or no better. Asked for a year that no page gave, a small model made one up in most tries.
func (s *webStats) lookAgain(ctx context.Context, infer inferFn, msgs []ChatMessage, out *InferenceOutput, maxOut int) *InferenceOutput {
	if s.otherTools || len(s.openedList) == 0 || emptyAnswer(out) || ctx.Err() != nil {
		return out
	}
	ask := s.secondLook(out.Text)
	if ask == "" {
		return out
	}
	again, err := infer(ctx, InferenceSpec{Messages: append(slices.Clip(msgs), ChatMessage{Role: "assistant", Content: out.Text}, ChatMessage{Role: "user", Content: ask}),
		Params: InferenceParams{MaxTokens: maxOut}})
	if err != nil || len(again.ToolCalls) > 0 || strings.TrimSpace(again.Text) == "" || strings.Contains(again.Text, "<tool_call>") ||
		len(s.strangeFigures(again.Text)) > len(s.strangeFigures(out.Text)) {
		return out
	}
	return again
}

func (s *webStats) strangeNote() string {
	const shown = 4
	if len(s.strange) == 0 {
		return ""
	}
	n := strings.Join(s.strange[:min(len(s.strange), shown)], ", ")
	if more := len(s.strange) - shown; more > 0 {
		n += fmt.Sprintf(" and %d more", more)
	}
	return "Check these figures, which are on none of the pages read (worked out by the model, or wrong): " + n + "."
}

// inventedNote is the line under an answer that names such addresses.
func (s *webStats) inventedNote() string {
	if len(s.madeUp) == 0 {
		return ""
	}
	if len(s.madeUp) == 1 {
		return "Check this address before you use it: " + s.madeUp[0] + ". It was not in the search results or on a page that was read."
	}
	return "Check " + strconv.Itoa(len(s.madeUp)) + " addresses before you use them: " + strings.Join(s.madeUp[:min(len(s.madeUp), 4)], ", ") + ". They were not in the search results or on a page that was read."
}

// ---- what the first results say ----

const (
	resultsRead     = 4               // pages opened for one search
	resultsReadRoom = 700             // characters given of each to a model that can open the page itself
	resultsOnceRoom = 1400            // and to one that cannot
	resultsReadWait = 6 * time.Second // a slow site must not hold up the answer
	resultsDocMax   = 4 << 20         // and of a PDF or office file; a bigger one waits for read_page
	resultsReadMin  = 5000            // characters one tool result may take, below which only the snippets are given
)

// resultsPageMax is how many bytes of a page are read when it is opened unasked. Variable for tests.
var resultsPageMax int64 = 1 << 20

// resultPageFetch opens one search result; tests that are not about it open none.
var resultPageFetch = realResultPageFetch

func realResultPageFetch(ctx context.Context, address string) (webPage, error) {
	return fetchWebPageMax(ctx, address, false, resultsPageMax, resultsDocMax)
}

// readResults opens the first search results and gives what they say about the question, with their dates. The snippets alone
// rarely hold the answer and are often older than the page, and a model that opens one page takes what that one says: side by
// side it can see which is newer and whether they agree. room is for each page.
func (c *Controller) readResults(ctx context.Context, st *webStats, res []searchResult, ask string, room int) string {
	ctx, cancel := context.WithTimeout(ctx, resultsReadWait)
	defer cancel()
	res = res[:min(len(res), resultsRead)]
	type opened struct {
		i   int
		p   webPage
		err error
	}
	pages, errs := make([]webPage, len(res)), make([]error, len(res))
	back := make(chan opened, len(res))
	left := 0
	for i, r := range res {
		if p, ok := st.read[pageKey(r.URL)]; ok {
			pages[i] = p
			continue
		}
		left++
		errs[i] = errors.New("it did not answer in time")
		go func() {
			p, err := resultPageFetch(ctx, r.URL)
			back <- opened{i, p, err}
		}()
	}
	for ; left > 0; left-- {
		select {
		case o := <-back:
			pages[o.i], errs[o.i] = o.p, o.err
		case <-ctx.Done(): // reading a file is not cut short by the context: what is not back by now is left out
			left = 1
		}
	}
	st.taint()
	var b strings.Builder
	for i, r := range res {
		if errs[i] != nil {
			fmt.Fprintf(&b, "\nPage %d: %s\n(could not be opened: %s)\n", i+1, r.URL, clipBytes(errs[i].Error(), 200))
			continue
		}
		st.keep(r.URL, pages[i])
		fmt.Fprintf(&b, "\nPage %d: %s\n%s\n", i+1, r.URL, pages[i].excerpt(ask, room))
	}
	if b.Len() == 0 {
		return ""
	}
	return "\nWhat the first pages say about it (today is " + chatNow().Format("Monday, 2 January 2006") + "; a date before that has passed):\n" + b.String()
}

// rePosing finds lines of a page that read like Outpost's own between two excerpts: a page could pose as the next, more
// trusted result.
var rePosing = regexp.MustCompile(`(?im)^[ \t]*(page \d+: ?http|https?://|title: |published: |last changed: |\(could not be opened|\[the rest of this article)`)

func ownLines(text string) string {
	return rePosing.ReplaceAllStringFunc(text, func(m string) string { return "> " + m })
}

// excerpt is the head and the matching parts of a page, or its start, in at most room characters or a little more.
func (p webPage) excerpt(ask string, room int) string {
	tail := ""
	if p.Walled {
		tail = paywallNote
	}
	if len(p.Text) <= room {
		return p.head() + ownLines(p.Text) + tail
	}
	var parts []string
	found := matchingParts(p.Text, ask, room/3, room)
	left := room
	for _, m := range found {
		left -= m.to - m.from
	}
	for i, m := range found { // what is left of the room goes to the text after each part: the answer often comes a line later
		end := len(p.Text)
		if i+1 < len(found) {
			end = found[i+1].from
		}
		if to := cutRune(p.Text, min(end, m.to+left/(len(found)-i))); to > m.to {
			left -= to - m.to
			m.to = to
		}
		parts = append(parts, strings.TrimSpace(p.Text[m.from:m.to]))
	}
	if len(parts) == 0 {
		parts = []string{clipBytes(p.Text, room)}
	}
	return p.head() + ownLines(strings.Join(parts, "\n[…]\n")) + "\n[…]" + tail
}
