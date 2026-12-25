package main

// Task attachments. The composer can send files with a new task:
//
//   - a .zip becomes the task's starting files (extracted into the task's repo,
//     which for a project task is the project's repo); a single top-level folder
//     in the archive is stripped, as GitHub's "Download ZIP" adds one;
//   - a PDF, DOCX, XLSX or ODT is read into text (docextract.go) and kept as
//     <task>/attachments/<name>.txt, shown to the planner like a text file;
//   - any other file must be text and is kept under <task>/attachments, to be shown
//     to the planner as context (not to the writing nodes).
//
// Everything together may be at most maxAttachBytes. Images and other binary
// files are refused for now (roadmap row 19).

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxAttachBytes    = 50 << 20
	maxZipEntries     = 20000
	maxZipUnpacked    = 500 << 20
	maxTextAttachment = 1 << 20
)

// Attachment records a file sent with a task. Kind is "zip", "text" or "doc"
// (a PDF, DOCX, XLSX or ODT read into text: docextract.go).
type Attachment struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Bytes   int64  `json:"bytes"`
	Files   int    `json:"files,omitempty"`   // zip: how many files were extracted
	Pages   int    `json:"pages,omitempty"`   // doc: PDF pages or XLSX sheets
	Words   int    `json:"words,omitempty"`   // doc: words read
	Warning string `json:"warning,omitempty"` // doc: e.g. no text layer
}

type createReq struct {
	Prompt      string        `json:"prompt"`
	Planner     string        `json:"planner"`
	AfterPlan   string        `json:"after_plan"` // a paid planner makes only the plan: "auto" or "node:<id>" does the rest
	ClaudeModel string        `json:"claude_model"`
	ORModel     string        `json:"openrouter_model"`
	CapUSD      float64       `json:"cap_usd"`
	Review      *bool         `json:"review"`
	Project     string        `json:"project"`
	Mockup      bool          `json:"mockup"`       // plan design variants to pick from first (visual.go)
	TestFirst   bool          `json:"test_first"`   // the plan starts with a subtask that writes the tests (tasks_testfirst.go)
	FixRounds   int           `json:"fix_rounds"`   // 0 = project or default
	TestMinutes int           `json:"test_minutes"` // 0 = project or default
	Images      []imageUpload `json:"images"`       // screenshots for the planner (tasks_images.go)
	NodeLabel   string        `json:"node_label"`   // only nodes with this label work on it; "" = project default, then any
}

type attachedFile struct {
	Name string
	Data []byte
}

// readCreateRequest reads a new-task request: plain JSON, or multipart/form-data
// with a "payload" field (the JSON) and any number of "files" parts.
func readCreateRequest(w http.ResponseWriter, r *http.Request) (createReq, []attachedFile, error) {
	var req createReq
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxImageBodyBytes)).Decode(&req); err != nil {
			return req, nil, errors.New("write what the task should do first")
		}
		return req, nil, nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAttachBytes+maxImageBodyBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		return req, nil, err
	}
	var files []attachedFile
	var total int64
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return req, nil, fmt.Errorf("attachments are larger than %d MB or could not be read", maxAttachBytes>>20)
		}
		switch part.FormName() {
		case "payload":
			if err := json.NewDecoder(io.LimitReader(part, maxImageBodyBytes)).Decode(&req); err != nil {
				return req, nil, errors.New("write what the task should do first")
			}
		case "files":
			name := filepath.Base(strings.ReplaceAll(part.FileName(), "\\", "/"))
			if name == "." || name == "/" || name == "" {
				continue
			}
			data, err := io.ReadAll(io.LimitReader(part, maxAttachBytes+1-total))
			total += int64(len(data))
			if err != nil || total > maxAttachBytes {
				return req, nil, fmt.Errorf("attachments are larger than %d MB", maxAttachBytes>>20)
			}
			files = append(files, attachedFile{Name: tidyFileName(name), Data: data})
		}
	}
	return req, files, nil
}

