package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"outpost/internal/llm"
)

func TestAdvisorChoiceIsKeptOnlyWhenWellFormed(t *testing.T) {
	long := "model:" + strings.Repeat("x", 294)
	for in, want := range map[string]string{
		" model:qwen ": "model:qwen", "claude:claude-opus-5-6": "claude:claude-opus-5-6", "openrouter:a/b": "openrouter:a/b",
		"model:": "", "claude:  ": "", "qwen": "", "": "", " off ": "off", long: long, long + "x": "",
	} {
		if got := normAdvisor(in); got != want {
			t.Errorf("%.30q became %.30q, want %.30q", in, got, want)
		}
	}
	for _, c := range []struct {
		choice, model string
		same          bool
	}{
		{"model:Qwen", "qwen", true}, {"model:qwen", "other", false}, {"model:qwen", "", false}, {"model:", "", false},
		{"claude:claude-opus-5-6", "claude-opus-5-6", true}, {"claude:claude-opus-5-6", "Claude Opus 5.6", true}, {"claude:claude-opus-5-6", "Claude Opus 5.5", false},
	} {
		if advisorIs(c.choice, c.model) != c.same {
			t.Errorf("%s and %q: same is not %v", c.choice, c.model, c.same)
		}
	}
}

// localAdvisor is a cluster whose node "n" runs the advisor "m" with a context of 4096.
func localAdvisor(t *testing.T, answer func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error)) *Controller {
	t.Helper()
	c := chatController(t)
	c.settings.Advisor = "model:m"
	c.liveLocked("n").conn = &nodeConn{}
	c.inferStub = func(ctx context.Context, _ string, spec InferenceSpec) (*InferenceOutput, error) {
		return answer(ctx, spec)
	}
	return c
}

func (c *Controller) heldBy(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peekLiveLocked(id).reserved
}

func TestLocalAdviceFitsTheModelAndFreesTheNode(t *testing.T) {
	text, fail := "  Use a map.  ", error(nil)
	var got InferenceSpec
	var c *Controller
	c = localAdvisor(t, func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		got = spec
		if left, ok := ctx.Deadline(); !ok || time.Until(left) > adviceLimit {
			t.Error("the call has no time limit")
		}
		if c.heldBy("n") != 1 {
			t.Errorf("%d slots held during the call", c.heldBy("n"))
		}
		return &InferenceOutput{Text: text}, fail
	})
	room, started := 0, 0
	ask := adviceAsk{system: "Be brief.", job: "advice", wait: time.Minute, skip: "small", onNode: func() { started++ },
		user: func(n int) string { room = n; return "the question" }}
	a, err := c.advise(t.Context(), ask)
	if err != nil || a.Text != "Use a map." || a.Model != "m" || a.Node != "gpu-box" || a.Cost != 0 || started != 1 {
		t.Fatalf("%+v %v, started %d times", a, err, started)
	}
	if got.Params.MaxTokens != 4096/3 || len(got.Messages) != 2 || got.Messages[0].Content != "Be brief." || got.Messages[1].Content != "the question" {
		t.Errorf("the model was sent %+v", got)
	}
	if want := (4096-4096/3)*3 - len("Be brief.") - 1500; room != want {
		t.Errorf("room for a question of %d characters, want %d", room, want)
	}

	c.nodes["n"].LoadPrefs.Ctx = 100000
	ask.onNode = nil
	text = strings.Repeat("é", maxAdvice+5)
	if a, err = c.advise(t.Context(), ask); err != nil || a.Text != strings.Repeat("é", maxAdvice) && !strings.HasPrefix(a.Text, strings.Repeat("é", maxAdvice-1)) || len([]rune(a.Text)) > maxAdvice+1 {
		t.Errorf("a long answer: %v", err)
	}
	if got.Params.MaxTokens != adviceMaxOut {
		t.Errorf("up to %d tokens asked for", got.Params.MaxTokens)
	}
	text = " \n "
	if _, err = c.advise(t.Context(), ask); err == nil || !strings.Contains(err.Error(), "gave no advice") {
		t.Errorf("an empty answer: %v", err)
	}
	fail = context.DeadlineExceeded
	if _, err = c.advise(t.Context(), ask); err == nil || !strings.Contains(err.Error(), "took longer than 6 minutes") {
		t.Errorf("too slow: %v", err)
	}
	fail = errors.New("the node went away")
	if _, err = c.advise(t.Context(), ask); err == nil || err.Error() != "the node went away" {
		t.Errorf("a fault: %v", err)
	}
	if n := c.heldBy("n"); n != 0 {
		t.Errorf("%d slots are still held: the node takes no other work", n)
	}
	ask.skip = "M"
	if _, err = c.advise(t.Context(), ask); !errors.Is(err, errAdvisorSame) {
		t.Errorf("the model was asked about itself: %v", err)
	}
	c.settings.Advisor = advisorOff
	if _, err = c.advise(t.Context(), ask); !errors.Is(err, errNoAdvisor) {
		t.Errorf("no advisor: %v", err)
	}
}

