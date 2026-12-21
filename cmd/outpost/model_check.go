package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"outpost/internal/gguf"
)

// Model file checks (survey 2026-12b idea 9). Once a model is ready (downloaded, uploaded, added from a
// disk or a network folder) its files' headers are read in the background and anything odd is kept as a
// warning on the model: a header llama.cpp cannot read, a file shorter than its header says, a chat
// template that links somewhere, reaches into Python internals, hides text or gives the model orders.
// A check never blocks or delays the model: it is usable as soon as it is ready, and the warning only
// shows on the Models page. Hugging Face's published SHA-256 is compared during the download itself
// (hfWantSums), which removes a file that does not match; files with no source to compare against
// (uploads, disks, network folders) are only read here.

// ModelCheck is the result of the last check of a model's files.
type ModelCheck struct {
	At       time.Time `json:"at"`
	Rules    int       `json:"rules"` // gguf.CheckRules when it ran; an older number is checked again at start
	Of       string    `json:"of"`    // checkKey of the files it read: a model downloaded or stored again is checked again
	Warnings []string  `json:"warnings,omitempty"`
}

// modelCheckBackground starts checks by themselves (after a model becomes ready, at start). Tests turn it
// off: a check saves the model record, which would race their temporary folders' removal.
var modelCheckBackground = true

// modelCheckSem keeps checks from reading many large files at once (after a restart with many models).
var modelCheckSem = make(chan struct{}, 2)

// modelCheckTimeout bounds one model's check: a header read from Hugging Face or a slow network folder.
const modelCheckTimeout = 2 * time.Minute

// modelNeedsCheck says whether a ready model has no check of its current files under the current rules.
// Caller holds c.mu (or owns m alone).
func modelNeedsCheck(m *ModelRec) bool {
	return m.Status == "ready" && (m.Check == nil || m.Check.Rules < gguf.CheckRules || m.Check.Of != checkKey(m))
}

// checkKey names what a check read: where the files are and each file's name, size and hash.
func checkKey(m *ModelRec) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%s|%s|%s\n", m.Storage, m.Repo, m.Format, m.Share, m.ShareDir)
	for _, f := range m.Files {
		fmt.Fprintf(h, "%s|%d|%s\n", f.Path, f.Bytes, f.SHA256)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// checkModelFiles checks a ready model's files and saves the result on it. It does nothing when the model
// was already checked under the current rules, or when its files cannot be reached from the controller
// (a model found on a node's disk).
func (c *Controller) checkModelFiles(m *ModelRec) {
	c.mu.Lock()
	if !modelNeedsCheck(m) || c.models[m.Name] != m {
		c.mu.Unlock()
		return
	}
	storage, repo, format, dir, key := m.Storage, m.Repo, m.Format, c.modelFileDir(m), checkKey(m)
	files := append([]ModelFile(nil), m.Files...)
	hfFiles := append([]string(nil), m.HFFiles...)
	c.mu.Unlock()

	modelCheckSem <- struct{}{}
	defer func() { <-modelCheckSem }()
	ctx, cancel := context.WithTimeout(context.Background(), modelCheckTimeout)
	defer cancel()

	var warns []string
	checked := false
	switch {
	case storage == "controller" && dir != "" && len(files) > 0:
		checked = true
		for _, f := range files {
			p := filepath.Join(dir, filepath.FromSlash(f.Path))
			for _, w := range checkLocalModelFile(p, format) {
				if len(files) > 1 {
					w = path.Base(f.Path) + ": " + w
				}
				warns = append(warns, w)
			}
		}
	case storage == "direct" && repo != "" && format == "hf":
		// A Hugging Face folder model that nodes download: fetch only its small template files.
		for _, f := range hfFiles {
			switch path.Base(f) {
			case "tokenizer_config.json", "chat_template.json", "chat_template.jinja":
				b, err := c.fetchHFSmall(ctx, repo, f)
				if err != nil {
					log.Printf("model %s: file check skipped: %v", m.Name, err)
					return
				}
				warns = append(warns, checkTemplateFile(path.Base(f), b)...)
			}
		}
		checked = true
	case storage == "direct" && repo != "" && format == "":
		// Nodes download it from Hugging Face, which checks the hash then. Read the header of the main file
		// from there for the template; its length is not known here, so the cut-short check is skipped.
		if hf := mainModelFile(hfFiles); strings.HasSuffix(strings.ToLower(hf), ".gguf") {
			w, err := c.checkHFHeader(ctx, repo, hf)
			if err == nil && len(w) > 0 && strings.HasPrefix(w[0], "Its GGUF header could not be read") {
				err = errors.New(w[0]) // over the network this is as likely a dropped connection as a bad file
			}
			if err != nil {
				log.Printf("model %s: file check skipped: %v", m.Name, err)
				return // tried again at the next start
			}
			checked, warns = true, w
		}
	}
	if !checked {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.models[m.Name] != m || m.Status != "ready" || checkKey(m) != key {
		return // removed, or its files changed while it was read: the change starts its own check
	}
	m.Check = &ModelCheck{At: time.Now(), Rules: gguf.CheckRules, Of: key, Warnings: warns}
	c.saveModelLocked(m)
	if len(warns) > 0 {
		log.Printf("model %s: file check found %d thing(s) to look at: %s", m.Name, len(warns), strings.Join(warns, " "))
	}
}

// checkLocalModelFile returns the warnings for one file on the controller (or a network folder).
func checkLocalModelFile(p, format string) []string {
	base := strings.ToLower(filepath.Base(p))
	switch {
	case strings.HasSuffix(base, ".gguf"):
		f, err := os.Open(p)
		if err != nil {
			return []string{"It could not be opened for the check: " + err.Error()}
		}
		defer f.Close()
		var size int64
		if st, err := f.Stat(); err == nil {
			size = st.Size()
		}
		return gguf.Check(f, size)
	case format == "hf":
		if base != "chat_template.jinja" && base != "tokenizer_config.json" && base != "chat_template.json" {
			return nil
		}
		b, err := readSmall(p)
		if err != nil {
			return nil
		}
		return checkTemplateFile(base, b)
	}
	return nil
}

// checkTemplateFile checks a Hugging Face folder model's template file by its name.
func checkTemplateFile(base string, b []byte) []string {
	if base == "chat_template.jinja" {
		return gguf.CheckTemplate("Its chat template", string(b))
	}
	return checkJSONTemplates(b)
}

// readSmall reads a config file, refusing one over 16 MB (a tokenizer config is well under that).
func readSmall(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 16<<20+1))
	if err == nil && len(b) > 16<<20 {
		return nil, fmt.Errorf("%s is over 16 MB", filepath.Base(p))
	}
	return b, err
}

