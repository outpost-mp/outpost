package main

// Shared core of the Anthropic Messages and Ollama APIs (anthropic_api.go,
// ollama_api.go) and of the OpenAI ones: pick a node like model "auto" (or the
// node that has the named model), run one inference job and hand the streamed
// text to the caller. Errors and signs of life for the client: api_client.go.

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

type apiRun struct {
	node, model string // node id and the model it has loaded
	ctxTok      int
	release     func()
}

// apiAcquire reserves a free slot for model ("" or "auto" = the strongest
// free node). A library model no node has loaded is loaded first (api_models.go);
// mayRemove says whether that may remove other models from a node's disk to make
// room. It returns an HTTP status with the error.
func (c *Controller) apiAcquire(ctx context.Context, model string, mayRemove bool) (*apiRun, int, error) {
	model = strings.TrimSpace(model)
	want := c.apiModelAlias(model)
	if want == "auto" || want == "outpost" {
		want = ""
	}
	if err := c.ensureModelReady(ctx, want, mayRemove); err != nil {
		return nil, loadErrCode(err), err
	}
	node, err := c.acquireAPINode(ctx, want)
	if err != nil {
		code := 503
		if retryIn(err) == 0 && strings.Contains(err.Error(), "no ready node has") {
			code = 404
		}
		return nil, code, err
	}
	run := &apiRun{node: node, model: firstNonEmpty(want, "auto"), ctxTok: c.nodeCtx(node), release: func() {
		if p := recover(); p != nil { // deferred by its callers; running after a fault (crash.go)
			defer crashAfterCleanup("an API call's release", p)()
		}
		c.releaseNode(node)
	}}
	c.mu.Lock()
	if hb := c.peekLiveLocked(node).hb; hb != nil && hb.LoadedModel != "" {
		run.model = hb.LoadedModel
	}
	c.mu.Unlock()
	return run, 0, nil
}

// apiModelAlias maps names a client cannot change to "auto": Claude Code asks
// for claude-* models (its main and its small fast model) unless told otherwise,
// and Ollama clients often add ":latest".
func (c *Controller) apiModelAlias(m string) string {
	if strings.HasPrefix(m, "claude-") {
		return ""
	}
	m = strings.TrimSuffix(m, ":latest")
	return m
}

// apiAnswerTimeout is the longest one answer of the outside APIs may take, reading the prompt included. Longer than
// a chat's (chatTimeout): a chat holds its own length to the node's speed, but a client asks for what it asks for,
// and an agent such as Hermes repeats a cut-off answer from the start. A client that goes away still ends the job.
const apiAnswerTimeout = time.Hour

// apiSink takes a streamed answer. All its functions are called from the goroutine that called apiInfer, so they may
// write to the client. Only delta is required.
type apiSink struct {
	delta func(text string, reason bool) // answer text, or thinking with reason set
	tool  func(d *ToolDelta, first bool) // a piece of a tool call; first: nothing of this call was sent yet
	quiet func()                         // time to show the client that the answer is still being worked on
}

// apiInfer runs the call on the reserved node; sink (nil: not streamed) gets the answer as it is written.
func (c *Controller) apiInfer(ctx context.Context, run *apiRun, spec InferenceSpec, label string, sink *apiSink) (*InferenceOutput, error) {
	if spec.Params.MaxTokens <= 0 || spec.Params.MaxTokens > run.ctxTok {
		spec.Params.MaxTokens = min(4096, run.ctxTok/2)
	}
	if sink == nil {
		return c.runInferenceJob(ctx, run.node, spec, label, apiAnswerTimeout)
	}
	spec.StreamTools = sink.tool != nil && len(spec.Tools) > 0
	key := "api_" + randHex(12)
	live := taskLive.begin(key, "", "API", c.nodeLabel(run.node), false)
	_, ch, cancel := taskLive.subscribe(key)
	defer cancel()
	type result struct {
		out *InferenceOutput
		err error
	}
	done := make(chan result, 1)
	ctx2, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		out, err := c.runInferenceJobLive(ctx2, run.node, spec, label, apiAnswerTimeout, live)
		live.End()
		done <- result{out, err}
	}()
	sent := newAPISent(sink)
	quiet := time.NewTimer(apiOpenAfter)
	defer quiet.Stop()
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				ch = nil
				continue
			}
			sent.forward(ev)
		case <-quiet.C:
			if sink.quiet != nil {
				sink.quiet()
			}
			quiet.Reset(apiQuietMax)
		case res := <-done:
			for n := len(ch); ch != nil && n > 0; n-- {
				sent.forward(<-ch)
			}
			if res.err != nil {
				return nil, res.err
			}
			return res.out, sent.rest(res.out)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// apiSent remembers what of an answer reached the client. The live hub drops a reader that falls too far behind (a
// slow client on a fast model); the finished answer then has the part that is missing.
type apiSent struct {
	sink        *apiSink
	text, think strings.Builder
	args        map[int]*strings.Builder // by the model server's number of the tool call
	named       map[int]bool             // calls whose name went out: the finished answer has only those
}

func newAPISent(sink *apiSink) *apiSent {
	return &apiSent{sink: sink, args: map[int]*strings.Builder{}, named: map[int]bool{}}
}

