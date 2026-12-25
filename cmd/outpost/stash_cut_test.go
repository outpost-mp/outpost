package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// cutTexts cuts a file and returns its passages as "headings|text".
func cutTexts(file, text string, size int) (out []string) {
	for _, p := range cutPassages("r", file, text, size, 0) {
		out = append(out, p.Head+"|"+p.Text)
	}
	return out
}

func TestCutKeepsSectionsApart(t *testing.T) {
	long := strings.Repeat("The wheel is trued before it leaves the stand. ", 7)
	ps := cutPassages("r", "crestline-600_manual.md", "# Service manual\n\n## 4 Wheels\n\n"+long+"\n\n### 4.1 Torque\n\nTighten the axle to 38 Nm. "+long+"\n\n## 5 Brakes\n\n"+long, 400, 60)
	for _, want := range []string{"Service manual › 4 Wheels|### 4.1 Torque\n\nTighten the axle to 38 Nm.", "Service manual|## 5 Brakes\n\nThe wheel"} {
		n := 0
		for _, p := range ps {
			if strings.HasPrefix(p.Head+"|"+p.Text, want) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("no passage begins with %q", want)
		}
	}
	for _, p := range ps {
		if last := p.Text[strings.LastIndex(p.Text, "\n")+1:]; strings.HasPrefix(last, "#") {
			t.Errorf("a heading left behind by its text: %q", p.Text)
		}
		if !strings.HasPrefix(p.searched(), "crestline 600 manual") {
			t.Errorf("searched as %q", p.searched())
		}
	}
}

func TestCutKeepsTableRowsWhole(t *testing.T) {
	var b strings.Builder
	b.WriteString("[sheet Orders]\nOrder\tCustomer\tAmount\n")
	for i := range 40 {
		fmt.Fprintf(&b, "A-%d\tCustomer number %d\t%d EUR\n", i, i, 100+i)
	}
	ps := cutPassages("r", "orders.xlsx", b.String(), 300, 60)
	if len(ps) < 4 {
		t.Fatalf("%d passages", len(ps))
	}
	rows := 0
	for i, p := range ps {
		if !strings.Contains(p.Text, "Order\tCustomer\tAmount") {
			t.Errorf("passage %d does not name its columns: %q", i, p.Text)
		}
		if i > 0 && p.Head != "sheet Orders" {
			t.Errorf("passage %d is under %q", i, p.Head)
		}
		for _, l := range strings.Split(p.Text, "\n") {
			if strings.HasPrefix(l, "A-") {
				if rows++; strings.Count(l, "\t") != 2 || !strings.HasSuffix(l, " EUR") {
					t.Errorf("a cut row: %q", l)
				}
			}
		}
	}
	if rows != 40 {
		t.Errorf("%d rows of 40, each once", rows)
	}
	// A first row of numbers names nothing, so it is not repeated.
	if got := cutTexts("n.tsv", strings.Repeat("17\t2025\t33\n", 40), 200); strings.Count(strings.Join(got, "\n"), "17\t") != 40 {
		t.Errorf("a row of numbers taken for column names: %q", got[1])
	}
}

func TestCutDropsRunningLines(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(&b, "[page %d]\nCrestline 600 Service Manual\nOn sheet %c the chain is oiled every month or after heavy rain.\nEdition 4 %d\n", i, 'A'+i, i)
	}
	all := strings.Join(cutTexts("m.pdf", b.String(), 800), "\n")
	if strings.Contains(all, "Edition") || strings.Contains(all, "Service Manual") || strings.Count(all, "oiled") != 5 {
		t.Errorf("%s", all)
	}
}

// In program code "# x" is a remark, and neither its lines nor their indents change.
func TestCutLeavesCodeAlone(t *testing.T) {
	src := "# Prices\ndef net(x):\n    # without tax\n    return x / 1.19\n"
	if got := cutTexts("price.py", src, 800); len(got) != 1 || got[0] != "|"+strings.TrimSpace(src) {
		t.Errorf("%q", got)
	}
}

func TestCutLosesNoWords(t *testing.T) {
	text := "Title of it\n\n" + strings.Repeat("One two three. ", 30) + "\n\nPart A\n" + strings.Repeat("This is a sentence that begins a longer line of the part. ", 9) + "\na\tb\nc\td\n\n```\n# not a heading\n```\n1. first\n2. second\n" + strings.Repeat("x", 500)
	for _, size := range []int{50, 120, 800} {
		got := strings.Join(cutTexts("n.txt", text, size), " ")
		for w, n := range wordCounts(text) {
			if wordCounts(strings.ReplaceAll(got, "|", " "))[w] < n && len(w) < 50 {
				t.Errorf("size %d: %q is there fewer than %d times", size, w, n)
			}
		}
		for _, p := range cutPassages("r", "n.txt", text, size, 0) {
			if n := len([]rune(p.Text)); n > size+20 {
				t.Errorf("size %d: a passage of %d characters", size, n)
			}
		}
	}
}

