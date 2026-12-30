package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func tryModel(c *Controller, name, body string) *httptest.ResponseRecorder {
	m := http.NewServeMux()
	m.HandleFunc("POST /api/models/{name}/try", c.handleTryModel)
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("POST", "/api/models/"+name+"/try", strings.NewReader(body)))
	return rec
}

// The named model is asked, not the one Outpost would pick itself.
func TestTryModelAsksTheNamedModel(t *testing.T) {
	c, specs, mu := speechController(t, []string{"job.transcribe"})
	c.mu.Lock()
	c.models["new-listener"] = &ModelRec{Name: "new-listener", Status: "ready", Kind: kindSpeech}
	c.nodes["n"].Hello.Models = append(c.nodes["n"].Hello.Models, ModelInfo{Name: "new-listener", Bytes: 1})
	c.mu.Unlock()
	wav := base64.StdEncoding.EncodeToString(testWAV(1, 1, 16000, 16, 1))
	if rec := tryModel(c, "new-listener", `{"node":"n","audio":"`+wav+`"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), "heard it") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*specs) != 1 || (*specs)[0].Model != "new-listener" {
		t.Fatalf("the node was asked %+v", *specs)
	}
}

func TestTryModelScoresEmbeddings(t *testing.T) {
	c, _, _ := embedController(t)
	rec := tryModel(c, "nomic-embed-text-v1.5-q8", `{"node":"n","query":"a","docs":["one","two and more"]}`)
	var out struct {
		Scores []float64 `json:"scores"`
		Dim    int       `json:"dim"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != 200 || err != nil || len(out.Scores) != 2 || out.Dim != 3 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, s := range out.Scores {
		if s <= 0 || s > 1.0001 {
			t.Errorf("score %v is not a cosine", s)
		}
	}
}

func TestTryModelRefuses(t *testing.T) {
	c, _, _ := embedController(t)
	c.mu.Lock()
	c.models["half"] = &ModelRec{Name: "half-embed", Status: "downloading"}
	c.models["rerank-x"] = &ModelRec{Name: "rerank-x", Status: "ready"}
	c.mu.Unlock()
	for _, x := range []struct {
		name, body string
		code       int
	}{
		{"nobody", `{"node":"n"}`, 404},
		{"half", `{"node":"n"}`, 409},
		{"nomic-embed-text-v1.5-q8", `{"node":"other","query":"a","docs":["b"]}`, 409},
		{"nomic-embed-text-v1.5-q8", `{"node":"n","query":"a"}`, 400},
		{"chatty", `{"node":"n","query":"a","docs":["b"]}`, 400},
		{"rerank-x", `{"node":"n","query":"a","docs":["b"]}`, 409}, // the node does not take rerank jobs
		{"chatty", `nope`, 400},
	} {
		if rec := tryModel(c, x.name, x.body); rec.Code != x.code {
			t.Errorf("%s %s: %d %s, want %d", x.name, x.body, rec.Code, rec.Body, x.code)
		}
	}
}
