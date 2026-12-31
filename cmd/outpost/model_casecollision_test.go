package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

const caseSays = "differ only in capital letters"

// Two files whose names differ only in capital letters would replace each other on a Mac or Windows, so a model that
// holds them is refused wherever it is added.
func TestCaseCollision(t *testing.T) {
	for _, tc := range []struct {
		names string
		want  bool
	}{{"TestModel.gguf testmodel.gguf", true}, {"a.gguf b.gguf A.GGUF", true}, {"TestModel-Q4.gguf TestModel-Q8.gguf", false}, {"a.gguf", false}, {"", false}} {
		if msg := caseCollision(strings.Fields(tc.names)); strings.Contains(msg, caseSays) != tc.want || (msg != "") != tc.want {
			t.Errorf("%q: %q", tc.names, msg)
		}
	}
	// Before the rule that several files must be parts of one split model, which would hide the reason.
	if _, msg := checkUploadFiles([]uploadFile{{Name: "Model.gguf", Size: 10}, {Name: "model.gguf", Size: 10}}); !strings.Contains(msg, caseSays) {
		t.Errorf("upload: %q", msg)
	}
}

// From Hugging Face the files may be in different folders of the repo: on disk they are together.
func TestAddModelRefusesCaseCollision(t *testing.T) {
	c := chatController(t)
	w := httptest.NewRecorder()
	c.handleAddModel(w, httptest.NewRequest("POST", "/api/models", strings.NewReader(`{"repo":"some/repo","files":["Model.gguf","old/model.gguf"],"name":"two"}`)))
	if w.Code != 400 || !strings.Contains(w.Body.String(), caseSays) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.models["two"] != nil {
		t.Error("the model is in the library")
	}
}

// A model that is in the library already is refused before anything is copied to a node.
func TestEnsureModelOnNodeRefusesCaseCollisionBeforeCopying(t *testing.T) {
	c := chatController(t)
	m := &ModelRec{Name: "collide", Storage: "controller", Status: "ready",
		Files: []ModelFile{{Path: "TestModel.gguf", Bytes: 10}, {Path: "testmodel.gguf", Bytes: 10}}}
	if err := c.ensureModelOnNode(t.Context(), "nobody", m); err == nil || !strings.Contains(err.Error(), caseSays) {
		t.Fatal(err)
	}
}