func wordCounts(s string) map[string]int {
	m := map[string]int{}
	for _, w := range strings.Fields(s) {
		m[w]++
	}
	return m
}

// Files that an older version cut are counted for the hint on the folder page and cut again by Re-index.
func TestReindexCutsOldFilesAgain(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	s := r.c.stashGet(v.ID)
	r.upload(v.ID, "a.md", "# Pumps\n\nThe pump is blue.")
	r.idle(s)
	s.mu.Lock()
	s.Resources[0].Cut = 0
	s.idx.ps[0].Head, s.idx.ps[0].Text = "", "an old passage"
	s.mu.Unlock()
	old := func() int {
		var d struct{ Stash stashView }
		_ = json.Unmarshal(r.do("GET", "/api/stash/"+v.ID, "").Body.Bytes(), &d)
		return d.Stash.OldCut
	}
	if old() != 1 {
		t.Errorf("%d old files", old())
	}
	r.do("POST", "/api/stash/"+v.ID+"/reindex", "")
	r.idle(s)
	if old() != 0 || len(s.idx.ps) != 1 || !strings.Contains(s.idx.ps[0].Text, "blue") {
		t.Errorf("after it: %d old, %+v", old(), s.idx.ps)
	}
}

func TestPassagesForLeavesOutTheFaint(t *testing.T) {
	hit := func(res, text string, fused float64, page int, head string) hitView {
		return hitView{StashHit{Passage: Passage{Text: text, Page: page, Head: head}, Cos: 0.8, BM25: 1, Fused: fused}, res}
	}
	hits := []hitView{hit("b.pdf", "second", 0.7, 3, "4 Wheels"), hit("a.txt", "first", 1, 0, ""), hit("c.txt", "faint", 0.2, 0, "")}
	given, text := passagesFor(hits, 6, 1000, func(hitView) string { return "Shop" })
	if want := "[1] Shop › b.pdf, page 3 › 4 Wheels\nsecond\n\n[2] Shop › a.txt\nfirst\n\n"; len(given) != 2 || text != want {
		t.Errorf("%d given:\n%s", len(given), text)
	}
	if given, _ := passagesFor(hits, 6, 3, nil); len(given) != 1 {
		t.Errorf("%d given, the first always fits", len(given))
	}
}

func TestAboutStash(t *testing.T) {
	near := nearFor("Nomic-Embed-text-v1.5-q8")
	for _, x := range []struct {
		cos, share, mean, near float64
		want                   bool
	}{{0.7, 0, 0.5, near, true}, {0.5, 0.2, 0.45, near, false}, {0.5, 0.6, 0.45, near, true}, {0.3, 0.2, 0.2, nearFor("some-embed"), true}, {0, 0.2, -1, near, true}} {
		if got := aboutStash([]hitView{{StashHit{Cos: x.cos, share: x.share, mean: x.mean, near: x.near}, "a"}}); got != x.want {
			t.Errorf("%+v: %v", x, got)
		}
	}
	if aboutStash(nil) {
		t.Error("nothing found")
	}
}

// The rows of a table that goes on over many pages look alike without their digits, as page numbers do.
func TestRowsAtPageEdgesAreKept(t *testing.T) {
	for name, form := range map[string]string{"tabs": "%d\t%d.%d\t%d.%d", "spaces": "%d %d.%d %d.%d", "words": "Unit %d  %d%d  %d%d"} {
		var b strings.Builder
		var rows []string
		for p := 1; p <= 6; p++ {
			fmt.Fprintf(&b, "[page %d]\nPump Manual, edition 4   %d\n", p, p+10)
			for i := 0; i < 5; i++ {
				rows = append(rows, fmt.Sprintf(form, 1900+p*10+i, p, i, 100+p*7, i))
				b.WriteString(rows[len(rows)-1] + "\n")
			}
			fmt.Fprintf(&b, "Page %d of 6\n\n", p)
		}
		text := b.String()
		for _, headed := range []bool{true, false} {
			if !headed {
				text = regexp.MustCompile(`(?m)^(Pump|Page).*\n`).ReplaceAllString(text, "")
			}
			all := ""
			for _, x := range cutPassages("r", "rain.pdf", text, 800, 120) {
				all += x.Text + "\n"
			}
			for _, row := range rows {
				if !strings.Contains(all, row) {
					t.Errorf("%s: %q is in no passage", name, row)
				}
			}
			if strings.Contains(all, "edition 4") || strings.Contains(all, "of 6") {
				t.Errorf("%s: the running lines are still there", name)
			}
		}
	}
}

func TestDigitValue(t *testing.T) {
	for r, want := range map[rune]int{'0': 0, '7': 7, '٣': 3, '९': 9, '०': 0, '๕': 5} {
		if got := digitValue(r); got != want {
			t.Errorf("%c: %d", r, got)
		}
	}
}
