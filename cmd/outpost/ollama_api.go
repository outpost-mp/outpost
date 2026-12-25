package main

// Ollama-compatible API under /ollama/api/...: chat, generate, embed, tags, show,
// version and ps, for apps that only know Ollama. Point them at
// https://<controller>:8443/ollama. Models are the ones loaded on nodes,
// "auto", and library models Outpost loads when a request names them; pull, push, create and delete are refused because models
// are managed on the Models page. Streaming is newline-delimited JSON as
// Ollama sends it. Auth is an API token like the other APIs, so the app must
// be able to send an Authorization header.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

func (c *Controller) ollamaRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /ollama/api/chat", c.apiCORS(c.authAPI(c.handleOllamaChat)))
	mux.HandleFunc("POST /ollama/api/generate", c.apiCORS(c.authAPI(c.handleOllamaGenerate)))
	mux.HandleFunc("GET /ollama/api/tags", c.apiCORS(c.authAPI(c.handleOllamaTags)))
	mux.HandleFunc("GET /ollama/api/ps", c.apiCORS(c.authAPI(c.handleOllamaPs)))
	mux.HandleFunc("POST /ollama/api/show", c.apiCORS(c.authAPI(c.handleOllamaShow)))
	mux.HandleFunc("GET /ollama/api/version", c.apiCORS(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"version": "0.9.6"}) // the Ollama version whose features are here (thinking, embed, capabilities), which clients check; this is not Outpost's version
	}))
	mux.HandleFunc("GET /ollama/{$}", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "Ollama is running") })
	mux.HandleFunc("POST /ollama/api/embed", c.apiCORS(c.authAPI(c.handleOllamaEmbed)))
	mux.HandleFunc("POST /ollama/api/embeddings", c.apiCORS(c.authAPI(c.handleOllamaEmbed)))
	mux.HandleFunc("POST /ollama/api/pull", c.apiCORS(c.authAPI(c.handleOllamaPull)))
	for _, p := range []string{"push", "create", "delete", "copy"} {
		method := "POST "
		if p == "delete" {
			method = "DELETE "
		}
		mux.HandleFunc(method+"/ollama/api/"+p, c.apiCORS(func(w http.ResponseWriter, r *http.Request) {
			ollamaError(w, 400, ollamaManaged)
		}))
	}
	mux.HandleFunc("OPTIONS /ollama/", c.apiCORS(func(w http.ResponseWriter, r *http.Request) {}))
}

const ollamaManaged = "models are managed in Outpost's web UI (Models page), not through this API"

func ollamaError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": advised(msg)})
}

type ollamaOptions struct {
	Temperature *float64 `json:"temperature"`
	TopP        *float64 `json:"top_p"`
	Seed        *int     `json:"seed"`
	NumPredict  int      `json:"num_predict"`
	Stop        []string `json:"stop"`

	TopK             *int     `json:"top_k"`
	MinP             *float64 `json:"min_p"`
	PresencePenalty  *float64 `json:"presence_penalty"`
	FrequencyPenalty *float64 `json:"frequency_penalty"`
}

type ollamaMsg struct {
	Role      string   `json:"role"`
	Content   string   `json:"content"`
	Images    []string `json:"images,omitempty"` // base64, no data: prefix
	Thinking  string   `json:"thinking,omitempty"`
	ToolCalls []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"` // newer clients name the call as well
}

type ollamaReq struct {
	Model    string          `json:"model"`
	Messages []ollamaMsg     `json:"messages"`
	Prompt   string          `json:"prompt"`
	System   string          `json:"system"`
	Images   []string        `json:"images"`
	Stream   *bool           `json:"stream"`
	Options  ollamaOptions   `json:"options"`
	Tools    []ToolDef       `json:"tools"`
	Format   json.RawMessage `json:"format"`
	Think    json.RawMessage `json:"think"` // false: answer without thinking; true or a level: a thinking model thinks, as it does by itself

	KeepAlive json.RawMessage `json:"keep_alive"` // read only to tell an unload request (0) from a load request
}

func (req *ollamaReq) streaming() bool { return req.Stream == nil || *req.Stream } // Ollama streams by default

