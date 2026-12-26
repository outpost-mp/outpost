package main

// OpenAI Responses API: POST /v1/responses, so tools that speak only this API (OpenAI's Codex CLI, newer agent
// kits) can run on the cluster's local models. A request is translated to the same inference job as
// /v1/chat/completions and the answer back: text as an output_text message, tool calls as function_call items
// (custom_tool_call for "custom" tools, which take one free-text input), streaming as the Responses API's
// server-sent events. Thinking text is left out, as on the Anthropic API. Hosted tools (web search, file search,
// computer use, code interpreter) have no local equivalent and are ignored. previous_response_id and store work
// as on chat completions (openai_state.go): kept in controller memory only, for the token owner who got the answer.
// Auth: the same API tokens as /v1 (authAPI).

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

type respRequest struct {
	Model              string          `json:"model"`
	Instructions       string          `json:"instructions"`
	Input              json.RawMessage `json:"input"`
	Tools              []respTool      `json:"tools"`
	ToolChoice         json.RawMessage `json:"tool_choice"`
	Stream             bool            `json:"stream"`
	MaxOutputTokens    int             `json:"max_output_tokens"`
	Temperature        *float64        `json:"temperature"`
	TopP               *float64        `json:"top_p"`
	PreviousResponseID string          `json:"previous_response_id"`
	Store              *bool           `json:"store"`
	Text               struct {
		Format json.RawMessage `json:"format"`
	} `json:"text"`
	Reasoning *struct {
		Effort string `json:"effort"`
	} `json:"reasoning"`
}

type respTool struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
	Tools       []respTool     `json:"tools"` // type "namespace": a group of function tools (Codex sends MCP tools this way)
}

// respNames maps the flat tool names the model sees back to what the client sent: custom tools take one
// free-text input, and namespaced tools are called as namespace + name.
type respNames struct {
	custom map[string]bool
	ns     map[string][2]string // flat name -> namespace, name
}

func respFlat(ns, name string) string {
	if strings.HasSuffix(ns, "_") || strings.HasSuffix(ns, ".") {
		return ns + name
	}
	return ns + "__" + name
}

// respItem is one input item: a message (with or without "type"), a function or custom tool call the model made,
// or the output of one.
type respItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Input     string          `json:"input"`
	Output    json.RawMessage `json:"output"`
	Namespace string          `json:"namespace"`
}

