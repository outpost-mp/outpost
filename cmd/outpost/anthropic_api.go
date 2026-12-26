package main

// Anthropic Messages API: POST /v1/messages (also under /anthropic/v1/...),
// so tools that only speak Claude's API, Claude Code among them, can run on
// the cluster's local models. Requests are translated to the same inference
// job the OpenAI API uses, and the answer back: text, tool_use and
// tool_result blocks, base64 images, streaming as Anthropic's SSE events.
// Thinking text from reasoning models is left out of the reply (it would need
// a signature the client may check). Any claude-* model name means "auto".
// Auth: an API token (full or chat only) as Authorization: Bearer or x-api-key.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

func (c *Controller) anthropicRoutes(mux *http.ServeMux) {
	for _, pre := range []string{"", "/anthropic"} {
		mux.HandleFunc("POST "+pre+"/v1/messages", c.apiCORS(c.authAPI(c.handleAnthropicMessages)))
		mux.HandleFunc("POST "+pre+"/v1/messages/count_tokens", c.apiCORS(c.authAPI(c.handleAnthropicCount)))
	}
	mux.HandleFunc("GET /anthropic/v1/models", c.apiCORS(c.authAPI(c.handleAnthropicModels)))
	mux.HandleFunc("GET /anthropic/v1/models/{id...}", c.apiCORS(c.authAPI(c.handleAnthropicModel)))
	mux.HandleFunc("OPTIONS /anthropic/", c.apiCORS(func(w http.ResponseWriter, r *http.Request) {}))
}

func antError(w http.ResponseWriter, status int, typ, msg string) {
	writeJSON(w, status, map[string]any{"type": "error", "error": map[string]any{"type": typ, "message": advised(msg)}})
}

type antBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Source    *antSource      `json:"source,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"` // tool_result: string or blocks
	IsError   bool            `json:"is_error,omitempty"`
	Title     string          `json:"title,omitempty"`   // document, search_result
	Context   string          `json:"context,omitempty"` // document
}

type antMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type antRequest struct {
	Model         string          `json:"model"`
	MaxTokens     int             `json:"max_tokens"`
	System        json.RawMessage `json:"system"`
	Messages      []antMessage    `json:"messages"`
	Stream        bool            `json:"stream"`
	Temperature   *float64        `json:"temperature"`
	TopP          *float64        `json:"top_p"`
	TopK          *int            `json:"top_k"`
	StopSequences []string        `json:"stop_sequences"`
	Tools         []struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		InputSchema map[string]any `json:"input_schema"`
		Type        string         `json:"type"`
	} `json:"tools"`
	ToolChoice *struct {
		Type string `json:"type"`
		Name string `json:"name"`
	} `json:"tool_choice"`
	Thinking struct {
		Type string `json:"type"`
	} `json:"thinking"`
	// Structured output: output_config.format is the current place, output_format the one before it.
	OutputConfig struct {
		Format antFormat `json:"format"`
	} `json:"output_config"`
	OutputFormat antFormat       `json:"output_format"`
	Thread       json.RawMessage `json:"thread"`
}

// antFormat is an output format; only json_schema exists.
type antFormat struct {
	Type   string          `json:"type"`
	Schema json.RawMessage `json:"schema"`
}

// antBlocks reads content that is a string or a list of blocks.
func antBlocks(raw json.RawMessage) ([]antBlock, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []antBlock{{Type: "text", Text: s}}, nil
	}
	var bs []antBlock
	if err := json.Unmarshal(raw, &bs); err != nil {
		return nil, errors.New("content must be a string or a list of content blocks")
	}
	return bs, nil
}

