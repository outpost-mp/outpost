package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// OpenRouter (openrouter.ai) is a second cloud provider next to the Claude
// API: one key reaches hundreds of hosted models through an OpenAI-style chat
// API. It can be picked as the planner, so it does everything Claude does
// today (planning, writing subtasks the nodes could not finish, fix rounds).
// Spend uses the cost OpenRouter reports for each call, so the live meter and
// the per-task cap work the same way as for Claude.

// ORModel is one entry of OpenRouter's model list. Prices are USD per token.
type ORModel struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Ctx      int     `json:"context_length"`
	In       float64 `json:"in"`     // per million tokens, for the UI
	Out      float64 `json:"out"`    // per million tokens, for the UI
	Vision   bool    `json:"vision"` // accepts image input
	inTok    float64
	outTok   float64
	cacheTok float64
	maxOut   int
}

type ORCatalog struct {
	mu      sync.Mutex
	models  map[string]*ORModel
	order   []string
	fetched time.Time
	err     error
}

var OpenRouterModels = &ORCatalog{}

func openRouterBaseURL() string {
	if u := os.Getenv("OUTPOST_OPENROUTER_URL"); u != "" { // for testing against a stub
		return strings.TrimRight(u, "/")
	}
	return "https://openrouter.ai/api"
}

// orBatchSuffix marks OpenRouter's batch variants (for example
// "anthropic/claude-opus-5-5:batch"). They are served by a batch adapter and
// the chat/completions endpoint rejects them with a 404, so Outpost never
// offers them and falls back to the base model if one was saved.
const orBatchSuffix = ":batch"

// OpenRouterBaseModel returns the model ID chat/completions can serve: the ID
// without a ":batch" suffix. changed is true when the suffix was removed.
func OpenRouterBaseModel(id string) (base string, changed bool) {
	if strings.HasSuffix(id, orBatchSuffix) {
		return strings.TrimSuffix(id, orBatchSuffix), true
	}
	return id, false
}

func parsePrice(s string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v < 0 { // "-1" marks a router whose price depends on the model it picks
		return 0
	}
	return v
}

