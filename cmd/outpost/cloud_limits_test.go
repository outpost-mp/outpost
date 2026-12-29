package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFitOutput(t *testing.T) {
	// $0.01 of input and $20 per million output tokens (Opus 5.6).
	est := func(n int) float64 { return 0.01 + float64(n)*20/1e6 }
	for _, k := range []struct {
		name       string
		want, need int
		room       float64
		out        int
		ok         bool
	}{
		{"room for all of it", 32000, 8000, 2, 32000, true},
		{"no monthly cap", 32000, 8000, math.Inf(1), 32000, true},
		{"cut to what there is room for", 32000, 8000, 0.41, 20000, true},
		{"too little for a plan", 32000, 8000, 0.07, 8000, false},
		{"nothing left", 32000, 8000, 0, 8000, false},
		{"a short call needs only what it asks for", 1000, 8000, 0.04, 1000, true},
	} {
		out, cost, ok := fitOutput(est, k.want, k.need, k.room)
		if ok != k.ok || out < k.out-1 || out > k.out {
			t.Errorf("%s: %d, %v (want %d, %v)", k.name, out, ok, k.out, k.ok)
		}
		if ok && cost > k.room+1e-9 {
			t.Errorf("%s: the call may cost %v with %v left", k.name, cost, k.room)
		}
	}
}

// stopStub answers planner calls with the given stop reasons in turn (the last for ever) and notes each max_tokens.
func stopStub(t *testing.T, stops ...string) *[]int {
	t.Helper()
	var mu sync.Mutex
	sent := &[]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Max int `json:"max_tokens"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		*sent = append(*sent, body.Max)
		stop := stops[min(len(*sent), len(stops))-1]
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"content":[{"type":"text","text":"{"}],"stop_reason":%q,"usage":{"input_tokens":100,"output_tokens":%d}}`, stop, body.Max)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	return sent
}

func cloudTask(t *testing.T, capUSD float64) (*Controller, *Task) {
	t.Helper()
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}}
	enc, err := c.encrypt("k")
	if err != nil {
		t.Fatal(err)
	}
	c.settings = defaultSettings()
	c.settings.AnthropicKeyEnc = enc
	tk := &Task{ID: "t1", dir: t.TempDir(), Planner: "claude", ClaudeModel: "claude-opus-5-6", CapUSD: capUSD,
		Status: "planning", Prompt: "a small web app", resume: make(chan struct{}, 1)}
	c.tasks[tk.ID] = tk
	return c, tk
}

// A plan has all the room a model writes from the start, so one that is cut is not asked for, and paid for, again.
func TestCutCloudPlanIsNotPaidForTwice(t *testing.T) {
	sent := stopStub(t, "max_tokens")
	c, tk := cloudTask(t, 10)
	c.planTask(context.Background(), tk)
	if len(*sent) != 1 || (*sent)[0] != cloudPlanOut {
		t.Fatalf("max_tokens sent: %v", *sent)
	}
}

// A refusal would be given again, and paid for again.
func TestRefusedCloudPlanIsAskedOnce(t *testing.T) {
	sent := stopStub(t, "refusal")
	c, tk := cloudTask(t, 10)
	c.planTask(context.Background(), tk)
	if len(*sent) != 1 {
		t.Fatalf("max_tokens sent: %v", *sent)
	}
}

func TestCutAndEmptyReasons(t *testing.T) {
	for _, tc := range []struct {
		r    llmResponse
		want string
	}{
		{llmResponse{Cut: true, StopReason: "max_tokens", Limit: 20000}, "20,000 tokens"},
		{llmResponse{Cut: true, ModelMax: 64000}, "64,000 tokens"},
		{llmResponse{Cut: true, Afford: 1234}, "credit paid for only 1,234"},
		{llmResponse{Cut: true, StopReason: "model_context_window_exceeded", Limit: 9}, "context window"},
		{llmResponse{Cut: true}, "length limit"},
	} {
		if got := cutReason(&tc.r); !strings.Contains(got, tc.want) {
			t.Errorf("%+v: %q has no %q", tc.r, got, tc.want)
		}
	}
	if got := paidEmptyReason(&llmResponse{Cut: true, StopReason: "model_context_window_exceeded"}); !strings.Contains(got, "context window") {
		t.Errorf("a full context: %q", got)
	}
}