// ollamaImage turns Ollama's bare base64 into a data URI, guessing the type from the bytes.
func ollamaImage(b64 string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) < 4 {
		return "", errors.New("images must be base64")
	}
	mt := http.DetectContentType(raw)
	if !strings.HasPrefix(mt, "image/") {
		return "", errors.New("an image is not PNG, JPEG, GIF or WebP")
	}
	return "data:" + mt + ";base64," + b64, nil
}

func (req *ollamaReq) spec(chat bool) (InferenceSpec, error) {
	o := req.Options
	spec := InferenceSpec{Tools: req.Tools, Params: InferenceParams{Temperature: o.Temperature, MaxTokens: o.NumPredict, Stop: o.Stop}}
	spec.Params.TopP, spec.Params.Seed = o.TopP, o.Seed
	spec.Params.TopK, spec.Params.MinP = o.TopK, o.MinP
	spec.Params.PresencePenalty, spec.Params.FrequencyPenalty = o.PresencePenalty, o.FrequencyPenalty
	spec.Params.NoThink = string(req.Think) == "false"
	switch f := strings.TrimSpace(string(req.Format)); {
	case f == `"json"`:
		spec.Params.ResponseFormat = json.RawMessage(`{"type":"json_object"}`)
	case strings.HasPrefix(f, "{"):
		spec.Params.ResponseFormat = schemaFormat(json.RawMessage(f))
	}
	if !chat {
		if req.System != "" {
			spec.Messages = append(spec.Messages, ChatMessage{Role: "system", Content: req.System})
		}
		req.Messages = []ollamaMsg{{Role: "user", Content: req.Prompt, Images: req.Images}}
	}
	if len(req.Messages) == 0 {
		return spec, errors.New("messages is required")
	}
	n := 0
	// Ollama's tool results name the tool, not the call: each goes to the oldest call of that tool still open, or
	// without a name to the oldest open call.
	type openCall struct{ id, tool string }
	var open []openCall
	for _, m := range req.Messages {
		cm := ChatMessage{Role: m.Role, Content: m.Content}
		switch m.Role {
		case "assistant":
			cm.Reasoning = m.Thinking
		case "system", "user":
		case "tool":
			cm.ToolCallID = firstNonEmpty(m.ToolCallID, m.ToolName)
			i := slices.IndexFunc(open, func(o openCall) bool { return m.ToolCallID != "" && o.id == m.ToolCallID })
			if i < 0 { // no id, or the client sent the calls back without theirs
				i = slices.IndexFunc(open, func(o openCall) bool { return m.ToolName == "" || o.tool == m.ToolName })
			}
			if i >= 0 {
				cm.ToolCallID = open[i].id
				open = slices.Delete(open, i, i+1)
			}
		default:
			return spec, fmt.Errorf("unknown role %q", m.Role)
		}
		for _, im := range m.Images {
			u, err := ollamaImage(im)
			if err != nil {
				return spec, err
			}
			cm.Images = append(cm.Images, u)
		}
		if len(m.ToolCalls) > 0 || m.Role == "user" {
			open = open[:0] // calls nobody answered before this point stay unanswered
		}
		for _, tc := range m.ToolCalls {
			var w WireToolCall
			n++
			w.ID, w.Type, w.Function.Name = firstNonEmpty(tc.ID, fmt.Sprintf("call_%d", n)), "function", tc.Function.Name
			open = append(open, openCall{w.ID, w.Function.Name})
			if w.Function.Arguments = string(tc.Function.Arguments); w.Function.Arguments == "" || w.Function.Arguments == "null" {
				w.Function.Arguments = "{}" // model servers want an object
			}
			cm.ToolCalls = append(cm.ToolCalls, w)
		}
		spec.Messages = append(spec.Messages, cm)
	}
	return spec, nil
}

func (c *Controller) handleOllamaChat(w http.ResponseWriter, r *http.Request) {
	c.ollamaRun(w, r, true)
}
func (c *Controller) handleOllamaGenerate(w http.ResponseWriter, r *http.Request) {
	c.ollamaRun(w, r, false)
}

