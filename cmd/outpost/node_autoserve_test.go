package main

import "testing"

func TestModelFamily(t *testing.T) {
	for in, want := range map[string]string{
		"qwen3.5-122b-a10b-q4km":    "qwen3.5",
		"qwen3.5-4b-q4km":           "qwen3.5",
		"gemma-4-31b-q4km":          "gemma-4",
		"gpt-oss-120b-mxfp4":        "gpt-oss",
		"qwen3-coder-30b-a3b-q4km":  "qwen3-coder",
		"devstral-small-2-24b-q4km": "devstral-small-2",
	} {
		if got := modelFamily(in); got != want {
			t.Errorf("modelFamily(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAutoDraftFor(t *testing.T) {
	const gib = 1 << 30
	models := []ModelInfo{
		{Name: "qwen3.5-122b-a10b-q4km", Bytes: 70 * gib},
		{Name: "qwen3.5-9b-q4km", Bytes: 5 * gib},
		{Name: "qwen3.5-4b-q4km", Bytes: 3 * gib},
		{Name: "qwen3.5-2b-q4km", Bytes: 50 << 20}, // too small to be a real model
		{Name: "gemma-4-e2b-q4km", Bytes: 2 * gib},
		{Name: "qwen3.6-27b-q4km", Bytes: 17 * gib},
		{Name: "qwen3.5-27b-q4km", Bytes: 17 * gib},
	}
	if got := autoDraftFor(models, "qwen3.5-122b-a10b-q4km"); got != "qwen3.5-4b-q4km" {
		t.Errorf("big model: got %q", got)
	}
	if got := autoDraftFor(models, "qwen3.6-27b-q4km"); got != "" {
		t.Errorf("no same-family draft: got %q", got)
	}
	if got := autoDraftFor(models, "qwen3.5-27b-q4km"); got != "qwen3.5-4b-q4km" {
		t.Errorf("27b: got %q", got)
	}
	if got := autoDraftFor(models, "qwen3.5-9b-q4km"); got != "" {
		t.Errorf("small main model gains nothing: got %q", got)
	}
}