// paidAdvisor is a cluster with keys for both clouds; calls counts what was sent and body is the last request.
func paidAdvisor(t *testing.T, claude, openRouter http.HandlerFunc) *Controller {
	t.Helper()
	c := chatController(t)
	for env, h := range map[string]http.HandlerFunc{"OUTPOST_ANTHROPIC_URL": claude, "OUTPOST_OPENROUTER_URL": openRouter} {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		t.Setenv(env, srv.URL)
	}
	saveKey(t, c, "good")
	c.settings.OpenRouterKeyEnc = c.settings.AnthropicKeyEnc
	c.settings.Advisor = "claude:claude-opus-5-6"
	old := llm.OpenRouterModels
	llm.OpenRouterModels = &llm.ORCatalog{}
	t.Cleanup(func() { llm.OpenRouterModels = old })
	return c
}

func TestPaidAdviceRespectsWhoMayPayAndTheCaps(t *testing.T) {
	var claude, router atomic.Int32
	var body map[string]any
	code := 200
	c := paidAdvisor(t, func(w http.ResponseWriter, r *http.Request) {
		claude.Add(1)
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		w.WriteHeader(code)
		if code != 200 {
			_, _ = w.Write([]byte(`{"error":{"message":"bad request"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"Use a map."}],"stop_reason":"end_turn","usage":{"input_tokens":1000,"output_tokens":1000}}`))
	}, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = w.Write([]byte(`{"data":[{"id":"v/m","name":"Vendor M","context_length":100000,"pricing":{"prompt":"0.001","completion":"0.001"}}]}`))
			return
		}
		router.Add(1)
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		_, _ = w.Write([]byte(`{"model":"v/m","choices":[{"message":{"content":"Use a list."},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"cost":0.25}}`))
	})
	asked, started := 0, 0
	ask := adviceAsk{uid: "u1", id: "chat1", title: "My chat", system: "Be brief.", user: func(int) string { asked++; return "the question" }, onNode: func() { started++ }}
	refused := func(what, why string) {
		t.Helper()
		before := claude.Load() + router.Load()
		if a, err := c.advise(t.Context(), ask); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %+v, %v", what, a, err)
		}
		if claude.Load()+router.Load() != before {
			t.Errorf("%s: the paid model was asked", what)
		}
	}

	c.users = []*User{{ID: "u1", Name: "kim", Role: "user"}}
	refused("an account without paid models", "may not use paid models")
	if asked != 0 || started != 0 {
		t.Error("the question was put together for somebody who may not ask it")
	}
	c.users[0].Paid = true
	c.settings.MonthlyCapUSD = 1000 // spending is only added up with a cap
	a, err := c.advise(t.Context(), ask)
	if err != nil || a.Text != "Use a map." || a.Model != "Claude Opus 5.6" || a.Node != "" || started != 1 {
		t.Fatalf("%+v %v, started %d times", a, err, started)
	}
	if want := (1000*4 + 1000*20) / 1e6; a.Cost < want*0.999 || a.Cost > want*1.001 {
		t.Errorf("cost $%f, want $%f", a.Cost, want)
	}
	if _, spent := c.monthlyCap(); spent != a.Cost {
		t.Errorf("$%f is on the books for a call of $%f", spent, a.Cost)
	}
	if body["model"] != "claude-opus-5-6" || body["max_tokens"] != float64(cloudShortOut) {
		t.Errorf("sent %v", body)
	}

	c.settings.MonthlyCapUSD = 0.025 // one more would pass it
	refused("the monthly cap", "monthly spending cap")
	c.settings.MonthlyCapUSD = 0
	ask.capUSD = 0.001
	refused("the caller's cap", "pass the spending cap")
	ask.capUSD = 1
	if _, err = c.advise(t.Context(), ask); err != nil {
		t.Errorf("under the caller's cap: %v", err)
	}
	code = 400
	refusedBy := claude.Load()
	if _, err = c.advise(t.Context(), ask); err == nil || !strings.Contains(err.Error(), "bad request") || claude.Load() != refusedBy+1 {
		t.Errorf("a refusal by Claude: %v", err)
	}

	// The same rules on OpenRouter, whose prices come from its own list.
	n := claude.Load()
	c.settings.Advisor = "openrouter:v/m"
	ask.capUSD, ask.onNode = 0.5, nil
	refused("the caller's cap on OpenRouter", "pass the spending cap")
	ask.capUSD = 100
	a, err = c.advise(t.Context(), ask)
	if err != nil || a.Text != "Use a list." || a.Cost != 0.25 || a.Model != "Vendor M via OpenRouter" || body["model"] != "v/m" {
		t.Errorf("OpenRouter: %+v %v, sent %v", a, err, body["model"])
	}
	if claude.Load() != n {
		t.Error("Claude was asked in place of OpenRouter")
	}
}
