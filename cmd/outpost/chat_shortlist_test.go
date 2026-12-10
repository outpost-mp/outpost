package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClipTextSaysWhatIsShown(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	out := clipText(b.String(), 200)
	if !strings.Contains(out, "[Cut: showing lines 1-") || !strings.Contains(out, "of 101") {
		t.Fatalf("no line range: %q", out)
	}
	if clipText("short", 200) != "short" {
		t.Fatal("short text changed")
	}
	one := clipText(strings.Repeat("é", 500), 100)
	if !strings.Contains(one, "showing the first") || strings.Contains(one, "�") {
		t.Fatalf("one-line cut: %q", one)
	}
}

func TestReadFileCutGivesStartLine(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&b, "row %d\n", i)
	}
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	out := readFileText(dir, "f.txt", 11, 300, 300)
	if !strings.Contains(out, "start_line=") || !strings.Contains(out, "of 300") {
		t.Fatalf("no continue hint: %q", out)
	}
}

func TestClipPageStart(t *testing.T) {
	page := strings.Repeat("abcdefghij", 100)
	first := clipPage(page, 0, 300)
	if !strings.Contains(first, "start=300") {
		t.Fatalf("first: %q", first[len(first)-120:])
	}
	last := clipPage(page, 900, 300)
	if !strings.Contains(last, "the end of the page") || !strings.HasSuffix(last, page[900:]) {
		t.Fatalf("last: %q", last)
	}
}

func shortlistFixture(n int) *connectorTools {
	cn := &connectorTools{}
	for i := 0; i < n; i++ {
		cn.defs = append(cn.defs, agentTool{Name: fmt.Sprintf("mcp_x_tool%d", i), Description: fmt.Sprintf("[X] does thing number %d", i)})
	}
	cn.defs = append(cn.defs, agentTool{Name: "mcp_cal_list_events", Description: "[Cal] Lists calendar events for a date"})
	cn.total = len(cn.defs)
	return cn
}

func TestShortlistKeepsMatchesAndAllToolsEscape(t *testing.T) {
	cn := shortlistFixture(30)
	cn.shortlist("what is on my calendar today?")
	if !cn.shortlisted() || len(cn.defs) != 2 || cn.defs[0].Name != "mcp_cal_list_events" || cn.defs[1].Name != connAllTools {
		t.Fatalf("defs %v hidden %d", cn.defs, len(cn.hidden))
	}
	if cn.takeExpanded() != nil {
		t.Fatal("expanded before all_tools")
	}
	list := cn.allTools()
	if !strings.Contains(list, "mcp_x_tool29") || !strings.Contains(list, "mcp_cal_list_events") {
		t.Fatalf("list: %q", list)
	}
	if got := cn.takeExpanded(); len(got) != 30 {
		t.Fatalf("hidden after expand: %d", len(got))
	}
	if cn.takeExpanded() != nil {
		t.Fatal("expand reported twice")
	}
}

func TestShortlistOffWithoutSignal(t *testing.T) {
	for _, q := range []string{"", "hello there", "zzz qqq"} {
		cn := shortlistFixture(30)
		cn.shortlist(q)
		if cn.shortlisted() || len(cn.defs) != 31 {
			t.Fatalf("%q narrowed to %d", q, len(cn.defs))
		}
	}
	few := shortlistFixture(5)
	few.shortlist("calendar")
	if few.shortlisted() {
		t.Fatal("few tools were narrowed")
	}
}
