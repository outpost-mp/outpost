package main

// Bringing things over from other AI apps (Settings → Import from other apps): the data export of Claude, ChatGPT and
// others, or the settings files of a desktop app or coding tool. internal/importer reads the files; this keeps what it
// found until the person has picked what to take, and then saves that.
//
//   - Everything in such a file is outside content. Nothing is saved before the person has seen it and pressed Import,
//     nothing imported runs or connects: a skill arrives switched off, a connector is only shown, with the names of the
//     keys it needs and never their values, and the messages of a chat are marked as outside text.
//   - Only a signed-in browser may use it, not a token: instructions and memory steer every later answer.
//   - The files lie in <data>/imports until the import is done or dropped, for importKeep at most, and never in a
//     backup. A restart drops them.
//   - A chat or project that came over before is known by its key, so the same export can be imported again, also
//     after an import that was cut off.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"outpost/internal/importer"
)

const (
	maxImportUpload = 4 << 30
	maxImportFiles  = 3000
	maxImportText   = 512 << 20 // text of the chats of one import: every chat is held in memory from then on
	maxImportDrafts = 8         // people with a file waiting at the same time: what was found is held in memory
	chatsLeftFree   = 2000      // an import stops this far from maxChatsStore, so that it cannot keep everyone from chatting
)

var importKeep = 2 * time.Hour // how long a file waits for the person; shortened by tests

// appImport is one person's import. What was found does not change after reading; the rest is under importStore.mu.
type appImport struct {
	id    string
	owner string
	dir   string
	files []importer.File
	open  []io.Closer
	found *importer.Found
	chats []importedChat
	timer *time.Timer

	state       string // "" waiting for the person | importing | done
	step        string
	done, total int
	result      importResult
}

// importedChat is a chat in the list the person picks from.
type importedChat struct {
	Key      string    `json:"key"`
	Title    string    `json:"title"`
	Source   string    `json:"source"`
	Updated  time.Time `json:"updated"`
	Messages int       `json:"messages"`
	Have     bool      `json:"have,omitempty"` // came over before
}

type importResult struct {
	Instructions int      `json:"instructions"`
	Memories     int      `json:"memories"`
	Projects     int      `json:"projects"`
	Skills       int      `json:"skills"`
	Chats        int      `json:"chats"`
	Problems     []string `json:"problems"`
}

func (r *importResult) problem(format string, a ...any) {
	if len(r.Problems) < 50 {
		r.Problems = append(r.Problems, fmt.Sprintf(format, a...))
	}
}

type importStore struct {
	mu      sync.Mutex
	byOwner map[string]*appImport
	sending map[string]bool // who is uploading, or waits for the reading
	reading turnLock        // one import is read at a time: a large one takes a core and a lot of memory. Taken under no lock
}

// begin lets a person send files, one lot at a time, and keeps the number of imports that are open small.
func (s *importStore) begin(uid string) (done func(), code int, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.sending[uid]:
		return nil, 409, "files of yours are still being uploaded or read; wait until that is done"
	case len(s.byOwner)+len(s.sending) >= maxImportDrafts:
		return nil, 503, "too many people are importing right now; try again in a while"
	}
	if s.sending == nil {
		s.sending = map[string]bool{}
	}
	s.sending[uid] = true
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.sending, uid)
	}, 0, ""
}

func (c *Controller) importsDir() string { return filepath.Join(c.dataDir, "imports") }

func (c *Controller) importRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/import", c.authSession(c.handleImportGet))
	mux.HandleFunc("POST /api/import", c.authSession(c.handleImportRead))
	mux.HandleFunc("POST /api/import/apply", c.authSession(c.handleImportApply))
	mux.HandleFunc("DELETE /api/import", c.authSession(c.handleImportDrop))
	mux.HandleFunc("DELETE /api/import/chats", c.authSession(c.handleImportChatsDelete))
}

func (s *importStore) get(uid string) *appImport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byOwner[uid]
}