func antText(bs []antBlock) string {
	var parts []string
	for _, b := range bs {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// spec translates the request into an OpenAI-shaped inference job.
func (req *antRequest) spec() (InferenceSpec, error) {
	if len(req.Messages) == 0 {
		return InferenceSpec{}, errors.New("messages: at least one message is required")
	}
	spec := InferenceSpec{Params: InferenceParams{Temperature: req.Temperature, MaxTokens: req.MaxTokens, Stop: req.StopSequences}}
	spec.Params.TopP, spec.Params.TopK = req.TopP, req.TopK
	spec.Params.NoThink = req.Thinking.Type == "disabled"
	f := req.OutputConfig.Format
	if f.Type == "" {
		f = req.OutputFormat
	}
	if f.Type == "json_schema" && len(f.Schema) > 0 {
		spec.Params.ResponseFormat = schemaFormat(f.Schema)
	}
	sys, err := antBlocks(req.System)
	if err != nil {
		return spec, fmt.Errorf("system: %v", err)
	}
	if t := antText(sys); t != "" {
		spec.Messages = append(spec.Messages, ChatMessage{Role: "system", Content: t})
	}
	for _, t := range req.Tools {
		if t.Type != "" && t.Type != "custom" { // server tools (web_search_…, bash_…) have no local equivalent
			continue
		}
		var d ToolDef
		d.Type, d.Function.Name, d.Function.Description, d.Function.Parameters = "function", t.Name, t.Description, t.InputSchema
		if d.Function.Parameters == nil {
			d.Function.Parameters = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		spec.Tools = append(spec.Tools, d)
	}
	if req.ToolChoice != nil && len(spec.Tools) > 0 {
		var tc any
		switch req.ToolChoice.Type {
		case "any":
			tc = "required"
		case "none":
			tc = "none"
		case "tool":
			if !slices.ContainsFunc(spec.Tools, func(d ToolDef) bool { return d.Function.Name == req.ToolChoice.Name }) {
				break // a server tool, left out above: the model server refuses a choice it was not given
			}
			tc = map[string]any{"type": "function", "function": map[string]string{"name": req.ToolChoice.Name}}
		}
		if tc != nil {
			spec.Params.ToolChoice, _ = json.Marshal(tc)
		}
	}
	tidy := false
	for i, m := range req.Messages {
		bs, err := antBlocks(m.Content)
		if err != nil {
			return spec, fmt.Errorf("messages.%d: %v", i, err)
		}
		switch m.Role {
		case "user":
			// tool_result blocks become tool turns, the rest one user turn after them.
			user := ChatMessage{Role: "user"}
			var texts []string
			for _, b := range bs {
				switch b.Type {
				case "tool_result":
					inner, err := antBlocks(b.Content)
					if err != nil {
						return spec, fmt.Errorf("messages.%d: tool_result: %v", i, err)
					}
					out := antText(inner)
					for _, in := range inner {
						switch in.Type {
						case "image":
							out = strings.TrimPrefix(out+"\n"+toolImageNote, "\n")
						case "document", "search_result":
							out = strings.TrimPrefix(out+"\n"+antDoc(in), "\n")
						}
					}
					if b.IsError {
						out = "Error: " + out
					}
					spec.Messages = append(spec.Messages, ChatMessage{Role: "tool", ToolCallID: b.ToolUseID, Content: out})
				case "text":
					texts = append(texts, b.Text)
				case "document", "search_result":
					texts = append(texts, antDoc(b))
				case "image":
					if b.Source == nil || b.Source.Type != "base64" || !strings.HasPrefix(b.Source.MediaType, "image/") {
						return spec, fmt.Errorf("messages.%d: images must be base64 sources", i)
					}
					user.Images = append(user.Images, "data:"+b.Source.MediaType+";base64,"+b.Source.Data)
				}
			}
			user.Content = strings.Join(texts, "\n")
			if user.Content != "" || len(user.Images) > 0 {
				spec.Messages = append(spec.Messages, user)
			}
		case "assistant":
			a := ChatMessage{Role: "assistant"}
			var texts []string
			for _, b := range bs {
				switch b.Type {
				case "text":
					texts = append(texts, b.Text)
				case "tool_use":
					var tc WireToolCall
					tc.ID, tc.Type, tc.Function.Name = b.ID, "function", b.Name
					tc.Function.Arguments = string(b.Input)
					if tc.Function.Arguments == "" {
						tc.Function.Arguments = "{}"
					}
					a.ToolCalls = append(a.ToolCalls, tc)
				}
			}
			a.Content = strings.Join(texts, "\n")
			spec.Messages = append(spec.Messages, a)
		case "system": // an instruction given partway through; most chat templates only take one at the top
			spec.Messages = append(spec.Messages, ChatMessage{Role: "system", Content: antText(bs)})
			tidy = true
		default:
			return spec, fmt.Errorf("messages.%d: role must be user, assistant or system", i)
		}
	}
	if tidy {
		spec.Messages = respTidy(spec.Messages)
	}
	return spec, nil
}

// schemaFormat is a JSON schema as the response_format of the OpenAI API, which model servers read.
func schemaFormat(schema json.RawMessage) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "answer", "schema": schema}})
	return b
}