// checkJSONTemplates checks the chat_template in a Hugging Face tokenizer_config.json or chat_template.json:
// a string, or a list of {"name", "template"}.
func checkJSONTemplates(b []byte) []string {
	var cfg struct {
		ChatTemplate json.RawMessage `json:"chat_template"`
	}
	if json.Unmarshal(b, &cfg) != nil || len(cfg.ChatTemplate) == 0 {
		return nil
	}
	var one string
	if json.Unmarshal(cfg.ChatTemplate, &one) == nil {
		return gguf.CheckTemplate("Its chat template", one)
	}
	var many []struct {
		Name     string `json:"name"`
		Template string `json:"template"`
	}
	if json.Unmarshal(cfg.ChatTemplate, &many) != nil {
		return nil
	}
	var out []string
	for _, t := range many {
		out = append(out, gguf.CheckTemplate(fmt.Sprintf("Its chat template %q", t.Name), t.Template)...)
	}
	return out
}

// fetchHFSmall downloads one small file (at most 16 MB) of a Hugging Face repo.
func (c *Controller) fetchHFSmall(ctx context.Context, repo, f string) ([]byte, error) {
	base := c.modelBase()
	req, _ := http.NewRequestWithContext(ctx, "GET", hfURLAt(base, repo, f), nil)
	if t := c.hfTokenFor(base); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %s for %s", srcName(base), resp.Status, f)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20+1))
	if err == nil && len(b) > 16<<20 {
		return nil, fmt.Errorf("%s is over 16 MB", f)
	}
	return b, err
}

// checkHFHeader streams just the header of a GGUF on Hugging Face (or the mirror in Settings) and checks it.
func (c *Controller) checkHFHeader(ctx context.Context, repo, hf string) ([]string, error) {
	base := c.modelBase()
	req, _ := http.NewRequestWithContext(ctx, "GET", hfURLAt(base, repo, hf), nil)
	if t := c.hfTokenFor(base); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() // closing early stops the download after the header
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		return nil, fmt.Errorf("%s: %s", srcName(base), resp.Status)
	}
	return gguf.Check(resp.Body, 0), nil
}
