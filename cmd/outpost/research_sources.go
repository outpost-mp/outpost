package main

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The sources of a research report. Outpost numbers them, gives the writing model findings that carry the numbers in place of
// addresses, and writes the list itself: left to the models, lists named pages that were never opened, numbers pointed at the
// wrong page, and the list was the first thing to go when the findings were too long.

type researchSource struct {
	url, title string
	opened     bool // a lane read the page, not only its line in the search results
}

type researchSources struct{ list []researchSource }

// number is the source's place in the list, from 1, or 0 when nothing the lane read held this address.
func (r *researchSources) number(ws *webStats, address string) int {
	k := looseKey(address)
	if ws != nil && (ws.searches+ws.pages == 0 || len(ws.invented(address)) > 0) {
		return 0
	}
	at := slices.IndexFunc(r.list, func(s researchSource) bool { return looseKey(s.url) == k })
	if at < 0 {
		at = len(r.list)
		r.list = append(r.list, researchSource{url: address})
	}
	if ws != nil {
		if t, ok := ws.opened[k]; ok {
			r.list[at].opened, r.list[at].title = true, firstNonEmpty(r.list[at].title, t)
		}
	}
	return at + 1
}

const noSource = "(no source)"

// findings joins what the lanes found, each address replaced by its number, in at most room characters. Every lane keeps its
// share, so that a long one does not push out the last.
func (r *researchSources) findings(lanes []ResearchLane, room int) string {
	r.list = nil
	type part struct{ q, text string }
	var parts []part
	var none []string
	for _, l := range lanes {
		if strings.TrimSpace(l.Findings) == "" {
			none = append(none, "- "+l.Q)
			continue
		}
		// The lane's own [1] is not Outpost's source 1, and as "(1)" right after an address it would read as a part of it.
		text := researchURLRe.ReplaceAllStringFunc(reLaneNumbers.ReplaceAllString(reNumberGlued.ReplaceAllString(l.Findings, "$1 $2"), "($1)"), func(u string) string {
			if n := r.number(l.web, u); n > 0 {
				return fmt.Sprintf("[%d]", n)
			}
			return noSource
		})
		parts = append(parts, part{l.Q, strings.ReplaceAll(reNumberInParens.ReplaceAllString(text, "$1"), "("+noSource+")", noSource)})
	}
	missing := ""
	if len(none) > 0 {
		missing = "Nothing was found for:\n" + clipBytes(strings.Join(none, "\n"), 1000) + "\n"
	}
	room -= len(missing)
	// The shortest first: what one does not use of its share goes to the longer ones.
	order := make([]int, len(parts))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return len(parts[a].text) - len(parts[b].text) })
	for i, at := range order {
		p := &parts[at]
		share := max(room/(len(order)-i)-len(p.q)-8, 200)
		if len(p.text) > share {
			p.text = clipBytes(p.text, share-25) + "\n[cut: too long]"
		}
		room -= len(p.q) + len(p.text) + 8
	}
	var b strings.Builder
	for _, p := range parts {
		fmt.Fprintf(&b, "## %s\n%s\n\n", p.q, p.text)
	}
	return b.String() + missing
}

var (
	reNumberInParens = regexp.MustCompile(`\(((?:\[\d+\][,; ]*)+)\)`)
	reLaneNumbers    = regexp.MustCompile(`\[(\d{1,3}(?:\s*[,;–-]\s*\d{1,3})*)\]`)
	reNumberGlued    = regexp.MustCompile(`(\S)(\[\d)`)
	reSourceNumbers  = regexp.MustCompile(` ?\[(\d{1,3}(?:\s*[,;–-]\s*\d{1,3})*)\](\(|:)?`)
	reNumberRange    = regexp.MustCompile(`(\d+)\s*[–-]\s*(\d+)`)
	reSourcesHead    = regexp.MustCompile(`(?im)^[ \t]*(#{1,6}[ \t]*)?[*_]*(sources|references|numbered sources)[*_]*:?[*_]*[ \t]*$`)
	reNoSourceLeft   = regexp.MustCompile(`\s*\(no source\)`)
)

// finish turns the report as the model wrote it into the one that is shown: numbers without a source go, the rest are counted
// from 1 in the order of the text, and the list under it names the sources used.
func (r *researchSources) finish(text string) string {
	if at := reSourcesHead.FindAllStringIndex(text, -1); len(at) > 0 {
		// The model's own list, when nothing but a list follows its heading.
		if last := at[len(at)-1]; onlyList(text[last[1]:]) {
			text = text[:last[0]]
		}
	}
	text = reNoSourceLeft.ReplaceAllString(strings.TrimSpace(text), "")
	renumber, used := map[int]int{}, []researchSource{}
	text = reSourceNumbers.ReplaceAllStringFunc(text, func(m string) string {
		g := reSourceNumbers.FindStringSubmatch(m)
		if g[2] == "(" { // a link: [2](address)
			return m
		}
		if strings.HasPrefix(g[1], "0") { // a range of values, [0, 5]
			return m
		}
		nums := reNumberRange.ReplaceAllStringFunc(g[1], func(s string) string { // [2-4] is 2, 3, 4
			ends := reNumberRange.FindStringSubmatch(s)
			from, _ := strconv.Atoi(ends[1])
			to, _ := strconv.Atoi(ends[2])
			s = ""
			for n := from; n <= min(to, len(r.list)); n++ {
				s += strconv.Itoa(n) + " "
			}
			return s
		})
		var out []string
		for _, f := range strings.FieldsFunc(nums, func(c rune) bool { return c == ',' || c == ';' || c == ' ' }) {
			n, _ := strconv.Atoi(f)
			if n < 1 || n > len(r.list) {
				continue
			}
			if renumber[n] == 0 {
				used = append(used, r.list[n-1])
				renumber[n] = len(used)
			}
			out = append(out, "["+strconv.Itoa(renumber[n])+"]")
		}
		if len(out) > 0 && m[0] == ' ' {
			out[0] = " " + out[0]
		}
		return strings.Join(out, "") + g[2]
	})
	head := "Sources"
	if len(used) == 0 {
		if used = r.list; len(used) == 0 {
			return text + "\n\n*No source was found for what this report says.*"
		}
		head = "Sources the findings came from"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n## %s\n", text, head)
	for i, s := range used {
		title := ""
		if s.title != "" {
			title = " " + mdPlain(s.title) + ":"
		}
		fmt.Fprintf(&b, "\n[%d]%s %s", i+1, title, s.url)
		if !s.opened {
			b.WriteString(" (not opened; from the search results)")
		}
		b.WriteString("  ")
	}
	return b.String()
}

// onlyList says whether every line is a list entry or holds an address.
func onlyList(s string) bool {
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "[") && !strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "*") && !strings.Contains(l, "://") && (l[0] < '0' || l[0] > '9') {
			return false
		}
	}
	return true
}

// mdPlain takes the characters out of a page's title that Markdown would act on.
func mdPlain(s string) string {
	return strings.TrimSpace(strings.Map(func(c rune) rune {
		if strings.ContainsRune("[]<>`*_|\\", c) {
			return -1
		}
		return c
	}, s))
}
