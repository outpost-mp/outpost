package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func lostBetween(t *testing.T, name string, before, after []byte) []string {
	t.Helper()
	a, ok1 := readDocContent(name, before)
	b, ok2 := readDocContent(name, after)
	if !ok1 || !ok2 {
		t.Fatalf("%s: not read (%v, %v)", name, ok1, ok2)
	}
	return docLost(a, b)
}

func TestDocLost(t *testing.T) {
	doc := func(p ...string) []byte { return probeDocx(p...) }
	book := func(rows ...[]any) []byte { return probeXlsx("Budget", rows...) }
	base := book([]any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Power", 150})
	rep := doc("Quarterly report", "Sales rose by 4 percent.", "The team met twice.")
	months := [][]any{{"Month", "North", "South", "Sum"}, {"Jan", 1, 2, "=B2+C2"}, {"Feb", 3, 4, "=B3+C3"}, {"Mar", 5, 6, "=B4+C4"}}
	table := `</w:t></w:r></w:p><w:tbl><w:tr><w:tc><w:p><w:r><w:t>Hotel</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>240</w:t></w:r></w:p></w:tc></w:tr></w:tbl><w:p><w:r><w:t>`
	var long, longNew, longGerman []string
	for _, w := range strings.Fields("apple birch cedar dune ember fjord grove heath inlet") {
		long = append(long, "The "+w+" walk starts at the old mill.")
		longGerman = append(longGerman, "Der Weg "+w+"weg beginnt an einer alten Mühle.")
	}
	longNew = append(longNew, long[0], long[8])
	for _, c := range []struct {
		what, name    string
		before, after []byte
		want          []string
	}{
		{"a row was added", "b.xlsx", base, book([]any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Power", 150}, []any{"Internet", 60}, []any{"Total", "=SUM(B2:B4)"}), nil},
		{"a new row took the place of one", "b.xlsx", base, book([]any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Internet", 60}, []any{"Total", 1410}), []string{`the row "Power | 150"`}},
		{"the same number elsewhere is not the row", "b.xlsx", base, book([]any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Total", 150}), []string{`the row "Power | 150"`}},
		{"every number changed", "b.xlsx", book(months...), book([]any{"Month", "North", "South", "Sum"}, []any{"Jan", 10, 20, "=B2+C2"}, []any{"Feb", 30, 40, "=B3+C3"}, []any{"Mar", 50, 60, "=B4+C4"}), nil},
		{"formulas became numbers", "b.xlsx", book(months...), book([]any{"Month", "North", "South", "Sum"}, []any{"Jan", 1, 2, 3}, []any{"Feb", 3, 4, 7}, []any{"Mar", 5, 6, "=B4+C4"}), []string{"the formulas in 2 rows"}},
		{"a column is gone", "b.xlsx", book(months...), book([]any{"Month", "North", "Sum"}, []any{"Jan", 1, "=B2"}, []any{"Feb", 3, "=B3"}, []any{"Mar", 5, "=B4"}), []string{`4 cells from rows that are still there, such as "2", "4", "6"`}},
		{"of two equal rows one is gone", "b.xlsx", book([]any{"Bolt", 5}, []any{"Bolt", 5}, []any{"Nut", 1}), book([]any{"Bolt", 5}, []any{"Nut", 1}), []string{`the row "Bolt | 5"`}},
		{"a sentence was changed and one added", "r.docx", rep, doc("Quarterly report", "Sales rose by 9 percent.", "The team met twice.", "Next review: March."), nil},
		{"a paragraph is gone", "r.docx", rep, doc("Quarterly report", "The team met twice.", "Next review: March."), []string{`the text "Sales rose by 4 percent."`}},
		{"a date was changed", "r.docx", doc("Plan", "12 March 2026", "The end."), doc("Plan", "3 April 2027", "The end."), nil},
		{"two paragraphs became one", "r.docx", rep, doc("Quarterly report", "Sales rose by 4 percent. The team met twice."), nil},
		{"a table row is gone", "r.docx", doc("Trip", "x"+table+"y"), doc("Trip", "x", "y"), []string{`the row "Hotel | 240"`}},
		{"written anew", "r.docx", doc(long...), doc(longGerman...), nil},
		{"most is gone", "r.docx", doc(long...), doc(longNew...), []string{`the text "The birch walk starts at the old mill."`, `the text "The cedar walk starts at the old mill."`, `the text "The dune walk starts at the old mill."`, "4 more paragraphs"}},
		{"Chinese", "r.docx", doc("会议记录", "销售额上升了百分之四。", "团队开了两次会。"), doc("会议记录", "团队开了两次会。"), []string{`the text "销售额上升了百分之四。"`}},
		{"CSV", "b.csv", []byte("a,b\n1,2\nx,3\n"), []byte("a,b\n1,2\n"), []string{`the row "x | 3"`}},
	} {
		if got := lostBetween(t, c.name, c.before, c.after); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
	// Pictures, macros and sheets are counted; a sheet that only got a new name is not missing.
	var a, b docContent
	a.kind, b.kind = "xlsx", "xlsx"
	a.parts, b.parts = map[string]int{"picture": 2, "chart": 1, "set of macros": 1}, map[string]int{"picture": 1, "chart": 1}
	a.sheets, b.sheets = []string{"2025", "Old", "New"}, []string{"2026", "New"}
	row := func(sheet string, cells ...string) docLine { l := rowLine(cells); l.sheet = sheet; return l }
	a.lines = []docLine{row("2025", "Rent", "5"), row("Old", "Gone", "1"), row("Old", "Too", "2"), row("New", "Stays", "3")}
	b.lines = []docLine{row("2026", "Rent", "5"), row("New", "Stays", "3")}
	if got, want := docLost(a, b), []string{`the sheet "Old"`, "1 picture", "1 set of macros"}; !reflect.DeepEqual(got, want) {
		t.Errorf("parts: %q, want %q", got, want)
	}
	b.short = true
	if docLost(a, b) != nil {
		t.Error("a file of which only the start was read was compared")
	}
	if _, ok := readDocContent("x.pdf", []byte("%PDF")); ok {
		t.Error("a PDF was read for comparing")
	}
	if _, ok := readDocContent("x.docx", []byte("not a zip")); ok {
		t.Error("a broken file was read for comparing")
	}
}

// filesRunner is a runner for a chat with the messages, whose programs write what files says.
func filesRunner(t *testing.T, msgs []ChatMsg, setup func(ch *Chat)) (*codeRunner, func(code string, files map[string][]byte) string) {
	t.Helper()
	c := chatController(t)
	ch := &Chat{ID: "chat_f", RunCode: true, dir: c.chatsDir(), Messages: msgs}
	os.MkdirAll(ch.runsDir(), 0o700)
	setup(ch)
	r := c.newCodeRunner(ch, nil)
	var out map[string][]byte
	r.stub = func(string, string) (*ExecOutput, map[string][]byte, error) { return &ExecOutput{}, out, nil }
	return r, func(code string, files map[string][]byte) string {
		out = files
		return r.run(t.Context(), runCall("python", code))
	}
}

func runInput(r *codeRunner, name string) string {
	for _, in := range r.runInputs("main.py", "x") {
		if in.Path == name {
			b, _ := base64.StdEncoding.DecodeString(in.InlineB64)
			return string(b)
		}
	}
	return ""
}

func TestStaleTotals(t *testing.T) {
	head := []any{"Item", "Cost"}
	rent, power, net := []any{"Rent", 1200}, []any{"Power", 150}, []any{"Internet", 60}
	old := [][]any{head, rent, power}
	withTotal := [][]any{head, rent, power, {"Total", 1350}}
	groups := [][]any{head, {"A", 10}, {"B", 20}, {"Subtotal", 30}, {"C", 5}, {"Total", 35}}
	shares := [][]any{{"Who", "Share"}, {"Ann", 50.0}, {"Bo", 50.0}}
	for _, c := range []struct {
		what          string
		before, after [][]any
		want          int
	}{
		{"the new total leaves the new row out", old, [][]any{head, rent, power, net, {"Total", 1350}}, 1},
		{"in German", old, [][]any{head, rent, power, net, {"Gesamtsumme", 1350}}, 1},
		{"in Chinese", old, [][]any{head, rent, power, net, {"合计", 1350}}, 1},
		{"the old total stayed", withTotal, [][]any{head, rent, power, net, {"Total", 1350}}, 1},
		{"a price changed", withTotal, [][]any{head, {"Rent", 1300}, power, {"Total", 1350}}, 1},
		{"a row went", [][]any{head, rent, power, net, {"Total", 1410}}, [][]any{head, rent, power, {"Total", 1410}}, 1},
		{"right", old, [][]any{head, rent, power, net, {"Total", 1410}}, 0},
		{"a formula", old, [][]any{head, rent, power, net, {"Total", "=SUM(B2:B4)"}}, 0},
		{"a formula between the numbers", old, [][]any{head, rent, power, {"Tax", "=B2/10"}, {"Total", 1350}}, 0},
		{"rows added below the total", withTotal, [][]any{head, rent, power, {"Total", 1350}, {"Paid", 350}, {"Total due", 1000}}, 0},
		{"paid in full", withTotal, [][]any{head, rent, power, {"Total", 1350}, {"Discount", 0}, {"Total due", 1350}}, 0},
		{"an old entry that is by chance the sum of others", [][]any{head, {"Tea", 1}, {"Milk", 4}, {"Gas", 5}}, [][]any{head, {"Tea", 3}, {"Milk", 4}, {"Gas", 5}}, 0},
		{"a new entry that is by chance the old sum", [][]any{head, {"Tea", 10}, {"Milk", 20}}, [][]any{head, {"Tea", 10}, {"Milk", 20}, {"Water", 5}, {"Gas", 30}}, 0},
		{"another figure under the numbers", old, [][]any{head, rent, power, net, {"Average", 470}, {"Total", 1}}, 0},
		{"groups", groups, [][]any{head, {"A", 10}, {"B", 20}, {"Subtotal", 30}, {"C", 5}, {"D", 5}, {"Total", 40}}, 0},
		{"rounded shares", append(shares[:3:3], []any{"Total", 100}), [][]any{shares[0], {"Ann", 33.3}, {"Bo", 33.3}, {"Cy", 33.3}, {"Total", 100}}, 0},
		{"another table", old, [][]any{head, {"Bus", 700}, {"Train", 600}, {"Total", 1350}}, 0},
	} {
		a, _ := readDocContent("b.xlsx", probeXlsx("Budget", c.before...))
		b, _ := readDocContent("b.xlsx", probeXlsx("Budget", c.after...))
		if got := staleTotals(a, b); len(got) != c.want {
			t.Errorf("%s: %q, want %d", c.what, got, c.want)
		}
	}
	a, _ := readDocContent("b.csv", []byte("Item,Cost\nRent,1200.50\nPower,150\n"))
	b, _ := readDocContent("b.csv", []byte("Item,Cost\nRent,1200.50\nPower,150\nInternet,60\nTotal,1350.50\n"))
	if got, want := staleTotals(a, b), []string{`the row "Total | 1350.50" still has the sum from before the edit, 1350.5; the numbers above it now add up to 1410.5`}; !slices.Equal(got, want) {
		t.Errorf("CSV: %q", got)
	}
}

// A total that adds up the rows from before the edit is told to the model and the person, until it is right.
func TestRunTellsOfAStaleTotal(t *testing.T) {
	r, run := filesRunner(t, []ChatMsg{{ID: "m1", Role: "user", Text: "edit"}}, func(ch *Chat) {
		ch.Messages[0].Docs = ch.saveDocs("m1", readDocs(t, "budget.xlsx", probeXlsx("Budget", []any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Power", 150})))
	})
	for i, total := range []int{1350, 1410} {
		got := run(strconv.Itoa(i), map[string][]byte{"budget.xlsx": probeXlsx("Budget", []any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Power", 150}, []any{"Internet", 60}, []any{"Total", total})})
		runs := r.done()
		if strings.Contains(got, "now add up to 1410") != (i == 0) || (len(runs[0].Files[0].Totals) == 1) != (i == 0) {
			t.Fatalf("step %d: %q %+v", i, got, runs)
		}
	}
}

func TestRunTellsWhatAnEditLost(t *testing.T) {
	orig := probeXlsx("Budget", []any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Power", 150})
	bad := probeXlsx("Budget", []any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Internet", 60}, []any{"Total", 1410})
	good := probeXlsx("Budget", []any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Power", 150}, []any{"Internet", 60}, []any{"Total", 1410})
	r, run := filesRunner(t, []ChatMsg{{ID: "m1", Role: "user", Text: "edit"}}, func(ch *Chat) {
		ch.Messages[0].Docs = ch.saveDocs("m1", readDocs(t, "budget.xlsx", orig))
	})
	const say = `Problem: out/budget.xlsx no longer has everything that files/budget.xlsx has. Missing: the row "Power | 150".`
	if got := run("a", map[string][]byte{"budget.xlsx": bad}); !strings.Contains(got, say) {
		t.Fatalf("the model was told %q", got)
	}
	if lost := r.done()[0].Files[0].Lost; !slices.Equal(lost, []string{`the row "Power | 150"`}) {
		t.Fatalf("lost = %q", lost)
	}
	// Under another name it is still known as a version of the same file; an unrelated workbook is not.
	if got := run("b", map[string][]byte{"budget-new.xlsx": bad}); !strings.Contains(got, "Power") {
		t.Fatalf("another name: %q", got)
	}
	if got := run("c", map[string][]byte{"other.xlsx": probeXlsx("S", []any{"Dog", 1}, []any{"Cat", 2}, []any{"Cow", 3})}); strings.Contains(got, "Problem") {
		t.Fatalf("a new workbook: %q", got)
	}
	// Written again in full, nothing is missing any more: the person sees no warning under either version.
	if got := run("d", map[string][]byte{"budget.xlsx": good}); strings.Contains(got, "Problem") {
		t.Fatalf("a full version: %q", got)
	}
	runs := r.done()
	if runs[0].Files[0].Lost != nil || runs[3].Files[0].Lost != nil || runs[1].Files[0].Lost == nil {
		t.Fatalf("lost after the fix: %+v", runs)
	}
	// A damaged file is marked for the person too, until a sound one replaces it.
	for i, data := range [][]byte{[]byte("not a workbook"), good} {
		run("e"+strconv.Itoa(i), map[string][]byte{"budget.xlsx": data})
		if runs = r.done(); runs[len(runs)-1].Files[0].Broken != (i == 0) || runs[4].Files[0].Broken != (i == 0) {
			t.Fatalf("damaged, step %d: %+v", i, runs)
		}
	}
}

func readDocs(t *testing.T, name string, data []byte) []chatDoc {
	t.Helper()
	docs, err := readChatDocs([]imageUpload{{Name: name, Data: base64.StdEncoding.EncodeToString(data)}})
	if err != nil {
		t.Fatal(err)
	}
	return docs
}

// A later answer goes on from the file an earlier one wrote, and is held to that version.
func TestLaterAnswersFindEarlierFiles(t *testing.T) {
	orig := probeXlsx("Budget", []any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Power", 150})
	made := probeXlsx("Budget", []any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Power", 150}, []any{"Internet", 60})
	msgs := []ChatMsg{{ID: "m1", Role: "user", Text: "add Internet"}, {ID: "m2", Role: "assistant", Text: "done", Runs: []CodeRun{
		{ID: "r1", Lang: "python", Files: []RunFile{{Name: "budget.xlsx", File: "r1-budget.xlsx"}, {Name: "evil", File: "../../evil"}}},
		{ID: "r2", Lang: "python", Files: []RunFile{{Name: "budget.xlsx", File: "r2-budget.xlsx"}, {Name: "gone.txt", File: "r2-gone.txt"}}}}},
		{ID: "m3", Role: "user", Text: "add Water"}}
	r, run := filesRunner(t, msgs, func(ch *Chat) {
		ch.Messages[0].Docs = ch.saveDocs("m1", readDocs(t, "budget.xlsx", orig))
		os.WriteFile(filepath.Join(ch.runsDir(), "r1-budget.xlsx"), orig, 0o600)
		os.WriteFile(filepath.Join(ch.runsDir(), "r2-budget.xlsx"), made, 0o600)
	})
	if r.made != nil {
		t.Error("the files were read before any program ran")
	}
	if runInput(r, "out/budget.xlsx") != string(made) || runInput(r, "files/budget.xlsx") != string(orig) {
		t.Fatal("out/ does not hold the newest version next to the attached file")
	}
	if len(r.made) != 1 {
		t.Fatalf("made = %d files", len(r.made))
	}
	// A program that has nothing to do with it does not hand it out again; one that names it does.
	if got := run("print(1)", map[string][]byte{"budget.xlsx": made}); strings.Contains(got, "Files returned") {
		t.Fatalf("an old file came back: %q", got)
	}
	if got := run("copy budget.xlsx", map[string][]byte{"budget.xlsx": made}); !strings.Contains(got, "Files returned") {
		t.Fatalf("a file that was asked for did not come back: %q", got)
	}
	// Made from the attached file, the row of the answer before is missing, and that version stays within reach.
	got := run("x", map[string][]byte{"budget.xlsx": probeXlsx("Budget", []any{"Item", "Cost"}, []any{"Rent", 1200}, []any{"Power", 150}, []any{"Water", 30})})
	if !strings.Contains(got, `that before/budget.xlsx has. Missing: the row "Internet | 60".`) {
		t.Fatalf("the model was told %q", got)
	}
	if runInput(r, "before/budget.xlsx") != string(made) || runInput(r, "out/budget.xlsx") == string(made) {
		t.Fatal("before/ and out/ do not hold the two versions")
	}
}

func TestRunAgainIsAsked(t *testing.T) {
	prior := []ChatMsg{{ID: "m1", Role: "user", Text: "run this"}, {ID: "m2", Role: "assistant", Text: "It printed NONET URLError.",
		Runs: []CodeRun{{ID: "r1", Lang: "python", Code: "print('probe')", Stdout: "NONET URLError\n"}}}, {ID: "m3", Role: "user", Text: "Run the same code again now."}}
	call := &InferenceOutput{ToolCalls: []WireToolCall{toolCallOf("c1", "run_code", `{"language":"python","code":"print('probe')"}`)}}
	for _, c := range []struct {
		what   string
		script []*InferenceOutput
		answer string
		runs   int
		asked  int
	}{
		{"it runs after all", []*InferenceOutput{{Text: "The code printed NONET URLError again."}, {Text: "A"}, {Text: "A"}, {Text: "Now it printed NET 200."}}, "Now it printed NET 200.", 1, 2},
		{"it runs with a change", []*InferenceOutput{{Text: "It printed NONET URLError."}, {Text: "A"}, {Text: "B."}, call, {Text: "NET 200"}}, "NET 200", 1, 3},
		{"it wants a change and calls nothing", []*InferenceOutput{{Text: "It printed NONET URLError."}, {Text: "A"}, {Text: "B"}, {Text: "hm"}}, "It printed NONET URLError.", 0, 3},
		{"the person only asked about it", []*InferenceOutput{{Text: "NONET URLError means the network is off."}, {Text: "B"}}, "NONET URLError means the network is off.", 0, 1},
		{"an answer about something else", []*InferenceOutput{{Text: "Paris."}}, "Paris.", 0, 0},
		{"it ran at once", []*InferenceOutput{call, {Text: "NONET URLError"}}, "NONET URLError", 1, 0},
	} {
		r, _ := filesRunner(t, prior, func(*Chat) {})
		r.c.settings.OwnNet, r.ch.NetOpen = ownNetChat, true
		var seen []InferenceSpec
		infer := scriptedInfer(c.script, nil, &seen)
		aside := 0
		out, _, ran, err := r.c.answerWithRun(t.Context(), func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
			if isAside(ctx) {
				aside++
				last := spec.Messages[len(spec.Messages)-1].Content
				if aside == 1 && !strings.Contains(last, `"Run the same code again now."`) || !spec.Params.NoThink {
					t.Errorf("%s: asked %q with %+v", c.what, last, spec.Params)
				}
			}
			return infer(ctx, spec)
		}, "qwen3-8b", chatHistoryDocs(prior, nil, nil), 8192, 1024, r)
		if runs := r.done(); c.runs > 0 && len(runs) > 0 && runs[0].Code != "print('probe')" {
			t.Errorf("%s: ran %q", c.what, runs[0].Code)
		}
		if err != nil || !ran || out.Text != c.answer || len(r.done()) != c.runs || aside != c.asked {
			t.Errorf("%s: %+v, %d runs, asked %d times, %v", c.what, out, len(r.done()), aside, err)
		}
	}
}

func TestReplyLetter(t *testing.T) {
	for s, want := range map[string]byte{"A": 'A', " B.": 'B', "**A**": 'A', "C: no run": 0, "A\n": 'A', "D": 0, "": 0, "An answer": 0, "A question": 0, "Again": 0, "a": 0} {
		if got := replyLetter(s); got != want {
			t.Errorf("replyLetter(%q) = %q", s, got)
		}
	}
}

// Whatever a program writes, comparing it must end soon and not fail.
func FuzzDocLost(f *testing.F) {
	f.Add([]byte(`<w:document><w:body><w:p><w:t>a b c</w:t></w:p><w:tbl><w:tr><w:tc><w:p><w:t>x</w:t></w:p></w:tc></w:tr></w:tbl></w:body></w:document>`), []byte(`<w:p><w:t>a b</w:t></w:p></w:tr></w:tc>`))
	f.Add([]byte("a\tb\n1\t2\n"), []byte("a\n"))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		for _, name := range []string{"x.docx", "x.csv"} {
			wrap := func(d []byte) []byte {
				if name == "x.csv" {
					return d
				}
				return probeZip(map[string]string{"word/document.xml": string(d)})
			}
			x, _ := readDocContent(name, wrap(a))
			y, _ := readDocContent(name, wrap(b))
			docLost(x, y)
			staleTotals(x, y)
			if same := docLost(x, x); same != nil {
				t.Fatalf("a file lost %q compared with itself", same)
			}
		}
	})
}

func TestDocLostIsQuick(t *testing.T) {
	var a, b strings.Builder
	for i := range 1200 { // a long document, every paragraph changed a little
		for w := range 60 {
			fmt.Fprintf(&a, "w%d ", (i*7+w*13)%900)
			fmt.Fprintf(&b, "w%d ", (i*7+w*13+w%3)%900)
		}
		a.WriteString("\n")
		b.WriteString("\n")
	}
	start := time.Now()
	lostBetween(t, "x.csv", []byte(a.String()), []byte(b.String()))
	x, y := docContent{kind: "docx"}, docContent{kind: "docx"}
	for l := range strings.SplitSeq(a.String(), "\n") {
		x.lines = append(x.lines, docLineOf(l))
	}
	for l := range strings.SplitSeq(b.String(), "\n") {
		y.lines = append(y.lines, docLineOf(l))
	}
	docLost(x, y)
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("took %s", d)
	} else {
		t.Log(d)
	}
}

func TestAnEmptyFileIsReturned(t *testing.T) {
	c := chatController(t)
	r := &codeRunner{c: c, ch: &Chat{ID: "c1", dir: t.TempDir()}}
	r.stub = func(string, string) (*ExecOutput, map[string][]byte, error) {
		return &ExecOutput{}, map[string][]byte{"__init__.py": {}}, nil
	}
	if out := r.run(t.Context(), `{"language":"python","code":"x"}`); strings.Contains(out, "Not returned") || !strings.Contains(out, "out/__init__.py") {
		t.Errorf("%s", out)
	}
}
