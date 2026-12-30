package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"outpost/internal/llm"
)

// awayStub answers as Claude would while it cannot be used, until mended.
func awayStub(t *testing.T, status int, body string) (*atomic.Int32, *atomic.Bool) {
	t.Helper()
	calls, mended := &atomic.Int32{}, &atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !mended.Load() {
			w.WriteHeader(status)
			w.Write([]byte(body))
			return
		}
		w.Write([]byte(`{"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1000,"output_tokens":100}}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	return calls, mended
}

func awayTask(t *testing.T, status string) (*Controller, *Task) {
	t.Helper()
	c := testController(t)
	c.settings = defaultSettings()
	saveKey(t, c, "k")
	tk := &Task{ID: "t1", dir: t.TempDir(), Planner: "claude", ClaudeModel: "claude-sonnet-5-5", CapUSD: 10, Status: status, resume: make(chan struct{}, 1)}
	c.tasks[tk.ID] = tk
	return c, tk
}

func planCall(ctx context.Context, c *Controller, tk *Task) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := c.plannerCall(ctx, tk, llmRequest{System: "s", User: "u", MaxTokens: 100, Label: "Fix round 1"})
		done <- err
	}()
	return done
}

func (t *Task) pausedAs(kind string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Status == "paused_cap" && t.CapKind == kind && t.PausedWhy != ""
}

// A task whose Claude call is refused for lack of credit waits instead of failing, and Resume sends that one call again.
func TestTaskPausesWhenClaudeHasNoCredit(t *testing.T) {
	for name, refusal := range map[string]struct {
		status int
		body   string
	}{
		"credit":      {400, `{"error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`},
		"billing":     {402, `{"error":{"type":"billing_error","message":"There is a problem with your payment."}}`},
		"spend limit": {429, `{"error":{"type":"rate_limit_error","message":"You have reached your API usage limits.","details":{"error_code":"enforced_spend_limit_reached"}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			calls, mended := awayStub(t, refusal.status, refusal.body)
			c, tk := awayTask(t, "running")
			done := planCall(context.Background(), c, tk)
			waitFor(t, func() bool { return tk.pausedAs("credit") || len(done) > 0 })
			if len(done) > 0 {
				t.Fatalf("the call gave up instead of waiting: %v", <-done)
			}
			if n := calls.Load(); n != 1 {
				t.Fatalf("an account without credit was asked %d times", n)
			}
			mended.Store(true)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/api/tasks/t1/resume", strings.NewReader(""))
			req.SetPathValue("id", tk.ID)
			c.handleResumeTask(rec, req)
			if rec.Code != 200 {
				t.Fatalf("resume: %d %s", rec.Code, rec.Body)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			tk.mu.Lock()
			defer tk.mu.Unlock()
			if tk.Status != "running" || tk.CapKind != "" || tk.PausedWhy != "" || calls.Load() != 2 || tk.ClaudeCalls != 1 {
				t.Fatalf("after Resume: status %q, kind %q, why %q, %d calls, %d counted", tk.Status, tk.CapKind, tk.PausedWhy, calls.Load(), tk.ClaudeCalls)
			}
		})
	}
}

// Claude being down is waited out: the task asks again by itself.
func TestTaskTriesClaudeAgainWhenItWasDown(t *testing.T) {
	defer func(w func(int) time.Duration, s time.Duration) { awayWait, llm.RetryStep = w, s }(awayWait, llm.RetryStep)
	llm.RetryStep = time.Millisecond
	awayWait = func(int) time.Duration { return 10 * time.Millisecond }
	calls, mended := awayStub(t, 529, `{"error":{"type":"overloaded_error","message":"Overloaded"}}`)
	c, tk := awayTask(t, "planning")
	done := planCall(context.Background(), c, tk)
	waitFor(t, func() bool { return calls.Load() > 12 }) // two full rounds of tries, and on
	mended.Store(true)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	tk.mu.Lock()
	defer tk.mu.Unlock()
	said := 0
	for _, e := range tk.Events {
		if strings.HasPrefix(e.Text, "Paused:") {
			said++
		}
	}
	if tk.Status != "planning" || said != 1 {
		t.Fatalf("status %q, said it paused %d times", tk.Status, said)
	}
}

// Stop ends a waiting call, a finished task is not turned into a paused one, and other errors still end the call.
func TestPauseForAwayLimits(t *testing.T) {
	awayStub(t, 400, `{"error":{"message":"Your credit balance is too low"}}`)
	c, tk := awayTask(t, "running")
	ctx, cancel := context.WithCancel(context.Background())
	done := planCall(ctx, c, tk)
	waitFor(t, func() bool { return tk.pausedAs("credit") })
	cancel()
	if err := <-done; err != errCancelled {
		t.Fatalf("Stop: %v", err)
	}
	c, tk = awayTask(t, "done")
	if err := <-planCall(context.Background(), c, tk); err == nil || tk.Status != "done" {
		t.Fatalf("a finished task: %v, status %q", err, tk.Status)
	}
	awayStub(t, 401, `{"error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
	c, tk = awayTask(t, "running")
	if err := <-planCall(context.Background(), c, tk); err == nil || tk.Status != "running" {
		t.Fatalf("a bad key: %v, status %q", err, tk.Status)
	}
}

// What a restart keeps of a paused task never resumes by itself: the planner is paid.
func TestPausedForCreditSurvivesAsItIs(t *testing.T) {
	tk := &Task{Planner: "claude", PausedFrom: "paused_cap", CapKind: "credit", PausedWhy: "why"}
	if autoResumeEligible(tk) {
		t.Fatal("a restart must not spend")
	}
	b, _ := json.Marshal(tk)
	if !strings.Contains(string(b), `"paused_why":"why"`) {
		t.Fatalf("%s", b)
	}
}

// A Stop that comes while a call is about to pause is not written over with "paused".
func TestStopIsNotOverwrittenByAPause(t *testing.T) {
	c, tk := awayTask(t, "cancelled")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.pauseAndWait(ctx, tk, llm.AwayCredit, 0, awayNote{why: "why"}, func() { t.Error("announced") }); err != errCancelled {
		t.Fatalf("got %v", err)
	}
	if tk.Status != "cancelled" || tk.PausedFrom != "" || len(tk.capWaiting) != 0 {
		t.Fatalf("status %q from %q", tk.Status, tk.PausedFrom)
	}
}

// Of several waiting calls, the reason shown is that of one that needs the person, and it follows who still waits.
func TestPauseShowsTheReasonThatNeedsThePerson(t *testing.T) {
	tk := &Task{capWaiting: map[int]string{1: "down", 2: "down", 3: ""}, awayNotes: map[int]awayNote{1: {why: "by itself", self: true}, 2: {why: "press Resume"}}}
	for _, want := range []struct{ kind, why string }{{"down", "press Resume"}, {"down", "by itself"}, {"", ""}} {
		tk.showPauseLocked()
		if tk.CapKind != want.kind || tk.PausedWhy != want.why {
			t.Fatalf("shows %q %q, want %v", tk.CapKind, tk.PausedWhy, want)
		}
		if want.why == "press Resume" {
			delete(tk.capWaiting, 2)
			delete(tk.awayNotes, 2)
		} else {
			delete(tk.capWaiting, 1)
			delete(tk.awayNotes, 1)
		}
	}
}
