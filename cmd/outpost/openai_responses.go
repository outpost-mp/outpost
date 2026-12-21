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
			if !strings.HasPrefix(p.ImageURL, "data:image/") {
				return "", nil, errors.New("images must be sent as data: URIs")
			}
			imgs = append(imgs, p.ImageURL)
		}
	}
	return strings.Join(texts, "\n"), imgs, nil
}

// spec translates the request into an inference job. custom is the set of tool names that are "custom" tools.
func (req *respRequest) spec() (InferenceSpec, map[string]bool, error) {
	spec := InferenceSpec{Params: InferenceParams{Temperature: req.Temperature, TopP: req.TopP, MaxTokens: req.MaxOutputTokens}}
	custom := map[string]bool{}
	for _, t := range req.Tools {
		var d ToolDef
		d.Type, d.Function.Name, d.Function.Description = "function", t.Name, t.Description
		switch t.Type {
		case "function":
			d.Function.Parameters = t.Parameters
			if d.Function.Parameters == nil {
				d.Function.Parameters = map[string]any{"type": "object", "properties": map[string]any{}}
			}
		case "custom": // free-text input: one string argument here, given back as custom_tool_call.input
			custom[t.Name] = true
			d.Function.Parameters = map[string]any{"type": "object", "required": []string{"input"},
				"properties": map[string]any{"input": map[string]any{"type": "string", "description": "The tool's input"}}}
		default: // hosted tools (web_search, file_search, local_shell, ...) have no local equivalent
			continue
		}
		if t.Name == "" {
			return spec, nil, errors.New("tools: a function tool needs a name")
		}
		spec.Tools = append(spec.Tools, d)
	}
	if len(spec.Tools) > 0 && len(req.ToolChoice) > 0 && string(req.ToolChoice) != "null" {
		var s string
		var obj struct {
			Type string `json:"type"`
			Name string `json:"name"`
		}
		switch {
		case json.Unmarshal(req.ToolChoice, &s) == nil:
			if s == "auto" || s == "none" || s == "required" {
				spec.Params.ToolChoice, _ = json.Marshal(s)
			}
		case json.Unmarshal(req.ToolChoice, &obj) == nil && (obj.Type == "function" || obj.Type == "custom") && obj.Name != "":
			spec.Params.ToolChoice, _ = json.Marshal(map[string]any{"type": "function", "function": map[string]string{"name": obj.Name}})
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
		return spec, custom, errors.New("input is required")
	}
	var s string
	if json.Unmarshal(req.Input, &s) == nil {
		spec.Messages = append(spec.Messages, ChatMessage{Role: "user", Content: s})
		return spec, custom, nil
	}
	var items []respItem
	if err := json.Unmarshal(req.Input, &items); err != nil {
		return spec, custom, errors.New("input must be a string or a list of items")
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
				return spec, custom, fmt.Errorf("input.%d: %v", i, err)
			}
			role := it.Role
			switch role {
			case "system", "developer":
				role = "system"
			case "user", "assistant":
			default:
				return spec, custom, fmt.Errorf("input.%d: unknown role %q", i, it.Role)
			}
			if role == "assistant" && pending != nil && len(imgs) == 0 && pending.Content == "" {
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
			call(it.CallID, it.Name, it.Arguments)
		case "custom_tool_call":
			b, _ := json.Marshal(map[string]string{"input": it.Input})
			call(it.CallID, it.Name, string(b))
		case "function_call_output", "custom_tool_call_output":
			flush()
			out, _, err := respText(it.Output)
			if err != nil {
				return spec, custom, fmt.Errorf("input.%d: output: %v", i, err)
			}
			spec.Messages = append(spec.Messages, ChatMessage{Role: "tool", ToolCallID: it.CallID, Content: out})
		case "reasoning", "item_reference":
			// reasoning is never sent back to the model here; references would need stored items
		default:
			return spec, custom, fmt.Errorf("input.%d: item type %q is not supported", i, it.Type)
		}
	}
	flush()
	return spec, custom, nil
}

// respOutput is the answer as Responses API output items.
func respOutput(out *InferenceOutput, custom map[string]bool) []map[string]any {
	var items []map[string]any
	if out.Text != "" {
		items = append(items, respMessageItem("msg_"+randHex(12), out.Text, "completed"))
	}
	for _, tc := range out.ToolCalls {
		items = append(items, respCallItem(tc, custom, "completed"))
	}
	if items == nil {
		items = []map[string]any{}
	}
	return items
}

func respMessageItem(id, text, status string) map[string]any {
	content := []any{}
	if status == "completed" || text != "" {
		content = []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}
	}
	return map[string]any{"type": "message", "id": id, "status": status, "role": "assistant", "content": content}
}

