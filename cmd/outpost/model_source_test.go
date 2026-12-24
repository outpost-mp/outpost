package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanModelSource(t *testing.T) {
	ok := map[string]string{"": "", "  ": "", "https://mirror.example.com/": "https://mirror.example.com", "http://192.0.2.5:8080/hf": "http://192.0.2.5:8080/hf"}
	for in, want := range ok {
		if got, err := cleanModelSource(in); err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"ftp://x.example", "mirror.example.com", "https://u:p@mirror.example.com", "https://m.example.com/?a=1", "https://m.example.com/#x", "https://"} {
		if _, err := cleanModelSource(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestMirrorNeverGetsTheToken(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), models: map[string]*ModelRec{}}
	c.settings.HFTokenEnc, _ = c.encrypt("hf_secret")
	if c.hfTokenFor(hfBase()) != "hf_secret" {
		t.Fatal("token not sent to Hugging Face")
	}
	if c.hfTokenFor("https://mirror.example.com") != "" {
		t.Fatal("token sent to a mirror")
	}
	c.settings.ModelSource = "https://mirror.example.com"
	if c.modelBase() != "https://mirror.example.com" {
		t.Fatal("setting ignored")
	}
	if got := hfURLAt(c.modelBase(), "a/b", "x y.gguf"); !strings.HasPrefix(got, "https://mirror.example.com/a/b/resolve/main/x%20y.gguf") {
		t.Fatal(got)
	}
}

// A node accepts file URLs under the base the controller names, and still refuses any other host.
func TestNodeFetchFromMirrorBase(t *testing.T) {
	content := []byte(strings.Repeat("gguf-bytes ", 5000))
	mirror := fakeHF(t, content, false) // answers the same paths as Hugging Face
	c := &Controller{dataDir: t.TempDir(), models: map[string]*ModelRec{}}
	useHF(t, mirror)
	m := &ModelRec{Name: "coder", Repo: "acme/coder-GGUF", HFFiles: []string{"coder-Q4_K_M.gguf"}, Storage: "direct"}
	c.models[m.Name] = m
	c.resolveModel(context.Background(), m, false)
	setHFBase("https://huggingface.co") // the node's own idea of Hugging Face is no longer the stand-in
	n := testNode(t)
	url := hfURLAt(mirror.URL, m.Repo, m.HFFiles[0])
	n.fetchModel(ModelFetch{Name: "coder", Base: "https://other.example.com", Files: []ModelFetchFile{{ModelFile: m.Files[0], URL: url}}})
	if _, err := n.modelManifest("coder"); err == nil {
		t.Fatal("a URL outside the base was fetched")
	}
	n.fetchModel(ModelFetch{Name: "coder", Base: mirror.URL, Files: []ModelFetchFile{{ModelFile: m.Files[0], URL: url}}})
	got, err := os.ReadFile(filepath.Join(n.modelsDir(), "coder", "coder-Q4_K_M.gguf"))
	if err != nil || string(got) != string(content) {
		t.Fatalf("download from the mirror base failed: %v", err)
	}
}

func TestSamplerFillAndHandler(t *testing.T) {
	temp, topP := 0.3, 0.9
	k, mp := 40, 0.05
	s := &Sampler{Temperature: &temp, TopP: &topP, TopK: &k, MinP: &mp}
	reqTemp := 1.0
	p := InferenceParams{Temperature: &reqTemp}
	s.fill(&p)
	if *p.Temperature != 1.0 || *p.TopP != 0.9 || *p.TopK != 40 || *p.MinP != 0.05 {
		t.Fatalf("request value must win and the rest be filled: %+v", p)
	}
	c := &Controller{dataDir: t.TempDir(), models: map[string]*ModelRec{"m": {Name: "m", Status: "ready"}}, lives: hbLives(map[string]*Heartbeat{"n1": {LoadedModel: "m"}})}
	post := func(body string) int {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.SetPathValue("name", "m")
		w := httptest.NewRecorder()
		c.handleSetModelSampling(w, r)
		return w.Code
	}
	if post(`{"temperature":3}`) != http.StatusBadRequest || post(`{"top_k":-1}`) != http.StatusBadRequest || post(`{"min_p":2}`) != http.StatusBadRequest {
		t.Fatal("bad ranges accepted")
	}
	if post(`{"temperature":0.2,"top_k":20}`) != 200 {
		t.Fatal("valid settings refused")
	}
	spec := InferenceSpec{}
	c.applyModelSampling("n1", &spec)
	if spec.Params.Temperature == nil || *spec.Params.Temperature != 0.2 || *spec.Params.TopK != 20 || spec.Params.TopP != nil {
		t.Fatalf("not applied: %+v", spec.Params)
	}
	if post(`{}`) != 200 || c.models["m"].Sampling != nil {
		t.Fatal("empty settings did not clear")
	}
}