// drop forgets an import and its files, unless it is being saved right now.
func (s *importStore) drop(x *appImport) bool {
	s.mu.Lock()
	if x == nil || s.byOwner[x.owner] != x || x.state == "importing" {
		s.mu.Unlock()
		return false
	}
	delete(s.byOwner, x.owner)
	s.mu.Unlock()
	if x.timer != nil {
		x.timer.Stop()
	}
	x.close()
	return true
}

func (x *appImport) close() {
	for _, f := range x.open {
		f.Close()
	}
	if err := os.RemoveAll(x.dir); err != nil {
		log.Printf("import: %v", explainErr(err))
	}
}

func (c *Controller) handleImportGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, c.importPage(c.me(r), c.imports.get(c.me(r).ID)))
}

// importPage is everything the page needs: the import that is open, and what the person has already.
func (c *Controller) importPage(me *User, x *appImport) map[string]any {
	chats := 0
	for range c.importedChats(me.ID) {
		chats++
	}
	out := map[string]any{"imported_chats": chats}
	if x != nil {
		out["import"] = c.importView(me, x)
	}
	return out
}

func (c *Controller) importView(me *User, x *appImport) map[string]any {
	c.imports.mu.Lock()
	state := x.state
	v := map[string]any{"id": x.id, "state": state, "step": x.step, "done": x.done, "total": x.total, "result": x.result}
	c.imports.mu.Unlock()
	v["sources"], v["servers"] = x.found.Sources, listOr(x.found.Servers)
	if state != "" { // the lists are long and no longer needed
		return v
	}
	v["notes"], v["instructions"], v["memories"], v["chats"] = listOr(x.found.Notes), listOr(x.found.Instructions), listOr(x.found.Facts), listOr(x.chats)
	type project struct {
		Key          string   `json:"key"`
		Name         string   `json:"name"`
		Source       string   `json:"source"`
		Instructions string   `json:"instructions"`
		Docs         []string `json:"docs"`
		Have         bool     `json:"have,omitempty"`
	}
	have := c.importedProjects(me.ID)
	projects := []project{}
	for _, p := range x.found.Projects {
		docs := []string{}
		for _, d := range p.Docs {
			docs = append(docs, d.Name)
		}
		projects = append(projects, project{p.Key, p.Name, p.Source, clip(p.Instructions, 2*maxInstructions), docs, have[p.Key] != nil})
	}
	v["projects"] = projects
	type skill struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Text        string `json:"text"`
		Files       int    `json:"files"`
		Have        bool   `json:"have,omitempty"`
		Error       string `json:"error,omitempty"`
	}
	skills := []skill{}
	for _, s := range x.found.Skills {
		k := skill{Name: clip(s.Path, 80), Files: len(s.Files), Text: s.Files[skillMDName]}
		if _, m, _, err := checkSkillFiles(s.Files); err != nil {
			k.Error = err.Error()
		} else {
			k.Name, k.Description, k.Have = m.Name, m.Description, c.ownSkillByName(me.ID, m.Name) != nil
		}
		skills = append(skills, k)
	}
	v["skills"] = skills
	used := 0
	for _, m := range c.mem().all() {
		if ownerID(m.Owner) == ownerID(me.ID) {
			used++
		}
	}
	chatInstr, taskInstr := c.ownInstructions(me.ID)
	v["room"] = map[string]int{"memories": max(0, maxMemories-used), "chat": max(0, maxChatInstructions-len([]rune(chatInstr))), "task": max(0, maxInstructions-len([]rune(taskInstr))),
		"chat_max": maxChatInstructions, "task_max": maxInstructions}
	v["has_account"] = c.hasAccount(me.ID)
	return v
}

func listOr[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}

func (c *Controller) hasAccount(uid string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.userByIDLocked(ownerID(uid)) != nil
}