// respText reads content that is a string or a list of parts; images come back as data URIs.
func respText(raw json.RawMessage) (string, []string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil, nil
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL string `json:"image_url"`
		FileName string `json:"filename"`
		FileData string `json:"file_data"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", nil, errors.New("content must be a string or a list of parts")
	}
	var texts, imgs []string
	for _, p := range parts {
		switch p.Type {
		case "input_text", "output_text", "text", "summary_text":
			texts = append(texts, p.Text)
		case "input_image":
			if !strings.HasPrefix(p.ImageURL, "data:image/") { // file ids and web addresses cannot be fetched here
				texts = append(texts, "[image omitted: only data: URIs are read]")
				continue
			}
			imgs = append(imgs, p.ImageURL)
		case "input_file":
			texts = append(texts, apiDoc(p.FileName, "", p.FileData))
		case "input_audio":
			return "", nil, errAPIAudio
		}
	}
	return strings.Join(texts, "\n"), imgs, nil
}

// spec translates the request into an inference job, with the names needed to translate the answer back.
func (req *respRequest) spec() (InferenceSpec, respNames, error) {
	spec := InferenceSpec{Params: InferenceParams{Temperature: req.Temperature, TopP: req.TopP, MaxTokens: req.MaxOutputTokens}}
	names := respNames{custom: map[string]bool{}, ns: map[string][2]string{}}
	custom := names.custom
	var add func(t respTool, ns string) error
	add = func(t respTool, ns string) error {
		var d ToolDef
		d.Type, d.Function.Name, d.Function.Description = "function", t.Name, t.Description
		switch t.Type {
		case "function":
			d.Function.Parameters = t.Parameters
			if d.Function.Parameters == nil {
				d.Function.Parameters = map[string]any{"type": "object", "properties": map[string]any{}}
			}
		case "custom": // free-text input: one string argument here, given back as custom_tool_call.input
			if ns != "" {
				return nil
			}
			custom[t.Name] = true
			d.Function.Parameters = map[string]any{"type": "object", "required": []string{"input"},
				"properties": map[string]any{"input": map[string]any{"type": "string", "description": "The tool's input"}}}
		case "namespace":
			if ns != "" || t.Name == "" {
				return nil
			}
			for _, in := range t.Tools {
				if err := add(in, t.Name); err != nil {
					return err
				}
			}
			return nil
		default: // hosted tools (web_search, file_search, local_shell, ...) have no local equivalent
			return nil
		}
		if t.Name == "" {
			return errors.New("tools: a function tool needs a name")
		}
		if ns != "" {
			d.Function.Name = respFlat(ns, t.Name)
			names.ns[d.Function.Name] = [2]string{ns, t.Name}
		}
		spec.Tools = append(spec.Tools, d)
		return nil
	}
	for _, t := range req.Tools {
		if err := add(t, ""); err != nil {
			return spec, names, err
		}
	}
	if len(spec.Tools) > 0 && len(req.ToolChoice) > 0 && string(req.ToolChoice) != "null" {
		var s string
		var obj struct {
			Type      string `json:"type"`
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		}
		switch {
		case json.Unmarshal(req.ToolChoice, &s) == nil:
			if s == "auto" || s == "none" || s == "required" {
				spec.Params.ToolChoice, _ = json.Marshal(s)
			}
		case json.Unmarshal(req.ToolChoice, &obj) == nil && (obj.Type == "function" || obj.Type == "custom") && obj.Name != "":
			name := obj.Name
			if obj.Namespace != "" {
				name = respFlat(obj.Namespace, name)
			}
			// Only a tool that is offered can be forced: a model server refuses the whole request otherwise.
			if slices.ContainsFunc(spec.Tools, func(d ToolDef) bool { return d.Function.Name == name }) {
				spec.Params.ToolChoice, _ = json.Marshal(map[string]any{"type": "function", "function": map[string]string{"name": name}})
			}
		}
	}
	if f := req.Text.Format; len(f) > 0 && string(f) != "null" {
		var tf struct {
			Type   string          `json:"type"`
			Name   string          `json:"name"`
			Schema json.RawMessage `json:"schema"`
			Strict *bool           `json:"strict"`
		}
		if json.Unmarshal(f, &tf) == nil {
			switch tf.Type {
			case "json_object":
				spec.Params.ResponseFormat = json.RawMessage(`{"type":"json_object"}`)
			case "json_schema":
				spec.Params.ResponseFormat, _ = json.Marshal(map[string]any{"type": "json_schema",
					"json_schema": map[string]any{"name": firstNonEmpty(tf.Name, "answer"), "schema": tf.Schema, "strict": tf.Strict}})
			}
		}
	}
	if req.Reasoning != nil && (req.Reasoning.Effort == "none" || req.Reasoning.Effort == "minimal") {
		spec.Params.NoThink = true
	}
	if strings.TrimSpace(req.Instructions) != "" {
		spec.Messages = append(spec.Messages, ChatMessage{Role: "system", Content: req.Instructions})
	}
	if len(req.Input) == 0 || string(req.Input) == "null" {
		return spec, names, errors.New("input is required")
	}
	var s string
	if json.Unmarshal(req.Input, &s) == nil {
		spec.Messages = append(spec.Messages, ChatMessage{Role: "user", Content: s})
		return spec, names, nil
	}
	var items []respItem
	if err := json.Unmarshal(req.Input, &items); err != nil {
		return spec, names, errors.New("input must be a string or a list of items")
	}
	// The model's tool calls in a row belong to one assistant turn.
	var pending *ChatMessage
	flush := func() {
		if pending != nil {
			spec.Messages = append(spec.Messages, *pending)
			pending = nil
		}
	}
	call := func(id, name, args string) {
		if pending == nil {
			pending = &ChatMessage{Role: "assistant"}
		}
		var tc WireToolCall
		tc.ID, tc.Type, tc.Function.Name, tc.Function.Arguments = id, "function", name, firstNonEmpty(args, "{}")
		pending.ToolCalls = append(pending.ToolCalls, tc)
	}
	for i, it := range items {
		switch it.Type {
		case "", "message":
			text, imgs, err := respText(it.Content)
			if err != nil {
				return spec, names, fmt.Errorf("input.%d: %v", i, err)
			}
			role := it.Role
			switch role {
			case "system", "developer":
				role = "system"
			case "user", "assistant":
			default:
				return spec, names, fmt.Errorf("input.%d: unknown role %q", i, it.Role)
			}
			if role == "assistant" && pending != nil && len(imgs) == 0 && pending.Content == "" && len(pending.ToolCalls) == 0 {
				pending.Content = text // text and the calls that follow it are one turn
				continue
			}
			flush()
			if role == "assistant" {
				pending = &ChatMessage{Role: "assistant", Content: text}
				continue
			}
			spec.Messages = append(spec.Messages, ChatMessage{Role: role, Content: text, Images: imgs})
		case "function_call":
			name := it.Name
			if it.Namespace != "" {
				name = respFlat(it.Namespace, it.Name)
			}
			call(it.CallID, name, it.Arguments)
		case "custom_tool_call":
			b, _ := json.Marshal(map[string]string{"input": it.Input})
			call(it.CallID, it.Name, string(b))
		case "function_call_output", "custom_tool_call_output":
			flush()
			out, imgs, err := respText(it.Output)
			if err != nil {
				return spec, names, fmt.Errorf("input.%d: output: %v", i, err)
			}
			for range imgs {
				out = strings.TrimPrefix(out+"\n"+toolImageNote, "\n")
			}
			spec.Messages = append(spec.Messages, ChatMessage{Role: "tool", ToolCallID: it.CallID, Content: out})
		default:
			// reasoning is never sent back to the model here; item references would need stored items; and
			// newer item types (hosted tool calls, compaction markers) have nothing a local model could use.
			// Skipped rather than refused, so one such item does not fail every later turn of a session.
		}
	}
	flush()
	spec.Messages = respTidy(spec.Messages)
	return spec, names, nil
}

// toolImageNote stands for a picture in a tool's output, on this API and Anthropic's. It is not handed on as one: a tool
// message cannot carry it, and a model that cannot see would refuse every later turn of the conversation.
const toolImageNote = "[image omitted: a picture in a tool's output cannot be shown to the model here]"

// respTidy suits strict chat templates: every system message (instructions, developer items, wherever they
// are) is folded into one at the top, and user messages in a row become one.
func respTidy(in []ChatMessage) []ChatMessage {
	var sys []string
	var out []ChatMessage
	for _, m := range in {
		switch {
		case m.Role == "system":
			if strings.TrimSpace(m.Content) != "" {
				sys = append(sys, m.Content)
			}
		case m.Role == "user" && len(out) > 0 && out[len(out)-1].Role == "user":
			last := &out[len(out)-1]
			last.Content = strings.TrimSpace(last.Content + "\n\n" + m.Content)
			last.Images = append(last.Images, m.Images...)
		default:
			out = append(out, m)
		}
	}
	if len(sys) > 0 {
		out = append([]ChatMessage{{Role: "system", Content: strings.Join(sys, "\n\n")}}, out...)
	}
	return out
}

// respFinish gives every tool call an id (saved with the answer, so a later function_call_output finds it)
// and drops the calls of an answer cut at the length limit, whose arguments are unfinished.
func respFinish(out *InferenceOutput) {
	if out.FinishReason == "length" {
		out.ToolCalls = nil
	}
	for i := range out.ToolCalls {
		if out.ToolCalls[i].ID == "" {
			out.ToolCalls[i].ID = "call_" + randHex(12)
		}
	}
}

// respOutput is the answer as Responses API output items.
func respOutput(out *InferenceOutput, names respNames) []map[string]any {
	var items []map[string]any
	if out.Text != "" {
		status := "completed"
		if out.FinishReason == "length" {
			status = "incomplete"
		}
		items = append(items, respMessageItem("msg_"+randHex(12), out.Text, status))
	}
	for _, tc := range out.ToolCalls {
		items = append(items, respCallItem(tc, names, "completed"))
	}
	if items == nil {
		items = []map[string]any{}
	}
	return items
}

func respMessageItem(id, text, status string) map[string]any {
	content := []any{}
	if status != "in_progress" || text != "" {
		content = []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}
	}
	return map[string]any{"type": "message", "id": id, "status": status, "role": "assistant", "content": content}
}

func respCallItem(tc WireToolCall, names respNames, status string) map[string]any {
	callID := firstNonEmpty(tc.ID, "call_"+randHex(12))
	if names.custom[tc.Function.Name] {
		var a struct {
			Input *string `json:"input"`
		}
		input := tc.Function.Arguments // not {"input": ...}: the model wrote the input itself
		if json.Unmarshal([]byte(tc.Function.Arguments), &a) == nil && a.Input != nil {
			input = *a.Input
		}
		return map[string]any{"type": "custom_tool_call", "id": "ctc_" + randHex(12), "call_id": callID, "name": tc.Function.Name, "input": input, "status": status}
	}
	item := map[string]any{"type": "function_call", "id": "fc_" + randHex(12), "call_id": callID, "name": tc.Function.Name, "arguments": firstNonEmpty(tc.Function.Arguments, "{}"), "status": status}
	if n, ok := names.ns[tc.Function.Name]; ok {
		item["namespace"], item["name"] = n[0], n[1]
	}
	return item
}

func respUsage(out *InferenceOutput) map[string]any {
	return map[string]any{"input_tokens": out.PromptTokens, "input_tokens_details": map[string]int{"cached_tokens": out.CachedTokens},
		"output_tokens": out.OutputTokens, "output_tokens_details": map[string]int{"reasoning_tokens": 0}, "total_tokens": out.PromptTokens + out.OutputTokens}
}

func (c *Controller) handleV1Responses(w http.ResponseWriter, r *http.Request) {
	var req respRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<20)).Decode(&req); err != nil {
		oaiError(w, 400, "invalid_request_error", "bad JSON: "+err.Error())
		return
	}
	spec, names, err := req.spec()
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
	history := spec.Messages
	id := "resp_" + randHex(16)
	keep := func(out *InferenceOutput) {
		if req.Store == nil || *req.Store {
			c.v1State.save(id, owner, append(append([]ChatMessage(nil), history...), v1AssistantMessage(out)))
		}
	}
	rawTools, rawChoice := json.RawMessage(`[]`), json.RawMessage(`"auto"`)
	if len(req.Tools) > 0 {
		rawTools, _ = json.Marshal(req.Tools)
	}
	if len(req.ToolChoice) > 0 && string(req.ToolChoice) != "null" {
		rawChoice = req.ToolChoice
	}
	created := time.Now().Unix()
	model := firstNonEmpty(strings.TrimSpace(req.Model), "auto")
	resp := func(status string, output []map[string]any, out *InferenceOutput) map[string]any {
		m := map[string]any{"id": id, "object": "response", "created_at": created, "status": status, "model": model, "output": output,
			"previous_response_id": nilIfEmpty(req.PreviousResponseID), "instructions": nilIfEmpty(req.Instructions), "error": nil,
			"incomplete_details": nil, "parallel_tool_calls": true, "tool_choice": rawChoice, "tools": rawTools, "store": req.Store == nil || *req.Store}
		if out != nil {
			m["usage"] = respUsage(out)
			if out.FinishReason == "length" {
				m["status"] = "incomplete"
				m["incomplete_details"] = map[string]string{"reason": "max_output_tokens"}
			}
			var texts []string
			for _, it := range output {
				if it["type"] == "message" {
					for _, p := range it["content"].([]any) {
						texts = append(texts, p.(map[string]any)["text"].(string))
					}
				}
			}
			m["output_text"] = strings.Join(texts, "")
		}
		return m
	}
	hold := newAPIHold(w, r)
	var st *apiStream
	seq := 0
	event := func(name string, v map[string]any) {
		st.begin() // first, for its opening events have the first numbers
		v["type"], v["sequence_number"] = name, seq
		seq++
		b, _ := json.Marshal(v)
		st.printf("event: %s\ndata: %s\n\n", name, b)
		st.flush()
	}
	inProgress := func() {
		event("response.in_progress", map[string]any{"response": resp("in_progress", []map[string]any{}, nil)})
	}
	if req.Stream {
		st = hold.streamed("text/event-stream")
		st.open = func() {
			event("response.created", map[string]any{"response": resp("in_progress", []map[string]any{}, nil)})
			inProgress()
		}
		st.fill = inProgress // again: Codex's 5 minute idle timer only counts events, not comments
	}
	fail := func(status int, e map[string]any) {
		if r.Context().Err() != nil {
			return
		}
		if st == nil || !st.ready {
			writeJSON(hold, status, map[string]any{"error": e})
			return
		}
		code := e["code"]
		if code == nil && status == http.StatusBadRequest {
			code = "invalid_prompt"
		} else if code == nil {
			code = "server_error"
		}
		failed := resp("failed", []map[string]any{}, nil)
		failed["error"] = map[string]any{"code": code, "message": e["message"]}
		event("response.failed", map[string]any{"response": failed})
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
	// Agent tools such as Codex send no max_output_tokens and treat an answer cut at the limit as a failed
	// turn, so the default here is half the context rather than the 4096 the other APIs use.
	if spec.Params.MaxTokens <= 0 {
		spec.Params.MaxTokens = max(run.ctxTok/2, 1024)
	}
	if !req.Stream {
		var out *InferenceOutput
		hold.during(func() { out, err = c.apiInfer(r.Context(), run, spec, "API: responses", nil) })
		if err != nil {
			f := apiFaultOf(err)
			fail(f.status, f.openAI())
			return
		}
		respFinish(out)
		keep(out)
		writeJSON(hold, 200, resp("completed", respOutput(out, names), out))
		return
	}
	var output []map[string]any
	// Thinking goes out as a reasoning summary: the client shows progress, and its idle timer (Codex: 5 minutes
	// without an event) does not run out while a slow node thinks. The text is never sent back to the model.
	rsID, rsOpen, rsIdx := "rs_"+randHex(12), false, 0
	var think strings.Builder
	closeReasoning := func() {
		if !rsOpen {
			return
		}
		rsOpen = false
		t := think.String()
		event("response.reasoning_summary_text.done", map[string]any{"item_id": rsID, "output_index": rsIdx, "summary_index": 0, "text": t})
		event("response.reasoning_summary_part.done", map[string]any{"item_id": rsID, "output_index": rsIdx, "summary_index": 0, "part": map[string]any{"type": "summary_text", "text": t}})
		item := map[string]any{"type": "reasoning", "id": rsID, "summary": []any{map[string]any{"type": "summary_text", "text": t}}}
		event("response.output_item.done", map[string]any{"output_index": rsIdx, "item": item})
		output = append(output, item)
	}
	msgID, textOpen, msgIdx := "msg_"+randHex(12), false, 0
	var text strings.Builder
	openText := func() {
		closeReasoning()
		msgIdx = len(output)
		event("response.output_item.added", map[string]any{"output_index": msgIdx, "item": respMessageItem(msgID, "", "in_progress")})
		event("response.content_part.added", map[string]any{"item_id": msgID, "output_index": msgIdx, "content_index": 0,
			"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}})
		textOpen = true
	}
	out, err := c.apiInfer(r.Context(), run, spec, "API: responses", &apiSink{quiet: st.quiet, delta: func(t string, reason bool) {
		if reason {
			if textOpen {
				return
			}
			if !rsOpen && think.Len() == 0 {
				rsOpen, rsIdx = true, len(output)
				event("response.output_item.added", map[string]any{"output_index": rsIdx, "item": map[string]any{"type": "reasoning", "id": rsID, "summary": []any{}}})
				event("response.reasoning_summary_part.added", map[string]any{"item_id": rsID, "output_index": rsIdx, "summary_index": 0, "part": map[string]any{"type": "summary_text", "text": ""}})
			}
			if rsOpen {
				think.WriteString(t)
				event("response.reasoning_summary_text.delta", map[string]any{"item_id": rsID, "output_index": rsIdx, "summary_index": 0, "delta": t})
			}
			return
		}
		if !textOpen {
			openText()
		}
		text.WriteString(t)
		event("response.output_text.delta", map[string]any{"item_id": msgID, "output_index": msgIdx, "content_index": 0, "delta": t})
	}})
	if err != nil {
		f := apiFaultOf(err)
		fail(f.status, f.openAI())
		return
	}
	closeReasoning()
	respFinish(out)
	if textOpen {
		full := text.String()
		event("response.output_text.done", map[string]any{"item_id": msgID, "output_index": msgIdx, "content_index": 0, "text": full})
		event("response.content_part.done", map[string]any{"item_id": msgID, "output_index": msgIdx, "content_index": 0,
			"part": map[string]any{"type": "output_text", "text": full, "annotations": []any{}}})
		status := "completed"
		if out.FinishReason == "length" {
			status = "incomplete"
		}
		item := respMessageItem(msgID, full, status)
		event("response.output_item.done", map[string]any{"output_index": msgIdx, "item": item})
		output = append(output, item)
	}
	for _, tc := range out.ToolCalls {
		i := len(output)
		item := respCallItem(tc, names, "completed")
		started := map[string]any{}
		for k, v := range item {
			started[k] = v
		}
		started["status"] = "in_progress"
		if item["type"] == "function_call" {
			started["arguments"] = ""
			event("response.output_item.added", map[string]any{"output_index": i, "item": started})
			event("response.function_call_arguments.delta", map[string]any{"item_id": item["id"], "output_index": i, "delta": item["arguments"]})
			event("response.function_call_arguments.done", map[string]any{"item_id": item["id"], "output_index": i, "name": item["name"], "arguments": item["arguments"]})
		} else {
			started["input"] = ""
			event("response.output_item.added", map[string]any{"output_index": i, "item": started})
			event("response.custom_tool_call_input.delta", map[string]any{"item_id": item["id"], "output_index": i, "delta": item["input"]})
			event("response.custom_tool_call_input.done", map[string]any{"item_id": item["id"], "output_index": i, "input": item["input"]})
		}
		event("response.output_item.done", map[string]any{"output_index": i, "item": item})
		output = append(output, item)
	}
	if output == nil {
		output = []map[string]any{}
	}
	keep(out)
	final := resp("completed", output, out)
	name := "response.completed"
	if final["status"] == "incomplete" {
		name = "response.incomplete"
	}
	event(name, map[string]any{"response": final})
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