func (c *Controller) ollamaRun(w http.ResponseWriter, r *http.Request, chat bool) {
	var req ollamaReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&req); err != nil {
		ollamaError(w, 400, "bad JSON: "+err.Error())
		return
	}
	mayRemove := c.apiMayRemove(r)
	if (chat && len(req.Messages) == 0) || (!chat && req.Prompt == "" && len(req.Images) == 0) {
		c.ollamaLoadOnly(w, r, &req, chat, mayRemove)
		return
	}
	spec, err := req.spec(chat)
	if err != nil {
		ollamaError(w, 400, err.Error())
		return
	}
	start := time.Now()
	hold := newAPIHold(w, r)
	var st *apiStream
	line := func(v any) {
		b, _ := json.Marshal(v)
		st.printf("%s\n", b)
		st.flush()
	}
	if req.streaming() {
		st = hold.streamed("application/x-ndjson")
		st.fill = func() { st.printf(" ") } // space in front of the next object; an empty line would break the Python library
	}
	fail := func(status int, msg string) {
		switch {
		case r.Context().Err() != nil:
		case st == nil || !st.ready:
			ollamaError(hold, status, msg)
		default:
			line(map[string]string{"error": advised(msg)})
		}
	}
	var run *apiRun
	var code int
	hold.during(func() { run, code, err = c.apiAcquire(r.Context(), req.Model, mayRemove) })
	if err != nil {
		sayWhen(hold, err)
		fail(code, err.Error())
		return
	}
	defer run.release()
	name := firstNonEmpty(req.Model, run.model)
	loaded := time.Now()
	piece := func(text, think string, calls []map[string]any, done bool) map[string]any {
		m := map[string]any{"model": name, "created_at": time.Now().UTC(), "done": done}
		if !chat {
			m["response"] = text
			if think != "" {
				m["thinking"] = think
			}
			return m
		}
		msg := map[string]any{"role": "assistant", "content": text}
		if think != "" {
			msg["thinking"] = think
		}
		if len(calls) > 0 {
			msg["tool_calls"] = calls
		}
		m["message"] = msg
		return m
	}
	toolCalls := func(out *InferenceOutput) []map[string]any {
		apiCutCalls(out)
		var calls []map[string]any
		for i, tc := range out.ToolCalls {
			calls = append(calls, map[string]any{"id": firstNonEmpty(tc.ID, "call_"+randHex(6)),
				"function": map[string]any{"index": i, "name": tc.Function.Name, "arguments": antToolInput(tc.Function.Arguments)}})
		}
		return calls
	}
	final := func(out *InferenceOutput, m map[string]any) map[string]any {
		m["done_reason"] = "stop"
		if out.FinishReason == "length" {
			m["done_reason"] = "length"
		}
		m["eval_count"], m["prompt_eval_count"] = out.OutputTokens, out.PromptTokens
		ollamaTimes(m, out, start, loaded, time.Now())
		return m
	}
	if !req.streaming() {
		var out *InferenceOutput
		hold.during(func() { out, err = c.apiInfer(r.Context(), run, spec, "API: ollama", nil) })
		if err != nil {
			fail(ollamaFault(err))
			return
		}
		writeJSON(hold, 200, final(out, piece(out.Text, out.Reasoning, toolCalls(out), true)))
		return
	}
	out, err := c.apiInfer(r.Context(), run, spec, "API: ollama", &apiSink{
		delta: func(text string, reason bool) {
			if reason {
				line(piece("", text, nil, false))
			} else {
				line(piece(text, "", nil, false))
			}
		},
		quiet: st.quiet,
	})
	if err != nil {
		fail(ollamaFault(err))
		return
	}
	if calls := toolCalls(out); chat && len(calls) > 0 { // before the last object, where Ollama has them
		line(piece("", "", calls, false))
	}
	line(final(out, piece("", "", nil, true)))
}

// ollamaFault is the status and text for an inference error: Ollama answers 500 when a model fails.
func ollamaFault(err error) (int, string) {
	f := apiFaultOf(err)
	if f.status == http.StatusBadRequest {
		return 400, f.msg
	}
	return 500, f.msg
}