// applyAttachments stores a task's attachments; on error nothing is kept by the caller.
func (c *Controller) applyAttachments(t *Task, files []attachedFile) error {
	docs := map[int]chatDoc{}
	var notes []string
	for i, f := range files { // check everything before writing anything
		if k := docKind(f.Name); k != "" && k != "csv" && k != "zip" { // a .zip is the starting files
			text, info, err := extractDocument(f.Name, f.Data)
			if err != nil {
				return err
			}
			docs[i] = chatDoc{info, text, nil}
			continue
		}
		if text, enc, ok := decodeText(f.Data, ""); ok && enc != "" && !strings.HasSuffix(strings.ToLower(f.Name), ".zip") {
			f.Data = []byte(text) // kept as UTF-8, which is what the models are shown and write
			notes = append(notes, f.Name+" was read as "+enc+" and is kept as UTF-8. If letters look wrong, attach it saved as UTF-8.")
			files[i].Data = f.Data
		}
		if !strings.HasSuffix(strings.ToLower(f.Name), ".zip") && !looksLikeText(f.Data) {
			return fmt.Errorf("%s is not a text file. Attach text files, documents (PDF, DOCX, XLSX, PPTX, ODT, ODP, RTF, EPUB) or a .zip; images go with the Image button", f.Name)
		}
		if !strings.HasSuffix(strings.ToLower(f.Name), ".zip") && len(f.Data) > maxTextAttachment {
			return fmt.Errorf("%s is larger than 1 MB; put big files in a .zip", f.Name)
		}
	}
	used := map[string]bool{} // by the name of the stored file: a document's text is kept as name.txt
	for i, f := range files {
		if d, ok := docs[i]; ok {
			name := f.Name
			for n := 2; used[name+".txt"]; n++ {
				name = fmt.Sprintf("%d-%s", n, f.Name)
			}
			used[name+".txt"] = true
			dir := filepath.Join(t.dir, "attachments")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			if err := writeFileAtomic(filepath.Join(dir, name+".txt"), []byte(d.text), 0o600); err != nil {
				return err
			}
			t.Attachments = append(t.Attachments, Attachment{Name: name, Kind: "doc", Bytes: int64(len(f.Data)), Pages: d.info.Pages, Words: d.info.Words, Warning: d.info.Warning})
			continue
		}
		if strings.HasSuffix(strings.ToLower(f.Name), ".zip") {
			n, err := unpackAttachedZip(f.Data, t.repoDir())
			if err == nil && n > 0 { // with nothing to use there may be no folder yet
				err = syncTree(t.repoDir())
			}
			if err != nil {
				return fmt.Errorf("%s: %w", f.Name, err)
			}
			t.Attachments = append(t.Attachments, Attachment{Name: f.Name, Kind: "zip", Bytes: int64(len(f.Data)), Files: n})
			if n > 0 {
				t.Seeded = true
			}
			continue
		}
		name := f.Name
		for i := 2; used[name]; i++ {
			name = fmt.Sprintf("%d-%s", i, f.Name)
		}
		used[name] = true
		dir := filepath.Join(t.dir, "attachments")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := writeFileAtomic(filepath.Join(dir, name), f.Data, 0o600); err != nil {
			return err
		}
		t.Attachments = append(t.Attachments, Attachment{Name: name, Kind: "text", Bytes: int64(len(f.Data))})
	}
	for _, n := range notes { // not with logf: its delayed save could bring back the folder of a task that is refused after this
		t.Events = append(t.Events, TaskEvent{Time: time.Now(), Level: "warn", Text: n})
	}
	return nil
}

func looksLikeText(b []byte) bool {
	return utf8.Valid(b) && !bytes.Contains(b, []byte{0})
}

// inGitDir reports whether a slash path has a .git component. Files there can run code
// (hooks, config), so neither models, archives nor the editor may write them.
// It also catches the spellings that Windows and macOS file systems treat as
// the same folder: other letter case, trailing dots or spaces (".git."), the
// short name "GIT~1", and an NTFS stream suffix (".git::$INDEX_ALLOCATION").
func inGitDir(rel string) bool {
	for _, seg := range strings.Split(strings.ReplaceAll(rel, "\\", "/"), "/") {
		if i := strings.IndexByte(seg, ':'); i >= 0 {
			seg = seg[:i]
		}
		seg = strings.ToLower(strings.TrimRight(seg, ". "))
		if seg == ".git" || (strings.HasPrefix(seg, "git~") && len(seg) > 4 && strings.Trim(seg[4:], "0123456789") == "") {
			return true
		}
	}
	return false
}

