package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func writeMark(t *testing.T, dir string, schema int, by string) {
	t.Helper()
	b := []byte(`{"schema":` + strconv.Itoa(schema) + `,"written_by":"` + by + `"}`)
	if err := os.WriteFile(filepath.Join(dir, stateSchemaFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStateSchemaFreshAndOlderDataPass(t *testing.T) {
	dir := t.TempDir()
	if err := checkStateSchema(dir, filepath.Join(dir, "agent")); err != nil {
		t.Fatalf("a folder with no marker must pass: %v", err)
	}
	writeStateMark(dir)
	m, ok := readStateMark(dir)
	if !ok || m.Schema != stateSchema || m.WrittenBy != Version {
		t.Fatalf("marker not written: %+v %v", m, ok)
	}
	if err := checkStateSchema(dir, filepath.Join(dir, "agent")); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, stateSchemaFile), []byte("{not json"), 0o600)
	if err := checkStateSchema(dir, filepath.Join(dir, "agent")); err != nil {
		t.Fatalf("a damaged marker must not stop the start: %v", err)
	}
	writeStateMark(dir)
	if _, ok := readStateMark(dir); !ok {
		t.Fatal("a damaged marker should be rewritten")
	}
}

func TestStateSchemaNewerWriterSameFormatPasses(t *testing.T) {
	dir := t.TempDir()
	writeMark(t, dir, stateSchema, "99.0.0")
	if err := checkStateSchema(dir, filepath.Join(dir, "agent")); err != nil {
		t.Fatal(err)
	}
	writeStateMark(dir) // an older program takes the marker over
	if m, _ := readStateMark(dir); m.WrittenBy != Version {
		t.Fatalf("written_by = %q, want %q", m.WrittenBy, Version)
	}
}

func TestStateSchemaNewerFormatRefusesAndNamesTheCopy(t *testing.T) {
	dir := t.TempDir()
	agent := filepath.Join(dir, "agent")
	for _, v := range []string{"99.0.0", "99.1.0", "0.0.1"} { // 0.0.1 is older than this program: not a candidate
		os.MkdirAll(filepath.Join(agent, "state-before-"+v), 0o700)
	}
	writeMark(t, dir, stateSchema+1, "99.1.0")
	err := checkStateSchema(dir, agent)
	if err == nil {
		t.Fatal("a newer state format must stop the start")
	}
	msg := err.Error()
	if !strings.Contains(msg, filepath.Join(agent, "state-before-99.0.0")) || strings.Contains(msg, "state-before-99.1.0") || strings.Contains(msg, "state-before-0.0.1") {
		t.Fatalf("message should name the lowest newer copy only: %s", msg)
	}
	if !strings.Contains(msg, "99.1.0") {
		t.Fatalf("message should name the version that wrote it: %s", msg)
	}
	// No copy kept: it says so instead of inventing a path.
	err = checkStateSchema(dir, filepath.Join(dir, "none"))
	if err == nil || !strings.Contains(err.Error(), "No state-before copy") {
		t.Fatalf("want the no-copy advice, got %v", err)
	}
}

func TestRestoreRefusesBackupFromNewerFormatAndChangesNothing(t *testing.T) {
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "settings.json"), []byte(`{"from":"backup"}`), 0o600)
	writeMark(t, src, stateSchema+1, "99.0.0")
	var buf bytes.Buffer
	if err := writeBackup(&buf, src, "correct horse", false); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	os.WriteFile(filepath.Join(dst, "settings.json"), []byte(`{"from":"disk"}`), 0o600)
	_, aside, err := restoreStaged(&buf, dst, "correct horse", checkBackupSchema)
	if err == nil || !strings.Contains(err.Error(), "99.0.0") {
		t.Fatalf("want a refusal naming the version, got %v", err)
	}
	if aside != "" {
		t.Fatalf("nothing should be moved aside, got %s", aside)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "settings.json")); string(b) != `{"from":"disk"}` {
		t.Fatalf("data folder changed: %s", b)
	}
	ents, _ := os.ReadDir(dst)
	if len(ents) != 1 {
		t.Fatalf("the data folder should hold only its own file, got %d entries", len(ents))
	}
}
