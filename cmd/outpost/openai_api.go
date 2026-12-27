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
	"cmp"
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
	for _, pre := range []string{"", "/ollama"} { // Ollama has the OpenAI API at the same address, and its apps use both
		mux.HandleFunc("GET "+pre+"/v1/models", c.apiCORS(c.authAPI(c.handleV1Models)))
		mux.HandleFunc("GET "+pre+"/v1/models/{id...}", c.apiCORS(c.authAPI(c.handleV1Model)))
		mux.HandleFunc("POST "+pre+"/v1/chat/completions", c.apiCORS(c.authAPI(c.handleV1Chat)))
		mux.HandleFunc("POST "+pre+"/v1/responses", c.apiCORS(c.authAPI(c.handleV1Responses))) // openai_responses.go
		mux.HandleFunc("POST "+pre+"/v1/embeddings", c.apiCORS(c.authAPI(c.handleV1Embeddings)))
	}
	mux.HandleFunc("OPTIONS /v1/", c.apiCORS(func(w http.ResponseWriter, r *http.Request) {}))
	c.openAIImageRoutes(mux)
	c.anthropicRoutes(mux)
	c.ollamaRoutes(mux)
}

// oaiError writes an error in the OpenAI shape.
func oaiError(w http.ResponseWriter, status int, typ, msg string) {
	writeJSON(w, status, map[string]any{"error": oaiErr(typ, nil, msg)})
}

// oaiErr is the error object itself. The official libraries hand code to the app, which acts on some of them
// (context_length_exceeded, model_not_found); nil when there is none.
func oaiErr(typ string, code any, msg string) map[string]any {
	return map[string]any{"message": advised(msg), "type": typ, "param": nil, "code": code}
}

// oaiModelErr is the error for a request whose model could not be had (apiAcquire).
func oaiModelErr(status int, err error) map[string]any {
	if status == http.StatusNotFound {
		return oaiErr("invalid_request_error", "model_not_found", err.Error())
	}
	return oaiErr("server_error", nil, err.Error())
}

