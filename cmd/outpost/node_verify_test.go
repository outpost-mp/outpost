package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVerifyModel(t *testing.T) {
	n := newTestPeerNode(t)
	dir := filepath.Join(n.modelsDir(), "m1")
	os.MkdirAll(dir, 0o755)
	data := []byte("model bytes")
	os.WriteFile(filepath.Join(dir, "a.gguf"), data, 0o644)
	sum := sha256.Sum256(data)
	b, _ := json.Marshal(modelManifest{Name: "m1", Files: []ModelFile{{Path: "a.gguf", SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data))}}})
	os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644)

	if err := n.verifyModel("m1"); err != nil {
		t.Fatal(err)
	}
	if n.readVerified()["m1"] != Version {
		t.Fatal("not marked verified")
	}
	// Damage that leaves size and time as they were: a verified model is not hashed again this version.
	fi, _ := os.Stat(filepath.Join(dir, "a.gguf"))
	os.WriteFile(filepath.Join(dir, "a.gguf"), []byte("model byteX"), 0o644)
	os.Chtimes(filepath.Join(dir, "a.gguf"), fi.ModTime(), fi.ModTime())
	if err := n.verifyModel("m1"); err != nil {
		t.Fatal("re-hashed an already verified model")
	}
	if err := n.verifyAfterFailure("m1"); err != nil {
		t.Fatal("re-hashed right after a check")
	}
	// The file changed since its check, so it is hashed again although this version did so before.
	os.Chtimes(filepath.Join(dir, "a.gguf"), time.Now(), time.Now().Add(time.Second))
	if err := n.verifyModel("m1"); err == nil {
		t.Fatal("corruption not detected")
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("corrupt model not deleted")
	}
}

// A new Outpost version does not hash a model again when its files are as they were at a check within verifyEvery;
// an old check, or a changed file, does.
func TestVerifyModelSkipsUnchangedFilesAcrossVersions(t *testing.T) {
	n := newTestPeerNode(t)
	dir := filepath.Join(n.modelsDir(), "m1")
	os.MkdirAll(dir, 0o755)
	data := []byte("model bytes")
	file := filepath.Join(dir, "a.gguf")
	os.WriteFile(file, data, 0o644)
	sum := sha256.Sum256(data)
	b, _ := json.Marshal(modelManifest{Name: "m1", Files: []ModelFile{{Path: "a.gguf", SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data))}}})
	os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644)
	if err := n.verifyModel("m1"); err != nil {
		t.Fatal(err)
	}
	otherVersion := func() { os.WriteFile(n.verifiedPath(), []byte(`{"m1":"0.0.1"}`), 0o644) }
	otherVersion()
	if !n.verifiedFresh("m1") {
		t.Fatal("an unchanged model is hashed again after an update")
	}
	// The check is older than verifyEvery: hash again (and pass, the file is good).
	st := n.readStamps()
	old := st["m1"]
	old.At -= int64(verifyEvery.Seconds()) + 60
	st["m1"] = old
	sb, _ := json.Marshal(st)
	os.WriteFile(n.stampPath(), sb, 0o644)
	if n.verifiedFresh("m1") {
		t.Fatal("an old check still counts")
	}
	if err := n.verifyModel("m1"); err != nil || n.readVerified()["m1"] != Version {
		t.Fatalf("re-check: %v", err)
	}
	// Same size, new modification time: not fresh.
	otherVersion()
	later := time.Now().Add(2 * time.Second)
	os.Chtimes(file, later, later)
	if n.verifiedFresh("m1") {
		t.Fatal("a file touched since its check still counts")
	}
	// A model that was never stamped (records from before this change) is hashed once.
	os.Remove(n.stampPath())
	if n.verifiedFresh("m1") {
		t.Fatal("no stamp, another version: must hash")
	}
}
