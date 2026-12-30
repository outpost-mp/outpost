package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// readReply reads a reply exactly as a server sent it.
func readReply(o chatStreamOpts, body io.Reader) (out *InferenceOutput, e *ErrInfo, said, thought string) {
	o.model, o.start = "m", time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out, e = readChatStream(context.Background(), ctx, cancel, body, o, func(reasoning bool, text string) {
		if reasoning {
			thought += text
		} else {
			said += text
		}
	}, nil, nil)
	return
}

func piece(text string) string {
	b, _ := json.Marshal(text)
	return `data: {"choices":[{"delta":{"content":` + string(b) + `}}]}` + "\n\n"
}

// Replies that are not quite what the API says, but have an answer in them.
func TestOddRepliesAreRead(t *testing.T) {
	for name, tc := range map[string]struct{ body, text, think, call string }{
		"no space after data": {body: `data:{"choices":[{"delta":{"content":"Hi"},"finish_reason":"stop"}]}` + "\n\ndata:[DONE]\n\n", text: "Hi"},
		"CR LF":               {body: "data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\r\n\r\ndata: [DONE]\r\n\r\n", text: "Hi"},
		"not a stream":        {body: "{\n \"choices\":[{\"message\":{\"content\":\"All at once\"},\"finish_reason\":\"stop\"}]\n}\n", text: "All at once"},
		"whole, with calls":   {body: `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"a","function":{"name":"one","arguments":"{}"}},{"id":"b","function":{"name":"two","arguments":"{}"}}]}}]}`, call: "one{} two{} "},
		"arguments as object": {body: `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"one","arguments":{"x":1}}}]}}]}` + "\n\ndata: [DONE]\n\n", call: `one{"x":1} `},
		"wrong kinds":         {body: `data: {"choices":[{"delta":{"content":"Hi"},"finish_reason":7}],"usage":"many"}` + "\n\ndata: [DONE]\n\n", text: "Hi"},
		"a torn piece":        {body: piece("one ") + "data: {\"choices\":[{\"del\n\n" + piece("two") + "data: [DONE]\n\n", text: "one two"},
		"inline thinking":     {body: piece("\n<thi") + piece("nk>\nhm, ") + piece("ok</th") + piece("ink>\n\nHi") + "data: [DONE]\n\n", text: "Hi", think: "hm, ok"},
		"thinking never ends": {body: piece("<think>hm, ") + piece("ok</th") + "data: [DONE]\n\n", think: "hm, ok</th"},
		"only a closing tag":  {body: piece("hm, ok\n</think>\n\nHi") + "data: [DONE]\n\n", text: "Hi", think: "hm, ok"},
		"about the tag":       {body: piece("Models write `</think>` when done.") + "data: [DONE]\n\n", text: "Models write `</think>` when done."},
		"starts like a tag":   {body: piece("<thi") + "data: [DONE]\n\n", text: "<thi"},
	} {
		out, e, said, thought := readReply(chatStreamOpts{}, strings.NewReader(tc.body))
		if e != nil {
			t.Errorf("%s: %v", name, e)
			continue
		}
		calls := ""
		for _, w := range out.ToolCalls {
			calls += w.Function.Name + w.Function.Arguments + " "
		}
		if out.Text != tc.text || out.Reasoning != tc.think || calls != tc.call {
			t.Errorf("%s: text %q, thinking %q, calls %q", name, out.Text, out.Reasoning, calls)
		}
		if name != "only a closing tag" && (said != out.Text || thought != out.Reasoning) {
			t.Errorf("%s: live text %q, thinking %q", name, said, thought)
		}
	}
}