// unpackAttachedZip unpacks data into dest and returns the number of files written.
// It skips symlinks, .git folders and macOS junk, and refuses paths that leave dest.
func unpackAttachedZip(data []byte, dest string) (int, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return 0, errors.New("not a valid zip file: make the archive again and attach that")
	}
	readZipNames(zr)
	if len(zr.File) > maxZipEntries {
		return 0, fmt.Errorf("the archive has more than %d entries", maxZipEntries)
	}
	var entries []*zip.File
	seen := map[string]bool{}
	for _, f := range zr.File {
		if tidy := tidyPath(f.Name); !seen[tidy] { // two names that differ only in how an accent is stored stay two files
			f.Name = tidy
		}
		seen[f.Name] = true
		name := strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), "./")
		if f.FileInfo().IsDir() || f.Mode()&os.ModeSymlink != 0 || name == "" ||
			strings.HasPrefix(name, "__MACOSX/") || path.Base(name) == ".DS_Store" || inGitDir(name) {
			continue
		}
		entries = append(entries, f)
	}
	// Strip one shared top-level folder.
	strip := ""
	if len(entries) > 0 {
		top := strings.SplitN(strings.TrimPrefix(strings.ReplaceAll(entries[0].Name, "\\", "/"), "./"), "/", 2)
		if len(top) == 2 {
			strip = top[0] + "/"
			for _, f := range entries {
				if !strings.HasPrefix(strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), "./"), strip) {
					strip = ""
					break
				}
			}
		}
	}
	var unpacked int64
	n := 0
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	for _, f := range entries {
		rel := strings.TrimPrefix(strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), "./"), strip)
		p, err := safeJoin(dest, rel)
		if err != nil {
			return n, fmt.Errorf("unsafe path %q in the archive", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			return n, err
		}
		b, err := io.ReadAll(io.LimitReader(rc, maxZipUnpacked-unpacked+1))
		rc.Close()
		unpacked += int64(len(b))
		if err != nil || unpacked > maxZipUnpacked {
			return n, fmt.Errorf("the archive unpacks to more than %d MB", maxZipUnpacked>>20)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return n, err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// attachmentContext renders a task's text attachments for the planner, using at most budget bytes.
func attachmentContext(t *Task, budget int) string {
	t.mu.Lock()
	list := append([]Attachment(nil), t.Attachments...)
	t.mu.Unlock()
	var b strings.Builder
	for _, a := range list {
		if a.Kind == "zip" {
			continue
		}
		file := a.Name
		if a.Kind == "doc" {
			file += ".txt"
		}
		data, err := os.ReadFile(filepath.Join(t.dir, "attachments", file))
		if err != nil {
			continue
		}
		s := string(data)
		if a.Kind == "doc" {
			info := DocInfo{Name: a.Name, Kind: docKind(a.Name), Pages: a.Pages}
			if b.Len() == 0 {
				b.WriteString("Attached files for context:\n")
			}
			if budget < len(s)+80 { // a later, shorter one may still fit
				fmt.Fprintf(&b, "Attached document %s: left out, too long for this prompt.\n", a.Name)
				continue
			}
			budget -= len(s) + 80
			b.WriteString(docBlock(info, s) + "\n")
			continue
		}
		if budget < len(s)+40 {
			if b.Len() == 0 {
				b.WriteString("Attached files for context:\n")
			}
			fmt.Fprintf(&b, "<<<FILE %s>>>\n(left out: too long for this prompt)\n<<<END>>>\n", a.Name)
			continue
		}
		budget -= len(s) + 40
		if b.Len() == 0 {
			b.WriteString("Attached files for context:\n")
		}
		fmt.Fprintf(&b, "<<<FILE %s>>>\n%s\n<<<END>>>\n", a.Name, s)
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	return b.String()
}
