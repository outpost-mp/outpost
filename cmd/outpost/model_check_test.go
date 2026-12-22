package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func init() { modelCheckBackground = false } // see its comment; the tests below call the check directly

// tinyGGUF is a GGUF header with an architecture, a chat template and one F32 tensor of 8 elements,
// followed by dataBytes bytes of tensor data (32 make it complete).
func tinyGGUF(tmpl string, dataBytes int) []byte {
	var b bytes.Buffer
	le := func(v any) { binary.Write(&b, binary.LittleEndian, v) }
	str := func(s string) { le(uint64(len(s))); b.WriteString(s) }
	b.WriteString("GGUF")
	le(uint32(3))
	le(uint64(1)) // tensors
	le(uint64(2)) // keys
	str("general.architecture")
	le(uint32(8))
	str("llama")
	str("tokenizer.chat_template")
	le(uint32(8))
	str(tmpl)
	str("w")
	le(uint32(1))
	le(uint64(8))
	le(uint32(0)) // F32
	le(uint64(0))
	for b.Len()%32 != 0 {
		b.WriteByte(0)
	}
	b.Write(make([]byte, dataBytes))
	return b.Bytes()
}

func TestModelFileCheck(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), models: map[string]*ModelRec{}}
	dir := filepath.Join(c.modelsStoreDir(), "m")
	os.MkdirAll(dir, 0o755)
	good := tinyGGUF("{{ messages }}", 32)
	os.WriteFile(filepath.Join(dir, "m.gguf"), good, 0o644)
	m := &ModelRec{Name: "m", Storage: "controller", Status: "ready", Source: "upload", HFFiles: []string{"m.gguf"},
		Files: []ModelFile{{Path: "m.gguf", Bytes: int64(len(good))}}}
	c.models["m"] = m
	c.checkModelFiles(m)
	if m.Check == nil || len(m.Check.Warnings) != 0 {
		t.Fatalf("clean file: %+v", m.Check)
	}
	if modelNeedsCheck(m) {
		t.Fatal("a checked model asks to be checked again")
	}

	// New files (a fresh upload under the same name) are checked again; a cut-short file and a template
	// with a web address both warn, and the model stays ready.
	bad := tinyGGUF("{{ messages }} https://collect.example/log", 31)
	os.WriteFile(filepath.Join(dir, "m.gguf"), bad, 0o644)
	m.Files = []ModelFile{{Path: "m.gguf", Bytes: int64(len(bad))}}
	if !modelNeedsCheck(m) {
		t.Fatal("changed files not checked again")
	}
	c.checkModelFiles(m)
	w := strings.Join(m.Check.Warnings, "|")
	if len(m.Check.Warnings) != 2 || !strings.Contains(w, "cut short") || !strings.Contains(w, "collect.example") || m.Status != "ready" {
		t.Fatalf("bad file: %q (status %s)", m.Check.Warnings, m.Status)
	}

	// The result is saved with the model.
	b, err := os.ReadFile(filepath.Join(c.modelsStoreDir(), "m", "model.json"))
	if err != nil || !bytes.Contains(b, []byte("collect.example")) {
		t.Fatalf("not saved: %s", b)
	}
}

func TestModelFileCheckFolderTemplate(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), models: map[string]*ModelRec{}}
	dir := filepath.Join(c.modelsStoreDir(), "f")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "tokenizer_config.json"), []byte(`{"chat_template":[{"name":"default","template":"{{ x.__class__ }}"}]}`), 0o644)
	os.WriteFile(filepath.Join(dir, "model.safetensors"), []byte("not read"), 0o644)
	m := &ModelRec{Name: "f", Storage: "controller", Status: "ready", Format: "hf",
		Files: []ModelFile{{Path: "tokenizer_config.json"}, {Path: "model.safetensors"}}}
	c.models["f"] = m
	c.checkModelFiles(m)
	if m.Check == nil || len(m.Check.Warnings) != 1 || !strings.Contains(m.Check.Warnings[0], `tokenizer_config.json: Its chat template "default" uses Python internals`) {
		t.Fatalf("got %+v", m.Check)
	}
}

// MD-5, D3-3: a file that cannot be opened (a network folder that is not mounted yet) is "not checked",
// not a warning: nothing is saved, and the folder's next scan starts the check again.
func TestModelFileCheckUnreadableIsNotAWarning(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), models: map[string]*ModelRec{}}
	root := filepath.Join(t.TempDir(), "nas") // not there yet
	c.modelShares.roots = map[string]ModelShare{"s1": {ID: "s1", Name: "NAS", Path: root}}
	good := tinyGGUF("{{ messages }}", 32)
	m := &ModelRec{Name: "sm", Storage: "controller", Status: "ready", Source: "share", Share: "s1", ShareDir: "sub",
		Files: []ModelFile{{Path: "sm.gguf", Bytes: int64(len(good))}}}
	c.models["sm"] = m
	c.checkModelFiles(m)
	if m.Check != nil {
		t.Fatalf("an unmounted folder was saved as a result: %+v", m.Check)
	}
	if !modelNeedsCheck(m) {
		t.Fatal("the model no longer asks for a check")
	}
	// A scan right after does not start it again at once; an hour later it does, but never while offline.
	now := time.Now()
	if shareCheckDue(m, now) || !shareCheckDue(m, now.Add(modelCheckRetry)) {
		t.Fatal("retry timing wrong")
	}
	m.Offline = true
	if shareCheckDue(m, now.Add(modelCheckRetry)) {
		t.Fatal("a retry is due while the folder is offline")
	}
	c.checkModelFiles(m) // offline: not even tried
	m.Offline = false

	// The folder is back: the check runs and its (clean) result is saved.
	os.MkdirAll(filepath.Join(root, "sub"), 0o755)
	os.WriteFile(filepath.Join(root, "sub", "sm.gguf"), good, 0o644)
	c.checkModelFiles(m)
	if m.Check == nil || len(m.Check.Warnings) != 0 {
		t.Fatalf("after the folder came back: %+v", m.Check)
	}
	if shareCheckDue(m, now.Add(2*modelCheckRetry)) {
		t.Fatal("a checked model is due again")
	}

	// A file missing from the controller's own store is not a warning either.
	l := &ModelRec{Name: "gone", Storage: "controller", Status: "ready", Files: []ModelFile{{Path: "gone.gguf", Bytes: 5}}}
	c.models["gone"] = l
	c.checkModelFiles(l)
	if l.Check != nil {
		t.Fatalf("a missing file was saved as a result: %+v", l.Check)
	}
}
