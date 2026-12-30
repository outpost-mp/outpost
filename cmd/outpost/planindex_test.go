package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// indexedProject is a project with many more names than an index has room for.
func indexedProject(t *testing.T) string {
	t.Helper()
	files := map[string]string{
		"app/share_links.go":      "// Read-only links to a task.\npackage app\n\nfunc MakeShareLink() {}\n",
		"app/share_links_test.go": "package app\n\nfunc TestShareLinks() {}\n",
		"zeta/last.go":            "package zeta\n\nfunc Last() { println(\"revoke the link\") }\n",
		"vendor/x/share.go":       "// Share links.\npackage x\n\nfunc ShareLink() {}\n",
		"vendor/y/other.go":       "package y\n",
	}
	for i := range 400 {
		files[fmt.Sprintf("app/part_number_%03d.go", i)] = fmt.Sprintf("// Part %d.\npackage app\n\nfunc Part%d() {}\n", i, i)
	}
	return writeTree(t, files)
}

func TestIndexStartsWithWhatTheRequestIsAbout(t *testing.T) {
	repo := indexedProject(t)
	const room = 6000
	got := plannerIndex(repo, "Project", "Let people revoke share links", buildIndex(repo), room)
	if len(got) > room+300 {
		t.Errorf("%d bytes", len(got))
	}
	top, folders, ok := strings.Cut(got, "All folders")
	first := strings.Split(top, "\n")[1]
	if !ok || !strings.HasPrefix(first, "app/share_links.go (") || !strings.Contains(top, "    func MakeShareLink()") || !strings.Contains(top, "zeta/last.go (") || strings.Contains(top, "part_number") {
		t.Errorf("top:\n%s", top)
	}
	for _, w := range []string{"\napp/ (402): ", "share_links.go", " not named\n", "\nvendor/ (2) … 2 not named\n", "\nzeta/ (1): last.go\n"} {
		if !strings.Contains(folders, w) {
			t.Errorf("no %q in\n%s", w, folders)
		}
	}
	if again := plannerIndex(repo, "Project", "Let people revoke share links", buildIndex(repo), room); again != got {
		t.Error("the same request gives another index: no cache would ever be hit")
	}
	if none := plannerIndex(repo, "Project", "", buildIndex(repo), room); !strings.HasPrefix(none, "Project index, too long to show whole. All folders") {
		t.Errorf("without a request: %.200s", none)
	}
}

func TestIndexTerms(t *testing.T) {
	if got := indexTerms("HTTPServer runs maxPlanTries, share_links a"); !slices.Equal(got, []string{"httpserver", "http", "server", "run", "maxplantrie", "max", "plan", "trie", "share_link", "share", "link"}) &&
		!slices.Equal(got, []string{"httpserver", "http", "server", "runs", "maxplantrie", "max", "plan", "trie", "share_link", "share", "link"}) {
		t.Errorf("%q", got)
	}
}

// A paid planner that asks for files: the second call sends the first one's text again, cut and marked at the same
// places, and what it reads from the cache is counted at its own price.
func TestPlannerCallsShareTheirCache(t *testing.T) {
	type block struct {
		Text  string         `json:"text"`
		Cache map[string]any `json:"cache_control"`
	}
	var calls [][]block
	answers := []string{`{"need_files":["m1.py"]}`, goodPlan}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content []block `json:"content"`
			} `json:"messages"`
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Error(err)
		}
		n := len(calls)
		calls = append(calls, body.Messages[0].Content)
		text, _ := json.Marshal(answers[min(n, 1)])
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"content":[{"type":"text","text":%s}],"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":10,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d}}`, text, 20000*(1-n), 20000*n)
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	r := newPlanRig(t)
	var err error
	if r.c.settings.AnthropicKeyEnc, err = r.c.encrypt("k"); err != nil {
		t.Fatal(err)
	}
	r.task.Seeded = true
	for i := range 80 {
		writeAt(t, filepath.Join(r.task.repoDir(), fmt.Sprintf("m%d.py", i)), "def f():\n"+strings.Repeat("    x = 1\n", 400))
	}
	r.task.Planner, r.task.ClaudeModel, r.task.CapUSD = "claude", defaultClaudeModel, 50
	r.c.planTask(shortCtx(t), r.task)
	if len(calls) != 2 || r.task.Plan == nil {
		t.Fatal(len(calls), r.logs())
	}
	a, b := calls[0], calls[1]
	if len(a) != 1 || a[0].Cache == nil || len(b) != 2 || b[0].Text != a[0].Text || b[0].Cache == nil || !strings.Contains(b[1].Text, "<<<FILE m1.py>>>") || b[1].Cache == nil {
		t.Errorf("%d and %d blocks", len(a), len(b))
	}
	want := usageCost(defaultClaudeModel, 200, 20, 20000, 20000)
	if d := r.task.CostUSD - want; d > 1e-9 || d < -1e-9 {
		t.Errorf("$%f, want $%f", r.task.CostUSD, want)
	}
	if !strings.Contains(r.logs(), "20,100 in (20,000 from the cache) / 10 out") {
		t.Error(r.logs())
	}
}

func TestAskingForFilesThatCannotBeShown(t *testing.T) {
	repo := writeTree(t, map[string]string{"a.py": strings.Repeat("x = 1\n", 500), "pic.bin": "a\x00b", "d/b.py": "y = 1\n", ".outpostignore": "secret/\n", "secret/k.py": "KEY = 'hidden'\n"})
	want := cleanWanted([]string{" ", "/", "a.py", "./a.py", "/d/", "pic.bin", "secret/k.py", "secret/", "../../etc/passwd", strings.Repeat("long", 5000)})
	got, again := moreFiles(repo, "", "x", want, 5000, 20000, 2)
	if !again || strings.Count(got, "<<<FILE a.py>>>") != 1 || !strings.Contains(got, "d/ index") || !strings.Contains(got, "Not a text file: pic.bin.") || !strings.Contains(got, "Not in the project: secret/k.py, secret, ../../etc/passwd, long") || strings.Contains(got, "hidden") || len(got) > 5500 {
		t.Errorf("%v, %d bytes: %s", again, len(got), got)
	}
	got, again = moreFiles(repo, "", "x", want, 5000, 1000, 2)
	if again || !strings.Contains(got, "There is no room to show: d/, a.py.") || !strings.Contains(got, "You cannot ask for more files") {
		t.Errorf("without room: %v %s", again, got)
	}
}

// An answer that has a plan is a plan, whatever else is in it, and costs no further call.
func TestAPlanThatAlsoAsksForFilesIsAPlan(t *testing.T) {
	r := newPlanRig(t, `{"need_files":["m1.py"],`+goodPlan[1:])
	r.bigProject(t)
	r.c.planTask(shortCtx(t), r.task)
	if len(r.asks) != 1 || r.task.Plan == nil {
		t.Error(len(r.asks), r.logs())
	}
}
