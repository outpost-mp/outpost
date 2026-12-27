package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Home Assistant can set only a model's name, so ":no-think" on it stands for reasoning_effort "none".
func TestV1ModelNoThink(t *testing.T) {
	_, m, last := clientMux(t)
	msgs := `"messages":[{"role":"user","content":"hi"}]`
	for _, name := range []string{"auto:no-think", "outpost:no-think"} {
		rec := send(m, "POST", "/v1/chat/completions", `{"model":"`+name+`",`+msgs+`}`, clientKey)
		if rec.Code != 200 || !last().Params.NoThink {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	rec := send(m, "POST", "/v1/chat/completions", `{"model":"auto",`+msgs+`}`, clientKey)
	if rec.Code != 200 || last().Params.NoThink {
		t.Errorf("auto: %d, NoThink %v", rec.Code, last().Params.NoThink)
	}
	rec = send(m, "POST", "/v1/chat/completions", `{"model":"nope:no-think",`+msgs+`}`, clientKey)
	if rec.Code != 404 || strings.Contains(rec.Body.String(), "no-think") {
		t.Errorf("nope:no-think: %d %s", rec.Code, rec.Body)
	}
}

// A model that thinks and then ends its turn with no answer is asked again without thinking.
func TestV1AnswerAfterThinkingOnly(t *testing.T) {
	_, m, last := clientMux(t)
	blank := func(s InferenceSpec) string {
		if s.Params.NoThink {
			return "the light is on"
		}
		return " "
	}
	fakeInferHold.Store(&blank)
	t.Cleanup(func() { fakeInferHold.Store(nil) })
	msgs := `"messages":[{"role":"user","content":"hi"}]`
	for _, stream := range []string{"false", "true"} {
		rec := send(m, "POST", "/v1/chat/completions", `{"stream":`+stream+`,`+msgs+`}`, clientKey)
		var text string
		if stream == "false" {
			msg := decode(t, rec)["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
			text, _ = msg["content"].(string)
		} else {
			for _, l := range strings.Split(rec.Body.String(), "\n") {
				var v struct {
					Choices []struct{ Delta struct{ Content string } }
				}
				if d, ok := strings.CutPrefix(l, "data: "); ok && json.Unmarshal([]byte(d), &v) == nil && len(v.Choices) > 0 {
					text += v.Choices[0].Delta.Content
				}
			}
		}
		if strings.TrimSpace(text) != "the light is on" || !last().Params.NoThink {
			t.Errorf("stream %s: %q in %s", stream, text, rec.Body)
		}
	}
}