// Under a cap that has no room for more than the cut answer got, the task pauses; it does not pay for the same again.
func TestCutCloudPlanPausesAtCap(t *testing.T) {
	sent := stopStub(t, "max_tokens")
	c, tk := cloudTask(t, 0.30) // Opus: 0.30 pays for some 14,900 tokens
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.planTask(ctx, tk) }()
	waitFor(t, func() bool { tk.mu.Lock(); defer tk.mu.Unlock(); return tk.Status == "paused_cap" })
	cancel()
	<-done
	if len(*sent) != 1 || (*sent)[0] < planNeed || (*sent)[0] >= cloudPlanOut {
		t.Fatalf("max_tokens sent: %v", *sent)
	}
	if tk.CostUSD > tk.CapUSD {
		t.Fatalf("spent %v of a %v cap", tk.CostUSD, tk.CapUSD)
	}
}

// A cap too small for any plan pauses before anything is paid.
func TestCapTooSmallForAPlan(t *testing.T) {
	sent := stopStub(t, "end_turn")
	c, tk := cloudTask(t, 0.07)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.planTask(ctx, tk) }()
	waitFor(t, func() bool { tk.mu.Lock(); defer tk.mu.Unlock(); return tk.Status == "paused_cap" })
	cancel()
	<-done
	if len(*sent) != 0 || tk.CostUSD != 0 {
		t.Fatalf("calls %v, spent %v", *sent, tk.CostUSD)
	}
}

// Stopping a task while a paid call streams counts what the stream had reported.
func TestStoppedCallIsCounted(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":5000}}}\n\n")
		io.WriteString(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"part\"}}\n\n")
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	c, tk := cloudTask(t, 10)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.plannerCall(ctx, tk, llmRequest{System: "s", User: "u", MaxTokens: 100, Label: "Planning"})
		done <- err
	}()
	<-started
	time.Sleep(100 * time.Millisecond) // for the client to have read the two events
	cancel()
	if err := <-done; err != errCancelled {
		t.Fatal(err)
	}
	if tk.ClaudeIn != 5000 || tk.CostUSD < 0.02 {
		t.Fatalf("counted %d tokens, $%v", tk.ClaudeIn, tk.CostUSD)
	}
}

// A plan of Outpost's own with a Go project that has no tests only builds it, says so, and runs the tests that a fix
// round adds.
func TestCompileCheckIsNotPassingTests(t *testing.T) {
	for _, x := range []struct {
		name   string
		runs   []ExecOutput
		fix    string
		status string
		last   string
		says   string
	}{
		{"no tests", []ExecOutput{{}}, "", "skipped", "go vet ./...", "The code compiles"},
		{"a fix round adds one", []ExecOutput{{ExitCode: 1, StderrTail: "vet: broken"}, {StdoutTail: "ok"}},
			"<<<FILE db_test.go>>>\npackage db\n<<<END>>>", "passed", "go vet ./... && go test ./...", "tests pass"},
	} {
		r := newFixRig(t, x.runs, []string{x.fix})
		r.c.nodes["n1"].Hello.Tools = []ToolInfo{{Name: "go", Path: "/usr/bin/go"}}
		repo := r.task.repoDir()
		os.Remove(filepath.Join(repo, "test_dice.py"))
		os.Remove(filepath.Join(repo, "dice.py"))
		writeAt(t, filepath.Join(repo, "go.mod"), "module db\n")
		writeAt(t, filepath.Join(repo, "db.go"), "package db\n")
		r.task.Plan.Fallback, r.task.Plan.TestCommand = true, ""
		r.c.testAndFix(shortCtx(t), r.task)
		_, tests, _ := r.state()
		if tests != x.status || len(r.cmds) != len(x.runs) || !strings.Contains(r.cmds[len(r.cmds)-1], x.last) || !strings.Contains(resultText(r.task), x.says) {
			t.Errorf("%s: tests %q, ran %q, says %q\n%s", x.name, tests, r.cmds, resultText(r.task), r.logs())
		}
	}
}
