package main

import (
	"strings"
	"testing"
)

func TestParseSubQuestions(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{`Sure! ["A one?", "B two?", "a one?", "C three?"]`, 3},              // prose around, a duplicate dropped
		{`[{"question": "X?"}, {"q": "Y?"}]`, 2},                             // objects
		{"1. What is A today?\n2. How does B compare?\n- not a question", 2}, // lines
		{`["1","2","3","4","5","6","7","8"]`, maxResearchLanes},              // capped
		{"no idea", 1}, // falls back to the question
	}
	for _, c := range cases {
		got := parseSubQuestions(c.in, "  the   question ")
		if len(got) != c.want {
			t.Errorf("%q: got %v", c.in, got)
		}
	}
	if got := parseSubQuestions("nothing", "the   question"); got[0] != "the question" {
		t.Errorf("fallback = %q", got[0])
	}
}

func TestResearchFindings(t *testing.T) {
	lanes := []ResearchLane{
		{Q: "Idle?", Findings: "- 2.7 W idle (https://example.org/a).\n- also (https://example.org/b)"},
		{Q: "Empty?", Status: "failed"},
		{Q: "Load?", Findings: "- 8 W (https://example.org/a)"},
	}
	r := &researchSources{}
	f := r.findings(lanes, 10000)
	if want := "## Idle?\n- 2.7 W idle [1].\n- also [2]\n\n## Load?\n- 8 W [1]\n\nNothing was found for:\n- Empty?\n"; f != want {
		t.Fatalf("findings:\n%s", f)
	}
	lanes[0].Node, lanes[2].Node, lanes[0].Status, lanes[2].Status, lanes[0].Searches = "a", "b", "done", "done", 3
	if n := researchNote(&ResearchRun{Lanes: lanes}); !strings.Contains(n, "2 of 3 sub-questions answered on 2 nodes, 3 searches") {
		t.Fatal(n)
	}
}

// The list of sources is Outpost's: numbers that name nothing go, the rest count from 1, and a page nobody opened says so.
func TestResearchSourceList(t *testing.T) {
	ws := &webStats{searches: 1}
	ws.addFound([]searchResult{{URL: "https://www.a.example/x"}, {URL: "https://b.example/y"}, {URL: "https://c.example/z"}})
	ws.keep("https://www.a.example/x", webPage{Title: "All [about] A", Text: "see https://linked.example/q"})
	r := &researchSources{}
	f := r.findings([]ResearchLane{{Q: "Q", web: ws, Findings: "- one (https://b.example/y)\n- two (http://a.example/x/)\n- three (https://madeup.example/1)\n- four (https://linked.example/q)"}}, 5000)
	if f != "## Q\n- one [1]\n- two [2]\n- three (no source)\n- four [3]\n\n" {
		t.Fatalf("%q", f)
	}
	list := "\n[1] All about A: http://a.example/x/  \n[2] https://b.example/y (not opened; from the search results)  "
	for in, want := range map[string]string{
		"Two [2], one [1, 2] and nothing [9]. Three (no source).\n\n## Sources\n[1] https://wrong.example\n[2] b": "Two [1], one [2][1] and nothing. Three.\n\n## Sources\n" + list,
		"Two [2]; see [1](https://b.example/y), one [1].\n\n**References:**\nand a closing word":                  "Two [1]; see [1](https://b.example/y), one [2].\n\n**References:**\nand a closing word\n\n## Sources\n" + list,
	} {
		if got := r.finish(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
	if got := r.finish("No numbers."); !strings.HasPrefix(got, "No numbers.\n\n## Sources the findings came from\n\n[1] https://b.example/y") || strings.Count(got, "\n[") != 3 {
		t.Errorf("%q", got)
	}
	if got := (&researchSources{}).finish("Nothing."); !strings.Contains(got, "No source was found") {
		t.Errorf("%q", got)
	}
	if got := r.finish("All [1-3], in the range [0, 5]."); !strings.HasPrefix(got, "All [1][2][3], in the range [0, 5].\n") {
		t.Errorf("%q", got)
	}
	// The lane's own footnotes are not Outpost's numbers.
	if f := r.findings([]ResearchLane{{Q: "Q", web: ws, Findings: "- 8 W [1]\n\n[1] https://c.example/z"}}, 5000); f != "## Q\n- 8 W (1)\n\n(1) [1]\n\n" {
		t.Errorf("%q", f)
	}
	// A lane that looked nothing up has no sources, whatever addresses it writes.
	if f := r.findings([]ResearchLane{{Q: "Q", web: &webStats{}, Findings: "- x (https://b.example/y)"}}, 5000); !strings.Contains(f, noSource) || len(r.list) != 0 {
		t.Errorf("%q %v", f, r.list)
	}
	// Every lane keeps its share of a small context.
	long := strings.Repeat("- word word word (https://b.example/y)\n", 200)
	f = r.findings([]ResearchLane{{Q: "A", web: ws, Findings: long}, {Q: "B", web: ws, Findings: "- short"}, {Q: "C", web: ws, Findings: long}}, 3000)
	if len(f) > 3100 || !strings.Contains(f, "- short") || strings.Count(f, "[cut: too long]") != 2 {
		t.Errorf("%d %q", len(f), f)
	}
}
