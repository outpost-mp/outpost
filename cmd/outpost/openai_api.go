package main

// OpenAI-compatible API (idea 15): GET /v1/models and POST /v1/chat/completions
// on the controller, so editors and tools (Continue, aider, Open WebUI) can use
// the cluster. Requests need an API token (Settings → Security and tokens); a token made
// as "chat only" works here and nowhere else. "model" is a model loaded on a
// node, a library model Outpost can load for the request (api_models.go), or
// "auto" for the strongest free node. Like chat, a request only takes
// a free node slot and waits up to apiWait for one, so it never interrupts
// task work.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

var apiWait = 2 * time.Minute

func (c *Controller) openAIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/models", c.apiCORS(c.authAPI(c.handleV1Models)))
	mux.HandleFunc("GET /v1/models/{id...}", c.apiCORS(c.authAPI(c.handleV1Model)))
	mux.HandleFunc("POST /v1/chat/completions", c.apiCORS(c.authAPI(c.handleV1Chat)))
	mux.HandleFunc("POST /v1/responses", c.apiCORS(c.authAPI(c.handleV1Responses))) // openai_responses.go
	mux.HandleFunc("POST /v1/embeddings", c.apiCORS(c.authAPI(c.handleV1Embeddings)))
	mux.HandleFunc("OPTIONS /v1/", c.apiCORS(func(w http.ResponseWriter, r *http.Request) {}))
	c.openAIImageRoutes(mux)
	c.anthropicRoutes(mux)
	c.ollamaRoutes(mux)
}

// oaiError writes an error in the OpenAI shape.
func oaiError(w http.ResponseWriter, status int, typ, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": advised(msg), "type": typ, "code": nil}})
}

// authAPI accepts a signed-in browser session or any API token, including chat-only ones.
func (c *Controller) authAPI(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ok := false
		var who *User
		c.mu.Lock()
		if k, found := c.liveSessionLocked(r); found {
			who = c.sessionUserLocked(k) // nil for an account that is gone or disabled
			ok = who != nil
		}
		if !ok {
			if i := c.bearerAPIToken(r); i >= 0 && c.apiTokens[i].Scope != "mcp" && c.apiTokens[i].Scope != "run" && c.tokenUserLocked(&c.apiTokens[i]) != nil {
				ok, who = true, c.tokenUserLocked(&c.apiTokens[i])
				if isDue(c.apiTokens[i].LastUsed, time.Now(), time.Minute) {
					c.apiTokens[i].LastUsed = time.Now()
					c.saveAPITokensLocked()
				}
			}
		}
		c.mu.Unlock()
		if !ok {
			oaiError(w, 401, "invalid_request_error", "missing or unknown API token (create one under Settings → Security and tokens)")
			return
		}
		c.withUser(r, who) // whose turn it is when nodes are busy (fairline.go)
		if c.admitted(w, r) {
			return
		}
		h(w, r)
	}
}

