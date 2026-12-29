package main

import (
	"context"
	"net/http"
	"testing"
)

// A .gitea folder means nothing to GitHub, so it must not hide the workflows GitHub runs.
func TestWorkflowFoldersOnGitHub(t *testing.T) {
	s := workflowServer{name: "GitHub", github: true, do: func(_ context.Context, _, path string, _ any) (int, []byte, error) {
		switch path {
		case "/contents/.gitea/workflows":
			return http.StatusOK, []byte(`[{"name":"lab.yml"}]`), nil
		case "/contents/.github/workflows":
			return http.StatusOK, []byte(`[{"name":"ci.yml"}]`), nil
		}
		return http.StatusNotFound, nil, nil
	}}
	got, err := s.Files(context.Background(), "")
	if err != nil || len(got) != 1 || got["ci.yml"] != ".github/workflows/ci.yml" {
		t.Fatalf("%v %v", got, err)
	}
}