// refresh downloads the model list at most once an hour (force skips the wait).
func (cat *ORCatalog) Refresh(ctx context.Context, key string, force bool) error {
	cat.mu.Lock()
	fresh := cat.models != nil && time.Since(cat.fetched) < time.Hour
	cat.mu.Unlock()
	if fresh && !force {
		return nil
	}
	hr, _ := http.NewRequestWithContext(ctx, "GET", openRouterBaseURL()+"/v1/models", nil)
	if key != "" {
		hr.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(hr)
	if err != nil {
		err = keyHidden(err, key)
		cat.setErr(err)
		return err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	resp.Body.Close()
	if resp.StatusCode != 200 {
		err := fmt.Errorf("OpenRouter model list: HTTP %d", resp.StatusCode)
		cat.setErr(err)
		return err
	}
	var out struct {
		Data []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Ctx     int    `json:"context_length"`
			Pricing struct {
				Prompt     string `json:"prompt"`
				Completion string `json:"completion"`
				CacheRead  string `json:"input_cache_read"`
			} `json:"pricing"`
			Top struct {
				MaxOut int `json:"max_completion_tokens"`
			} `json:"top_provider"`
			Arch struct {
				In []string `json:"input_modalities"`
			} `json:"architecture"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		cat.setErr(err)
		return fmt.Errorf("OpenRouter model list: %v", err)
	}
	models := map[string]*ORModel{}
	order := []string{}
	for _, d := range out.Data {
		if d.ID == "" {
			continue
		}
		m := &ORModel{ID: d.ID, Name: d.Name, Ctx: d.Ctx, maxOut: d.Top.MaxOut,
			inTok: parsePrice(d.Pricing.Prompt), outTok: parsePrice(d.Pricing.Completion), cacheTok: parsePrice(d.Pricing.CacheRead)}
		if m.Name == "" {
			m.Name = d.ID
		}
		m.In, m.Out = m.inTok*1e6, m.outTok*1e6
		for _, mod := range d.Arch.In {
			if mod == "image" {
				m.Vision = true
			}
		}
		models[d.ID] = m
		order = append(order, d.ID)
	}
	sort.Strings(order)
	cat.mu.Lock()
	cat.models, cat.order, cat.fetched, cat.err = models, order, time.Now(), nil
	cat.mu.Unlock()
	return nil
}

func (cat *ORCatalog) setErr(err error) {
	cat.mu.Lock()
	cat.err = err
	cat.mu.Unlock()
}

// get returns a copy of one model, or nil if the list has not got it.
func (cat *ORCatalog) Get(id string) *ORModel {
	cat.mu.Lock()
	defer cat.mu.Unlock()
	if m := cat.models[id]; m != nil {
		cp := *m
		return &cp
	}
	return nil
}

func (cat *ORCatalog) List() ([]ORModel, error) {
	cat.mu.Lock()
	defer cat.mu.Unlock()
	out := make([]ORModel, 0, len(cat.order))
	for _, id := range cat.order {
		out = append(out, *cat.models[id])
	}
	return out, cat.err
}

// OpenRouterEstimate gives an upper-bound guess for a call before it is made.
// Unknown prices (list not loaded yet) estimate as zero; the reported cost of
// the call still counts against the cap, so the next call pauses.
func OpenRouterEstimate(model string, inputChars, maxOut int) float64 {
	model, _ = OpenRouterBaseModel(model)
	m := OpenRouterModels.Get(model)
	if m == nil {
		return 0
	}
	if m.maxOut > 0 {
		maxOut = min(maxOut, m.maxOut) // as the request itself is cut to
	}
	inTok := m.inTok
	if strings.HasPrefix(model, "anthropic/") {
		inTok *= 1.25 // callOpenRouter has these keep the prompt in their cache, and writing it there costs more
	}
	return float64(inputChars/CharsPerToken)*inTok + float64(maxOut)*m.outTok
}

func OpenRouterLabel(model string) string {
	model, _ = OpenRouterBaseModel(model)
	if m := OpenRouterModels.Get(model); m != nil && m.Name != "" {
		return m.Name + " via OpenRouter"
	}
	if model == "" {
		return "OpenRouter"
	}
	return model + " via OpenRouter"
}

// CallOpenRouter sends one chat completion, retrying rate limits and provider errors. Anthropic models get the system prompt cached
// the same way CallClaude does it.
//
// A try that breaks off (Stop, a lost connection, an error part way) may still be billed. What it cost is then returned
// beside the error, or added to the answer of a later try: the figure OpenRouter has on record for it, else an estimate.
func CallOpenRouter(ctx context.Context, key, model string, req Request) (*Response, error) {
	r, err := callOpenRouter(ctx, key, model, req)
	return r, keyHidden(err, key)
}

func callOpenRouter(ctx context.Context, key, model string, req Request) (*Response, error) {
	if key == "" {
		return nil, errors.New("no OpenRouter API key: add one in Settings, or pick a planner on your nodes")
	}
	if model == "" {
		return nil, errors.New("no OpenRouter model chosen; pick one in Settings")
	}
	if base, changed := OpenRouterBaseModel(model); changed {
		log.Printf("OpenRouter: %s is a batch variant that chat/completions cannot serve; using %s instead. Pick the base model in Settings to stop this message.", model, base)
		model = base
	}
	var system any = req.System
	if strings.HasPrefix(model, "anthropic/") {
		system = []map[string]any{{"type": "text", "text": req.System, "cache_control": map[string]string{"type": "ephemeral"}}}
	}
	if !strings.HasPrefix(model, "anthropic/") {
		req.CacheAt = nil // the others that have a cache use it by themselves
	}
	body := map[string]any{
		"model":      model,
		"max_tokens": req.MaxTokens,
		"messages":   []map[string]any{{"role": "system", "content": system}, {"role": "user", "content": openRouterUser(req)}},
		"usage":      map[string]bool{"include": true},
	}
	if len(req.Msgs) > 0 {
		msgs := []any{map[string]any{"role": "system", "content": system}}
		for _, m := range openAIMessages(req.Msgs) {
			msgs = append(msgs, m)
		}
		body["messages"] = msgs
	}
	if len(req.Tools) > 0 {
		body["tools"] = ToolDefs(req.Tools)
	}
	modelMax, afford := 0, 0
	if m := OpenRouterModels.Get(model); m != nil {
		limit := req.MaxTokens
		if m.maxOut > 0 {
			limit = min(limit, m.maxOut)
		}
		if m.Ctx > 0 { // the context has to hold the request too: about three characters a token, and some to spare
			limit = min(limit, max(m.Ctx-req.Size()/3-2000, min(4000, m.Ctx/4)))
		}
		if limit < req.MaxTokens {
			modelMax = limit
		}
		if modelMax > 0 {
			body["max_tokens"] = modelMax
		}
	}
	if req.WebSearch {
		// OpenRouter's web plugin works with any model; the search cost is part of the reported usage cost.
		body["plugins"] = []map[string]any{{"id": "web", "max_results": WebSearchUses}}
	}
	if req.Temperature > 0 {
		body["temperature"] = req.Temperature
	}
	// Always streamed, also with nobody watching: the answer's ID arrives at once, so a call that is stopped can be
	// looked up, and closing the stream stops the billing where the provider supports that.
	body["stream"] = true
	b, _ := json.Marshal(body)
	client := &http.Client{Timeout: longAnswerTimeout(req.MaxTokens)}
	start := time.Now()
	var lastErr error
	var lost Response // what the tries that broke off used
	spent := func(err error) (*Response, error) {
		if lost.CostUSD == 0 && lost.InTokens+lost.OutTokens+lost.CacheRead == 0 {
			return nil, err
		}
		u := lost
		u.Model = model
		return &u, err
	}
	addLost := func(u Response) {
		lost.InTokens += u.InTokens
		lost.OutTokens += u.OutTokens
		lost.CacheRead += u.CacheRead
		lost.CostUSD += u.CostUSD
	}
	broke := 0
	for attempt := 0; attempt < maxTries; attempt++ {
		orDiscard(req.Live).Reset()
		hr, _ := http.NewRequestWithContext(ctx, "POST", openRouterBaseURL()+"/v1/chat/completions", bytes.NewReader(b))
		hr.Header.Set("Authorization", "Bearer "+key)
		hr.Header.Set("Content-Type", "application/json")
		hr.Header.Set("HTTP-Referer", "https://github.com/outpost-mp/outpost")
		hr.Header.Set("X-Title", "Outpost")
		var sent atomic.Bool
		hr = hr.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteRequest: func(i httptrace.WroteRequestInfo) {
			if i.Err == nil {
				sent.Store(true)
			}
		}}))
		tried := time.Now()
		resp, err := client.Do(hr)
		if err != nil {
			// Given up on while waiting for the answer to begin: the request was out, so its input may be billed.
			var timeout interface{ Timeout() bool }
			if sent.Load() && (ctx.Err() != nil || errors.As(err, &timeout) && timeout.Timeout()) {
				addLost(openRouterGuess(model, req, 0))
			}
			if ctx.Err() != nil {
				return spent(ctx.Err())
			}
			if time.Since(tried) >= client.Timeout {
				return spent(errTooLong(client.Timeout))
			}
			lastErr = &downError{err}
		} else {
			var raw []byte
			var got orStream
			streamed := resp.StatusCode == 200 && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
			if streamed {
				raw, got = readOpenRouterStream(resp.Body, req.Live)
			} else {
				var rerr error
				raw, rerr = io.ReadAll(io.LimitReader(resp.Body, 32<<20))
				got.broke = resp.StatusCode == 200 && rerr != nil
			}
			resp.Body.Close()
			if id := resp.Header.Get("X-Generation-Id"); id != "" {
				got.id = id
			}
			var out struct {
				Model   string `json:"model"`
				Choices []struct {
					Message struct {
						Content   string         `json:"content"`
						ToolCalls []WireToolCall `json:"tool_calls"`
					} `json:"message"`
					FinishReason string `json:"finish_reason"`
				} `json:"choices"`
				Usage *struct {
					In      int      `json:"prompt_tokens"`
					Out     int      `json:"completion_tokens"`
					Cost    *float64 `json:"cost"`
					Details struct {
						Cached int `json:"cached_tokens"`
					} `json:"prompt_tokens_details"`
				} `json:"usage"`
				Error *struct {
					Code    any    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			_ = json.Unmarshal(raw, &out)
			if resp.StatusCode == 200 && !got.broke && out.Error == nil && len(out.Choices) > 0 {
				r := &Response{Text: out.Choices[0].Message.Content, Cut: out.Choices[0].FinishReason == "length", StopReason: out.Choices[0].FinishReason, Calls: FromWireCalls(out.Choices[0].Message.ToolCalls), Model: model, ElapsedSecond: time.Since(start).Seconds()}
				if u := out.Usage; u != nil {
					r.InTokens, r.OutTokens, r.CacheRead = u.In-u.Details.Cached, u.Out, u.Details.Cached
					if r.InTokens < 0 {
						r.InTokens = 0
					}
					if u.Cost != nil {
						r.CostUSD = *u.Cost
					} else if m := OpenRouterModels.Get(model); m != nil {
						cache := m.cacheTok
						if cache == 0 {
							cache = m.inTok
						}
						r.CostUSD = float64(r.InTokens)*m.inTok + float64(r.CacheRead)*cache + float64(r.OutTokens)*m.outTok
					}
				} else if streamed {
					// The answer is complete but the connection ended before the figures that follow it.
					u := openRouterBrokenCost(ctx, key, model, req, got)
					r.InTokens, r.OutTokens, r.CacheRead, r.CostUSD = u.InTokens, u.OutTokens, u.CacheRead, u.CostUSD
				}
				r.InTokens += lost.InTokens
				r.OutTokens += lost.OutTokens
				r.CacheRead += lost.CacheRead
				r.CostUSD += lost.CostUSD
				r.ModelMax, r.Afford = modelMax, afford
				return r, nil
			}
			// An error part way through an answer with nothing written is not billed, unless OpenRouter has it on record.
			if got.broke {
				if got.chars > 0 || !got.refused || ctx.Err() != nil {
					addLost(openRouterBrokenCost(ctx, key, model, req, got))
					broke++
				} else if u, ok := openRouterLookup(ctx, key, got.id); ok {
					addLost(u)
					broke++
				}
				if ctx.Err() != nil {
					return spent(ctx.Err())
				}
				if time.Since(tried) >= client.Timeout {
					return spent(errTooLong(client.Timeout))
				}
			}
			ce := &openRouterError{Status: resp.StatusCode}
			if out.Error != nil {
				ce.Message = out.Error.Message
				if n, ok := out.Error.Code.(float64); ok && resp.StatusCode == 200 {
					ce.Status = int(n)
				}
			}
			if ce.Message == "" {
				ce.Message = strings.TrimSpace(string(raw))
			}
			// OpenRouter refuses a max_tokens that the account's credit does not cover, and says what it would.
			if m := canAfford.FindStringSubmatch(ce.Message); ce.Status == 402 && m != nil && afford == 0 {
				need := req.MinTokens
				if need <= 0 {
					need = 4000
				}
				if n, err := strconv.Atoi(m[1]); err == nil && n >= min(need, req.MaxTokens) && n < req.MaxTokens {
					modelMax, afford = 0, n
					body["max_tokens"] = n
					b, _ = json.Marshal(body)
					continue
				}
			}
			ce.Message = shortMsg(ce.Message)
			// 400 bad request, 401 bad key, 402 out of credits, 403 moderation or a key's limit, 404 no such model.
			if ce.Status != 429 && ce.Status < 500 && ce.Status != 200 {
				return spent(ce)
			}
			lastErr = ce
			if got.broke && ce.Status == 200 { // the connection was lost, or the answer ended early: it may work later
				lastErr = &downError{ce}
			}
			// A broken answer that is billed is not asked for over and over (as with Claude).
			if broke >= maxBrokenTries {
				return spent(lastErr)
			}
		}
		if err := waitRetry(ctx, attempt); err != nil {
			return spent(err)
		}
	}
	return spent(lastErr)
}

var canAfford = regexp.MustCompile(`can only afford (\d+)`)

// orStream is what is known about an answer besides its text.
type orStream struct {
	id      string // the generation ID, to look its cost up by
	chars   int    // how much the model had written, thinking and tool calls included
	broke   bool   // the answer did not arrive whole
	refused bool   // it broke off with an error from OpenRouter, not with a lost connection
}

// openRouterBrokenCost is what a try that did not arrive whole is counted as.
func openRouterBrokenCost(ctx context.Context, key, model string, req Request, got orStream) Response {
	if u, ok := openRouterLookup(ctx, key, got.id); ok {
		return u
	}
	return openRouterGuess(model, req, got.chars)
}

// openRouterGuess counts a try nobody has figures for: the input at about three characters a token, as the estimate
// before the call does, and what had arrived of the answer. Zero cost when the model has no known price.
func openRouterGuess(model string, req Request, chars int) Response {
	u := Response{InTokens: req.Size() / 3, OutTokens: chars / 3}
	if m := OpenRouterModels.Get(model); m != nil {
		u.CostUSD = float64(u.InTokens)*m.inTok + float64(u.OutTokens)*m.outTok
	}
	if req.WebSearch {
		u.CostUSD += float64(WebSearchUses) * openRouterSearchUSD // the search runs before the model writes
	}
	return u
}

// openRouterSearchUSD is what OpenRouter's web plugin charges for each result.
const openRouterSearchUSD = 0.004

// openRouterLookupWaits are the pauses before each try to read a generation's record, which is written a moment after
// the call ends. Stop waits for this, so it is kept short.
var openRouterLookupWaits = []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second}

// openRouterLookup asks OpenRouter what one call used and cost. It also works when ctx is already cancelled.
func openRouterLookup(ctx context.Context, key, id string) (Response, bool) {
	if id == "" {
		return Response{}, false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	for _, wait := range openRouterLookupWaits {
		select {
		case <-ctx.Done():
			return Response{}, false
		case <-time.After(wait):
		}
		hr, _ := http.NewRequestWithContext(ctx, "GET", openRouterBaseURL()+"/v1/generation?id="+url.QueryEscape(id), nil)
		hr.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(hr)
		if err != nil {
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		var out struct {
			Data struct {
				Cost   *float64 `json:"total_cost"`
				In     int      `json:"native_tokens_prompt"`
				Out    int      `json:"native_tokens_completion"`
				Cached int      `json:"native_tokens_cached"`
			} `json:"data"`
		}
		if resp.StatusCode == 200 && json.Unmarshal(raw, &out) == nil && out.Data.Cost != nil && *out.Data.Cost >= 0 {
			d := out.Data
			return Response{InTokens: max(d.In-d.Cached, 0), OutTokens: max(d.Out, 0), CacheRead: max(d.Cached, 0), CostUSD: *d.Cost}, true
		}
		if resp.StatusCode != 200 && resp.StatusCode != 404 && resp.StatusCode != 429 && resp.StatusCode < 500 {
			break
		}
	}
	return Response{}, false
}

type openRouterError struct {
	Status  int
	Message string
}

func (e *openRouterError) Error() string {
	return fmt.Sprintf("OpenRouter %d: %s", e.Status, e.Message)
}

// maxStreamToolCalls bounds the tool calls one streamed answer may carry.
const maxStreamToolCalls = 64

// readOpenRouterStream reads a streamed chat completion, sending text to live,
// and returns the equivalent non-streamed JSON body so the caller parses one shape.
// A stream that ends without a finish reason yields an error body. The second result says what arrived of it.
func readOpenRouterStream(body io.Reader, live Sink) ([]byte, orStream) {
	live = orDiscard(live)
	var text strings.Builder
	var usage json.RawMessage
	var finish string
	var errBody json.RawMessage
	var calls []WireToolCall
	var got orStream
	_ = sseData(body, func(data string) bool {
		if data == "[DONE]" {
			return false
		}
		var ch struct {
			ID      string `json:"id"`
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					Reasoning string `json:"reasoning"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage json.RawMessage `json:"usage"`
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal([]byte(data), &ch) != nil {
			return true // keep-alive comments and the like
		}
		if ch.ID != "" {
			got.id = ch.ID
		}
		if len(ch.Error) > 0 && string(ch.Error) != "null" {
			errBody = ch.Error
			return false
		}
		for _, c := range ch.Choices {
			got.chars += len(c.Delta.Content) + len(c.Delta.Reasoning)
			for _, tc := range c.Delta.ToolCalls {
				got.chars += len(tc.Function.Name) + len(tc.Function.Arguments)
			}
			if c.Delta.Content != "" {
				text.WriteString(c.Delta.Content)
				live.Write(c.Delta.Content)
			}
			for _, tc := range c.Delta.ToolCalls { // pieces keyed by index
				if tc.Index < 0 || tc.Index >= maxStreamToolCalls {
					continue // an index from the wire is never trusted as a slice position
				}
				for len(calls) <= tc.Index {
					calls = append(calls, WireToolCall{Type: "function"})
				}
				w := &calls[tc.Index]
				if tc.ID != "" {
					w.ID = tc.ID
				}
				w.Function.Name += tc.Function.Name
				w.Function.Arguments += tc.Function.Arguments
			}
			if c.FinishReason != nil {
				finish = *c.FinishReason
			}
		}
		if len(ch.Usage) > 0 && string(ch.Usage) != "null" {
			usage = ch.Usage
		}
		return true
	})
	if errBody != nil {
		b, _ := json.Marshal(map[string]any{"error": errBody})
		got.broke, got.refused = true, true
		return b, got
	}
	if finish == "" {
		b, _ := json.Marshal(map[string]any{"error": map[string]any{"code": 502, "message": "OpenRouter stream ended early"}})
		got.broke = true
		return b, got
	}
	msg := map[string]any{"content": text.String()}
	if len(calls) > 0 {
		msg["tool_calls"] = calls
	}
	out := map[string]any{"choices": []any{map[string]any{"message": msg, "finish_reason": finish}}}
	if usage != nil {
		out["usage"] = usage
	}
	b, _ := json.Marshal(out)
	return b, got
}

// openRouterUser is the user turn: plain text, or text plus image_url parts
// (data URIs) when images are attached.
func openRouterUser(req Request) any {
	if len(req.CacheAt) == 0 {
		return openAIContent(req.User, req.Images)
	}
	parts := cachedText(req)
	for _, img := range req.Images {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": img.DataURI()}})
	}
	return parts
}

func openAIContent(text string, images []Image) any {
	if len(images) == 0 {
		return text
	}
	parts := []map[string]any{{"type": "text", "text": text}}
	for _, img := range images {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": img.DataURI()}})
	}
	return parts
}