// ollamaTimes adds the durations (nanoseconds). Apps divide the token counts by them to show a speed, so none is 0.
func ollamaTimes(m map[string]any, out *InferenceOutput, start, loaded, end time.Time) {
	spent := end.Sub(loaded)
	eval := time.Duration(0)
	if out.TokensPerSec > 0 {
		eval = time.Duration(float64(out.OutputTokens) / out.TokensPerSec * float64(time.Second))
	}
	if eval <= 0 || eval > spent {
		eval = spent - min(spent, time.Duration(out.FirstTokenMS)*time.Millisecond)
	}
	m["total_duration"] = max(end.Sub(start), 1).Nanoseconds()
	m["load_duration"] = max(loaded.Sub(start), 1).Nanoseconds()
	m["prompt_eval_duration"] = max(spent-eval, 1).Nanoseconds()
	m["eval_duration"] = max(eval, 1).Nanoseconds()
}

// ollamaLoadOnly answers a request without a prompt, which in Ollama only loads
// the model (apps send one to warm it up), or unloads it with keep_alive 0.
// Unloading is Outpost's own business, so that is accepted and ignored.
func (c *Controller) ollamaLoadOnly(w http.ResponseWriter, r *http.Request, req *ollamaReq, chat, mayRemove bool) {
	reason := "load"
	switch strings.Trim(string(req.KeepAlive), `"`) {
	case "0", "0s", "0m", "0h":
		reason = "unload"
	default:
		var code int
		var err error
		hold := newAPIHold(w, r)
		w = hold
		hold.during(func() { code, err = c.apiPreload(r.Context(), req.Model, mayRemove) })
		if err != nil {
			if r.Context().Err() == nil {
				sayWhen(w, err)
				ollamaError(w, code, err.Error())
			}
			return
		}
	}
	m := map[string]any{"model": req.Model, "created_at": time.Now().UTC(), "done": true, "done_reason": reason}
	if chat {
		m["message"] = map[string]any{"role": "assistant", "content": ""}
	} else {
		m["response"] = ""
	}
	writeJSON(w, 200, m)
}

