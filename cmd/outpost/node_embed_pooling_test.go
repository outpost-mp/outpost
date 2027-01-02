package main

import (
	"slices"
	"testing"
)

func TestEmbedArgsDefaultMean(t *testing.T) {
	t.Helper()
	args := embedArgs("/nonexistent/model.gguf", "some-model", 1234)
	if !slices.Contains(args, "--pooling") || !slices.Contains(args, "mean") {
		t.Errorf("embedArgs(%q, %q, %d) = %v, want --pooling mean", "/nonexistent/model.gguf", "some-model", 1234, args)
	}
}

func TestEmbedArgsJinaCode(t *testing.T) {
	t.Helper()
	args := embedArgs("/nonexistent/model.gguf", "jina-code-embeddings", 1234)
	if !slices.Contains(args, "--pooling") || !slices.Contains(args, "last") {
		t.Errorf("embedArgs(%q, %q, %d) = %v, want --pooling last", "/nonexistent/model.gguf", "jina-code-embeddings", 1234, args)
	}
}

func TestEmbedArgsContainsCode(t *testing.T) {
	t.Helper()
	args := embedArgs("/nonexistent/model.gguf", "my-code-embedder", 1234)
	if !slices.Contains(args, "--pooling") || !slices.Contains(args, "last") {
		t.Errorf("embedArgs(%q, %q, %d) = %v, want --pooling last", "/nonexistent/model.gguf", "my-code-embedder", 1234, args)
	}
}

func TestEmbedArgsBasic(t *testing.T) {
	t.Helper()
	path := "/models/model.gguf"
	model := "my-model"
	port := 1234
	args := embedArgs(path, model, port)

	for _, want := range []string{"--model", path, "--embeddings", model, "--host", "127.0.0.1", "--port", "1234"} {
		if !slices.Contains(args, want) {
			t.Errorf("embedArgs(%q, %q, %d) = %v, missing %q", path, model, port, args, want)
		}
	}
}
