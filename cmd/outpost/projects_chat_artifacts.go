package main

// Project Artifacts for the project's chats: list_artifacts and read_artifact let a project chat see
// the files uploaded to the project's Artifacts (and task outputs kept there), which list_files and
// read_file do not reach, because those read the project's code folder. Found by the live lab run of
// 2026-12-12: a chat asked about prices.csv in the Artifacts looked only at the code. Read-only, like
// the other project tools; documents (PDF, Word, Excel, ...) are read as their text.

import (
	"fmt"
	"os"
	"strings"
)

var (
	toolListArtifacts = agentTool{Name: "list_artifacts", Description: "Lists the files in the project's Artifacts: files the owner uploaded to the project (data, documents, notes) and outputs kept there. Use when: the owner mentions an uploaded file, or a file that list_files does not show.",
		Params: objSchema(nil, map[string]any{"dir": str("folder inside the Artifacts (optional)")})}
	toolReadArtifact = agentTool{Name: "read_artifact", Description: "Returns the text of one file in the project's Artifacts (PDF, Word, Excel and other documents as their text). Also opens .zip and .tar archives without running code: it lists them, reads one file inside (entry) and searches them (search). Use when: you know its path from list_artifacts.",
		Params: objSchema([]string{"path"}, map[string]any{"path": str("path inside the Artifacts, as list_artifacts shows it"),
			"entry":      str("zip and tar archives only: one file inside the archive to read, or a folder inside it to list or search (optional)"),
			"search":     str("zip and tar archives only: find lines in the files inside (regular expression or plain text, optional)"),
			"start_line": map[string]any{"type": "integer", "description": "first line to return (1-based, optional)"},
			"end_line":   map[string]any{"type": "integer", "description": "last line to return (optional)"}})}
)

const projectArtifactsHelp = `

The project also has Artifacts: files the owner uploaded to the project, kept apart from the code. list_files and read_file do not see them; use list_artifacts and read_artifact. When the owner names a file you cannot find with list_files, look in the Artifacts.
A .zip or .tar archive there needs no unpacking and no Run code: read_artifact with its path lists what is inside, "entry" reads one file and "search" finds lines in all of them. Never ask the owner to unzip it or to switch Run code on to read it. When you could not read every file, say which you did read.`

// The notes an answer keeps about what it opened; usedArtifacts reads them.
const (
	noteReadArtifact    = "Read Artifacts/"
	noteListedArtifacts = "Listed Artifacts"
)

func isArtifactNote(s string) bool {
	return strings.HasPrefix(s, noteReadArtifact) || strings.HasPrefix(s, noteListedArtifacts)
}

// artifactsHeldNote is shown under a paid model's answer that wanted to look into the Artifacts.
const artifactsHeldNote = "Files in this project's Artifacts are never sent to paid models, so this answer was written without them. Ask again with a model on your nodes to use them."

// withArtifacts lets pr read the project's Artifacts folder when it holds any file.
func (pr *projectReads) withArtifacts(dir string) {
	if files, _, _ := listUploads(dir); len(files) > 0 {
		pr.arts = dir
	}
}

// artifactsHelp is the system text for the Artifacts tools ("" when they are not offered).
func (pr *projectReads) artifactsHelp() string {
	if pr.arts == "" {
		return ""
	}
	return projectArtifactsHelp
}

// runArtifactTool runs list_artifacts or read_artifact; ok is false for any other tool.
func (pr *projectReads) runArtifactTool(name string, s func(string) string, n func(string) int, resCap int) (string, bool) {
	if pr.arts == "" || (name != "list_artifacts" && name != "read_artifact") {
		return "", false
	}
	if pr.artsHeld {
		pr.held = artifactsHeldNote
		return "error: the project's Artifacts are never sent to paid models such as you, neither their names nor their text. Do not try again. " +
			"Tell the owner in one line that you cannot see them and that a model on their own nodes can, then answer what you can without them.", true
	}
	if name == "list_artifacts" {
		dir := readRel(s("dir"))
		pr.note(strings.TrimSuffix(noteListedArtifacts+"/"+dir, "/"))
		files, _, cut := listUploads(pr.arts)
		var b strings.Builder
		list := func(dir string) {
			for _, f := range files {
				if dir == "" || strings.HasPrefix(f.Path, dir+"/") {
					how := ""
					if isListedArchive(f.Path) {
						how = ", archive: read_artifact opens it"
					}
					fmt.Fprintf(&b, "%s (%s%s)\n", f.Path, humanBytes(f.Bytes), how)
				}
			}
		}
		list(dir)
		if in, ok := strings.CutPrefix(dir+"/", "Artifacts/"); ok && b.Len() == 0 { // the name the place itself goes by
			list(strings.TrimSuffix(in, "/"))
		}
		if cut {
			b.WriteString("…(more files than can be listed)\n")
		}
		if b.Len() == 0 {
			return "no files in the Artifacts" + map[bool]string{true: " folder " + dir, false: ""}[dir != ""], true
		}
		return clipText(b.String(), resCap), true
	}
	rel := readRel(s("path"))
	rel = strings.TrimPrefix(rel, "Artifacts/")
	if rel == "" {
		return "error: path is required", true
	}
	from, to := n("start_line"), n("end_line")
	entry, search := s("entry"), s("search")
	// "site.zip/src/app.js" is taken as the file inside the archive, unless a folder is really named so.
	if entry == "" {
		rel, entry = splitArchivePath(pr.arts, rel)
	}
	pr.note(noteReadArtifact + strings.TrimSuffix(rel+"/"+strings.Trim(entry, "/"), "/"))
	if docKind(rel) == "" || docKind(rel) == "text" || docKind(rel) == "csv" {
		return readFileText(pr.arts, rel, from, to, resCap), true
	}
	p, err := safeJoin(pr.arts, rel)
	if err != nil {
		return "error: " + err.Error(), true
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return "error: no such file " + rel + " (use list_artifacts)", true
	}
	if st.Size() > maxDocBytes {
		return fmt.Sprintf("error: larger than %d MB, too big to read here", maxDocBytes>>20), true
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "error: " + err.Error(), true
	}
	if isListedArchive(rel) {
		return readArchive(rel, b, entry, search, from, to, resCap), true
	}
	text, info, err := extractDocument(rel, b)
	if err != nil {
		return "error: " + err.Error(), true
	}
	if info.Warning != "" {
		text = "(" + info.Warning + ")\n\n" + text
	}
	return textLines(text, from, to, resCap), true
}

// textLines is lines from to to of text (both 1-based, 0 for the start or the end), cut to resCap.
func textLines(text string, from, to, resCap int) string {
	if from > 0 || to > 0 {
		lines := strings.Split(text, "\n")
		from = max(from, 1)
		if to < from || to > len(lines) {
			to = len(lines)
		}
		if from > len(lines) {
			return fmt.Sprintf("error: the text has %d lines", len(lines))
		}
		text = strings.Join(lines[from-1:to], "\n")
	}
	return clipText(text, resCap)
}
