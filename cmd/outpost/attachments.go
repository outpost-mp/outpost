package main

// Task attachments. The composer can send files with a new task:
//
//   - a .zip becomes the task's starting files (extracted into the task's repo; for
//     a project task they wait in the task's folder until no other task works in the
//     project: placeStart); a single top-level folder in the archive is stripped, as
//     GitHub's "Download ZIP" adds one;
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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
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
	ProjectID   string        `json:"project_id,omitempty"` // the same, as chats and the task list call it
	Mockup      bool          `json:"mockup"`               // plan design variants to pick from first (visual.go)
	TestFirst   bool          `json:"test_first"`           // the plan starts with a subtask that writes the tests (tasks_testfirst.go)
	FixRounds   int           `json:"fix_rounds"`           // 0 = project or default
	TestMinutes int           `json:"test_minutes"`         // 0 = project or default
	Images      []imageUpload `json:"images"`               // screenshots for the planner (tasks_images.go)
	NodeLabel   string        `json:"node_label"`           // only nodes with this label work on it; "" = project default, then any
}

// decode reads the request's JSON. A field that Outpost does not know is refused by name: a task that quietly leaves out
// what its sender set, such as its project, does the wrong work.
func (req *createReq) decode(r io.Reader) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(req); err != nil {
		if _, field, ok := strings.Cut(err.Error(), "unknown field "); ok {
			return fmt.Errorf("there is no field %s in a task request", field)
		}
		if te := (*json.UnmarshalTypeError)(nil); errors.As(err, &te) && te.Field != "" {
			return fmt.Errorf("the field %q cannot be a %s", te.Field, te.Value)
		}
		return errors.New("write what the task should do first")
	}
	if req.Project != "" && req.ProjectID != "" && req.Project != req.ProjectID {
		return errors.New("project and project_id name two projects: send one of them")
	}
	req.Project = firstNonEmpty(req.Project, req.ProjectID)
	return nil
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
		err := req.decode(http.MaxBytesReader(w, r.Body, maxImageBodyBytes))
		return req, nil, err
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
			if err := req.decode(io.LimitReader(part, maxImageBodyBytes)); err != nil {
				return req, nil, err
			}
		case "files":
			name := filepath.Base(strings.ReplaceAll(part.FileName(), "\\", "/"))
			if name == "." || name == "/" || name == `\` || name == "" { // Base("/") is \ on Windows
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
			dest := t.repoDir()
			waits := t.repo != "" || t.GitBranch != ""
			if waits { // the project's, or a copy that is not made yet: nothing in it changes while the task may still be refused
				dest = t.startDir()
			}
			n, err := unpackAttachedZip(f.Data, dest)
			if err == nil && n > 0 { // with nothing to use there may be no folder yet
				err = syncTree(dest)
			}
			if err == nil && waits {
				err = t.startFits()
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
		// Copied to the file as it is unpacked: one entry may be as large as the whole limit.
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			rc.Close()
			return n, err
		}
		out, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			rc.Close()
			return n, err
		}
		got, err := io.Copy(out, io.LimitReader(rc, maxZipUnpacked-unpacked+1))
		rc.Close()
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		unpacked += got
		if unpacked > maxZipUnpacked {
			os.Remove(p)
			return n, fmt.Errorf("the archive unpacks to more than %d MB", maxZipUnpacked>>20)
		}
		if err != nil {
			os.Remove(p)
			return n, err
		}
		if f.Mode()&0o111 != 0 { // a script such as gradlew: the tests run it
			if err := setExec(p); err != nil {
				return n, err
			}
		}
		n++
	}
	return n, nil
}

// isExec says whether a file has an execute bit. Windows keeps none.
func isExec(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode()&0o111 != 0
}

func setExec(p string) error {
	st, err := os.Stat(p)
	if err != nil {
		return err
	}
	return os.Chmod(p, st.Mode().Perm()|0o111)
}

// startDir holds the files of the zips attached to a project task until they are put into the project.
func (t *Task) startDir() string { return filepath.Join(t.dir, "start") }

// startFiles lists what waits in startDir, as slash paths.
func (t *Task) startFiles() (rels []string, err error) {
	err = filepath.WalkDir(t.startDir(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(t.startDir(), p)
		rels = append(rels, filepath.ToSlash(rel))
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return rels, err
}

// startFits says why a waiting file cannot be put into the project: a folder stands there, or a file where its folder goes.
func (t *Task) startFits() error {
	rels, err := t.startFiles()
	if err != nil {
		return err
	}
	for _, rel := range rels {
		p, err := safeJoin(t.repoDir(), rel)
		if err != nil {
			return err
		}
		if st, err := os.Stat(p); err == nil && !st.Mode().IsRegular() {
			return fmt.Errorf("%s is a folder in the project and a file in the archive: rename one of them", rel)
		}
		for d := path.Dir(rel); d != "."; d = path.Dir(d) {
			if st, err := os.Stat(filepath.Join(t.repoDir(), filepath.FromSlash(d))); err == nil && !st.IsDir() {
				return fmt.Errorf("%s is a file in the project and a folder in the archive: rename one of them", d)
			}
		}
	}
	return nil
}

// placeStart puts the files of the attached zips into the project before the task is planned, once no other task works
// there. What they replace is kept as round 0, which no Undo takes back (a request that is edited or run again still
// needs its starting files), and which tells an Undo in another task that this one changed them. False: the task ended.
func (c *Controller) placeStart(ctx context.Context, t *Task) bool {
	if rels, err := t.startFiles(); err == nil && len(rels) == 0 {
		return true
	}
	if p := c.getProject(t.ProjectID); p != nil {
		slot := c.taskSlot(t)
		select {
		case slot <- struct{}{}:
		default:
			t.logf("info", "The attached files wait: another task in project %q is not finished. It is working, or it waits for a person.", p.Name)
			t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "Another task in this project is not finished: it is still working, or it needs you (an answer, or Resume at its spending cap). When it finishes, the attached files are put into the project and planning starts."})
			// The status stays "planning", because that is where a restart has to go on; the mark says that nothing runs.
			t.waitsForProject(1)
			select {
			case slot <- struct{}{}:
				t.logf("info", "The project is free: putting the attached files into it.") // also the sign of life that checkStalled counts from
				t.waitsForProject(-1)
			case <-ctx.Done():
				t.waitsForProject(-1)
				return false
			}
		}
		defer func() { <-slot }()
	}
	if ctx.Err() != nil {
		return false
	}
	files, replaced, err := t.placeFiles(ctx)
	if err != nil {
		var half *halfPlaced
		switch errors.As(err, &half); {
		case t.isDeleted():
			if half != nil {
				log.Printf("task %s was deleted while its attached files were put into the project: %v", t.ID, err)
			}
		case ctx.Err() != nil:
			if half != nil {
				t.logf("warn", "Stopped while the attached files were put into the project: %s.", half.left)
			}
		case half != nil:
			c.failTask(t, fmt.Errorf("the attached files could not be put into the project: %w. Solve that, then press Try again", err))
		default:
			c.failTask(t, fmt.Errorf("the attached files could not be put into the project, and it was left as it was: %w", err))
		}
		return false
	}
	if files > 0 {
		note := "Put " + countOf(files, "attached file") + " into the project."
		if replaced > 0 {
			note = fmt.Sprintf("Put %s into the project; %d of them replaced a file that was different.", countOf(files, "attached file"), replaced)
		}
		t.logf("info", "%s", note)
		t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: note})
	}
	return ctx.Err() == nil
}

// waitsForProject counts the runs of the task that wait in placeStart: a run that was stopped can still be ending when the next one waits.
func (t *Task) waitsForProject(n int) {
	t.mu.Lock()
	t.projectWaits += n
	t.mu.Unlock()
}

// placeStopped says why placeFiles must not go on: the task was deleted or stopped.
func (t *Task) placeStopped(ctx context.Context) error {
	if t.isDeleted() {
		return errTaskDeleted
	}
	return ctx.Err()
}

// startPlaced says whether the project's file rel has the content of the attached one.
func (t *Task) startPlaced(rel string) bool {
	to, err := safeJoin(t.repoDir(), rel)
	if err != nil {
		return false
	}
	b, err := os.ReadFile(filepath.Join(t.startDir(), filepath.FromSlash(rel)))
	if err != nil {
		return false
	}
	now, err := os.ReadFile(to)
	return err == nil && bytes.Equal(now, b)
}

// placeFiles copies startDir into the project's files and removes it. A crash on the way leaves it, and the next try
// goes on; an error, a stop or a delete puts everything back.
func (t *Task) placeFiles(ctx context.Context) (files, replaced int, err error) {
	t.placeMu.Lock() // a delete waits for it (retire)
	defer t.placeMu.Unlock()
	if err := t.placeStopped(ctx); err != nil { // deleted: its folder may be gone
		return 0, 0, err
	}
	rels, err := t.startFiles()
	if err == nil && len(rels) == 0 { // another run of this task did it while this one waited
		return 0, 0, nil
	}
	if err == nil {
		err = t.placeAll(ctx, rels)
	}
	if err != nil {
		return 0, 0, t.unplace(err)
	}
	for _, how := range readManifest(t.roundDir(0)).Files {
		if how == "modified" {
			replaced++
		}
	}
	return len(rels), replaced, nil
}

func (t *Task) placeAll(ctx context.Context, rels []string) error {
	if err := t.startFits(); err != nil {
		return err
	}
	var todo []string
	for _, rel := range rels {
		if err := t.placeStopped(ctx); err != nil {
			return err
		}
		to, err := safeJoin(t.repoDir(), rel)
		if err != nil {
			return err
		}
		if from := filepath.Join(t.startDir(), filepath.FromSlash(rel)); !t.startPlaced(rel) || isExec(from) && !isExec(to) {
			todo = append(todo, rel)
		}
	}
	if err := t.keepStart(ctx, todo); err != nil {
		return err
	}
	for _, rel := range todo {
		if err := t.placeStopped(ctx); err != nil {
			return err
		}
		from := filepath.Join(t.startDir(), filepath.FromSlash(rel))
		b, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		to, err := safeJoin(t.repoDir(), rel)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if st, err := os.Stat(to); err == nil {
			mode = st.Mode().Perm()
		}
		if isExec(from) {
			mode |= 0o111
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		if err := writeFileAtomic(to, b, mode); err != nil { // never half a file, which the next run would take for somebody's work
			return err
		}
	}
	if err := syncTree(t.repoDir()); err != nil {
		return err
	}
	// In one step: with only some of them left, a later run would put those over newer work.
	gone := t.startDir() + ".done"
	if err := os.RemoveAll(gone); err != nil {
		return err
	}
	if err := os.Rename(t.startDir(), gone); err != nil {
		return err
	}
	syncDir(t.dir)
	_ = os.RemoveAll(gone) // what is left goes with the task
	return nil
}

// halfPlaced is the error of placeFiles when it could not put everything back after cause.
type halfPlaced struct {
	cause error
	left  string
}

func (e *halfPlaced) Error() string { return e.cause.Error() + ". " + e.left }
func (e *halfPlaced) Unwrap() error { return e.cause }

// unplace takes back what placeFiles wrote before cause, also in a run before a restart. When a file cannot be put
// back, the error is a halfPlaced, and the next try has all it needs.
func (t *Task) unplace(cause error) error {
	dir := t.roundDir(0)
	m := readManifest(dir)
	failed, others := 0, false
	var first error
	for rel := range m.Files {
		theirs, err := t.unplaceFile(dir, m, rel)
		if err != nil {
			if failed++; first == nil {
				first = err
			}
		}
		others = others || theirs
	}
	if failed > 0 {
		return &halfPlaced{cause, fmt.Sprintf("%s of the project could not be put back (%v); the task keeps the originals", countOf(failed, "file"), first)}
	}
	if !others { // else round 0 may have the only copy of what was there before
		_ = os.Remove(filepath.Join(dir, "manifest.json")) // first: a manifest without its originals would mislead
		_ = os.RemoveAll(dir)
	}
	return cause
}

// unplaceFile puts one file back that has the attached content. One with another content was not written yet, or
// another task changed it since (theirs): it stays.
func (t *Task) unplaceFile(dir string, m roundManifest, rel string) (theirs bool, err error) {
	to, err := safeJoin(t.repoDir(), rel)
	if err != nil {
		return true, nil // a link there now: not ours
	}
	st, err := os.Stat(to)
	if os.IsNotExist(err) {
		return m.Files[rel] != "added", nil
	}
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() {
		return true, nil
	}
	now, err := os.ReadFile(to)
	if err != nil {
		return false, err
	}
	old, oldErr := os.ReadFile(filepath.Join(dir, "orig", filepath.FromSlash(rel)))
	if !t.startPlaced(rel) {
		return m.Files[rel] == "added" || oldErr != nil || !bytes.Equal(now, old), nil
	}
	if m.Files[rel] == "added" {
		if err := os.Remove(to); err != nil {
			return false, err
		}
		pruneEmptyDirs(filepath.Dir(to), t.repoDir())
		return false, nil
	}
	if oldErr != nil {
		return false, oldErr
	}
	mode, ok := m.Modes[rel]
	if !ok {
		mode = st.Mode().Perm()
	}
	return false, writeFileAtomic(to, old, mode)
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