// ownInstructions are the person's own, without the cluster's that stand in for empty ones. Without accounts the
// cluster's are the person's (handlePrefs).
func (c *Controller) ownInstructions(uid string) (chat, task string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	u := c.userByIDLocked(ownerID(uid))
	if u == nil {
		return c.settings.ChatInstructions, c.settings.Instructions
	}
	if v := u.Prefs.ChatInstructions; v != nil {
		chat = *v
	}
	if v := u.Prefs.TaskInstructions; v != nil {
		task = *v
	}
	return
}

// importedChats are the person's chats that came from another app, by key.
func (c *Controller) importedChats(uid string) map[string]*Chat {
	out := map[string]*Chat{}
	for _, ch := range c.allChats() {
		if ch.Imported != "" && owns(uid, ch.Owner) { // both are set once, before the chat is in the list
			out[ch.Imported] = ch
		}
	}
	return out
}

func (c *Controller) importedProjects(uid string) map[string]*Project {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]*Project{}
	for _, p := range c.projects {
		if p.Imported != "" && owns(uid, p.Owner) {
			out[p.Imported] = p
		}
	}
	return out
}

// handleImportRead takes the files as multipart parts. The name of each part is the file's path.
func (c *Controller) handleImportRead(w http.ResponseWriter, r *http.Request) {
	me := c.me(r)
	fail := func(code int, msg string) { writeJSON(w, code, map[string]string{"error": msg}) }
	tooBig := fmt.Sprintf("an import holds at most %d GB: leave out the pictures, or add the files in parts", maxImportUpload>>30)
	if r.ContentLength > maxImportUpload {
		fail(413, tooBig)
		return
	}
	if old := c.imports.get(me.ID); old != nil && !c.imports.drop(old) {
		fail(409, "an import is being saved; wait until it is done")
		return
	}
	done, code, msg := c.imports.begin(me.ID)
	if done == nil {
		fail(code, msg)
		return
	}
	defer done()
	x := &appImport{id: newID("imp"), owner: me.ID}
	x.dir = filepath.Join(c.importsDir(), x.id)
	if err := os.MkdirAll(x.dir, 0o700); err != nil {
		fail(500, explainErr(err))
		return
	}
	keep := false
	defer func() {
		if !keep {
			x.close()
		}
	}()
	if r.ContentLength > 0 && uint64(r.ContentLength)+minArtifactFree > diskFree(x.dir) {
		fail(507, "not enough free disk on the controller for this file")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxImportUpload)
	mr, err := r.MultipartReader()
	if err != nil {
		fail(400, "send the files as multipart/form-data")
		return
	}
	for n := 0; ; n++ {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err == nil && n == maxImportFiles {
			fail(400, fmt.Sprintf("at most %d files at once: add a zip instead", maxImportFiles))
			return
		}
		if err == nil {
			err = x.add(part.FormName(), filepath.Join(x.dir, strconv.Itoa(n)), &roomReader{r: part, dir: x.dir})
		}
		var mbe *http.MaxBytesError
		var bad *badImportFile
		switch {
		case err == nil:
		case errors.As(err, &mbe):
			fail(413, tooBig)
			return
		case errors.As(err, &bad):
			fail(400, bad.Error())
			return
		case r.Context().Err() != nil || errors.Is(err, io.ErrUnexpectedEOF):
			fail(400, "the upload was cut off")
			return
		default:
			fail(507, "the file could not be kept: "+explainErr(err))
			return
		}
	}
	if len(x.files) == 0 {
		fail(400, "no files in the upload")
		return
	}
	err = c.readImport(r.Context(), x)
	if err != nil {
		fail(400, "the files could not be read: "+explainErr(err))
		return
	}
	if len(x.found.Sources) == 0 {
		msg := "nothing in there that Outpost knows how to bring over"
		if len(x.found.Notes) > 0 {
			msg += ": " + strings.Join(x.found.Notes, " ")
		}
		fail(400, msg)
		return
	}
	have := c.importedChats(me.ID)
	for i := range x.chats {
		x.chats[i].Have = have[x.chats[i].Key] != nil
	}
	c.imports.mu.Lock()
	switch {
	case c.imports.byOwner[me.ID] != nil: // a second tab was quicker
		c.imports.mu.Unlock()
		fail(409, "another import of yours was started meanwhile; reload the page to see it")
		return
	}
	if c.imports.byOwner == nil {
		c.imports.byOwner = map[string]*appImport{}
	}
	c.imports.byOwner[me.ID] = x
	x.timer = time.AfterFunc(importKeep, func() { c.expireImport(x) })
	c.imports.mu.Unlock()
	keep = true
	writeJSON(w, 200, c.importPage(me, x))
}