func (s *apiSent) forward(ev liveEvent) {
	switch {
	case ev.T == "tool" && ev.Tool != nil && s.sink.tool != nil:
		s.tool(ev.Tool)
	case ev.T == "delta" && ev.Text != "":
		s.delta(ev.Text, ev.Reason)
	}
}

func (s *apiSent) delta(text string, reason bool) {
	if reason {
		s.think.WriteString(text)
	} else {
		s.text.WriteString(text)
	}
	s.sink.delta(text, reason)
}

func (s *apiSent) tool(d *ToolDelta) {
	b := s.args[d.Index]
	first := b == nil
	if first {
		b = &strings.Builder{}
		s.args[d.Index] = b
	}
	b.WriteString(d.Args)
	s.named[d.Index] = s.named[d.Index] || d.Name != ""
	s.sink.tool(d, first)
}

// rest sends what the stream left out, or fails when that cannot be told: a client must never take a part of an
// answer for the whole.
func (s *apiSent) rest(out *InferenceOutput) error {
	if more, ok := strings.CutPrefix(out.Reasoning, s.think.String()); ok && more != "" && s.text.Len() == 0 {
		s.delta(more, true)
	}
	more, ok := strings.CutPrefix(out.Text, s.text.String())
	if !ok && len(out.Text) > s.text.Len() {
		return errAnswerGap
	}
	if ok && more != "" {
		s.delta(more, false)
	}
	if s.sink.tool == nil {
		return nil
	}
	// By order, not by number: a model server may number its calls from 1 or leave gaps, and the finished list has none.
	next := 0
	for i := range s.args {
		next = max(next, i+1)
	}
	order := slices.Sorted(maps.Keys(s.named))
	order = slices.DeleteFunc(order, func(i int) bool { return !s.named[i] })
	for k, tc := range out.ToolCalls {
		if k >= len(order) {
			s.tool(&ToolDelta{Index: next, ID: tc.ID, Name: tc.Function.Name, Args: tc.Function.Arguments})
			next++
			continue
		}
		have := s.args[order[k]].String()
		more, ok := strings.CutPrefix(tc.Function.Arguments, have)
		if !ok && len(tc.Function.Arguments) > len(have) {
			return errAnswerGap
		}
		if ok && more != "" {
			s.tool(&ToolDelta{Index: order[k], Args: more})
		}
	}
	return nil
}

var errAnswerGap = errors.New("part of the answer was lost on the way: ask again")

// apiCORS answers browser preflights and adds the CORS headers for origins
// listed in Settings (api_cors_origins). Requests from other origins get no
// CORS headers, so browsers keep blocking them as before.
func (c *Controller) apiCORS(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o != "" && c.corsAllowed(o) {
			w.Header().Set("Access-Control-Allow-Origin", o)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", apiCORSHeaders(r))
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.Header().Set("Access-Control-Expose-Headers", "Retry-After") // else a page's library cannot read it (api_retry.go)
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		h(w, r)
	}
}

// apiCORSHeaders lists the headers a page may send: the ones every client needs, and what the official libraries add
// about themselves (X-Stainless-Lang and so on), which change from version to version.
func apiCORSHeaders(r *http.Request) string {
	out := "Authorization, Content-Type, X-Api-Key, Anthropic-Version, Anthropic-Beta, Anthropic-Dangerous-Direct-Browser-Access"
	for _, h := range strings.Split(clip(r.Header.Get("Access-Control-Request-Headers"), 2000), ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		if strings.HasPrefix(h, "x-stainless-") || strings.HasPrefix(h, "openai-") || strings.HasPrefix(h, "anthropic-") {
			if strings.Trim(h, "abcdefghijklmnopqrstuvwxyz0123456789-") == "" {
				out += ", " + h
			}
		}
	}
	return out
}

func (c *Controller) corsAllowed(origin string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, o := range c.settings.APICORSOrigins {
		if strings.EqualFold(strings.TrimRight(o, "/"), strings.TrimRight(origin, "/")) {
			return true
		}
	}
	return false
}

// apiCutCalls drops the tool calls that an answer cut at its length limit left unfinished: their arguments are not
// JSON, and a client would run the tool with whatever could be read of them.
func apiCutCalls(out *InferenceOutput) {
	if out.FinishReason != "length" {
		return
	}
	var whole []WireToolCall
	for _, tc := range out.ToolCalls {
		if json.Valid([]byte(tc.Function.Arguments)) {
			whole = append(whole, tc)
		}
	}
	out.ToolCalls = whole
}

const maxCORSOrigins = 20

// normCORSOrigins keeps http(s) origins only, without paths, at most maxCORSOrigins.
func normCORSOrigins(in []string) []string {
	var out []string
	for _, o := range in {
		o = strings.TrimRight(strings.TrimSpace(o), "/")
		scheme, host, _ := strings.Cut(o, "://")
		if (scheme == "http" || scheme == "https") && host != "" && !strings.Contains(host, "/") && len(out) < maxCORSOrigins {
			out = append(out, o)
		}
	}
	return out
}

// maxJSONBody caps a small JSON request (settings, a message, an answer) for
// handlers that have no reason to accept more. Without a cap one request,
// including a sign-in attempt from someone not signed in, could make the
// controller read an endless body into memory.
const maxJSONBody = 4 << 20