func (c *Controller) handleV1Models(w http.ResponseWriter, r *http.Request) {
	var data []map[string]any
	now := time.Now().Unix()
	// context_length is the largest context a node serves the model with, so tools such as `outpost launch` can
	// warn when it is too small for them. For "auto" it is the smallest one loaded: any of those nodes may answer.
	// Other clients ignore the extra field.
	ctx := map[string]int{}
	for _, m := range c.loadedModels() {
		ctx[m.Model] = max(ctx[m.Model], m.Ctx)
		if m.Ctx > 0 && (ctx["auto"] == 0 || m.Ctx < ctx["auto"]) {
			ctx["auto"] = m.Ctx
		}
	}
	// "loaded" says whether a node has the model ready now; a request naming one that is not loads it first.
	for _, m := range c.apiModels() {
		e := map[string]any{"id": m.ID, "object": "model", "created": now, "owned_by": "outpost"}
		if n := ctx[m.ID]; n > 0 {
			e["context_length"] = n
		}
		if m.ID != "auto" {
			e["loaded"] = m.Loaded
		}
		data = append(data, e)
	}
	for _, id := range c.readyEmbeddingModels() {
		data = append(data, map[string]any{"id": id, "object": "model", "created": now, "owned_by": "outpost", "capabilities": []string{"embedding"}})
	}
	if c.imageAPIOn() {
		for i := range imageCatalog {
			if imageCatalog[i].Kind != genImage {
				continue
			}
			data = append(data, map[string]any{"id": imageCatalog[i].ID, "object": "model", "created": now, "owned_by": "outpost", "capabilities": []string{"image"}})
		}
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": data})
}

// handleV1Model answers GET /v1/models/{id} (some clients probe a model before using it).
func (c *Controller) handleV1Model(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	for _, m := range c.apiModels() {
		if m.ID == id {
			writeJSON(w, 200, map[string]any{"id": id, "object": "model", "created": time.Now().Unix(), "owned_by": "outpost"})
			return
		}
	}
	oaiError(w, 404, "invalid_request_error", "no ready node has "+id+" loaded, and Outpost cannot load it from the library")
}

// v1Message accepts content as a string or as a list of parts (text only;
// image parts become data URIs for vision models).
type v1Message struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []WireToolCall  `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
}

type v1Request struct {
	Model       string      `json:"model"`
	Messages    []v1Message `json:"messages"`
	Stream      bool        `json:"stream"`
	MaxTokens   int         `json:"max_tokens"`
	MaxCompl    int         `json:"max_completion_tokens"`
	Temperature *float64    `json:"temperature"`
	Stop        any         `json:"stop"`
	Tools       []ToolDef   `json:"tools"`

	TopP             *float64        `json:"top_p"`
	TopK             *int            `json:"top_k"`
	MinP             *float64        `json:"min_p"`
	Seed             *int            `json:"seed"`
	PresencePenalty  *float64        `json:"presence_penalty"`
	FrequencyPenalty *float64        `json:"frequency_penalty"`
	ToolChoice       json.RawMessage `json:"tool_choice"`
	// ChatTemplateKwargs is the llama.cpp name for template switches; only enable_thinking is read.
	ChatTemplateKwargs struct {
		EnableThinking *bool `json:"enable_thinking"`
	} `json:"chat_template_kwargs"`
	ResponseFormat json.RawMessage `json:"response_format"`
	StreamOptions  struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	PreviousResponseID string `json:"previous_response_id"` // continue an earlier answer (openai_state.go)
	Store              *bool  `json:"store"`                // false: do not keep this answer for continuing
}

func (m v1Message) toChat() (ChatMessage, error) {
	out := ChatMessage{Role: m.Role, ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID}
	switch m.Role {
	case "system", "developer":
		out.Role = "system"
	case "user", "assistant", "tool":
	default:
		return out, fmt.Errorf("unknown role %q", m.Role)
	}
	if len(m.Content) == 0 || string(m.Content) == "null" {
		return out, nil
	}
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		out.Content = s
		return out, nil
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(m.Content, &parts); err != nil {
		return out, errors.New("content must be a string or a list of parts")
	}
	var sb strings.Builder
	for _, p := range parts {
		switch p.Type {
		case "text":
			sb.WriteString(p.Text)
		case "image_url":
			if !strings.HasPrefix(p.ImageURL.URL, "data:image/") {
				return out, errors.New("images must be sent as data: URIs")
			}
			out.Images = append(out.Images, p.ImageURL.URL)
		}
	}
	out.Content = sb.String()
	return out, nil
}

func (req *v1Request) spec() (InferenceSpec, error) {
	if len(req.Messages) == 0 {
		return InferenceSpec{}, errors.New("messages is required")
	}
	spec := InferenceSpec{Tools: req.Tools, Params: InferenceParams{Temperature: req.Temperature, MaxTokens: req.MaxTokens}}
	spec.Params.TopP, spec.Params.Seed = req.TopP, req.Seed
	spec.Params.TopK, spec.Params.MinP = req.TopK, req.MinP
	spec.Params.PresencePenalty, spec.Params.FrequencyPenalty = req.PresencePenalty, req.FrequencyPenalty
	if req.ChatTemplateKwargs.EnableThinking != nil && !*req.ChatTemplateKwargs.EnableThinking {
		spec.Params.NoThink = true // a thinking model answers without thinking (builds that ignore it just think)
	}
	if len(req.Tools) > 0 && string(req.ToolChoice) != "null" {
		spec.Params.ToolChoice = req.ToolChoice
	}
	if string(req.ResponseFormat) != "null" {
		spec.Params.ResponseFormat = req.ResponseFormat
	}
	if req.MaxCompl > 0 {
		spec.Params.MaxTokens = req.MaxCompl
	}
	switch st := req.Stop.(type) {
	case string:
		spec.Params.Stop = []string{st}
	case []any:
		for _, x := range st {
			if s, ok := x.(string); ok {
				spec.Params.Stop = append(spec.Params.Stop, s)
			}
		}
	}
	for _, m := range req.Messages {
		cm, err := m.toChat()
		if err != nil {
			return spec, err
		}
		spec.Messages = append(spec.Messages, cm)
	}
	return spec, nil
}

func (c *Controller) handleV1Chat(w http.ResponseWriter, r *http.Request) {
	var req v1Request
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&req); err != nil {
		oaiError(w, 400, "invalid_request_error", "bad JSON: "+err.Error())
		return
	}
	spec, err := req.spec()
	if err != nil {
		oaiError(w, 400, "invalid_request_error", err.Error())
		return
	}
	owner := ""
	if u := c.identify(r); u != nil {
		owner = u.ID
	}
	if req.PreviousResponseID != "" {
		saved, err := c.v1State.history(req.PreviousResponseID, owner)
		if err != nil {
			oaiError(w, 404, "invalid_request_error", err.Error())
			return
		}
		spec.Messages = v1WithHistory(saved, spec.Messages)
	}
	history := spec.Messages // what the answer continues, kept for the next turn
	keep := func(out *InferenceOutput, id string) {
		if req.Store == nil || *req.Store {
			c.v1State.save(id, owner, append(append([]ChatMessage(nil), history...), v1AssistantMessage(out)))
		}
	}
	model := strings.TrimSpace(req.Model)
	if model == "outpost" {
		model = "auto"
	}
	want := model
	if want == "auto" || want == "" {
		want = ""
	}
	if err := c.ensureModelReady(r.Context(), want, c.apiMayRemove(r)); err != nil {
		if r.Context().Err() == nil {
			oaiError(w, loadErrCode(err), "server_error", err.Error())
		}
		return
	}
	node, err := c.acquireAPINode(r.Context(), want)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		code := 503
		if strings.Contains(err.Error(), "no ready node has") {
			code = 404
		}
		oaiError(w, code, "server_error", err.Error())
		return
	}
	defer c.releaseNode(node)
	ctxTok := c.nodeCtx(node)
	if spec.Params.MaxTokens <= 0 || spec.Params.MaxTokens > ctxTok {
		spec.Params.MaxTokens = min(4096, ctxTok/2)
	}
	id := "chatcmpl-" + randHex(12)
	created := time.Now().Unix()
	if !req.Stream {
		out, err := c.runInferenceJob(r.Context(), node, spec, "API: chat", chatTimeout)
		if err != nil {
			if r.Context().Err() == nil {
				oaiError(w, 502, "server_error", err.Error())
			}
			return
		}
		msg := map[string]any{"role": "assistant", "content": out.Text}
		finish := firstNonEmpty(out.FinishReason, "stop")
		if len(out.ToolCalls) > 0 {
			msg["tool_calls"] = out.ToolCalls
			finish = "tool_calls"
		}
		keep(out, id)
		writeJSON(w, 200, map[string]any{"id": id, "object": "chat.completion", "created": created, "model": out.Model, "timings": v1Timings(out),
			"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}},
			"usage": map[string]any{"prompt_tokens": out.PromptTokens, "completion_tokens": out.OutputTokens, "total_tokens": out.PromptTokens + out.OutputTokens,
				"prompt_tokens_details": map[string]int{"cached_tokens": out.CachedTokens}}})
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		oaiError(w, 500, "server_error", "this connection cannot stream the answer: ask without streaming, or check the proxy in front of Outpost")
		return
	}
	// The node's streamed text arrives through the live hub under a key of its own.
	key := "api_" + id
	live := taskLive.begin(key, "", "API", c.nodeLabel(node), false)
	_, ch, cancel := taskLive.subscribe(key)
	defer cancel()
	type result struct {
		out *InferenceOutput
		err error
	}
	done := make(chan result, 1)
	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	spec.StreamTools = len(spec.Tools) > 0
	go func() {
		out, err := c.runInferenceJobLive(ctx, node, spec, "API: chat", chatTimeout, live)
		live.End()
		done <- result{out, err}
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	modelName := firstNonEmpty(model, "auto")
	c.mu.Lock()
	if hb := c.lastHB[node]; hb != nil && hb.LoadedModel != "" {
		modelName = hb.LoadedModel
	}
	c.mu.Unlock()
	chunk := func(delta map[string]any, finish any) {
		b, _ := json.Marshal(map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": modelName,
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	chunk(map[string]any{"role": "assistant", "content": ""}, nil)
	fl.Flush()
	streamedTools := map[int]bool{} // tool-call indexes already announced to the client
	forward := func(ev liveEvent) {
		if ev.T == "tool" && ev.Tool != nil {
			chunk(map[string]any{"tool_calls": []any{toolDeltaChunk(ev.Tool, !streamedTools[ev.Tool.Index])}}, nil)
			streamedTools[ev.Tool.Index] = true
			return
		}
		if ev.T != "delta" || ev.Text == "" {
			return
		}
		if ev.Reason {
			chunk(map[string]any{"reasoning_content": ev.Text}, nil)
		} else {
			chunk(map[string]any{"content": ev.Text}, nil)
		}
	}
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				ch = nil
				continue
			}
			forward(ev)
			fl.Flush()
		case res := <-done:
			// Text still queued in the hub went out before the call ended.
			for n := len(ch); ch != nil && n > 0; n-- {
				forward(<-ch)
			}
			if res.err != nil {
				if r.Context().Err() == nil {
					b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": res.err.Error(), "type": "server_error"}})
					fmt.Fprintf(w, "data: %s\n\n", b)
					fmt.Fprint(w, "data: [DONE]\n\n")
					fl.Flush()
				}
				return
			}
			finish := firstNonEmpty(res.out.FinishReason, "stop")
			if len(res.out.ToolCalls) > 0 {
				if len(streamedTools) == 0 { // an older node: the calls only come with the final output
					calls := make([]map[string]any, len(res.out.ToolCalls))
					for i, tc := range res.out.ToolCalls {
						calls[i] = map[string]any{"index": i, "id": tc.ID, "type": "function", "function": tc.Function}
					}
					chunk(map[string]any{"tool_calls": calls}, nil)
				}
				finish = "tool_calls"
			}
			keep(res.out, id)
			b, _ := json.Marshal(map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": modelName,
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}, "timings": v1Timings(res.out)})
			fmt.Fprintf(w, "data: %s\n\n", b)
			fmt.Fprint(w, "data: [DONE]\n\n")
			fl.Flush()
			return
		case <-r.Context().Done():
			return
		}
	}
}

// toolDeltaChunk is one entry of a streamed delta's tool_calls list. The first fragment of a call
// carries its id, type and name, later ones only the next piece of the arguments, as OpenAI clients expect.
func toolDeltaChunk(d *ToolDelta, first bool) map[string]any {
	fn := map[string]any{"arguments": d.Args}
	if first || d.Name != "" {
		fn["name"] = d.Name
	}
	m := map[string]any{"index": d.Index, "function": fn}
	if first {
		m["id"] = firstNonEmpty(d.ID, "call_"+randHex(12))
		m["type"] = "function"
	} else if d.ID != "" {
		m["id"] = d.ID
	}
	return m
}
