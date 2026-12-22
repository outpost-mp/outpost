package main

// Models that are on a node's disk but not in its library: copied into the models folder by hand. listStrays
// reports them in the hello; adoptModel (model.adopt) makes one a normal stored model by writing its manifest.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// listStrays finds .gguf files without a manifest: in folders of the models folder, and loose files in it.
func (n *Node) listStrays() []StrayModel {
	root := n.modelsDir()
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	n.mu.Lock()
	busy := map[string]bool{}
	for k := range n.busyModels {
		busy[k] = true
	}
	n.mu.Unlock()
	var out []StrayModel
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			if !validName(name) || busy[name] {
				continue
			}
			if _, err := n.modelManifest(name); err == nil {
				continue
			}
			files := ggufFilesIn(filepath.Join(root, name))
			if len(files) == 0 {
				continue
			}
			sm := StrayModel{Name: name, Files: files}
			for _, f := range files {
				sm.Bytes += f.Bytes
			}
			out = append(out, sm)
		} else if strings.HasSuffix(strings.ToLower(name), ".gguf") && validName(name) {
			if st, err := e.Info(); err == nil && st.Size() > 0 {
				out = append(out, StrayModel{Name: modelNameFromFile(name), Loose: true, Bytes: st.Size(), Files: []ModelFile{{Path: name, Bytes: st.Size()}}})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ggufFilesIn lists the .gguf files directly in dir (finished files only, not .part).
func ggufFilesIn(dir string) []ModelFile {
	entries, _ := os.ReadDir(dir)
	var files []ModelFile
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".part") {
			return nil // a download that did not finish: not a model to adopt
		}
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".gguf") || !validName(e.Name()) {
			continue
		}
		if st, err := e.Info(); err == nil && st.Size() > 0 {
			files = append(files, ModelFile{Path: e.Name(), Bytes: st.Size()})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files
}

// adoptModel takes a stray model into the library: checksums, manifest, new hello.
func (n *Node) adoptModel(name string) {
	op := "model.adopt"
	fail := func(format string, a ...any) {
		msg := advised(fmt.Sprintf(format, a...))
		log.Printf("adopt %s: %s", name, msg)
		n.opStatus(op, name, "failed", 0, 0, msg)
	}
	if !validName(name) {
		fail("bad model name")
		return
	}
	var stray *StrayModel
	for _, s := range n.listStrays() {
		if s.Name == name {
			s := s
			stray = &s
		}
	}
	if stray == nil {
		fail("%s is not a loose model in this node's models folder", name)
		return
	}
	defer n.markModelBusy(name)()
	dir := filepath.Join(n.modelsDir(), name)
	if stray.Loose {
		if _, err := os.Stat(dir); err == nil {
			fail("a folder called %s is already in the models folder", name)
			return
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fail("%v", err)
			return
		}
		if err := os.Rename(filepath.Join(n.modelsDir(), stray.Files[0].Path), filepath.Join(dir, stray.Files[0].Path)); err != nil {
			os.Remove(dir)
			fail("%v", err)
			return
		}
	}
	var total, done int64
	for _, f := range stray.Files {
		total += f.Bytes
	}
	n.opStatus(op, name, "checking", 0, total, "")
	files := make([]ModelFile, 0, len(stray.Files))
	for _, f := range stray.Files {
		sum, size, err := fileSHA256(filepath.Join(dir, f.Path))
		if err != nil {
			fail("reading %s: %v", f.Path, err)
			return
		}
		done += size
		n.opStatus(op, name, "checking", done, total, "")
		files = append(files, ModelFile{Path: f.Path, SHA256: sum, Bytes: size})
	}
	b, _ := json.MarshalIndent(modelManifest{Name: name, Files: files}, "", "  ")
	if err := writeFileAtomic(filepath.Join(dir, "manifest.json"), b, 0o644); err != nil {
		fail("%v", err)
		return
	}
	n.markVerified(name, true)
	n.touchModel(name)
	log.Printf("model %s adopted (%s)", name, humanBytes(total))
	n.resendHello() // before "done": the controller reads the model list next
	n.opStatus(op, name, "done", total, total, "")
}
