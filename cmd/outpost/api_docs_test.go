package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// Documents sent to the outside APIs reach the model as text. They were dropped without a word, so it answered as if there
// had been none.
func TestAPIDocuments(t *testing.T) {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	docx := b64(string(testZip(map[string]string{"word/document.xml": `<w:document xmlns:w="x"><w:body><w:p><w:r><w:t>The pump runs dry.</w:t></w:r></w:p></w:body></w:document>`})))
	word := "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	ant := func(body string) []ChatMessage {
		t.Helper()
		var req antRequest
		if err := json.Unmarshal([]byte(`{"model":"m","max_tokens":5,"messages":[{"role":"user","content":`+body+`}]}`), &req); err != nil {
			t.Fatal(err)
		}
		spec, err := req.spec()
		if err != nil {
			t.Fatal(err)
		}
		return spec.Messages
	}
	chat := func(body string) []ChatMessage {
		t.Helper()
		var req v1Request
		if err := json.Unmarshal([]byte(`{"model":"m","messages":[{"role":"user","content":`+body+`}]}`), &req); err != nil {
			t.Fatal(err)
		}
		spec, err := req.spec()
		if err != nil {
			t.Fatal(err)
		}
		return spec.Messages
	}
	resp := func(body string) []ChatMessage {
		t.Helper()
		var req respRequest
		if err := json.Unmarshal([]byte(`{"model":"m","input":[{"role":"user","content":`+body+`}]}`), &req); err != nil {
			t.Fatal(err)
		}
		spec, _, err := req.spec()
		if err != nil {
			t.Fatal(err)
		}
		return spec.Messages
	}
	for name, c := range map[string]struct {
		got  []ChatMessage
		want []string
	}{
		"anthropic word":       {ant(`[{"type":"document","title":"Pump v1.2 notes","context":"from 2025","source":{"type":"base64","media_type":"` + word + `","data":"` + docx + `"}},{"type":"text","text":"why?"}]`), []string{"Pump v1.2 notes", "from 2025", "runs dry", "why?"}},
		"anthropic text":       {ant(`[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"The valve leaks."}}]`), []string{"The valve leaks."}},
		"anthropic parts":      {ant(`[{"type":"document","source":{"type":"content","content":[{"type":"text","text":"The seal broke."}]}}]`), []string{"The seal broke."}},
		"anthropic link":       {ant(`[{"type":"document","source":{"type":"url","url":"https://example.com/a.pdf"}},{"type":"text","text":"why?"}]`), []string{"omitted", "why?"}},
		"anthropic from tool":  {ant(`[{"type":"tool_result","tool_use_id":"t","content":[{"type":"document","source":{"type":"base64","media_type":"` + word + `","data":"` + docx + `"}}]}]`), []string{"runs dry"}},
		"anthropic search":     {ant(`[{"type":"search_result","source":"https://example.com/faq","title":"FAQ","content":[{"type":"text","text":"Oil it weekly."}]}]`), []string{"FAQ", "Oil it weekly."}},
		"anthropic bad":        {ant(`[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"` + b64("no pdf") + `"}}]`), []string{"document.pdf omitted"}},
		"chat completions":     {chat(`[{"type":"text","text":"why?"},{"type":"file","file":{"filename":"pump.docx","file_data":"data:` + word + `;base64,` + docx + `"}}]`), []string{"why?", "pump.docx", "runs dry"}},
		"chat, a stored file":  {chat(`[{"type":"text","text":"why?"},{"type":"file","file":{"file_id":"file-1"}}]`), []string{"why?", "omitted"}},
		"responses":            {resp(`[{"type":"input_file","filename":"pump.docx","file_data":"data:` + word + `;base64,` + docx + `"},{"type":"input_text","text":"why?"}]`), []string{"pump.docx", "runs dry", "why?"}},
		"responses, plain b64": {resp(`[{"type":"input_file","filename":"a.md","file_data":"` + b64("# The filter") + `"}]`), []string{"# The filter"}},
	} {
		if len(c.got) != 1 {
			t.Errorf("%s: %d messages", name, len(c.got))
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(c.got[0].Content, w) {
				t.Errorf("%s: no %q in %q", name, w, c.got[0].Content)
			}
		}
	}
	var req v1Request
	json.Unmarshal([]byte(`{"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AA==","format":"wav"}}]}]}`), &req)
	if _, err := req.spec(); err == nil {
		t.Error("sound was dropped without a word")
	}
}

// A choice of a tool that was left out (Anthropic's own server tools) went on to the model server, which refuses it.
func TestAnthropicChoiceOfAToolLeftOut(t *testing.T) {
	var req antRequest
	json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_20250305","name":"web_search"},{"name":"add","input_schema":{"type":"object"}}],"tool_choice":{"type":"tool","name":"web_search"}}`), &req)
	if spec, err := req.spec(); err != nil || spec.Params.ToolChoice != nil {
		t.Errorf("%v %s", err, spec.Params.ToolChoice)
	}
	req.ToolChoice.Name = "add"
	if spec, _ := req.spec(); !strings.Contains(string(spec.Params.ToolChoice), "add") {
		t.Errorf("%s", spec.Params.ToolChoice)
	}
}