// Replies with no answer in them say so, as a trouble of the node's, and are not taken for a crash or an empty answer.
func TestUnreadableRepliesAreErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		body, want string
		retry      bool
	}{
		"a web page":     {"<!DOCTYPE html>\n<html><body>It works!</body></html>\n", "not an answer", true},
		"only torn ones": {"data: {\"choi\n\ndata: {\"cho\n\ndata: [DONE]\n\n", "not an answer", true},
		"a bare error":   {piece("Half. ") + `data: {"error":"CUDA out of memory"}` + "\n\n", "CUDA out of memory", false},
		"a dropped call": {`data: {"error":{"code":500,"message":"Invalid diff: now finding less tool calls!\n  Previous (1):\n    - name: 'save', args: '{\"secret\": 1}'\n"}}` + "\n\n", "Invalid diff: now finding less tool calls!", false},
		"error, whole":   {`{"error":{"message":"no such model"}}`, "no such model", false},
		"nothing at all": {"", errModelStopped, true},
	} {
		out, e, _, _ := readReply(chatStreamOpts{}, strings.NewReader(tc.body))
		if out != nil || e == nil || !strings.Contains(e.Message, tc.want) || e.Retryable != tc.retry || isNodeProblem(e) != tc.retry {
			t.Errorf("%s: %+v, %+v", name, out, e)
		}
		if e != nil && strings.Contains(e.Message, "secret") {
			t.Errorf("%s: the error repeats what the model wrote: %s", name, e.Message)
		}
	}
}

// endless is a server that never stops writing.
type endless struct {
	piece string
	left  string
	n     int
}

func (r *endless) Read(b []byte) (int, error) {
	if r.left == "" {
		r.left = r.piece
	}
	n := copy(b, r.left)
	r.left, r.n = r.left[n:], r.n+n
	return n, nil
}

func TestAnAnswerThatNeverEndsIsCutOff(t *testing.T) {
	for name, p := range map[string]string{
		"text":      piece("word "),
		"thinking":  `data: {"choices":[{"delta":{"reasoning_content":"word "}}]}` + "\n\n",
		"arguments": `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"","arguments":"word "}}]}}]}` + "\n\n",
		"big ones":  piece(strings.Repeat("x", 9000)),
	} {
		src := &endless{piece: p}
		out, e, _, _ := readReply(chatStreamOpts{maxTokens: 500}, src)
		if e != nil || out.FinishReason != "length" || out.OutputTokens > 500+answerSlack+1 || len(out.Text) > answerBytes(500)+9000 || len(out.ToolCalls) > 0 {
			t.Errorf("%s: %v, finish %q, %d tokens, %d characters, %d calls", name, e, out.FinishReason, out.OutputTokens, len(out.Text), len(out.ToolCalls))
		}
	}
	src := &endless{piece: piece(strings.Repeat("x", 9000))}
	if out, e, _, _ := readReply(chatStreamOpts{}, src); e != nil || len(out.Text) > maxAnswerBytes+9000 {
		t.Errorf("with no length limit: %v", e)
	}
	// An honest answer of exactly the limit is left alone.
	body := strings.Repeat(piece("word "), 500) + `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
	if out, e, _, _ := readReply(chatStreamOpts{maxTokens: 500}, strings.NewReader(body)); e != nil || out.FinishReason != "stop" || len(out.Text) != 2500 {
		t.Errorf("an answer as long as the limit: %+v, %v", out, e)
	}
}

func TestImpossibleNumbersAreDropped(t *testing.T) {
	out := &InferenceOutput{PromptTokens: -7, CachedTokens: 1 << 50, OutputTokens: 12, TokensPerSec: 1e19, PromptTPS: -1, FinishReason: "tool_calls",
		ToolCalls: []WireToolCall{{}}}
	tidyOutput(out)
	if out.PromptTokens != 0 || out.CachedTokens != 0 || out.OutputTokens != 12 || out.TokensPerSec != 0 || out.PromptTPS != 0 || len(out.ToolCalls) != 0 || out.FinishReason != "stop" {
		t.Errorf("%+v", out)
	}
	var w WireToolCall
	w.Function.Name = "read"
	out = &InferenceOutput{ToolCalls: []WireToolCall{w, w}, FinishReason: "tool_calls"}
	tidyOutput(out)
	if len(out.ToolCalls) != 2 || out.ToolCalls[0].ID == "" || out.ToolCalls[0].ID == out.ToolCalls[1].ID || out.FinishReason != "tool_calls" {
		t.Errorf("%+v", out)
	}
}

// A call that was cut off must not make the server refuse the rest of the conversation.
func TestBrokenCallsGoBackAsEmptyOnes(t *testing.T) {
	calls := make([]WireToolCall, 4)
	for i, a := range []string{`{"path":"a"}`, `{"path":"a`, ``, `"text"`} {
		calls[i].Function.Arguments = a
	}
	got := sendableCalls(calls)
	for i, want := range []string{`{"path":"a"}`, "{}", "{}", "{}"} {
		if got[i].Function.Arguments != want {
			t.Errorf("call %d: %q", i, got[i].Function.Arguments)
		}
	}
	if calls[1].Function.Arguments != `{"path":"a` {
		t.Error("the caller's own list was changed")
	}
}