func respCallItem(tc WireToolCall, custom map[string]bool, status string) map[string]any {
	callID := firstNonEmpty(tc.ID, "call_"+randHex(12))
	if custom[tc.Function.Name] {
		var a struct {
			Input string `json:"input"`
		}
		json.Unmarshal([]byte(tc.Function.Arguments), &a)
		return map[string]any{"type": "custom_tool_call", "id": "ctc_" + randHex(12), "call_id": callID, "name": tc.Function.Name, "input": a.Input, "status": status}
	}
	return map[string]any{"type": "function_call", "id": "fc_" + randHex(12), "call_id": callID, "name": tc.Function.Name, "arguments": firstNonEmpty(tc.Function.Arguments, "{}"), "status": status}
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
	spec, custom, err := req.spec()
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
	run, code, err := c.apiAcquire(r.Context(), req.Model)
	if err != nil {
		if r.Context().Err() == nil {
			oaiError(w, max(code, 503), "server_error", err.Error())
		}
		return
	}
	defer run.release()
	created := time.Now().Unix()
	resp := func(status string, output []map[string]any, out *InferenceOutput) map[string]any {
		m := map[string]any{"id": id, "object": "response", "created_at": created, "status": status, "model": run.model, "output": output,
			"previous_response_id": nilIfEmpty(req.PreviousResponseID), "instructions": nilIfEmpty(req.Instructions), "error": nil,
			"incomplete_details": nil, "parallel_tool_calls": true, "tool_choice": "auto", "tools": req.Tools, "store": req.Store == nil || *req.Store}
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
	if !req.Stream {
		out, err := c.apiInfer(r.Context(), run, spec, "API: responses", nil)
		if err != nil {
			if r.Context().Err() == nil {
				oaiError(w, 502, "server_error", err.Error())
			}
			return
		}
		keep(out)
		writeJSON(w, 200, resp("completed", respOutput(out, custom), out))
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		oaiError(w, 500, "server_error", "streaming not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	seq := 0
	event := func(name string, v map[string]any) {
		v["type"], v["sequence_number"] = name, seq
		seq++
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
		fl.Flush()
	}
	event("response.created", map[string]any{"response": resp("in_progress", []map[string]any{}, nil)})
	event("response.in_progress", map[string]any{"response": resp("in_progress", []map[string]any{}, nil)})
	var output []map[string]any
	msgID, textOpen := "msg_"+randHex(12), false
	var text strings.Builder
	openText := func() {
		event("response.output_item.added", map[string]any{"output_index": 0, "item": respMessageItem(msgID, "", "in_progress")})
		event("response.content_part.added", map[string]any{"item_id": msgID, "output_index": 0, "content_index": 0,
			"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}})
		textOpen = true
	}
	out, err := c.apiInfer(r.Context(), run, spec, "API: responses", func(t string, reason bool) {
		if reason {
			return
		}
		if !textOpen {
			openText()
		}
		text.WriteString(t)
		event("response.output_text.delta", map[string]any{"item_id": msgID, "output_index": 0, "content_index": 0, "delta": t})
	})
	if err != nil {
		if r.Context().Err() == nil {
			failed := resp("failed", []map[string]any{}, nil)
			failed["error"] = map[string]string{"code": "server_error", "message": err.Error()}
			event("response.failed", map[string]any{"response": failed})
		}
		return
	}
	if !textOpen && out.Text != "" { // a node that answers in one piece
		openText()
		text.WriteString(out.Text)
		event("response.output_text.delta", map[string]any{"item_id": msgID, "output_index": 0, "content_index": 0, "delta": out.Text})
	}
	if textOpen {
		full := text.String()
		event("response.output_text.done", map[string]any{"item_id": msgID, "output_index": 0, "content_index": 0, "text": full})
		event("response.content_part.done", map[string]any{"item_id": msgID, "output_index": 0, "content_index": 0,
			"part": map[string]any{"type": "output_text", "text": full, "annotations": []any{}}})
		item := respMessageItem(msgID, full, "completed")
		event("response.output_item.done", map[string]any{"output_index": 0, "item": item})
		output = append(output, item)
	}
	for _, tc := range out.ToolCalls {
		i := len(output)
		item := respCallItem(tc, custom, "completed")
		started := map[string]any{}
		for k, v := range item {
			started[k] = v
		}
		started["status"] = "in_progress"
		if item["type"] == "function_call" {
			started["arguments"] = ""
			event("response.output_item.added", map[string]any{"output_index": i, "item": started})
			event("response.function_call_arguments.delta", map[string]any{"item_id": item["id"], "output_index": i, "delta": item["arguments"]})
			event("response.function_call_arguments.done", map[string]any{"item_id": item["id"], "output_index": i, "arguments": item["arguments"]})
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
