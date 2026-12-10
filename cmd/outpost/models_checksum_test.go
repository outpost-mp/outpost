package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A controller download whose bytes differ from what Hugging Face publishes (same size, so the size check passes)
// is removed and reported, not kept as a "ready" model.
func TestControllerDownloadChecksTheHuggingFaceChecksum(t *testing.T) {
	content := []byte(strings.Repeat("gguf-bytes ", 5000))
	for _, corrupt := range []bool{false, true} {
		useHF(t, fakeHF(t, content, corrupt))
		c := chatController(t)
		m := &ModelRec{Name: "coder", Repo: "acme/coder-GGUF", HFFiles: []string{"coder-Q4_K_M.gguf"}, Storage: "controller", Status: "downloading"}
		c.models[m.Name] = m
		m.gen = 1
		c.downloadModel(context.Background(), m, 1)
		c.mu.Lock()
		status, errMsg := m.Status, m.Error
		c.mu.Unlock()
		_, statErr := os.Stat(filepath.Join(c.modelsStoreDir(), "coder", "coder-Q4_K_M.gguf"))
		if corrupt {
			if status != "failed" || !strings.Contains(errMsg, "checksum") || statErr == nil {
				t.Fatalf("corrupt download kept: status=%s err=%q stat=%v", status, errMsg, statErr)
			}
		} else if status != "ready" || statErr != nil {
			t.Fatalf("good download rejected: status=%s err=%q", status, errMsg)
		}
	}
}