// readImport waits for its turn and reads; it ends when the person leaves.
func (c *Controller) readImport(ctx context.Context, x *appImport) error {
	unlock, err := c.imports.reading.lock(ctx, x.owner, "read", false)
	if err != nil {
		return err
	}
	defer unlock()
	return x.read(ctx)
}

// roomReader stops an upload when the disk gets full, also one that did not say how large it is.
type roomReader struct {
	r    io.Reader
	dir  string
	next int64 // look again after so many bytes
}

func (r *roomReader) Read(p []byte) (int, error) {
	if r.next <= 0 {
		if diskFree(r.dir) < minArtifactFree {
			return 0, errors.New("not enough free disk on the controller")
		}
		r.next = 64 << 20
	}
	n, err := r.r.Read(p)
	r.next -= int64(n)
	return n, err
}

func (c *Controller) expireImport(x *appImport) {
	if c.imports.drop(x) {
		return
	}
	c.imports.mu.Lock()
	defer c.imports.mu.Unlock()
	if c.imports.byOwner[x.owner] == x { // it is being saved: look again later
		x.timer.Reset(importKeep)
	}
}

// badImportFile is a fault of the file itself, as against one of the disk.
type badImportFile struct{ error }

// add keeps one uploaded file; a zip stands for the files in it.
func (x *appImport) add(name, at string, in io.Reader) error {
	f, err := os.OpenFile(at, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, in)
	head := make([]byte, 4)
	if err == nil {
		_, _ = f.ReadAt(head, 0) // a shorter file is no zip
	}
	if err == nil && string(head) == "PK\x03\x04" {
		files, zerr := importer.Unzip(f, n)
		if zerr != nil {
			f.Close()
			return &badImportFile{zerr}
		}
		x.open = append(x.open, f)
		x.files = append(x.files, files...)
		if len(x.files) > importer.MaxZipEntries {
			return &badImportFile{fmt.Errorf("an import holds at most %d files: add them in parts", importer.MaxZipEntries)}
		}
		return nil
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		x.files = append(x.files, importer.New(name, n, func() (io.ReadCloser, error) { return os.Open(at) }))
	}
	return err
}

func importOptions() importer.Options { return importer.Options{HTMLText: htmlToText} }

func (x *appImport) read(ctx context.Context) (err error) {
	x.found, err = importer.Scan(ctx, x.files, importOptions(), func(ch *importer.Chat) error {
		x.chats = append(x.chats, importedChat{Key: ch.Key, Title: ch.Title, Source: ch.Source, Updated: ch.Updated, Messages: len(ch.Messages)})
		return nil
	})
	slices.SortStableFunc(x.chats, func(a, b importedChat) int { return b.Updated.Compare(a.Updated) })
	return err
}