// authAPI accepts a signed-in browser session or any API token, including chat-only ones.
func (c *Controller) authAPI(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ok := false
		var who *User
		c.mu.Lock()
		if who = c.sealedUserLocked(r); who != nil {
			ok = true // from the account's own Hermes or OpenClaw, which holds no key (sealed_run.go)
		} else if k, found := c.liveSessionLocked(r); found {
			who = c.sessionUserLocked(k) // nil for an account that is gone or disabled
			ok = who != nil
		}
		if !ok {
			if i := c.bearerAPIToken(r); i >= 0 && c.apiTokens[i].Scope != "mcp" && c.apiTokens[i].Scope != "run" && c.tokenUserLocked(&c.apiTokens[i]) != nil {
				ok, who = true, c.tokenUserLocked(&c.apiTokens[i])
				withToken(r, c.apiTokens[i])
				if isDue(c.apiTokens[i].LastUsed, time.Now(), time.Minute) {
					c.apiTokens[i].LastUsed = time.Now()
					c.saveAPITokensLocked()
				}
			}
		}
		c.mu.Unlock()
		if !ok {
			apiAuthError(w, r)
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
	if forAnthropic(r) {
		c.handleAnthropicModels(w, r)
		return
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": c.v1Models()})
}

// v1Models is every model the OpenAI APIs take: chat, embedding and picture models.
func (c *Controller) v1Models() []map[string]any {
	var data []map[string]any
	now := time.Now().Unix()
	ctx := c.apiContexts() // context_length: tools such as `outpost launch` read it, other clients ignore the extra field
	// "loaded" says whether a node has the model ready now; a request naming one that is not loads it first.
	for _, m := range c.apiModels() {
		e := map[string]any{"id": m.ID, "object": "model", "created": now, "owned_by": "outpost"}
		if n := cmp.Or(ctx[m.ID], m.Ctx); n > 0 { // m.Ctx: for a model not loaded, what a request would get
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
	return data
}

// apiContexts is the largest context a node serves each loaded model with, so a client can warn when it is too small.
// For "auto" it is the smallest one loaded: any of those nodes may answer.
func (c *Controller) apiContexts() map[string]int {
	ctx := map[string]int{}
	for _, m := range c.loadedModels() {
		ctx[m.Model] = max(ctx[m.Model], m.Ctx)
		if m.Ctx > 0 && (ctx["auto"] == 0 || m.Ctx < ctx["auto"]) {
			ctx["auto"] = m.Ctx
		}
	}
	return ctx
}

// handleV1Model answers GET /v1/models/{id} (some clients probe a model before using it).
func (c *Controller) handleV1Model(w http.ResponseWriter, r *http.Request) {
	if forAnthropic(r) {
		c.handleAnthropicModel(w, r)
		return
	}
	id := r.PathValue("id")
	for _, m := range c.v1Models() {
		if m["id"] == id {
			writeJSON(w, 200, m)
			return
		}
	}
	writeJSON(w, 404, map[string]any{"error": oaiModelErr(404, errors.New("no ready node has "+id+" loaded, and Outpost cannot load it from the library"))})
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
	ReasoningEffort    string `json:"reasoning_effort"`     // "none": answer without thinking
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
		File struct {
			Name string `json:"filename"`
			Data string `json:"file_data"`
		} `json:"file"`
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
		case "file":
			if sb.Len() > 0 {
				sb.WriteString("\n\n")
			}
			sb.WriteString(apiDoc(p.File.Name, "", p.File.Data) + "\n\n")
		case "input_audio":
			return out, errAPIAudio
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
	if req.ReasoningEffort == "none" || (req.ChatTemplateKwargs.EnableThinking != nil && !*req.ChatTemplateKwargs.EnableThinking) {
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
	// "auto:no-think" or "name:no-think": for a program that can set a model's name but not reasoning_effort, such as
	// Home Assistant, where a voice command should not wait for the model to think.
	var noThink bool
	if req.Model, noThink = strings.CutSuffix(strings.TrimSpace(req.Model), ":no-think"); noThink {
		spec.Params.NoThink = true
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
	id := "chatcmpl-" + randHex(12)
	created := time.Now().Unix()
	model := firstNonEmpty(strings.TrimSpace(req.Model), "auto")
	hold := newAPIHold(w, r)
	var st *apiStream
	send := func(choices []any, extra string, v any) {
		m := map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": choices}
		if extra != "" {
			m[extra] = v
		}
		b, _ := json.Marshal(m)
		st.printf("data: %s\n\n", b)
	}
	chunk := func(delta map[string]any) {
		send([]any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}, "", nil)
		st.flush()
	}
	if req.Stream {
		st = hold.streamed("text/event-stream")
		st.fill = func() { st.printf(": still working\n\n") } // a comment: clients skip it
		st.open = func() { chunk(map[string]any{"role": "assistant", "content": ""}) }
	}
	fail := func(status int, e map[string]any) {
		if r.Context().Err() != nil {
			return
		}
		if st == nil || !st.ready {
			writeJSON(hold, status, map[string]any{"error": e})
			return
		}
		b, _ := json.Marshal(map[string]any{"error": e})
		st.printf("data: %s\n\ndata: [DONE]\n\n", b)
		st.flush()
	}
	var run *apiRun
	var code int
	hold.during(func() { run, code, err = c.apiAcquire(r.Context(), req.Model, c.apiMayRemove(r)) })
	if err != nil {
		sayWhen(hold, err)
		fail(code, oaiModelErr(code, err))
		return
	}
	defer run.release()
	model = run.model
	usage := func(out *InferenceOutput) map[string]any {
		return map[string]any{"prompt_tokens": out.PromptTokens, "completion_tokens": out.OutputTokens, "total_tokens": out.PromptTokens + out.OutputTokens,
			"prompt_tokens_details": map[string]int{"cached_tokens": out.CachedTokens}}
	}
	finishOf := func(out *InferenceOutput) string {
		finish := firstNonEmpty(out.FinishReason, "stop")
		if len(out.ToolCalls) > 0 && finish != "length" { // cut at the limit: the last call may be unfinished, and the client must know
			finish = "tool_calls"
		}
		return finish
	}
	// A thinking model sometimes ends its turn with thinking and no answer, most often after a tool result. It is asked
	// again without thinking, as in chats: a program such as Home Assistant would otherwise say nothing.
	infer := func(sink *apiSink) (*InferenceOutput, error) {
		return withAnswerAfterThinking(func(ctx context.Context, s InferenceSpec) (*InferenceOutput, error) {
			return c.apiInfer(ctx, run, s, "API: chat", sink)
		})(r.Context(), spec)
	}
	if !req.Stream {
		var out *InferenceOutput
		hold.during(func() { out, err = infer(nil) })
		if err != nil {
			f := apiFaultOf(err)
			fail(f.status, f.openAI())
			return
		}
		msg := map[string]any{"role": "assistant", "content": out.Text}
		if out.Reasoning != "" {
			msg["reasoning_content"] = out.Reasoning
		}
		if len(out.ToolCalls) > 0 {
			msg["tool_calls"] = out.ToolCalls
			if out.Text == "" {
				msg["content"] = nil // as OpenAI does: apps test for it
			}
		}
		keep(out, id)
		writeJSON(hold, 200, map[string]any{"id": id, "object": "chat.completion", "created": created, "model": firstNonEmpty(out.Model, run.model), "timings": v1Timings(out),
			"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finishOf(out)}}, "usage": usage(out)})
		return
	}
	out, err := infer(&apiSink{
		delta: func(text string, reason bool) {
			if reason {
				chunk(map[string]any{"reasoning_content": text})
			} else {
				chunk(map[string]any{"content": text})
			}
		},
		tool:  func(d *ToolDelta, first bool) { chunk(map[string]any{"tool_calls": []any{toolDeltaChunk(d, first)}}) },
		quiet: st.quiet,
	})
	if err != nil {
		f := apiFaultOf(err)
		fail(f.status, f.openAI())
		return
	}
	keep(out, id)
	send([]any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finishOf(out)}}, "timings", v1Timings(out))
	if req.StreamOptions.IncludeUsage {
		send([]any{}, "usage", usage(out))
	}
	st.printf("data: [DONE]\n\n")
	st.flush()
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
