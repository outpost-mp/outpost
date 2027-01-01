package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestCommandRunsTests(t *testing.T) {
	tests := []struct {
		command string
		testCmd string
		want    bool
	}{
		{"sh testing/node_check.sh", "go test ./...", true},
		{"go test ./cmd/outpost -run TestX", "sh testing/node_check.sh", true},
		{"cd web && npm test", "", false},
		{"FOO=1 .venv/bin/python -m pytest tests/test_a.py -q", "", false},
		{"./check.sh unit", "./check.sh", true},
		{"go vet ./...", "sh testing/node_check.sh", false},
		{"sleep 600", "sh testing/node_check.sh", false},
		{"ls tests", "sh testing/node_check.sh", false},
		{"cat tests/test_a.py", "sh testing/node_check.sh", false},
		{"grep -r \"go test\" .", "sh testing/node_check.sh", false},
		{"echo 'sh testing/node_check.sh'", "sh testing/node_check.sh", false},
		{"pip install pytest", "sh testing/node_check.sh", false},
	}

	for _, tt := range tests {
		got := commandRunsTests(tt.command, tt.testCmd)
		if got != tt.want {
			t.Errorf("commandRunsTests(%q, %q) = %v, want %v", tt.command, tt.testCmd, got, tt.want)
		}
	}
}

func TestAgentCommandLimit(t *testing.T) {
	tk := agentTask(t, map[string]string{})
	tk.TestMinutes = 30

	a := (&Controller{}).newAgent(tk, "", "Fix", "sys", "user", "", []agentTool{toolRun})
	a.testTime = 0

	// Test with TestMinutes 30
	limit, apart := a.commandLimit(true)
	if limit != 30*time.Minute || !apart {
		t.Errorf("commandLimit(true) with TestMinutes=30: got %v, %v, want 30m, true", limit, apart)
	}

	limit, apart = a.commandLimit(false)
	if limit != agentRunLimit || apart {
		t.Errorf("commandLimit(false) with TestMinutes=30: got %v, %v, want 5m, false", limit, apart)
	}

	// Test with TestMinutes 0
	tk.TestMinutes = 0
	a.testTime = 0

	limit, apart = a.commandLimit(true)
	if limit != testTimeout || !apart {
		t.Errorf("commandLimit(true) with TestMinutes=0: got %v, %v, want 10m, true", limit, apart)
	}

	// Test with existing testTime
	a.testTime = tk.agentTestBudget()
	limit, apart = a.commandLimit(true)
	if limit != agentRunLimit || apart {
		t.Errorf("commandLimit(true) with existing testTime: got %v, %v, want 5m, false", limit, apart)
	}

	// Test with active time close to limit
	a.active = a.limit - time.Minute
	limit, apart = a.commandLimit(false)
	if limit != time.Minute || apart {
		t.Errorf("commandLimit(false) with active time near limit: got %v, %v, want 1m, false", limit, apart)
	}
}

func TestLongTestRunIsNotWorkingTime(t *testing.T) {
	tk := agentTask(t, map[string]string{})
	tk.TestMinutes = 30

	a := (&Controller{}).newAgent(tk, "", "Fix", "sys", "user", "", []agentTool{toolRun})
	a.limit = 100 * time.Millisecond
	a.runFn = func(ctx context.Context, command string) string {
		time.Sleep(300 * time.Millisecond)
		a.testTime += 300 * time.Millisecond
		return "exit code 0\n"
	}

	// Mock the step function to return a run call and then a done response
	stepCalled := false
	a.step = func(ctx context.Context, _ llmRequest) (*llmResponse, error) {
		if !stepCalled {
			stepCalled = true
			return &llmResponse{
				Calls: []toolCall{call("r", "run", `{"command":"go test ./..."}`)},
			}, nil
		}
		return &llmResponse{Text: "done"}, nil
	}

	ctx := context.Background()
	err := a.loop(ctx)
	if err != nil {
		t.Fatalf("loop failed: %v", err)
	}

	if a.Stopped != "" {
		t.Errorf("a.Stopped = %q, want empty", a.Stopped)
	}
	if a.Summary != "done" {
		t.Errorf("a.Summary = %q, want 'done'", a.Summary)
	}
	if a.active >= a.limit {
		t.Errorf("a.active = %v >= a.limit = %v", a.active, a.limit)
	}
}

func TestAgentToldItsLimits(t *testing.T) {
	tk := agentTask(t, map[string]string{})
	tk.TestMinutes = 30

	a := (&Controller{}).newAgent(tk, "", "Fix", "sys", "user", "", []agentTool{toolRun})
	user := a.user
	if !contains(user, "5 minutes") || !contains(user, "30 minutes") || !contains(user, "90 minutes") {
		t.Errorf("user string should contain time limits: %q", user)
	}

	a2 := (&Controller{}).newAgent(tk, "", "Fix", "sys", "user", "", []agentTool{})
	user2 := a2.user
	if contains(user2, "5 minutes") || contains(user2, "30 minutes") || contains(user2, "90 minutes") {
		t.Errorf("user string should not contain time limits when run tool is absent: %q", user2)
	}
}

func TestLongTestNoteUsesProjectLimit(t *testing.T) {
	tk := agentTask(t, map[string]string{})
	tk.TestMinutes = 30

	// Set testTook directly since it's unexported
	tk.testTook = 16 * time.Minute
	note := tk.longTestNote()
	if note != "" {
		t.Errorf("longTestNote with 16m should return empty, got %q", note)
	}

	tk.testTook = 25 * time.Minute
	note = tk.longTestNote()
	if !contains(note, "do not run it whole") || !contains(note, "30m0s") {
		t.Errorf("longTestNote with 25m should contain hint and limit: %q", note)
	}

	tk.TestMinutes = 0
	tk.testTook = 7 * time.Minute
	note = tk.longTestNote()
	if note != "" {
		t.Errorf("longTestNote with TestMinutes=0 and 7m should return empty, got %q", note)
	}

	tk.testTook = 9 * time.Minute
	note = tk.longTestNote()
	if note == "" {
		t.Errorf("longTestNote with TestMinutes=0 and 9m should return hint, got empty")
	}
}

func contains(s, substr string) bool {
	return strings.Contains(s, substr)
}