func TestRefusalsAreShort(t *testing.T) {
	for body, want := range map[string]string{
		`{"error":{"code":500,"message":"bad template","type":"server_error"}}`: "llama-server 500 X: bad template",
		"<!DOCTYPE html><html>" + strings.Repeat("<p>x</p>", 900):               "llama-server 500 X: it sent a web page, not an answer",
		`{"detail":"Not Found"}`: "llama-server 500 X: Not Found",
		"":                       "llama-server 500 X",
	} {
		if got := serverRefusal("llama-server", "500 X", []byte(body)); got != want {
			t.Errorf("%q", got)
		}
	}
	if got := serverRefusal("x", "500", []byte(strings.Repeat("é", 5000))); len(got) > 700 {
		t.Errorf("%d characters", len(got))
	}
	if e := refusedErr("x", "501", 501, []byte(`{"error":{"message":"this server does not support chat/completions"}}`)); e.fault != "" {
		t.Errorf("a restart does not teach a model to chat: %+v", e)
	}
	const why = `{"code":500,"message":"failed to get logits","type":"server_error"}`
	_, inStream, _, _ := readReply(chatStreamOpts{}, strings.NewReader("data: {\"error\":"+why+"}\n\n"))
	if e := refusedErr("x", "500", 500, []byte(`{"error":`+why+`}`)); inStream == nil || e.fault == "" || e.fault != inStream.fault {
		t.Errorf("the same fault in two ways: %+v, %+v", e, inStream)
	}
	if e := refusedErr("x", "503", 503, nil); !isNodeProblem(e) {
		t.Error("a server that is still loading must send the work to another node")
	}
	if e := refusedErr("x", "500", 500, []byte(`{"error":{"message":"Failed to parse tool call arguments as JSON: [json.exception.parse_error.101]"}}`)); !toolCallParseError(e) {
		t.Error("a broken tool call must still be known as one")
	}
}

// stuckLlama writes the start of an answer and then nothing. health and slots say how it answers those two pages.
func stuckLlama(t *testing.T, words bool, health, slots func(w http.ResponseWriter, r *http.Request)) int {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			health(w, r)
			return
		case "/slots":
			slots(w, r)
			return
		}
		if words {
			io.WriteString(w, piece("The start"))
		}
		w.(http.Flusher).Flush()
		for { // keep-alive comments, as newer llama-server builds send whatever the model does
			select {
			case <-r.Context().Done():
				return
			case <-release:
				return
			case <-time.After(20 * time.Millisecond):
				io.WriteString(w, ":\n\n")
				w.(http.Flusher).Flush()
			}
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	port, _ := strconv.Atoi(srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	return port
}

func okPage(w http.ResponseWriter, r *http.Request)   { w.WriteHeader(200) }
func deadPage(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }
func noAnswerPage(w http.ResponseWriter, r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(3 * time.Second):
	}
}

// slowPage answers /slots as a server on a slow node does: only once the batch it is reading is done.
func slowPage(w http.ResponseWriter, r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(250 * time.Millisecond): // well over watchdogProbe, under watchdogBlocked
		io.WriteString(w, `[]`)
	}
}

func shortStalls(t *testing.T) {
	fastWatchdog(t)
	st, bl, sp, re := watchdogStall, watchdogBlocked, watchdogStopped, watchdogRecheck
	watchdogStall, watchdogBlocked, watchdogStopped, watchdogRecheck = 400*time.Millisecond, time.Second, 100*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() {
		waitWatchdogs(t)
		watchdogStall, watchdogBlocked, watchdogStopped, watchdogRecheck = st, bl, sp, re
	})
}

func ask(l *llamaMgr, ctx context.Context) (*InferenceOutput, *ErrInfo) {
	return l.chatT(ctx, InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}}, func(bool, string) {}, nil, nil)
}