// handleOllamaEmbed answers /api/embed (one text or a list) and the older /api/embeddings (one "prompt").
func (c *Controller) handleOllamaEmbed(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model      string          `json:"model"`
		Input      json.RawMessage `json:"input"`
		Prompt     string          `json:"prompt"`
		Truncate   *bool           `json:"truncate"`
		Dimensions int             `json:"dimensions"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&req); err != nil {
		ollamaError(w, 400, "bad JSON: "+err.Error())
		return
	}
	old := strings.HasSuffix(r.URL.Path, "/embeddings")
	texts, bad := []string{req.Prompt}, ""
	if !old {
		texts, bad = embedInput(req.Input)
	}
	model := strings.TrimSuffix(req.Model, ":latest")
	if raw := strings.TrimSpace(string(req.Input)); (old && req.Prompt == "") || (!old && (raw == "" || raw == `""` || raw == "[]" || raw == "null")) {
		// Ollama only loads the model then; here it is loaded when it is needed.
		if _, err := c.embedModel(model); err != nil {
			ollamaError(w, embedErrCode(err), err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"model": req.Model, "embeddings": []any{}, "embedding": []any{}})
		return
	}
	if bad != "" {
		ollamaError(w, 400, bad)
		return
	}
	if req.Truncate == nil || *req.Truncate { // Ollama's default: a text over the model's window is cut, not refused
		for i := range texts {
			texts[i] = clipForEmbed(texts[i])
		}
	}
	start := time.Now()
	var res *EmbedResult
	var err error
	hold := newAPIHold(w, r)
	w = hold
	hold.during(func() { res, err = c.Embed(r.Context(), model, "", texts) })
	if err != nil {
		if r.Context().Err() == nil {
			sayWhen(w, err)
			ollamaError(w, embedErrCode(err), withoutErrCode(err.Error()))
		}
		return
	}
	if err := cutVectors(res, req.Dimensions); err != nil {
		ollamaError(w, 400, err.Error())
		return
	}
	if old {
		writeJSON(w, 200, map[string]any{"embedding": res.Vectors[0]})
		return
	}
	writeJSON(w, 200, map[string]any{"model": req.Model, "embeddings": res.Vectors, "prompt_eval_count": res.Tokens,
		"total_duration": max(time.Since(start), 1).Nanoseconds(), "load_duration": 1})
}

// handleOllamaPull: scripts pull a model before they use it. One that is here already needs nothing; others are added
// on the Models page.
func (c *Controller) handleOllamaPull(w http.ResponseWriter, r *http.Request) {
	var req struct{ Model, Name string }
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req)
	name := c.apiModelAlias(firstNonEmpty(req.Model, req.Name))
	if slices.ContainsFunc(c.ollamaModels(), func(m ollamaModel) bool { return m.ID == name }) {
		writeJSON(w, 200, map[string]string{"status": "success"}) // one line: right for a streamed answer too
		return
	}
	ollamaError(w, 400, ollamaManaged)
}

// ollamaModel is a chat or embedding model with what Ollama says about one.
type ollamaModel struct {
	apiModel
	Embedding bool
	Arch      string
	Ctx       int // the context it runs with, or would
}

func (c *Controller) ollamaModels() []ollamaModel {
	var out []ollamaModel
	for _, m := range c.apiModels() {
		out = append(out, ollamaModel{apiModel: m})
	}
	for _, id := range c.readyEmbeddingModels() {
		out = append(out, ollamaModel{apiModel: apiModel{ID: id}, Embedding: true})
	}
	ctx := c.apiContexts()
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range out {
		o := &out[i]
		o.Ctx = ctx[o.ID]
		m := c.models[o.ID]
		if m == nil {
			continue
		}
		if o.Embedding {
			o.Bytes, o.Added = m.BytesTotal, m.Added
		}
		if o.Ctx == 0 {
			o.Ctx = m.Ctx
		}
		if sh := pickShape(m.Shape, c.catShapes[m.Name]); sh != nil {
			o.Arch = sh.Arch
		}
	}
	return out
}

func (m *ollamaModel) details() map[string]any {
	families := []string{}
	if m.Arch != "" {
		families = append(families, m.Arch)
	}
	return map[string]any{"parent_model": "", "format": "gguf", "family": m.Arch, "families": families, "parameter_size": "", "quantization_level": ""}
}

func (c *Controller) handleOllamaTags(w http.ResponseWriter, r *http.Request) { c.ollamaList(w, false) }

// handleOllamaPs lists only what is loaded now, as Ollama does.
func (c *Controller) handleOllamaPs(w http.ResponseWriter, r *http.Request) { c.ollamaList(w, true) }

func (c *Controller) ollamaList(w http.ResponseWriter, loadedOnly bool) {
	models := []map[string]any{}
	now := time.Now().UTC()
	for _, m := range c.ollamaModels() {
		if loadedOnly && !m.Loaded {
			continue
		}
		mod := m.Added.UTC()
		if m.Added.IsZero() {
			mod = now
		}
		e := map[string]any{"name": m.ID, "model": m.ID, "modified_at": mod, "size": m.Bytes, "digest": "", "details": m.details()}
		if loadedOnly {
			// Loaded models stay (Outpost decides when one goes), which Ollama shows as a date far ahead.
			e["expires_at"], e["size_vram"], e["context_length"] = now.AddDate(100, 0, 0), 0, m.Ctx
		}
		models = append(models, e)
	}
	writeJSON(w, 200, map[string]any{"models": models})
}

func (c *Controller) handleOllamaShow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model string `json:"model"`
		Name  string `json:"name"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req)
	id := firstNonEmpty(c.apiModelAlias(firstNonEmpty(req.Model, req.Name)), "auto")
	for _, m := range c.ollamaModels() {
		if m.ID != id {
			continue
		}
		caps := []string{"completion", "tools"}
		if m.Embedding {
			caps = []string{"embedding"}
		}
		if m.Vision {
			caps = append(caps, "vision")
		}
		// Apps read the context size from here, under the name of the architecture.
		arch := firstNonEmpty(m.Arch, "llama")
		info := map[string]any{"general.architecture": arch, "general.basename": m.ID}
		if m.Ctx > 0 {
			info[arch+".context_length"] = m.Ctx
		}
		writeJSON(w, 200, map[string]any{"modelfile": "", "parameters": "", "template": "", "modified_at": m.Added.UTC(),
			"details": m.details(), "model_info": info, "capabilities": caps})
		return
	}
	ollamaError(w, 404, "model '"+id+"' not found: no ready node has it loaded, and Outpost cannot load it from the library")
}
