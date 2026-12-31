package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNewNames(t *testing.T) {
	dir := t.TempDir()
	line := `	return h.meta["tokenizer.ggml.pooling_type"].str`
	for name, text := range map[string]string{
		"gguf/read.go":      "a := meta[\"general.name\"]\nb := meta[arch+\".expert_count\"]\nc := meta[\"split.no\"]\nd := meta[\"split.no\"]\n",
		"gguf/pool.go":      "old := meta[\"general.name\"]\n" + line + "\n",
		"gguf/pool_test.go": "put(\"tokenizer.ggml.other_type\")\n",
		"docs/x.md":         "`general.known`",
		"web/a.js":          `meta["one.two"]`,
	} {
		writeAt(t, filepath.Join(dir, filepath.FromSlash(name)), text)
	}
	change := func(path string, lines ...string) []pullFile {
		return []pullFile{{Path: path, Text: "@@ -1 +1,2 @@\n old\n+" + strings.Join(lines, "\n+")}}
	}
	got := newNames(dir, change("gguf/pool.go", line, `x := meta["general.known"]`, `y := meta["general.name"]`, `z := single["other.place"]`))
	if len(got) != 1 || got[0].Name != "tokenizer.ggml.pooling_type" || got[0].File != "gguf/pool.go" || !slices.Equal(slices.Sorted(slices.Values(got[0].Like)), []string{`meta["general.name"]`, `meta["split.no"]`, `meta[arch+".expert_count"]`}) {
		t.Errorf("%+v", got)
	}
	if text := namesText(got); !strings.Contains(text, strings.TrimSpace(line)) || !strings.Contains(text, "=== gguf/pool.go ===") {
		t.Error(text)
	}
	for _, p := range []string{"gguf/pool_test.go", "testing/e2e/pool.go", "docs/x.md"} {
		if got := newNames(dir, change(p, line)); len(got) != 0 {
			t.Errorf("%s: %+v", p, got)
		}
	}
}

// What a made-up name was compared with goes along to the second look and to the fixer.
func TestReviewOfANewName(t *testing.T) {
	c := testController(t)
	c.settings.AgentOff = true
	c.nodes = map[string]*NodeRec{"n": {ID: "n", LoadPrefs: &ModelLoad{Name: "m", Ctx: 32768}}}
	c.lives = hbLives(map[string]*Heartbeat{"n": {LoadedModel: "m", InferenceRdy: true}})
	tk := &Task{ID: "t1", dir: t.TempDir(), Planner: "node:n", Status: "fixing"}
	tk.repo = t.TempDir()
	c.tasks["t1"] = tk
	line := `v := meta["tokenizer.pooling"]`
	writeAt(t, filepath.Join(tk.repoDir(), "a.go"), "meta[\"a.b\"]\nmeta[\"a.c\"]\nmeta[\"a.d\"]\n"+line+"\n")
	c.inferStub = func(_ context.Context, _ string, spec InferenceSpec) (*InferenceOutput, error) {
		if spec.Messages[0].Content == pullNamesSystem {
			return &InferenceOutput{Text: findings("a.go", line, "made up.")}, nil
		}
		return &InferenceOutput{Text: `{"findings":[],"points":[]}`}, nil
	}
	files := []pullFile{{Path: "a.go", Text: "@@ -1 +1 @@\n+" + line}}
	found, _, err := c.readPull(t.Context(), tk, files, files, "Read it.")
	if err != nil || len(found) != 1 || !strings.Contains(found[0].Problem, `made up. Used in the same place elsewhere: meta["a.b"], meta["a.c"]`) {
		t.Errorf("%+v %v", found, err)
	}
}

func TestMissingElements(t *testing.T) {
	dir := t.TempDir()
	writeAt(t, filepath.Join(dir, "web", "page.js"), `<button id="save-all" data-act="project-save">`)
	writeAt(t, filepath.Join(dir, "testing", "e2e", "old.py"), `click('[data-act="old-only"]')`)
	for line, want := range map[string]string{
		`await pg.click('[data-act="pj-save"]'); await pg.fill('#save-all', '1')`: "pj-save",
		`await pg.click("[data-act=project-save]"); await pg.click('#save-none')`: "save-none",
		`await pg.click("[data-act=project-save]"); assert x.locator("#ffaa00")`:  "",
		`await pg.click('[data-act="old-only"]'); await pg.click('#save-all')`:    "old-only",
		`await pg.click('#other-site')`:                                           "", // nothing of it is here
		`x = "[data-act=pj-save]" # save-all`:                                     "",
	} {
		got := missingElements(dir, []pullFile{{Path: "testing/e2e/new.py", Text: "@@ -1 +1 @@\n+    " + line}})
		if want == "" && len(got) != 0 || want != "" && (len(got) != 1 || !strings.Contains(got[0].Problem, `"`+want+`"`)) {
			t.Errorf("%s: %+v", line, got)
		}
	}
	if got := missingElements(dir, []pullFile{{Path: "web/new.js", Text: "+click('#save-none'); click('#save-all')"}}); len(got) != 0 {
		t.Error(got)
	}
}