func (c *Controller) handleImportDrop(w http.ResponseWriter, r *http.Request) {
	if x := c.imports.get(c.me(r).ID); x != nil && !c.imports.drop(x) {
		writeJSON(w, 409, map[string]string{"error": "the import is being saved; wait until it is done"})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// importPick is what the person chose. Lists hold places in, or keys of, what the page was shown.
type importPick struct {
	ID           string `json:"id"`
	Instructions []struct {
		Text string `json:"text"` // as the person left it
		To   string `json:"to"`   // chat | task
	} `json:"instructions"`
	Replace  bool     `json:"replace"` // the picked instructions take the place of the person's own
	Memories []int    `json:"memories"`
	Projects []string `json:"projects"`
	Skills   []int    `json:"skills"`
	Chats    []string `json:"chats"`
}

func (c *Controller) handleImportApply(w http.ResponseWriter, r *http.Request) {
	me := c.me(r)
	fail := func(code int, msg string) { writeJSON(w, code, map[string]string{"error": msg}) }
	var p importPick
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&p); err != nil {
		fail(400, msgBadRequest)
		return
	}
	x := c.imports.get(me.ID)
	if x == nil || x.id != p.ID {
		fail(409, "this import is gone; add the file again")
		return
	}
	// What does not fit is said before anything is saved.
	chat, task, err := c.mergedInstructions(me.ID, p)
	if err != nil {
		fail(400, err.Error())
		return
	}
	if err := c.canSave("what you import"); err != nil {
		fail(507, err.Error())
		return
	}
	c.imports.mu.Lock()
	if c.imports.byOwner[me.ID] != x || x.state != "" {
		c.imports.mu.Unlock()
		fail(409, "this import was already started")
		return
	}
	x.state, x.total = "importing", len(p.Instructions)+len(p.Memories)+len(p.Projects)+len(p.Skills)+len(p.Chats)
	c.imports.mu.Unlock()
	c.audit(r, "import.apps", strings.Join(x.found.Sources, ", "))
	go c.saveImport(x, p, chat, task)
	writeJSON(w, 202, c.importPage(me, x))
}

// mergedInstructions are the person's instructions as they will be; nil for what stays as it is.
func (c *Controller) mergedInstructions(uid string, p importPick) (chat, task *string, err error) {
	oldChat, oldTask := c.ownInstructions(uid)
	merge := func(to, old string, most int, where string) (*string, error) {
		var parts []string
		for _, i := range p.Instructions {
			if t := strings.TrimSpace(i.Text); i.To == to && t != "" && (p.Replace || !strings.Contains(old, t)) {
				parts = append(parts, t)
			}
		}
		if len(parts) == 0 {
			return nil, nil
		}
		if o := strings.TrimSpace(old); o != "" && !p.Replace {
			parts = append([]string{o}, parts...)
		}
		s := strings.Join(parts, "\n\n")
		if n := len([]rune(s)); n > most {
			return nil, fmt.Errorf("the instructions for %s would be %d characters long, and %d is the most: shorten them or leave some out", where, n, most)
		}
		return &s, nil
	}
	for _, i := range p.Instructions {
		if i.To != "chat" && i.To != "task" {
			return nil, nil, errors.New(msgBadRequest)
		}
		if i.To == "task" && !c.hasAccount(uid) {
			return nil, nil, errors.New("there are no accounts yet, so instructions for tasks are the cluster's: set them under Settings → Tasks")
		}
	}
	if chat, err = merge("chat", oldChat, maxChatInstructions, "chats"); err != nil {
		return nil, nil, err
	}
	task, err = merge("task", oldTask, maxInstructions, "tasks")
	return chat, task, err
}

// saveImport saves what was picked, one thing after the other. It is not undone when the controller stops in between:
// the same file can be imported again, and what is here already is left out then.
func (c *Controller) saveImport(x *appImport, p importPick, chat, task *string) {
	var res importResult
	done := 0
	at := func(step string, n int) {
		c.imports.mu.Lock()
		if step != "" {
			x.step = step
		}
		done += n
		x.done = min(done, x.total)
		c.imports.mu.Unlock()
	}
	from := strings.Join(x.found.Sources, ", ")

	at("instructions", 0)
	if chat != nil || task != nil {
		c.saveInstructions(x.owner, chat, task)
		res.Instructions = len(p.Instructions)
	}
	at("projects", len(p.Instructions))
	made := c.importedProjects(x.owner)
	for _, pr := range x.found.Projects {
		if !slices.Contains(p.Projects, pr.Key) {
			continue
		}
		if made[pr.Key] == nil {
			np, err := c.importProject(x.owner, pr, &res)
			if err != nil {
				res.problem("The project %s was not added: %s", pr.Name, explainErr(err))
			} else {
				made[pr.Key] = np
				res.Projects++
			}
		}
		at("", 1)
	}
	at("memory", 0)
	slices.Sort(p.Memories)
	for _, i := range slices.Compact(p.Memories) {
		if i < 0 || i >= len(x.found.Facts) {
			continue
		}
		f, project := x.found.Facts[i], ""
		if f.Project != "" {
			if made[f.Project] == nil {
				res.problem("Left out, because its project was not imported: %s", f.Text)
				continue
			}
			project = made[f.Project].ID
		}
		if _, _, err := c.addMemory(x.owner, f.Text, project, "imported from "+from); err != nil {
			res.problem("Memory: %s", explainErr(err))
			break
		}
		res.Memories++
		at("", 1)
	}
	at("skills", 0)
	slices.Sort(p.Skills)
	for _, i := range slices.Compact(p.Skills) {
		if i < 0 || i >= len(x.found.Skills) {
			continue
		}
		if err := c.addSkillOff(x.owner, x.found.Skills[i].Files, "imported from "+from); err != nil {
			res.problem("The skill in %s was not added: %s", clip(x.found.Skills[i].Path, 80), explainErr(err))
		} else {
			res.Skills++
		}
		at("", 1)
	}
	at("chats", 0)
	c.importChats(x, p.Chats, &res, func() { at("", 1) })

	c.imports.mu.Lock()
	x.state, x.step, x.done, x.result = "done", "", x.total, res
	c.imports.mu.Unlock()
}

// addSkillOff adds a skill that is switched off from its first moment: the person reads it and switches it on.
func (c *Controller) addSkillOff(uid string, files map[string]string, source string) error {
	id := newID("skill")
	c.setSkillOff(uid, id, true)
	_, _, err := c.saveSkill(uid, "", id, files, source, true)
	if err != nil {
		c.setSkillOff(uid, id, false)
	}
	return err
}

// saveInstructions sets the person's instructions, as handlePrefs does; nil leaves one as it is.
func (c *Controller) saveInstructions(uid string, chat, task *string) {
	if chat != nil {
		old, _, _ := c.prefsFor(uid)
		c.setChatInstrDefault(uid, *chat)
		c.dropCopiedChatInstr(uid, old)
	}
	if task != nil {
		c.mu.Lock()
		if u := c.userByIDLocked(ownerID(uid)); u != nil {
			u.Prefs.TaskInstructions = task
			c.saveUsersLocked()
		}
		c.mu.Unlock()
		c.usersSavedNow()
	}
}

// importProject makes a plain project with the documents in its Artifacts.
func (c *Controller) importProject(owner string, in importer.Project, res *importResult) (*Project, error) {
	p := &Project{Schema: projectSchema, Owner: owner, ID: newID("proj"), Created: time.Now(), slot: make(chan struct{}, 1), Imported: in.Key}
	p.dir = filepath.Join(c.projectsDir(), p.ID)
	instr := clipInstructions(in.Instructions)
	if err := c.applyProjectReq(p, projectReq{Name: in.Name, Instr: &instr}); err != nil {
		return nil, err
	}
	p.InstrOthers = instr != ""
	docs := in.Docs
	if instr != strings.TrimSpace(in.Instructions) {
		docs = append(slices.Clone(docs), importer.Doc{Name: "Full instructions from " + in.Source + ".md", Text: in.Instructions})
		res.problem("The instructions of the project %s were cut to %d characters. The whole text is in its Artifacts.", in.Name, maxInstructions)
	}
	err := os.MkdirAll(p.repoDir(), 0o755)
	for _, d := range docs {
		if err != nil {
			break
		}
		rel := cleanUploadPath("", d.Name)
		if rel == "" {
			res.problem("A document of the project %s was left out: its name cannot be used.", in.Name)
			continue
		}
		var dst string
		if dst, err = safeJoin(p.artifactsDir(), rel); err == nil {
			err = writeUpload(dst, strings.NewReader(d.Text))
		}
	}
	if err == nil {
		err = p.save()
	}
	if err != nil {
		os.RemoveAll(p.dir)
		return nil, err
	}
	c.mu.Lock()
	c.projects[p.ID] = p
	c.mu.Unlock()
	return p, nil
}

var errImportFull, errImportText = errors.New("full"), errors.New("too much text")

// importChats saves the picked chats as archived ones: a history of years would bury the chats of today in the sidebar.
// Search finds them, and a message sent in one brings it back.
func (c *Controller) importChats(x *appImport, keys []string, res *importResult, tick func()) {
	if len(keys) == 0 {
		return
	}
	want := map[string]bool{}
	for _, k := range keys {
		want[k] = true
	}
	have := c.importedChats(x.owner)
	now := time.Now()
	n, size := 0, 0
	err := importer.EachChat(context.Background(), x.files, importOptions(), func(in *importer.Chat) error {
		if !want[in.Key] {
			return nil
		}
		defer tick()
		if have[in.Key] != nil {
			return nil
		}
		if n++; n%50 == 0 {
			if err := c.canSave("the rest of the chats"); err != nil {
				return err
			}
		}
		ch := &Chat{ID: newID("chat"), Owner: x.owner, Title: in.Title, Node: "auto", Created: in.Created, Updated: in.Updated, Archived: true, Imported: in.Key, ImportedAt: time.Now(), dir: c.chatsDir()}
		if ch.Created.IsZero() {
			ch.Created, ch.Updated = now, now
		}
		if in.Messages[0].Role != "user" { // model templates want a question first
			ch.Messages = append(ch.Messages, ChatMsg{ID: newID("m"), Role: "user", Text: "(The question is not in the export.)", Outside: true, At: ch.Created})
		}
		for _, m := range in.Messages {
			size += len(m.Text)
			if m.At.IsZero() {
				m.At = ch.Created
			}
			ch.Messages = append(ch.Messages, ChatMsg{ID: newID("m"), Role: m.Role, Text: m.Text, Outside: true, At: m.At})
		}
		if size > maxImportText {
			return errImportText
		}
		c.chatMu.Lock()
		if len(c.chats) >= maxChatsStore-chatsLeftFree {
			c.chatMu.Unlock()
			return errImportFull
		}
		c.chats[ch.ID] = ch
		c.chatMu.Unlock()
		ch.mu.Lock()
		ch.saveLocked()
		ch.mu.Unlock()
		res.Chats++
		return nil
	})
	switch {
	case errors.Is(err, errImportFull):
		res.problem("The controller holds as many chats as it can, so the rest was left out. Delete some, then import the same file again.")
	case errors.Is(err, errImportText):
		res.problem("One import brings at most %d MB of chats, so the rest was left out. Import the same file again to add more.", maxImportText>>20)
	case err != nil:
		res.problem("Not all chats were added: %s. Import the same file again to add the rest.", explainErr(err))
	}
}

// handleImportChatsDelete takes back the chats that came over and were not used since.
func (c *Controller) handleImportChatsDelete(w http.ResponseWriter, r *http.Request) {
	me := c.me(r)
	if x := c.imports.get(me.ID); x != nil {
		c.imports.mu.Lock()
		busy := x.state == "importing"
		c.imports.mu.Unlock()
		if busy {
			writeJSON(w, 409, map[string]string{"error": "the import is being saved; wait until it is done"})
			return
		}
	}
	gone, kept := 0, 0
	for _, ch := range c.importedChats(me.ID) {
		ch.mu.Lock()
		unused := ch.Archived && !ch.Updated.After(ch.ImportedAt) && ch.Busy == ""
		id := ch.ID
		ch.mu.Unlock()
		if unused && c.removeChat(id) {
			gone++
		} else {
			kept++
		}
	}
	c.audit(r, "import.chats.delete", fmt.Sprintf("%d removed, %d kept", gone, kept))
	writeJSON(w, 200, map[string]int{"removed": gone, "kept": kept})
}
