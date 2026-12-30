package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Small faults found by reading the whole repository (2026-12-29): spending, tasks and tools.

// Spending put back from a month that has not come yet keeps its project and its provider.
func TestSpendingFromAFutureMonthStaysWithItsProject(t *testing.T) {
	now := time.Date(2027, 3, 10, 12, 0, 0, 0, time.UTC)
	l := &spendLedger{path: filepath.Join(t.TempDir(), "spend.json"), Months: map[string]*spendMonth{
		"2027-03": {Days: map[string]*spendDay{}, Tasks: map[string]*spendTask{"t": {USD: 1, ClaudeUSD: 1}}, Projects: map[string]float64{"p1": 1}},
		"2027-07": {Days: map[string]*spendDay{}, Tasks: map[string]*spendTask{"t": {USD: 3, ClaudeUSD: 2, ORUSD: 1}}, Projects: map[string]float64{"p1": 3}},
	}}
	l.tidyFuture(now)
	if got := l.projectTotal("p1", now); got != 4 {
		t.Errorf("the project's month: %v", got)
	}
	if got := l.Months["2027-03"].Tasks["t"]; got.USD != 4 || got.ClaudeUSD != 3 || got.ORUSD != 1 {
		t.Errorf("%+v", got)
	}
}

// The visual review is told what is asked now, not what the task was first asked.
func TestVisualReviewJudgesAgainstTheCurrentRequest(t *testing.T) {
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = string(b)
		writeJSON(w, 200, map[string]any{"content": []map[string]string{{"type": "text", "text": "<<<OK>>>"}}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	c := newShotController("unused")
	c.dataDir = t.TempDir()
	enc, err := c.encrypt("test-key")
	if err != nil {
		t.Fatal(err)
	}
	c.settings.AnthropicKeyEnc = enc
	tk := shotTask(t)
	tk.Status, tk.Prompt, tk.CapUSD, tk.ClaudeModel, tk.Round = "running", "a page with a red heading", 5, "claude-sonnet-5-5", 2
	tk.Messages = []TaskMessage{{Role: "user", Kind: "text", Text: "a page with a red heading", Round: 1}, {Role: "user", Kind: "text", Text: "make the heading blue", Round: 2}}
	os.MkdirAll(tk.shotsDir(), 0o755)
	os.WriteFile(filepath.Join(tk.shotsDir(), "d.png"), []byte("png"), 0o600)
	if _, _, err := c.reviewShots(context.Background(), tk, &Plan{Title: "Page"}, []Shot{{Page: "index.html", Desktop: "d.png"}}, 1); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sent, "make the heading blue") || strings.Contains(sent, "a page with a red heading") {
		t.Errorf("sent: %s", sent)
	}
}

// Picking another version by hand says anew what the result lost.
func TestPickingAVersionNotesWhatIsLost(t *testing.T) {
	c, p, a, _ := sharedFiles(t)
	big := strings.Repeat("a line of the program that matters a great deal to somebody\n", 200)
	writeAt(t, filepath.Join(p.repoDir(), "app.py"), big)
	a.Plan = &Plan{Title: "x", Subtasks: []PlanSubtask{{ID: "s1", Title: "x", Files: []string{"app.py"}}}}
	a.Subtasks = []*SubtaskState{{ID: "s1", Status: "done", BestOfN: 2, BestOfRound: 1}}
	wrote(t, a, "app.py", big+"one more\n")
	if err := a.saveBonRecord(&bonRecord{Sub: "s1", Title: "x", Round: 1, Files: []string{"app.py"}, Winner: "A",
		Cands: []bonRecordCand{{Label: "A", Files: map[string]string{"app.py": big + "one more\n"}}, {Label: "B", Files: map[string]string{"app.py": "B\n"}}}}); err != nil {
		t.Fatal(err)
	}
	if code, msg := askTask(c.handleBestOfPick, "a", "", `{"label":"B"}`, "sid", "s1"); code != 200 {
		t.Fatalf("pick: %d %s", code, msg)
	}
	if len(a.Losses) != 1 {
		t.Errorf("losses: %+v", a.Losses)
	}
}

// A setup step that leaves a here-document open does not take the test command into it.
func TestOpenHereDocumentDoesNotSwallowTheTests(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh")
	}
	for _, setup := range []string{"cat > conf.ini <<EOF\nx = 1", "cat > conf.ini <<-'END'\n\tx = 1\n", "true; cat <<A <<B\n1\nA\n2"} {
		script := shSteps([]string{setup, "echo ran > ran; false"})
		cmd := exec.Command("sh", "-c", script)
		cmd.Dir = t.TempDir()
		err := cmd.Run()
		if _, statErr := os.Stat(filepath.Join(cmd.Dir, "ran")); statErr != nil || err == nil {
			t.Errorf("%q: run %v, the test command: %v", setup, err, statErr)
		}
	}
	for _, fine := range []string{"cat > f <<EOF\nx\nEOF", "echo $((1<<3))", "echo '<<EOF'", "true # <<EOF", "cat <<< word", "echo $((x<<y))"} {
		if got := closeHereDocs(fine); got != fine {
			t.Errorf("%q became %q", fine, got)
		}
	}
}

// A chat that is deleted is no longer remembered as one to leave alone.
func TestForgottenChatLeavesTheRecallList(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	c.recallIx.leaveAlone("chat_1", time.Now())
	c.recallForget("chat_1")
	if len(c.recallIx.failed) != 0 {
		t.Errorf("kept: %v", c.recallIx.failed)
	}
}

// A background skill that cannot be saved stays as it was.
func TestBackgroundSkillThatCannotBeSavedIsUnchanged(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0o600)
	s := &bgStore{path: filepath.Join(file, "skills", "background.json"), edits: map[string]bgEdit{}}
	text := "new words"
	if _, err := s.set("x", "admin", &text, nil, false); err == nil {
		t.Fatal("saved under a file")
	}
	if got := s.get("x"); got.Text != "" {
		t.Errorf("kept: %+v", got)
	}
}

// Completion offers every tool that "launch" takes.
func TestLaunchCompletionHasEveryTool(t *testing.T) {
	for tool := range launchTools {
		if !slices.Contains(cliCommands["launch"], tool) {
			t.Errorf("%s is missing", tool)
		}
	}
}
