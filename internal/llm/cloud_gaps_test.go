package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests that mutation testing (testing/mutate) showed were missing for the two cloud clients: what is sent, what is read
// back, what it costs, and which failures are tried again.

// reply is one answer of the stand-in service.
type reply struct {
	code int
	ct   string
	body string
}

// cloud answers with each reply in turn (the last one for ever) and keeps the last request.
type cloud struct {
	tries atomic.Int32
	body  map[string]any
	head  http.Header
	path  string
}

func newCloud(t *testing.T, replies ...reply) *cloud {
	t.Helper()
	c := &cloud{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(c.tries.Add(1))
		b, _ := io.ReadAll(r.Body)
		c.body, c.head, c.path = nil, r.Header, r.URL.Path
		json.Unmarshal(b, &c.body)
		x := replies[min(n, len(replies))-1]
		if x.ct == "" {
			x.ct = "application/json"
		}
		w.Header().Set("Content-Type", x.ct)
		w.WriteHeader(x.code)
		io.WriteString(w, x.body)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL+"/")
	t.Setenv("OUTPOST_OPENROUTER_URL", srv.URL+"/")
	return c
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

type sink struct {
	text   strings.Builder
	resets int
}

func (s *sink) Write(x string) { s.text.WriteString(x) }
func (s *sink) Reset()         { s.text.Reset(); s.resets++ }

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

const claudeOK = `{"content":[{"type":"text","text":"Hi "},{"type":"server_tool_use","id":"s","name":"web_search","text":"no"},{"type":"text","text":"there"},{"type":"tool_use","id":"t1","name":"read","input":{"p":1}},{"type":"tool_use","id":"t2","name":"list"}],
"stop_reason":"max_tokens","usage":{"input_tokens":1000,"output_tokens":100,"cache_creation_input_tokens":2000,"cache_read_input_tokens":4000,"server_tool_use":{"web_search_requests":3}}}`

func TestClaudeCallInFull(t *testing.T) {
	const model = "claude-opus-5-5"
	c := newCloud(t, reply{code: 200, body: claudeOK})
	r, err := CallClaude(context.Background(), "KEY", model, Request{System: "sys", User: "ask", MaxTokens: 50, Temperature: 0.5, Images: []Image{{Media: "image/png", B64: "QUJD"}}})
	if err != nil {
		t.Fatal(err)
	}
	p := ClaudePrices[model]
	cost := (1000*p.In+100*p.Out+2000*p.CacheWrite+4000*p.CacheR)/1e6 + 3*WebSearchUSD
	if r.Text != "Hi there" || !r.Cut || len(r.Calls) != 2 || r.Calls[0] != (ToolCall{ID: "t1", Name: "read", Args: `{"p":1}`}) || r.Calls[1].Args != "{}" || r.InTokens != 1000 || r.OutTokens != 100 || r.CacheWrite != 2000 || r.CacheRead != 4000 || r.WebSearches != 3 || r.Model != model || !near(r.CostUSD, cost) {
		t.Errorf("%+v, want $%f", r, cost)
	}
	if c.path != "/v1/messages" || c.head.Get("x-api-key") != "KEY" || c.head.Get("anthropic-version") == "" || c.head.Get("content-type") != "application/json" {
		t.Errorf("%s %v", c.path, c.head)
	}
	want := `{"max_tokens":50,"messages":[{"content":[{"source":{"data":"QUJD","media_type":"image/png","type":"base64"},"type":"image"},{"text":"ask","type":"text"}],"role":"user"}],"model":"claude-opus-5-5","stream":true,"system":[{"cache_control":{"type":"ephemeral"},"text":"sys","type":"text"}]}`
	if js(c.body) != want {
		t.Errorf("sent %s", js(c.body))
	}
	if _, err := CallClaude(context.Background(), "KEY", model, Request{User: "ask", WebSearch: true}); err != nil || c.body["messages"].([]any)[0].(map[string]any)["content"] != "ask" || c.body["tools"] == nil || c.body["temperature"] != nil || c.body["stream"] != true {
		t.Errorf("%v %s", err, js(c.body))
	}
	if _, err := CallClaude(context.Background(), "", model, Request{}); err == nil || !strings.Contains(err.Error(), "no Claude API key") {
		t.Error(err)
	}
}

func TestClaudeStreamInFull(t *testing.T) {
	const model = "claude-opus-5-5"
	events := func(evs ...string) string {
		out := ": hello\n\n"
		for _, e := range evs {
			out += "event: x\ndata: " + e + "\n\n"
		}
		return out
	}
	start := `{"type":"message_start","message":{"usage":{"input_tokens":1000,"cache_creation_input_tokens":2000,"cache_read_input_tokens":4000}}}`
	text := `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}}`
	other := `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","text":"SECRET"}}`
	stray := `{"type":"content_block_delta","index":9,"delta":{"type":"input_json_delta","partial_json":"{}"}}`
	end := `{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":100,"server_tool_use":{"web_search_requests":2}}}`
	later := `{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":100,"server_tool_use":{"web_search_requests":1}}}`
	stop := `{"type":"message_stop"}`
	c := newCloud(t, reply{200, "text/event-stream", events(start, "not json", text, other, stray, end, later, stop, text)})
	s := &sink{}
	r, err := CallClaude(context.Background(), "K", model, Request{User: "u", Live: s})
	p := ClaudePrices[model]
	cost := (1000*p.In+100*p.Out+2000*p.CacheWrite+4000*p.CacheR)/1e6 + 2*WebSearchUSD
	if err != nil || r.Text != "Hi" || s.text.String() != "Hi" || s.resets != 1 || !r.Cut || r.Model != model || r.WebSearches != 2 || !near(r.CostUSD, cost) || c.body["stream"] != true {
		t.Errorf("%+v %v, shown %q after %d resets, want $%f", r, err, s.text.String(), s.resets, cost)
	}
	for _, x := range []struct{ body, want string }{
		{events(start, text), "before the answer was complete"},
		{events(start, `{"type":"error","error":{"message":"overloaded"}}`, stop), "overloaded"},
	} {
		if r, err := readClaudeStream(strings.NewReader(x.body), nil); err == nil || r.InTokens != 1000 || r.Text != "" || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%+v %v", r, err)
		}
	}
	if r, err := readClaudeStream(io.MultiReader(strings.NewReader(events(start, text)), broken{}), nil); err == nil || r.InTokens != 1000 || !strings.Contains(err.Error(), "line dropped") {
		t.Errorf("%+v %v", r, err)
	}
	if r, err := readClaudeStream(strings.NewReader(events(start, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`, stop)), nil); err != nil || r.Cut {
		t.Errorf("%+v %v", r, err)
	}
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, errors.New("line dropped") }

// A busy or failing service is asked again and its half answer is not kept; a refusal is told at once.
func TestCloudCallsTriedAgain(t *testing.T) {
	const orOK = `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`
	call := map[string]func(ctx context.Context, r Request) (*Response, error){
		"claude": func(ctx context.Context, r Request) (*Response, error) {
			return CallClaude(ctx, "K", "claude-opus-5-5", r)
		},
		"openrouter": func(ctx context.Context, r Request) (*Response, error) { return CallOpenRouter(ctx, "K", "x/y", r) },
	}
	ok := map[string]string{"claude": `{"content":[{"type":"text","text":"ok"}]}`, "openrouter": orOK}
	half := map[string]string{
		"claude":     "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"half\"}}\n\n",
		"openrouter": "data: {\"choices\":[{\"delta\":{\"content\":\"half\"}}]}\n\n"}
	for name, f := range call {
		for i, first := range []reply{{code: 429}, {code: 529}, {code: 500}, {200, "text/event-stream", half[name]}} {
			t.Run(fmt.Sprint(name, i), func(t *testing.T) {
				c := newCloud(t, first, reply{code: 200, body: ok[name]})
				s := &sink{}
				if r, err := f(context.Background(), Request{User: "u", Live: s}); err != nil || r.Text != "ok" || c.tries.Load() != 2 || s.text.Len() != 0 || s.resets != 2 {
					t.Errorf("%+v %v after %d tries, shown %q", r, err, c.tries.Load(), s.text.String())
				}
			})
		}
		for code, body := range map[int]string{400: `{"error":{"message":"too long"}}`, 401: `<b>no</b>`, 404: `{"error":{"message":"no such model"}}`} {
			c := newCloud(t, reply{code: code, body: body})
			want := strings.TrimSuffix(strings.TrimPrefix(body, `{"error":{"message":"`), `"}}`)
			start := time.Now()
			if r, err := f(context.Background(), Request{User: "u"}); err == nil || r != nil || !strings.HasSuffix(err.Error(), fmt.Sprint(code, ": ", want)) || c.tries.Load() != 1 || time.Since(start) > time.Second {
				t.Errorf("%s %d: %+v %v after %d tries", name, code, r, err, c.tries.Load())
			}
		}
		// Stopped while it waits for the next try, or during the call.
		c := newCloud(t, reply{code: 503})
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		if _, err := f(ctx, Request{User: "u"}); !errors.Is(err, context.DeadlineExceeded) || c.tries.Load() != 1 {
			t.Errorf("%s: %v after %d tries", name, err, c.tries.Load())
		}
		if _, err := f(ctx, Request{User: "u"}); !errors.Is(err, context.DeadlineExceeded) || c.tries.Load() != 1 {
			t.Errorf("%s: %v after %d tries", name, err, c.tries.Load())
		}
		cancel()
	}
	c := newCloud(t, reply{code: 200, body: `[`})
	if _, err := CallClaude(context.Background(), "K", "claude-opus-5-5", Request{}); err == nil || !strings.Contains(err.Error(), "cannot be read") || c.tries.Load() != 1 {
		t.Error(err)
	}
}

const orModels = `{"data":[
{"id":"b/priced","name":"Priced","context_length":1000,"pricing":{"prompt":"0.000002","completion":"0.00001","input_cache_read":"0.0000005"},"top_provider":{"max_completion_tokens":40},"architecture":{"input_modalities":["text","image"]}},
{"id":"a/bare","pricing":{"prompt":"-1","completion":"x"},"architecture":{"input_modalities":["text"]}},
{"id":"c/nocache","name":"No cache","pricing":{"prompt":"0.000003","completion":"0.000001"}},
{"id":"","name":"nothing"}]}`

func TestOpenRouterModelList(t *testing.T) {
	old := OpenRouterModels
	OpenRouterModels = &ORCatalog{}
	defer func() { OpenRouterModels = old }()
	cat := OpenRouterModels
	ctx := context.Background()
	c := newCloud(t, reply{code: 500}, reply{code: 200, body: `{`}, reply{code: 200, body: orModels}, reply{code: 200, body: `{"data":[]}`})
	if err := cat.Refresh(ctx, "", false); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Error(err)
	}
	if _, err := cat.List(); err == nil {
		t.Error("the failure is not told")
	}
	if err := cat.Refresh(ctx, "", false); err == nil || !strings.Contains(err.Error(), "OpenRouter model list") {
		t.Error(err)
	}
	if err := cat.Refresh(ctx, "KEY", false); err != nil || c.head.Get("Authorization") != "Bearer KEY" || c.path != "/v1/models" {
		t.Error(err, c.head)
	}
	ms, err := cat.List()
	if err != nil || len(ms) != 3 || ms[0].ID != "a/bare" || ms[0].Name != "a/bare" || ms[0].Vision || ms[0].In != 0 || ms[0].Out != 0 || ms[1].Name != "Priced" || !ms[1].Vision || !near(ms[1].In, 2) || !near(ms[1].Out, 10) || ms[1].Ctx != 1000 {
		t.Errorf("%+v %v", ms, err)
	}
	// Fresh for an hour, unless it is asked for by hand.
	if err := cat.Refresh(ctx, "", false); err != nil || c.tries.Load() != 3 {
		t.Error(err, c.tries.Load())
	}
	cat.mu.Lock()
	cat.fetched = time.Now().Add(-59 * time.Minute)
	cat.mu.Unlock()
	cat.Refresh(ctx, "", false)
	if c.tries.Load() != 3 {
		t.Error("asked again too soon")
	}
	if got := OpenRouterEstimate("b/priced", 3000, 300); !near(got, 1000*0.000002+40*0.00001) {
		t.Error(got)
	}
	if got := OpenRouterEstimate("b/priced"+orBatchSuffix, 3000, 0); !near(got, 0.002) || OpenRouterEstimate("none", 3000, 300) != 0 {
		t.Error(got)
	}
	for in, want := range map[string]string{"b/priced": "Priced via OpenRouter", "b/priced" + orBatchSuffix: "Priced via OpenRouter", "q/new": "q/new via OpenRouter", "": "OpenRouter"} {
		if got := OpenRouterLabel(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}

	// What a call costs: what the service says, else by the list, where cached input without a price costs the full one.
	for _, x := range []struct {
		model, usage string
		cost         float64
		in, cached   int
	}{
		{"b/priced", `{"prompt_tokens":100,"completion_tokens":10,"cost":0.5}`, 0.5, 100, 0},
		{"b/priced", `{"prompt_tokens":100,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":40}}`, 60*0.000002 + 40*0.0000005 + 10*0.00001, 60, 40},
		{"c/nocache", `{"prompt_tokens":100,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":40}}`, 100*0.000003 + 10*0.000001, 60, 40},
		{"q/new", `{"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":40}}`, 0, 0, 40},
	} {
		newCloud(t, reply{code: 200, body: `{"choices":[{"message":{"content":"x"},"finish_reason":"length"}],"usage":` + x.usage + `}`})
		if r, err := CallOpenRouter(ctx, "K", x.model, Request{User: "u"}); err != nil || !near(r.CostUSD, x.cost) || r.InTokens != x.in || r.CacheRead != x.cached || !r.Cut {
			t.Errorf("%s %s: %+v %v, want $%f", x.model, x.usage, r, err, x.cost)
		}
	}
	// What is sent.
	c = newCloud(t, reply{code: 200, body: `{"choices":[{"message":{"content":"x"}}]}`})
	if _, err := CallOpenRouter(ctx, "KEY", "b/priced"+orBatchSuffix, Request{System: "sys", User: "ask", MaxTokens: 41, Temperature: 0.5, Images: []Image{{Media: "image/png", B64: "QUJD"}}}); err != nil {
		t.Fatal(err)
	}
	want := `{"max_tokens":40,"messages":[{"content":"sys","role":"system"},{"content":[{"text":"ask","type":"text"},{"image_url":{"url":"data:image/png;base64,QUJD"},"type":"image_url"}],"role":"user"}],"model":"b/priced","stream":true,"temperature":0.5,"usage":{"include":true}}`
	if js(c.body) != want || c.head.Get("Authorization") != "Bearer KEY" || c.path != "/v1/chat/completions" || c.head.Get("Content-Type") != "application/json" {
		t.Errorf("sent %s", js(c.body))
	}
	msgs := []Msg{{Role: "user", Text: "go"}, {Role: "assistant", Text: "ok", Calls: []ToolCall{{ID: "1", Name: "read", Args: `{"a":1}`}}}, {Role: "tool", CallID: "1", Text: "data"}, {Role: "assistant", Text: "done"}}
	if _, err := CallOpenRouter(ctx, "K", "anthropic/z", Request{System: "sys", MaxTokens: 900, Msgs: msgs, Live: &sink{}}); err != nil {
		t.Fatal(err)
	}
	want = `{"max_tokens":900,"messages":[{"content":[{"cache_control":{"type":"ephemeral"},"text":"sys","type":"text"}],"role":"system"},{"content":"go","role":"user"},` +
		`{"content":"ok","role":"assistant","tool_calls":[{"function":{"arguments":"{\"a\":1}","name":"read"},"id":"1","type":"function"}]},{"content":"data","role":"tool","tool_call_id":"1"},{"content":"done","role":"assistant"}],"model":"anthropic/z","stream":true,"usage":{"include":true}}`
	if js(c.body) != want {
		t.Errorf("sent %s", js(c.body))
	}
	if _, err := CallOpenRouter(ctx, "", "x", Request{}); err == nil || !strings.Contains(err.Error(), "no OpenRouter API key") {
		t.Error(err)
	}
	if _, err := CallOpenRouter(ctx, "K", "", Request{}); err == nil || !strings.Contains(err.Error(), "no OpenRouter model chosen") {
		t.Error(err)
	}
	// An error in an answer that says all went well, and a long one that is not JSON.
	c = newCloud(t, reply{code: 200, body: `{"error":{"code":402,"message":"out of credits"}}`})
	if _, err := CallOpenRouter(ctx, "K", "x", Request{}); err == nil || err.Error() != "OpenRouter 402: out of credits" || c.tries.Load() != 1 {
		t.Error(err)
	}
	newCloud(t, reply{code: 400, body: "x" + strings.Repeat("é", 400)})
	if _, err := CallOpenRouter(ctx, "K", "x", Request{}); err == nil || err.Error() != "OpenRouter 400: x"+strings.Repeat("é", 249) {
		t.Error(err)
	}
}

func TestOpenRouterStreamInFull(t *testing.T) {
	read := func(lines ...string) (string, string) {
		s := &sink{}
		b := ": OPENROUTER PROCESSING\n\n"
		for _, l := range lines {
			b += "data: " + l + "\n\n"
		}
		return string(orBody(strings.NewReader(b), s)), s.text.String()
	}
	hi, fin := `{"choices":[{"delta":{"content":"Hi"}}],"usage":null,"error":null}`, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`
	if got, shown := read(hi, "oops", fin, `{"choices":[],"usage":{"cost":1}}`, `{"choices":[],"usage":null}`, "[DONE]", hi); got != `{"choices":[{"finish_reason":"stop","message":{"content":"Hi"}}],"usage":{"cost":1}}` || shown != "Hi" {
		t.Errorf("%s, shown %q", got, shown)
	}
	if got, _ := read(hi, fin); got != `{"choices":[{"finish_reason":"stop","message":{"content":"Hi"}}]}` {
		t.Error(got)
	}
	if got, _ := read(hi); !strings.Contains(got, `"code":502`) || !strings.Contains(got, "ended early") {
		t.Error(got)
	}
	if got, _ := read(hi, `{"error":{"code":429,"message":"slow down"}}`, fin); got != `{"error":{"code":429,"message":"slow down"}}` {
		t.Error(got)
	}
}

func TestMessagesForClaude(t *testing.T) {
	msgs := []Msg{{Role: "user", Text: "go"}, {Role: "assistant", Text: " ", Calls: []ToolCall{{ID: "1", Name: "a", Args: `{"x":1}`}, {ID: "2", Name: "b", Args: `{broken`}}},
		{Role: "tool", CallID: "1", Text: "one"}, {Role: "tool", CallID: "2", Text: "two"}, {Role: "assistant", Text: "hm"}, {Role: "user", Text: "more"}, {Role: "tool", CallID: "3", Text: "late"}}
	want := `[{"content":[{"text":"go","type":"text"}],"role":"user"},{"content":[{"id":"1","input":{"x":1},"name":"a","type":"tool_use"},{"id":"2","input":{},"name":"b","type":"tool_use"}],"role":"assistant"},` +
		`{"content":[{"content":"one","tool_use_id":"1","type":"tool_result"},{"content":"two","tool_use_id":"2","type":"tool_result"}],"role":"user"},{"content":[{"text":"hm","type":"text"}],"role":"assistant"},{"content":[{"text":"more","type":"text"}],"role":"user"},` +
		`{"content":[{"cache_control":{"type":"ephemeral"},"content":"late","tool_use_id":"3","type":"tool_result"}],"role":"user"}]`
	if got := js(claudeMessages(msgs)); got != want {
		t.Errorf("%s", got)
	}
	if claudeMessages(nil) != nil {
		t.Error("something from nothing")
	}
	r := Request{System: "123", User: "45", Images: make([]Image, 2), Msgs: []Msg{{Text: "6789"}, {Text: "0", Calls: []ToolCall{{Name: "ab", Args: "cde"}, {Name: "f"}}}}}
	if got := r.Size(); got != 3+2+2*ImageTokenChars+4+1+5+1 {
		t.Error(got)
	}
	calls := FromWireCalls(append(WireCalls([]ToolCall{{ID: "z", Name: "n", Args: " {} "}}), WireToolCall{}))
	if len(calls) != 2 || calls[0] != (ToolCall{ID: "z", Name: "n", Args: "{}"}) || calls[1] != (ToolCall{ID: "call_1", Args: "{}"}) {
		t.Errorf("%+v", calls)
	}
}

func TestPricesAndEstimates(t *testing.T) {
	const h = "claude-haiku-5-5"
	p := ClaudePrices[h]
	for _, x := range []struct {
		in, w, r int
		inP      float64
		outP     float64
	}{{100000, 0, 0, p.In, p.Out}, {50000, 25000, 25001, p.LongIn, p.LongOut}, {50000, 25000, 25000, p.In, p.Out}} {
		up := x.inP / p.In // the cache prices of a long prompt go up as its input price does
		want := (float64(x.in)*x.inP + 1000*x.outP + float64(x.w)*p.CacheWrite*up + float64(x.r)*p.CacheR*up) / 1e6
		if got := UsageCost(h, x.in, 1000, x.w, x.r); !near(got, want) {
			t.Errorf("%+v: %f, want %f", x, got, want)
		}
	}
	s := ClaudePrices["claude-sonnet-5-5"]
	if got := UsageCost("claude-sonnet-5-5", 200000, 0, 0, 0); !near(got, 0.2*s.In) {
		t.Error("a model with one price", got)
	}
	if got := EstimateCost("claude-sonnet-5-5", 3000, 300); !near(got, (1000*s.CacheWrite+300*s.Out)/1e6) {
		t.Error(got)
	}
}

func TestFilesInAnAnswer(t *testing.T) {
	show := func(bs []FileBlock) string { return js(bs) }
	for in, want := range map[string]string{
		"x<<<FILE a >>>\r\none\n<<<END>>>y<<<FILE b>>>two<<<END>>>": `[{"Path":"a","Content":"one\n"},{"Path":"b","Content":"two\n"}]`,
		"<<<FILE a>>>\n```go\ncode\n```\n<<<END>>>":                 `[{"Path":"a","Content":"code\n"}]`,
		"<<<FILE a>>>\ncut":             `[{"Path":"a","Content":"cut\n"}]`,
		"<<<FILE a>>>\nwhole\n<<END>>>": `[{"Path":"a","Content":"whole\n"}]`,
		"<<<FILE  >>>\nno name\n<<<END>>><<<FILE b>>>\n<<<END>>><<<FILE unfini": `[{"Path":"b","Content":""}]`,
		"none": "null",
	} {
		if got := show(ParseFileBlocks(in)); got != want {
			t.Errorf("%q: %s", in, got)
		}
	}
	text := "<<<FILE a>>>\n1\n<<<END>>><<<FILE b>>>\n2"
	for _, x := range []struct {
		cut  bool
		text string
		n    int
	}{{true, text, 1}, {false, text, 2}, {true, text + "\n<<<END>>>", 2}, {true, "", 0}} {
		if got := (&Response{Text: x.text, Cut: x.cut}).FileBlocks(); len(got) != x.n {
			t.Errorf("%+v: %v", x, got)
		}
	}
	for in, want := range map[string]string{"```\na\n```": "a\n", "```x```": "```x```\n", "``````": "``````\n", "```\nopen": "```\nopen\n", "a\n```": "a\n```\n", "": "", "a\n": "a\n"} {
		if got := StripFence(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	for in, want := range map[string]string{`ok {"a":{}} bye`: `{"a":{}}`, "} {": "", "{": "", "}": "", "{}": "{}"} {
		if got := ExtractJSON(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// A model that writes less than asked for is asked again for its own limit, and the tool calls of a broken-off answer
// are part of what it used.
func TestClaudeSmallerModelAndBrokenToolCall(t *testing.T) {
	c := newCloud(t, reply{code: 400, body: `{"error":{"message":"max_tokens: 64000 > 32000, which is the maximum allowed number of output tokens for this model"}}`},
		reply{code: 200, body: claudeOK})
	r, err := CallClaude(context.Background(), "K", "claude-opus-5-6", Request{User: "u", MaxTokens: 64000})
	if err != nil || r.ModelMax != 32000 || c.body["max_tokens"] != float64(32000) || c.tries.Load() != 2 {
		t.Fatalf("%+v %v, sent %v", r, err, c.body)
	}
	body := "data: " + strings.Join([]string{`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t","name":"write_file"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"` + strings.Repeat("a", 400) + `"}}`}, "\n\ndata: ") + "\n\n"
	if r, err := readClaudeStream(strings.NewReader(body), nil); err == nil || r.OutTokens != 100 {
		t.Errorf("%+v %v", r, err)
	}
}

// OpenRouter refuses a max_tokens the account's credit does not cover, and says what it does; the call is sent again
// with that, unless it is too little to be of use.
func TestOpenRouterCallCutToTheCredit(t *testing.T) {
	broke := `{"error":{"code":402,"message":"This request requires more credits, or fewer max_tokens. You requested up to 128000 tokens, but can only afford 9000."}}`
	ok := `{"choices":[{"message":{"content":"Hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"cost":0.001}}`
	c := newCloud(t, reply{code: 402, body: broke}, reply{code: 200, body: ok})
	r, err := CallOpenRouter(context.Background(), "KEY", "vendor/m", Request{User: "ask", MaxTokens: 128000, MinTokens: 8000})
	if err != nil || r.Afford != 9000 || c.body["max_tokens"] != float64(9000) {
		t.Fatalf("%+v %v %s", r, err, js(c.body))
	}
	c = newCloud(t, reply{code: 402, body: broke})
	if _, err := CallOpenRouter(context.Background(), "KEY", "vendor/m", Request{User: "ask", MaxTokens: 128000, MinTokens: 20000}); err == nil || c.tries.Load() != 1 {
		t.Fatalf("%v after %d tries", err, c.tries.Load())
	}
}
