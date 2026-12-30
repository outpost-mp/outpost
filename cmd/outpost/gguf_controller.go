package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"outpost/internal/gguf"
)

// ModelShape is what the KV cache size depends on, read from a GGUF file's header.
// The parser lives in internal/gguf; this alias keeps the name used across the controller.
type ModelShape = gguf.Shape

// modelShapeTimeout bounds reading a header from Hugging Face.
const modelShapeTimeout = 2 * time.Minute

// (for split models, part 1 holds the metadata).
func mainModelFile(files []string) string {
	for _, f := range files {
		if !isMMProj(f) {
			return f
		}
	}
	return ""
}

// readModelShape reads the model's GGUF header from the controller's copy, or
// streams just the header from Hugging Face for a direct model.
func (c *Controller) readModelShape(ctx context.Context, m *ModelRec) (*ModelShape, error) {
	c.mu.Lock()
	storage, repo, hf := m.Storage, m.Repo, mainModelFile(m.HFFiles)
	var local string
	for _, f := range m.Files {
		if !isMMProj(f.Path) {
			if d := c.modelFileDir(m); d != "" {
				local = filepath.Join(d, f.Path)
			}
			break
		}
	}
	c.mu.Unlock()
	if storage == "controller" && local != "" {
		if _, err := os.Stat(local); err == nil {
			return gguf.ReadShapeFile(local)
		}
	}
	if repo == "" || hf == "" {
		return nil, errors.New("the model has no file to read: remove it and add it again")
	}
	return c.readShapeFromHF(ctx, repo, hf)
}

// readShapeFromHF streams just the headers of a model on Hugging Face; hf is its first file.
func (c *Controller) readShapeFromHF(ctx context.Context, repo, hf string) (*ModelShape, error) {
	parts := gguf.Parts(hf)
	return gguf.ReadShapeParts(len(parts), func(i int) (io.ReadCloser, error) { return c.openHF(ctx, repo, parts[i]) })
}

// openHF starts reading a file on Hugging Face. Closing it early stops the download.
func (c *Controller) openHF(ctx context.Context, repo, hf string) (io.ReadCloser, error) {
	base := c.modelBase()
	req, _ := http.NewRequestWithContext(ctx, "GET", hfURLAt(base, repo, hf), nil)
	if t := c.hfTokenFor(base); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: %s", srcName(base), httpSays(resp.StatusCode))
	}
	return resp.Body, nil
}

// fillModelShape reads and saves a ready model's shape if it is not known yet, then checks its files in
// the background (model_check.go). Every path that makes a model ready calls it.
func (c *Controller) fillModelShape(m *ModelRec) {
	if modelCheckBackground {
		defer c.checkModelFiles(m)
	}
	c.mu.Lock()
	skip := (m.Shape != nil && !m.Shape.NeedsHeaderRefresh()) || m.Status != "ready" || m.Source == sourcePicture || !strings.HasSuffix(strings.ToLower(mainModelFile(m.HFFiles)), ".gguf")
	c.mu.Unlock()
	if skip {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), modelShapeTimeout)
	defer cancel()
	s, err := c.readModelShape(ctx, m)
	if err != nil {
		log.Printf("model %s: could not read the GGUF header for the context estimate: %v", m.Name, explainErr(err))
		return
	}
	c.mu.Lock()
	if c.models[m.Name] == m {
		m.Shape = s
		c.saveModelLocked(m)
	}
	c.mu.Unlock()
}
