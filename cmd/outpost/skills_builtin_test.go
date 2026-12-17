package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The built-in skills are found for the requests they are written for, even though the list is shortlisted.
func TestBuiltinSkillShortlist(t *testing.T) {
	var list []*Skill
	for _, b := range builtinSkills() {
		list = append(list, b.skill)
	}
	for msg, want := range map[string]string{
		"make me a powerpoint deck about our sales":             "office-documents",
		"review this code and find the bug":                     "code-review",
		"draw a diagram of the network flow":                    "diagrams",
		"translate this letter into German":                     "translate",
		"my node is offline and the model will not load":        "cluster-troubleshooter",
		"write a spreadsheet formula to sum by month":           "spreadsheet-formulas",
		"summarize these meeting notes into action items":       "meeting-notes",
		"explain how recursion works, I am studying for a test": "study-and-explain",
	} {
		found := false
		for _, s := range shortlistSkills(list, msg) {
			found = found || s.Name == want
		}
		if !found {
			t.Errorf("%q: %s not shortlisted", msg, want)
		}
	}
	// A person's own skill is not pushed out by the built-ins when nothing matches better.
	own := append([]*Skill{{Name: "release-notes", Description: "Use when writing release notes."}}, list...)
	got := shortlistSkills(own, "change my skill so it lists breaking changes first")
	if !slices.ContainsFunc(got, func(s *Skill) bool { return s.Name == "release-notes" }) {
		t.Fatal("own skill dropped")
	}
}

// A loaded skill's extra files reach run_code under skills/<name>/, and nothing else's do.
func TestSkillFilesReachRunCode(t *testing.T) {
	c, a, _ := clusterFixture(t)
	c.settings.ChatSkillsOff = false
	st := c.newSkillTools(adminID, "make a word document")
	if in, _ := st.runFiles(); in != nil {
		t.Fatal("files before any skill is loaded")
	}
	ct := c.newClusterTools(a.ID, true, "")
	ct.skills = st
	out := st.run(context.Background(), ct, toolUseSkill, map[string]any{"name": "office-documents"})
	if !strings.Contains(out, "skills/office-documents/") || !strings.Contains(out, "office.py") {
		t.Fatalf("use_skill %q", out)
	}
	in, outside := st.runFiles()
	if outside || len(in) != 1 || in[0].Path != "skills/office-documents/office.py" || in[0].Bytes < 1000 {
		t.Fatalf("run files %+v", in)
	}
	r := &codeRunner{c: c}
	r.setSkills(in)
	got := r.runInputs("main.py", "print(1)")
	if got[len(got)-1].Path != "skills/office-documents/office.py" {
		t.Fatalf("inputs %v", got)
	}
	var nilST *skillTools
	if in, _ := nilST.runFiles(); in != nil {
		t.Fatal("skills off")
	}
}

// office.py writes files that pass Outpost's own Office check and read back, when python3 is here.
func TestOfficePyWritesValidFiles(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	dir := t.TempDir()
	b := builtinSkillByName("office-documents")
	os.MkdirAll(filepath.Join(dir, "skills", "office-documents"), 0o700)
	os.WriteFile(filepath.Join(dir, "skills", "office-documents", "office.py"), []byte(b.files["office.py"]), 0o600)
	prog := `import os, sys; sys.path.insert(0, "skills/office-documents"); from office import *; os.makedirs("out", exist_ok=True)
make_docx("out/a.docx", [("title", "Report \x0b & <x>"), ("p", "one\ntwo\tthree **bold**"), ("table", [["A", "B", "C"], ["1", 2]]), ("table", [])])
make_xlsx("out/b.xlsx", {"Q3: [draft]": [["Name", "N"], ["x", 1], ["y", float("nan")], ["Total", "=SUM(B2:B3)"], ["=== text", "=XLOOKUP(1,B2:B3,A2:A3)"]], "Q3- -draft-": [[1]]})
make_xlsx("out/c.xlsx", {})
make_pptx("out/d.pptx", [{"title": "Hello", "bullets": ["a", "b"]}])
`
	os.WriteFile(filepath.Join(dir, "main.py"), []byte(prog), 0o600)
	cmd := exec.Command(py, "-I", "main.py")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("office.py: %v\n%s", err, out)
	}
	for _, f := range []string{"a.docx", "b.xlsx", "c.xlsx", "d.pptx"} {
		data, err := os.ReadFile(filepath.Join(dir, "out", f))
		if err != nil {
			t.Fatal(err)
		}
		if p := officeFileProblem(f, data); p != "" {
			t.Fatalf("%s: %s", f, p)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, "out", "a.docx"))
	if txt, err := docxText(data); err != nil || !strings.Contains(txt, "Report  & <x>") || !strings.Contains(txt, "two\tthree") || !strings.Contains(txt, "bold") {
		t.Fatalf("docx text %q %v", txt, err)
	}
}

// Without skill tools (a cloud model, a project chat), the skill picked for the message still gives run_code its files.
func TestPickedSkillFilesReachRunCode(t *testing.T) {
	c, _, _ := clusterFixture(t)
	c.settings.ChatSkillsOff = false
	ch := &Chat{ID: "c1", Messages: []ChatMsg{{Role: "user", Text: "a budget sheet", Skill: builtinSkillID + "office-documents"}}}
	in, outside := c.pickedSkillRunFiles(ch)
	if len(in) != 1 || in[0].Path != "skills/office-documents/office.py" || outside {
		t.Fatalf("picked %v %v", in, outside)
	}
	ch.Messages = append(ch.Messages, ChatMsg{Role: "user", Text: "now a letter"})
	if in, _ := c.pickedSkillRunFiles(ch); in != nil {
		t.Fatal("a pick is for one message")
	}
	// An uploaded skill with only SKILL.md still marks the run as outside text.
	code, out, body := skillCall(t, c, nil, "POST", "/api/skills/upload", []byte(skillMD("from-web", "Use when asked about the web.", "")))
	if code != 201 {
		t.Fatalf("upload %d %s", code, body)
	}
	ch.Messages = append(ch.Messages, ChatMsg{Role: "user", Text: "go", Skill: out["skills"].([]any)[0].(map[string]any)["id"].(string)})
	if in, outside := c.pickedSkillRunFiles(ch); in != nil || !outside {
		t.Fatalf("outside SKILL.md-only skill: %v %v", in, outside)
	}
	c.settings.ChatSkillsOff = true
	ch.Messages = ch.Messages[:1]
	if in, _ := c.pickedSkillRunFiles(ch); in != nil {
		t.Fatal("skills off")
	}
}
