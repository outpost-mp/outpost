package main

import "testing"

func TestSamplingDefaults(t *testing.T) {
	cases := []struct {
		name    string
		noThink bool
		key     string
		want    any
	}{
		{"qwen3.6-27b-q4km", false, "temperature", 0.6},
		{"qwen3.6-27b-q4km", true, "temperature", 0.7},
		{"qwen3-coder-30b-a3b-q4km", false, "repeat_penalty", 1.05},
		{"gemma-4-12b-q4km", false, "top_k", 64},
		{"gpt-oss-20b-mxfp4", false, "top_k", 0},
		{"devstral-small-2-24b-q4km", false, "temperature", 0.15},
	}
	for _, c := range cases {
		if got := samplingDefaults(c.name, c.noThink)[c.key]; got != c.want {
			t.Errorf("%s noThink=%v %s = %v, want %v", c.name, c.noThink, c.key, got, c.want)
		}
	}
	if samplingDefaults("some-unknown-model", false) != nil || samplingDefaults("qwen3-embedding-4b-q8", false) != nil {
		t.Error("unknown families and embedding models get no defaults")
	}
}

func TestApplySamplingKeepsCallerSettings(t *testing.T) {
	body := map[string]any{"temperature": 0.2}
	applySampling(body, "gemma-4-12b-q4km", false)
	if body["temperature"] != 0.2 || body["top_k"] != 64 {
		t.Fatalf("body = %v", body)
	}
}
