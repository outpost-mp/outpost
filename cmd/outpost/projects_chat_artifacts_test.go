package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A project chat can list and read the project's Artifacts (live lab run, 2026-12-12: prices.csv was
// uploaded there and the chat looked only at the code).
func TestProjectReadsArtifacts(t *testing.T) {
	repo, arts := t.TempDir(), t.TempDir()
	pr := newProjectReads(repo)
	pr.withArtifacts(arts)
	if pr.arts != "" || len(pr.tools()) != len(projectReadTools) || pr.artifactsHelp() != "" {
		t.Fatal("artifact tools offered for an empty Artifacts folder")
	}
	os.MkdirAll(filepath.Join(arts, "data"), 0o755)
	os.WriteFile(filepath.Join(arts, "data", "prices.csv"), []byte("plan,price\nbasic,9\npro,29\n"), 0o600)
	os.WriteFile(filepath.Join(arts, "spec.docx"), testZip(map[string]string{"word/document.xml": `<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>Codename MARMOT</w:t></w:r></w:p></w:body></w:document>`}), 0o600)
	os.WriteFile(filepath.Join(repo, "secret.txt"), []byte("not an artifact"), 0o600)
	pr.withArtifacts(arts)
	names := map[string]bool{}
	for _, tl := range pr.tools() {
		names[tl.Name] = true
	}
	if !names["list_artifacts"] || !names["read_artifact"] || pr.artifactsHelp() == "" {
		t.Fatal("artifact tools not offered")
	}
	call := func(name string, args map[string]any) string {
		b, _ := json.Marshal(args)
		return pr.run(toolCall{Name: name, Args: string(b)}, 10000)
	}
	if out := call("list_artifacts", nil); !strings.Contains(out, "data/prices.csv") || !strings.Contains(out, "spec.docx") {
		t.Fatal(out)
	}
	if out := call("list_artifacts", map[string]any{"dir": "data"}); strings.Contains(out, "spec.docx") {
		t.Fatal(out)
	}
	if out := call("read_artifact", map[string]any{"path": "data/prices.csv"}); !strings.Contains(out, "pro,29") {
		t.Fatal(out)
	}
	if out := call("read_artifact", map[string]any{"path": "Artifacts/spec.docx"}); !strings.Contains(out, "MARMOT") {
		t.Fatal(out)
	}
	for _, bad := range []string{"../" + filepath.Base(repo) + "/secret.txt", "nope.csv", ""} {
		if out := call("read_artifact", map[string]any{"path": bad}); !strings.HasPrefix(out, "error") {
			t.Fatalf("%q: %s", bad, out)
		}
	}
	// A link inside the Artifacts that leads out is not followed.
	os.Symlink(filepath.Join(repo, "secret.txt"), filepath.Join(arts, "link.txt"))
	if out := call("read_artifact", map[string]any{"path": "link.txt"}); !strings.HasPrefix(out, "error") {
		t.Fatal(out)
	}
	if !strings.Contains(strings.Join(pr.Notes, "|"), "Read Artifacts/data/prices.csv") {
		t.Fatal(pr.Notes)
	}
}