func antStop(out *InferenceOutput) string {
	switch {
	case out.FinishReason == "length":
		return "max_tokens"
	case len(out.ToolCalls) > 0:
		return "tool_use"
	}
	return "end_turn"
}

// antToolInput turns a tool call's argument string into the input object. The text stays as the model wrote it: decoded
// and written again, a whole number above 2^53, such as an id, would be another one.
func antToolInput(args string) json.RawMessage {
	var v map[string]json.RawMessage
	if json.Unmarshal([]byte(args), &v) != nil || v == nil {
		return json.RawMessage("{}")
	}
	return json.RawMessage(args)
}

func (c *Controller) handleAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	var req antRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&req); err != nil {
		antError(w, 400, "invalid_request_error", "bad JSON: "+err.Error())
		return
	}
	spec, err := req.spec()
	if err != nil {
		antError(w, 400, "invalid_request_error", err.Error())
		return
	}
	if len(req.Thread) > 0 && string(req.Thread) != "null" {
		// Message threads: the server keeps the conversation and later requests carry only what is new. The libraries' tool
		// runners ask for one by default, and send everything themselves after exactly this refusal. Ignoring the field
		// would answer their next request without the conversation and without the tools.
		writeJSON(w, 400, map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error",
			"message": "thread: Outpost keeps no message threads; send the whole conversation", "details": map[string]string{"error_code": "thread_unsupported_request"}}})
		return
	}
	id := "msg_" + randHex(12)
	model := firstNonEmpty(strings.TrimSpace(req.Model), "auto")
	hold := newAPIHold(w, r)
	var st *apiStream
	event := func(name string, v any) {
		b, _ := json.Marshal(v)
		st.printf("event: %s\ndata: %s\n\n", name, b)
		st.flush()
	}
	if req.Stream {
		st = hold.streamed("text/event-stream")
		st.fill = func() { event("ping", map[string]string{"type": "ping"}) }
		st.open = func() {
			event("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": id, "type": "message", "role": "assistant", "model": model,
				"content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 0, "output_tokens": 0}}})
			st.fill()
		}
	}
	fail := func(status int, typ, msg string) {
		switch {
		case r.Context().Err() != nil:
		case st == nil || !st.ready:
			antError(hold, status, typ, msg)
		default:
			event("error", map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": advised(msg)}})
		}
	}
	var run *apiRun
	var code int
	hold.during(func() { run, code, err = c.apiAcquire(r.Context(), req.Model, c.apiMayRemove(r)) })
	if err != nil {
		sayWhen(hold, err)
		switch code {
		case 404:
			fail(404, "not_found_error", err.Error())
		case 502: // the model could not be loaded
			fail(500, "api_error", err.Error())
		default: // every node busy: clients retry on 529
			fail(529, "overloaded_error", err.Error())
		}
		return
	}
	defer run.release()
	model = run.model
	usage := func(out *InferenceOutput) map[string]int {
		return map[string]int{"input_tokens": out.PromptTokens, "output_tokens": out.OutputTokens}
	}
	if !req.Stream {
		var out *InferenceOutput
		hold.during(func() { out, err = c.apiInfer(r.Context(), run, spec, "API: messages", nil) })
		if err != nil {
			fail(apiFaultOf(err).anthropic())
			return
		}
		apiCutCalls(out)
		content := []map[string]any{}
		if out.Text != "" {
			content = append(content, map[string]any{"type": "text", "text": out.Text})
		}
		for _, tc := range out.ToolCalls {
			content = append(content, map[string]any{"type": "tool_use", "id": antToolID(tc.ID), "name": tc.Function.Name, "input": antToolInput(tc.Function.Arguments)})
		}
		writeJSON(hold, 200, map[string]any{"id": id, "type": "message", "role": "assistant", "model": run.model, "content": content,
			"stop_reason": antStop(out), "stop_sequence": nil, "usage": usage(out)})
		return
	}
	idx, textOpen := 0, false
	out, err := c.apiInfer(r.Context(), run, spec, "API: messages", &apiSink{quiet: st.quiet, delta: func(text string, reason bool) {
		if reason {
			return
		}
		if !textOpen {
			event("content_block_start", map[string]any{"type": "content_block_start", "index": idx, "content_block": map[string]string{"type": "text", "text": ""}})
			textOpen = true
		}
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]string{"type": "text_delta", "text": text}})
	}})
	if err != nil {
		fail(apiFaultOf(err).anthropic())
		return
	}
	apiCutCalls(out)
	st.begin()
	if textOpen {
		event("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	for _, tc := range out.ToolCalls {
		event("content_block_start", map[string]any{"type": "content_block_start", "index": idx, "content_block": map[string]any{"type": "tool_use", "id": antToolID(tc.ID), "name": tc.Function.Name, "input": map[string]any{}}})
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]string{"type": "input_json_delta", "partial_json": string(antToolInput(tc.Function.Arguments))}})
		event("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": antStop(out), "stop_sequence": nil}, "usage": map[string]int{"input_tokens": out.PromptTokens, "output_tokens": out.OutputTokens}})
	event("message_stop", map[string]string{"type": "message_stop"})
}

