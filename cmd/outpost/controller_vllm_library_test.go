package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeHFFolder serves one folder-model repo: acme/coder (plain), acme/custom (needs repo code)
// and acme/pickle (no safetensors).
func fakeHFFolder(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file := func(p string, n int) map[string]any { return map[string]any{"type": "file", "path": p, "size": n} }
		switch r.URL.Path {
		case "/api/models/acme/coder/tree/main", "/api/models/acme/custom/tree/main":
			json.NewEncoder(w).Encode([]map[string]any{
				file("README.md", 10), file("config.json", 20), file("tokenizer.json", 30), file("chat_template.jinja", 5),
				file("model-00001-of-00002.safetensors", 4000), file("model-00002-of-00002.safetensors", 3000),
				file("pytorch_model.bin", 9000), file("modeling_custom.py", 50), file("onnx/model.safetensors", 70),
				{"type": "directory", "path": "onnx"},
			})
		case "/api/models/acme/pickle/tree/main":
			json.NewEncoder(w).Encode([]map[string]any{file("config.json", 20), file("pytorch_model.bin", 9000)})
		case "/acme/coder/resolve/main/config.json":
			w.Write([]byte(`{"max_position_embeddings": 262144}`))
		case "/acme/custom/resolve/main/config.json":
			w.Write([]byte(`{"auto_map": {"AutoModelForCausalLM": "modeling_custom.Model"}, "max_position_embeddings": 4096}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestResolveFolderModelPicksOnlyWhatVLLMReads(t *testing.T) {
	useHF(t, fakeHFFolder(t))
	c := &Controller{dataDir: t.TempDir(), models: map[string]*ModelRec{}}
	m := &ModelRec{Name: "coder", Repo: "acme/coder", Storage: "direct", Format: modelFormatHF}
	c.models[m.Name] = m
	c.resolveModel(context.Background(), m, false)
	if m.Status != "ready" {
		t.Fatalf("status %s: %s", m.Status, m.Error)
	}
	got := strings.Join(m.HFFiles, " ")
	if got != "chat_template.jinja config.json model-00001-of-00002.safetensors model-00002-of-00002.safetensors tokenizer.json" {
		t.Fatalf("files: %s", got)
	}
	if len(m.Files) != 5 || m.BytesTotal != 7055 {
		t.Fatalf("files %d, bytes %d", len(m.Files), m.BytesTotal)
	}
	if m.Ctx != vllmDefaultCtx {
		t.Fatalf("context %d: a larger limit in the model must not become the default", m.Ctx)
	}

	for repo, want := range map[string]string{"acme/custom": "code from its own repo", "acme/pickle": "safetensors"} {
		bad := &ModelRec{Name: "bad", Repo: repo, Storage: "direct", Format: modelFormatHF}
		c.models["bad"] = bad
		c.resolveModel(context.Background(), bad, false)
		if bad.Status != "failed" || !strings.Contains(bad.Error, want) {
			t.Fatalf("%s: status %s, error %q", repo, bad.Status, bad.Error)
		}
	}
}

func TestFolderModelsStayOutOfAutomaticChoices(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), models: map[string]*ModelRec{}, nodes: map[string]*NodeRec{}, lastHB: map[string]*Heartbeat{}}
	files := []ModelFile{{Path: "config.json", Bytes: 20}, {Path: "model.safetensors", Bytes: 8 << 30}}
	c.models["coder"] = &ModelRec{Name: "coder", Label: "acme/coder", Repo: "acme/coder", Storage: "direct", Format: modelFormatHF, Status: "ready", Files: files, BytesTotal: 8 << 30, Ctx: 8192}
	gpus := []GPUInfo{{Name: "RTX", Vendor: "nvidia", VRAMBytes: 24 << 30}}
	c.nodes["a"] = &NodeRec{ID: "a", Hello: &Hello{OS: "linux", GPUs: gpus, Engines: []EngineInfo{{Name: engineVLLM, Version: vllmVersion}}}}
	c.nodes["b"] = &NodeRec{ID: "b", Hello: &Hello{OS: "linux", GPUs: gpus}}
	c.lastHB["a"], c.lastHB["b"] = &Heartbeat{}, &Heartbeat{}

	for _, id := range []string{"a", "b"} {
		opts, _ := c.loadOptionsFor(id, 0)
		for _, o := range opts {
			if o.Name == "coder" {
				t.Fatalf("node %s: a folder model is among the options the automatic choosers use", id)
			}
		}
	}
	c.mu.Lock()
	a, b := c.vllmOptionsLocked("a"), c.vllmOptionsLocked("b")
	c.mu.Unlock()
	if len(a) != 1 || a[0].Engine != engineVLLM || a[0].Fit != fitVRAM {
		t.Fatalf("node with vLLM: %+v", a)
	}
	if len(b) != 0 {
		t.Fatalf("node without vLLM was offered a folder model: %+v", b)
	}
	c.mu.Lock()
	c.nodes["a"].Hello.GPUs[0].VRAMBytes = 6 << 30
	a = c.vllmOptionsLocked("a")
	c.mu.Unlock()
	if len(a) != 1 || a[0].Fit != fitNo || a[0].Reason == "" {
		t.Fatalf("too small a card: %+v", a)
	}
}