func (l *llamaMgr) isReady() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.ready }

func TestAStuckModelIsNoticed(t *testing.T) {
	shortStalls(t)
	slotsSay := func(format string, n *atomic.Int64) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, format, n.Add(1)) }
	}
	var n atomic.Int64
	for name, tc := range map[string]struct {
		words  bool
		slots  func(http.ResponseWriter, *http.Request)
		code   string // "" = left alone
		killed bool
	}{
		"the working thread is stuck, before the first word": {false, noAnswerPage, "model_hung", true},
		"the working thread is stuck, halfway":               {true, noAnswerPage, "model_hung", true},
		"it answers but writes nothing more": {true, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `[{"id_task":1,"next_token":[{"n_decoded":5}]}]`)
		}, "inference_unavailable", false},
		"nothing can tell":                    {true, okPage, "inference_unavailable", false},
		"it reads a long prompt":              {false, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `[]`) }, "", false},
		"it reads one batch for a long time":  {false, slowPage, "", false},
		"it writes what it does not send yet": {true, slotsSay(`[{"id_task":1,"next_token":[{"n_decoded":%d}]}]`, &n), "", false},
		"the same, older build":               {true, slotsSay(`[{"id_task":1,"next_token":{"n_decoded":%d}}]`, &n), "", false},
	} {
		l := idleTestMgr("m", nil)
		l.port = stuckLlama(t, tc.words, okPage, tc.slots)
		ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		out, e := ask(l, ctx)
		cancel()
		code := ""
		if e != nil {
			code = e.Code
		}
		if out != nil || code != tc.code || e != nil && !isNodeProblem(e) || l.isReady() == tc.killed {
			t.Errorf("%s: %+v, %+v, ready %v", name, out, e, l.isReady())
		}
	}
}

// Someone presses Stop on a frozen server: the next request must not have to find out all over again.
func TestAFrozenServerIsRestartedAfterStop(t *testing.T) {
	shortStalls(t)
	watchdogQuiet = time.Hour // the request itself never gets that far
	for name, tc := range map[string]struct {
		health, slots func(http.ResponseWriter, *http.Request)
		killed        bool
	}{
		"frozen": {deadPage, okPage, true},
		"stuck":  {okPage, noAnswerPage, true},
		"fine":   {okPage, okPage, false},
		"slow":   {okPage, slowPage, false},
	} {
		l := idleTestMgr("m", nil)
		l.srv = &child{cmd: exec.Command("true")} // never started: only its identity counts
		l.port = stuckLlama(t, true, tc.health, tc.slots)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		_, _ = ask(l, ctx)
		cancel()
		time.Sleep(300 * time.Millisecond) // the look at the server has begun by now
		for end := time.Now().Add(testPatience); time.Now().Before(end) && (l.isReady() && tc.killed || l.rechecking.Load()); {
			time.Sleep(10 * time.Millisecond)
		}
		if l.isReady() == tc.killed {
			t.Errorf("%s: ready %v", name, l.isReady())
		}
	}
}

func TestAnAttachedServerThatStopsHalfwayIsGivenUp(t *testing.T) {
	shortStalls(t)
	port := stuckLlama(t, true, okPage, okPage)
	out, e := engineChat(context.Background(), &engineConfig{URL: fmt.Sprintf("http://127.0.0.1:%d", port), Label: "vLLM"}, "", "m",
		InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}}, false, func(bool, string) {}, nil, nil)
	if out != nil || e == nil || !isNodeProblem(e) || !strings.Contains(e.Message, "stopped writing") {
		t.Errorf("%+v, %+v", out, e)
	}
	// With tools it may be writing a long call that it sends in one piece.
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	out, e = engineChat(ctx, &engineConfig{URL: fmt.Sprintf("http://127.0.0.1:%d", port), Label: "vLLM"}, "", "m",
		InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}, Tools: toolDefs([]agentTool{{Name: "x"}})}, false, func(bool, string) {}, nil, nil)
	if ctx.Err() == nil || e != nil && strings.Contains(e.Message, "stopped writing") {
		t.Errorf("with tools: %+v, %+v", out, e)
	}
}