// antToolID gives tool calls the toolu_ prefix clients expect, keeping llama.cpp's id inside.
func antToolID(id string) string {
	if id == "" {
		return "toolu_" + randHex(12)
	}
	if strings.HasPrefix(id, "toolu_") {
		return id
	}
	return "toolu_" + id
}

// handleAnthropicCount estimates input tokens (about 4 characters each); Claude
// Code uses it to decide when to compact a conversation.
func (c *Controller) handleAnthropicCount(w http.ResponseWriter, r *http.Request) {
	var req antRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&req); err != nil {
		antError(w, 400, "invalid_request_error", "bad JSON: "+err.Error())
		return
	}
	spec, err := req.spec()
	if err != nil {
		antError(w, 400, "invalid_request_error", err.Error())
		return
	}
	n := 0
	for _, m := range spec.Messages {
		n += len(m.Content) + 8
		for _, tc := range m.ToolCalls {
			n += len(tc.Function.Arguments) + len(tc.Function.Name)
		}
	}
	for _, t := range spec.Tools {
		b, _ := json.Marshal(t)
		n += len(b)
	}
	writeJSON(w, 200, map[string]int{"input_tokens": n/4 + 1})
}

func (c *Controller) handleAnthropicModels(w http.ResponseWriter, r *http.Request) {
	data := c.anthropicModels()
	first, last := "", ""
	if len(data) > 0 {
		first, last = data[0]["id"].(string), data[len(data)-1]["id"].(string)
	}
	writeJSON(w, 200, map[string]any{"data": data, "has_more": false, "first_id": first, "last_id": last})
}

func (c *Controller) handleAnthropicModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	for _, m := range c.anthropicModels() {
		if m["id"] == id {
			writeJSON(w, 200, m)
			return
		}
	}
	antError(w, 404, "not_found_error", "no ready node has "+id+" loaded, and Outpost cannot load it from the library")
}

func (c *Controller) anthropicModels() []map[string]any {
	data := []map[string]any{}
	now := time.Now().UTC()
	ctx := c.apiContexts()
	for _, m := range c.apiModels() {
		added := m.Added.UTC()
		if m.Added.IsZero() {
			added = now
		}
		e := map[string]any{"type": "model", "id": m.ID, "display_name": firstNonEmpty(m.Label, m.ID), "created_at": added.Format(time.RFC3339)}
		if n := ctx[m.ID]; n > 0 {
			e["max_input_tokens"], e["max_tokens"] = n, n
		}
		data = append(data, e)
	}
	return data
}
