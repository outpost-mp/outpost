package main

// The Stash: named collections of Resources (files and pasted text) that chats
// and tasks can search. Resources live on the controller only (data/stash/<id>/);
// a node never receives one: it is only handed passages of text to embed, in
// memory, and keeps nothing (node_embed.go). Indexing and search: stash_chunk.go,
// stash_search.go, stash_http.go; chat use: stash_chat.go.

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxStashes                                  = 50
	maxStashResources                           = 500
	maxResourceBytes                            = 50 << 20
	maxResourcePassages                         = 6000
	maxStashPassages                            = 200000
	stashEmbedGroup                             = 64 // passages per embedding call while indexing
	stashNameMax                                = 80
	stashDescMax                                = 300
	resQueued, resIndexing, resReady, resFailed = "queued", "indexing", "ready", "failed"
)

// Resource is one file or pasted text in a stash.
type Resource struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Kind     string    `json:"kind"` // pdf | docx | xlsx | pptx | odt | odp | rtf | epub | zip | csv | text
	Bytes    int64     `json:"bytes"`
	Passages int       `json:"passages"`
	Status   string    `json:"status"`
	Done     int       `json:"done,omitempty"` // passages embedded so far while indexing
	Total    int       `json:"total,omitempty"`
	Error    string    `json:"error,omitempty"`
	Warning  string    `json:"warning,omitempty"`
	Added    time.Time `json:"added"`
	File     string    `json:"file"`          // stored name in files/
	Cut      int       `json:"cut,omitempty"` // which way of cutting made its passages (stashCutNow)
}

// stashCutNow goes up when files are cut so differently that indexing them again finds more in them. 2: at headings and
// table rows, with the file's name and the headings beside each passage. Passages of an older cut still work.
const stashCutNow = 2

// Stash is a collection of resources and its search index.
type Stash struct {
	ID          string      `json:"id"`
	Owner       string      `json:"owner,omitempty"` // user id; empty (saved before 1.0.0) is the admin (users.go)
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	ProjectID   string      `json:"project_id,omitempty"` // a project's own stash
	Model       string      `json:"model,omitempty"`      // embedding model the passages were made with
	Dim         int         `json:"dim,omitempty"`
	ChunkChars  int         `json:"chunk_chars,omitempty"`
	Overlap     int         `json:"overlap,omitempty"` // 0 = never set, -1 = none (cut)
	Created     time.Time   `json:"created"`
	Updated     time.Time   `json:"updated"`
	Resources   []*Resource `json:"resources"`

	mu      sync.RWMutex
	dir     string
	idx     *stashIndex
	working bool
	gone    bool
	curRes  string
	cancel  context.CancelFunc
}

type stashStore struct {
	once sync.Once
	mu   sync.Mutex
	m    map[string]*Stash
}

// cut is the passage size and overlap in use (s.mu held, or the stash not shared yet).
func (s *Stash) cut() (size, overlap int) {
	if s.ChunkChars != 0 && s.Overlap == 0 { // "none", chosen in a version that saved it as 0
		return s.ChunkChars, 0
	}
	return firstInt(s.ChunkChars, stashChunkDefault), max(firstInt(s.Overlap, stashOverlapDefault), 0)
}

func (c *Controller) stashDir() string { return filepath.Join(c.dataDir, "stash") }

// stashAll loads the stashes from disk the first time it is called.
func (c *Controller) stashAll() map[string]*Stash {
	c.stash.once.Do(func() {
		c.stash.m = map[string]*Stash{}
		loadItems(c, "Artifacts folder", c.stashDir(), "stash.json", func(s *Stash) string { return s.ID }, func(dir string, s *Stash) {
			s.dir = dir
			s.loadIndex()
			// A restart interrupted indexing: those resources start again with Reindex.
			for _, r := range s.Resources {
				if r.Status == resQueued || r.Status == resIndexing {
					r.Status, r.Error, r.Warning, r.Done = resFailed, "interrupted by a restart; use Re-index to try again", "", 0
				}
			}
			c.stash.m[s.ID] = s
		})
	})
	return c.stash.m
}

func (c *Controller) stashGet(id string) *Stash {
	m := c.stashAll()
	c.stash.mu.Lock()
	defer c.stash.mu.Unlock()
	return m[id]
}

func (c *Controller) stashList() []*Stash {
	m := c.stashAll()
	c.stash.mu.Lock()
	out := make([]*Stash, 0, len(m))
	for _, s := range m {
		out = append(out, s)
	}
	c.stash.mu.Unlock()
	names := make(map[*Stash]string, len(out)) // read once: a rename during the sort could not change the order then
	for _, s := range out {
		name, _ := s.label()
		names[s] = foldText(name)
	}
	sort.Slice(out, func(i, j int) bool { return names[out[i]] < names[out[j]] })
	return out
}

// label is the folder's name and the project it belongs to ("" for an ordinary folder); a rename or a deleted project
// changes them at any time.
func (s *Stash) label() (name, projectID string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.Name, s.ProjectID
}

func cleanStashText(s string, max int) string {
	s = strings.TrimSpace(strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " "))
	if r := []rune(s); len(r) > max {
		s = string(r[:max])
	}
	return s
}

func (c *Controller) stashCreate(owner, name, desc, projectID string) (*Stash, error) {
	name = cleanStashText(name, stashNameMax)
	if name == "" {
		return nil, errors.New("give the folder a name")
	}
	m := c.stashAll()
	type label struct{ name, project string }
	had := map[*Stash]label{} // read before the list is locked: a folder that saves its index keeps its own lock for a while
	for _, s := range c.stashList() {
		n, p := s.label()
		had[s] = label{n, p}
	}
	c.stash.mu.Lock()
	defer c.stash.mu.Unlock()
	own := 0 // ordinary folders: a project's own is one per project, and is not in the list where a person deletes one
	for _, s := range m {
		if !owns(ownerID(owner), s.Owner) {
			continue
		}
		l, ok := had[s]
		if !ok { // made a moment ago
			l.name, l.project = s.label()
		}
		if l.project == "" {
			own++
		}
		if l.project == projectID && strings.EqualFold(l.name, name) {
			return nil, fmt.Errorf("an Artifacts folder called %q already exists", name)
		}
	}
	if projectID == "" && own >= maxStashes {
		return nil, fmt.Errorf("too many Artifacts folders (%d); delete one first", maxStashes)
	}
	now := time.Now()
	s := &Stash{ID: newID("stash"), Owner: owner, Name: name, Description: cleanStashText(desc, stashDescMax), ProjectID: projectID, Created: now, Updated: now, Resources: []*Resource{}}
	s.dir = filepath.Join(c.stashDir(), s.ID)
	if err := os.MkdirAll(filepath.Join(s.dir, "files"), 0o700); err != nil {
		return nil, err
	}
	s.mu.Lock()
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		os.RemoveAll(s.dir)
		return nil, err
	}
	m[s.ID] = s
	return s, nil
}

func (c *Controller) stashDelete(id string) bool {
	m := c.stashAll()
	c.stash.mu.Lock()
	s := m[id]
	delete(m, id)
	c.stash.mu.Unlock()
	if s == nil {
		return false
	}
	s.mu.Lock()
	s.gone = true
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	removeForGood(s.dir)
	return true
}

// stashDetach turns a project's own stash into an ordinary one (kept when the
// project is deleted and the owner chose to keep its artifacts).
func (c *Controller) stashDetach(id, projectName string) {
	s := c.stashGet(id)
	if s == nil {
		return
	}
	s.mu.Lock()
	s.ProjectID = ""
	s.Name = clip("Archived: "+projectName, stashNameMax)
	s.saveLocked()
	s.mu.Unlock()
}

// saveLocked writes stash.json (s.mu held).
func (s *Stash) saveLocked() error {
	if s.gone { // deleted: a write now could bring its folder back
		return nil
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	return writeFileAtomicTwice(filepath.Join(s.dir, "stash.json"), b, 0o600)
}

// saveIndexLocked writes the passages and their vectors (s.mu held, for reading is enough).
func (s *Stash) saveIndexLocked() error {
	if s.gone {
		return nil
	}
	ix := s.idx
	if ix == nil {
		ix = &stashIndex{}
	}
	pb, _ := json.Marshal(ix.ps)
	if err := writeFileAtomic(filepath.Join(s.dir, "passages.json"), pb, 0o600); err != nil {
		return err
	}
	pb = nil // a big index is held twice while it is written: not three times
	vb := make([]byte, 4*len(ix.vecs))
	for i, x := range ix.vecs {
		binary.LittleEndian.PutUint32(vb[4*i:], math.Float32bits(x))
	}
	return writeFileAtomic(filepath.Join(s.dir, "vectors.bin"), vb, 0o600)
}

func (s *Stash) loadIndex() {
	ix := &stashIndex{dim: s.Dim}
	if b, err := os.ReadFile(filepath.Join(s.dir, "passages.json")); err == nil {
		_ = json.Unmarshal(b, &ix.ps)
	}
	names := map[string]string{}
	for _, r := range s.Resources {
		names[r.ID] = r.Name
	}
	for i, p := range ix.ps {
		ix.ps[i].file = names[p.Res]
	}
	if vb, err := os.ReadFile(filepath.Join(s.dir, "vectors.bin")); err == nil && s.Dim > 0 && len(vb) == 4*s.Dim*len(ix.ps) {
		ix.vecs = make([]float32, len(vb)/4)
		for i := range ix.vecs {
			ix.vecs[i] = math.Float32frombits(binary.LittleEndian.Uint32(vb[4*i:]))
		}
	}
	s.idx = ix
}

// vectorsOK says whether every passage has a vector.
func (s *Stash) vectorsOK() bool {
	ix := s.idx
	return ix != nil && (len(ix.ps) == 0 || (ix.dim > 0 && len(ix.vecs) == ix.dim*len(ix.ps)))
}

func (s *Stash) hasPassages() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.passageCount() > 0
}

// passageCount is the number of indexed passages (s.mu held).
func (s *Stash) passageCount() int {
	if s.idx == nil {
		return 0
	}
	return len(s.idx.ps)
}

// stashStatus is empty, indexing, needs_reindex or ready (s.mu held for reading).
func (c *Controller) stashStatusLocked(s *Stash) string {
	busy := false
	for _, r := range s.Resources {
		if r.Status == resQueued || r.Status == resIndexing {
			busy = true
		}
	}
	switch {
	case busy:
		return "indexing"
	case len(s.Resources) == 0:
		return "empty"
	case s.passageCount() > 0 && (!s.vectorsOK() || c.stashModelStale(s)):
		return "needs_reindex"
	}
	return "ready"
}

// stashModelStale: the passages were embedded by another model than the one used now.
func (c *Controller) stashModelStale(s *Stash) bool {
	m, err := c.embedModel("")
	return err == nil && s.Model != "" && s.Model != m.Name
}

// ---- resources ----

// textLike says whether data can be read as plain text (a Markdown, text or code file).
func textLike(name string, data []byte) bool {
	if docKind(name) != "" {
		return false
	}
	_, _, ok := decodeText(data, "")
	return ok
}

func cleanResourceName(name string) string {
	name = path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, name)
	if name == "" || name == "." || name == "/" {
		return "Pasted text.txt"
	}
	if ext := path.Ext(name); utf8.RuneCountInString(name) > 120 && len(ext) <= 20 {
		return tidyFileName(clipRunes(strings.TrimSuffix(name, ext), 120-utf8.RuneCountInString(ext)) + ext)
	}
	return tidyFileName(clipRunes(name, 120))
}

// stashAddResource stores a file and queues it for indexing.
func (c *Controller) stashAddResource(s *Stash, name string, data []byte) (*Resource, error) {
	name = cleanResourceName(name)
	if len(data) == 0 {
		return nil, errors.New("the file is empty")
	}
	if len(data) > maxResourceBytes {
		return nil, fmt.Errorf("%s is larger than %d MB", name, maxResourceBytes>>20)
	}
	kind := docKind(name)
	if kind == "" {
		if !textLike(name, data) {
			return nil, fmt.Errorf("%s is not a PDF, Word, Excel, PowerPoint, OpenDocument, RTF, EPUB, zip or CSV file, and does not look like text", name)
		}
		kind = "text"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone {
		return nil, errors.New("this Artifacts folder was deleted")
	}
	if len(s.Resources) >= maxStashResources {
		return nil, fmt.Errorf("an Artifacts folder holds at most %d files", maxStashResources)
	}
	r := &Resource{ID: newID("res"), Name: name, Kind: kind, Bytes: int64(len(data)), Status: resQueued, Added: time.Now()}
	r.File = r.ID + strings.ToLower(path.Ext(name))
	if len(path.Ext(name)) > 8 {
		r.File = r.ID
	}
	if err := os.MkdirAll(filepath.Join(s.dir, "files"), 0o700); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(filepath.Join(s.dir, "files", r.File), data, 0o600); err != nil {
		return nil, err
	}
	s.Resources = append(s.Resources, r)
	s.Updated = time.Now()
	if err := s.saveLocked(); err != nil { // not added: left in the list it would wait to be indexed for ever
		s.Resources = s.Resources[:len(s.Resources)-1]
		os.Remove(filepath.Join(s.dir, "files", r.File))
		return nil, err
	}
	c.stashKick(s)
	return r, nil
}

// stashKick starts the stash's indexing worker if it is not running (s.mu held).
func (c *Controller) stashKick(s *Stash) {
	if s.working {
		return
	}
	s.working = true
	go c.stashWork(s)
}

// stashSaveShare: the index is written whole, so while many files are being indexed it is written only when that keeps
// the disk busy for about one part in this many. After every file, 500 files wrote 6.5 GB for an index of 23 MB.
const stashSaveShare = 20

// stashSaveNew writes the index with the resources in fresh in it and marks them ready. Until then they stay "indexing",
// also in stash.json, because after a restart their passages would be gone.
func (c *Controller) stashSaveNew(s *Stash, fresh []*Resource) {
	s.mu.RLock() // searches go on meanwhile
	err := s.saveIndexLocked()
	s.mu.RUnlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range fresh {
		if r.Status != resIndexing {
			continue
		}
		if r.Status = resReady; err != nil {
			r.Status, r.Error = resFailed, explainErr(err)
		}
	}
	s.Updated = time.Now()
	_ = s.saveLocked()
}

// Files wait for a node that is away for a moment (it restarts, rests after a failed job, or is paused): stashLook is the
// time between two looks, and after stashPatience without a file getting through they are marked failed.
var (
	stashPatience = 15 * time.Minute
	stashLook     = 5 * time.Second
)

// stashAway says whether err only means that no node can embed right now, so the same file is worth trying again.
func stashAway(err error) bool { return retryIn(err) > 0 || errors.Is(err, errAllNodesAway) }

// embedReady says why nothing can embed right now; nil when a node can.
func (c *Controller) embedReady() error {
	m, err := c.embedModel("")
	if err == nil {
		_, err = c.embedNode(m)
	}
	return err
}

// stashWork indexes queued resources one at a time, then returns.
func (c *Controller) stashWork(s *Stash) {
	var fresh []*Resource // indexed, but not on disk yet
	var saved time.Time   // when the index was last written, and how long that took
	var took time.Duration
	var stuck time.Time // since when no node could embed; the files share this wait
	save := func() {
		start := time.Now()
		c.stashSaveNew(s, fresh)
		saved, fresh = time.Now(), nil
		took = saved.Sub(start)
	}
	saveDue := func() { // also while a long file is being indexed: the files before it are ready
		if len(fresh) > 0 && time.Since(saved) >= stashSaveShare*took {
			save()
		}
	}
	for {
		s.mu.Lock()
		var r *Resource
		for _, x := range s.Resources {
			if x.Status == resQueued {
				r = x
				break
			}
		}
		if r == nil && len(fresh) > 0 && !s.gone {
			s.mu.Unlock()
			save()
			continue // another file may have come meanwhile
		}
		if r == nil || s.gone {
			s.working, s.curRes, s.cancel = false, "", nil
			s.mu.Unlock()
			return
		}
		ctx, cancel := context.WithCancel(asUser(context.Background(), s.Owner))
		s.curRes, s.cancel = r.ID, cancel
		r.Status, r.Done, r.Error = resIndexing, 0, ""
		s.mu.Unlock()
		err := func() (err error) {
			// One file's indexing ends alone after a fault (crash.go): what is read here is somebody's file, and one
			// that Outpost cannot read must not end the controller each time it is indexed again. crashSurvived ends
			// the program after all if the fault left this folder's lock held.
			defer func() {
				if p := recover(); p != nil {
					c.crashSurvived("indexing the Artifacts file "+r.ID, p, &s.mu) // by id: the log outlives a file that is deleted
					err = fmt.Errorf("indexing failed unexpectedly (%s)", crashMsg(p))
				}
			}()
			return c.stashIndexResource(ctx, s, r, saveDue)
		}()
		if err == nil {
			stuck = time.Time{}
		} else if stashAway(err) && ctx.Err() == nil {
			if stuck.IsZero() {
				stuck = time.Now()
			}
			if time.Since(stuck) < stashPatience {
				s.mu.Lock()
				r.Status, r.Done, r.Warning = resQueued, 0, "Waiting: "+explainErr(err)
				s.mu.Unlock()
				saveDue() // the files before it are ready meanwhile
				for again := true; again; {
					select {
					case <-ctx.Done(): // the file was removed, or the folder deleted
					case <-time.After(stashLook):
					}
					// Only the node is looked for: the file itself may take a while to read.
					again = ctx.Err() == nil && time.Since(stuck) < stashPatience && stashAway(c.embedReady())
				}
				cancel()
				continue
			}
		}
		cancel()
		s.mu.Lock()
		if err != nil {
			// Its passages from an earlier index stay (stashIndexResource swaps
			// them only when it has the new ones): dropping them here emptied
			// the search in memory while passages.json still held them.
			r.Status, r.Error = resFailed, explainErr(err)
			if strings.HasPrefix(r.Warning, "Waiting: ") {
				r.Warning = ""
			}
			s.Updated = time.Now()
			_ = s.saveLocked()
		} else {
			fresh = append(fresh, r)
		}
		s.mu.Unlock()
		saveDue()
	}
}

// stashIndexResource reads, cuts and embeds one resource and adds its passages in memory; stashSaveNew writes them.
// It calls between now and then while it embeds, without a lock held.
func (c *Controller) stashIndexResource(ctx context.Context, s *Stash, r *Resource, between func()) error {
	data, err := os.ReadFile(filepath.Join(s.dir, "files", r.File))
	if err != nil {
		return err
	}
	var text string
	warning := "" // set on the resource under the lock below: the page reads it while this runs
	if r.Kind == "text" {
		var enc string
		if text, enc, _ = decodeText(data, ""); enc != "" {
			warning = "This file is in an older encoding and was read as " + enc + ". If letters look wrong, save it as UTF-8 and add it again."
		}
		text = strings.TrimSpace(strings.ToValidUTF8(text, ""))
		if len(text) > maxDocText {
			text = strings.ToValidUTF8(text[:maxDocText], "") // not half a character
			warning = "The file is longer than the text kept (400,000 characters); the rest was left out."
		}
	} else {
		var info DocInfo
		text, info, err = extractDocumentMax(r.Name, data, maxResourceBytes, maxDocText)
		if err != nil {
			return err
		}
		warning = info.Warning
		if info.Cut {
			warning = firstNonEmpty(warning, "The document is longer than the text kept (400,000 characters); the rest was left out.")
		}
	}
	s.mu.RLock()
	size, overlap := s.cut()
	s.mu.RUnlock()
	ps := cutPassages(r.ID, r.Name, text, size, overlap)
	if len(ps) == 0 {
		return errors.New("no text found in it (a scan or an image?)")
	}
	if len(ps) > maxResourcePassages {
		ps = ps[:maxResourcePassages]
		warning = firstNonEmpty(warning, fmt.Sprintf("Only the first %d passages were kept.", maxResourcePassages))
	}
	s.mu.Lock()
	old := 0 // this file's own passages from before, which the new ones take the place of
	if s.idx != nil {
		for _, p := range s.idx.ps {
			if p.Res == r.ID {
				old++
			}
		}
	}
	if s.passageCount()-old+len(ps) > maxStashPassages {
		s.mu.Unlock()
		return fmt.Errorf("the Artifacts folder would pass %d passages", maxStashPassages)
	}
	r.Total, r.Warning = len(ps), warning
	s.mu.Unlock()
	var vecs []float32
	model, dim := "", 0
	for i := 0; i < len(ps); i += stashEmbedGroup {
		grp := ps[i:min(i+stashEmbedGroup, len(ps))]
		texts := make([]string, len(grp))
		for j, p := range grp {
			texts[j] = p.searched()
		}
		res, err := c.Embed(ctx, "", "document", texts)
		if err != nil {
			return err
		}
		if model == "" {
			model, dim = res.Model, len(res.Vectors[0])
		}
		if res.Model != model { // vectors of two models cannot be compared
			return errors.New("the embedding model changed while it was being indexed; use Re-index")
		}
		for _, v := range res.Vectors {
			vecs = append(vecs, v...)
		}
		s.mu.Lock()
		r.Done = i + len(grp)
		s.mu.Unlock()
		between()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone {
		return errors.New("this Artifacts folder was deleted")
	}
	if s.idx == nil {
		s.idx = &stashIndex{}
	}
	if s.passageCount() == 0 || s.Model == "" {
		s.Model, s.Dim, s.idx.dim, s.idx.vecs = model, dim, dim, nil
	} else if s.Model != model {
		return fmt.Errorf("this Artifacts folder was indexed with %s and %s is in use now; use Re-index first", s.Model, model)
	}
	listed := false // the resource may have been removed while it was being embedded
	for _, x := range s.Resources {
		listed = listed || x == r
	}
	if !listed {
		return errors.New("the resource was removed")
	}
	s.dropPassagesLocked(r.ID)
	s.idx.ps = append(s.idx.ps, ps...)
	s.idx.vecs = append(s.idx.vecs, vecs...)
	if s.idx.post != nil {
		s.idx.build() // adds the new ones
	}
	r.Passages, r.Done, r.Cut = len(ps), len(ps), stashCutNow
	return nil
}

// dropPassagesLocked removes a resource's passages and their vectors (s.mu held).
func (s *Stash) dropPassagesLocked(resID string) {
	ix := s.idx
	if ix == nil {
		return
	}
	ix.drop(func(p Passage) bool { return p.Res == resID })
}

// stashRemoveResource deletes a resource, its file and its passages.
func (c *Controller) stashRemoveResource(s *Stash, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, r := range s.Resources {
		if r.ID != id {
			continue
		}
		if s.curRes == id && s.cancel != nil { // being indexed, or waiting for a node
			s.cancel()
		}
		s.Resources = append(s.Resources[:i], s.Resources[i+1:]...)
		os.Remove(filepath.Join(s.dir, "files", r.File))
		s.dropPassagesLocked(id)
		if s.passageCount() == 0 {
			s.Model, s.Dim = "", 0
			if s.idx != nil {
				s.idx.dim = 0
			}
		}
		s.Updated = time.Now()
		_ = s.saveLocked()
		_ = s.saveIndexLocked()
		return true
	}
	return false
}

// stashReindex retries failed resources, cuts the files again that an older version cut, and, when the embedding model changed, embeds every passage again.
func (c *Controller) stashReindex(s *Stash) error {
	cur, err := c.embedModel("")
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.working {
		s.mu.Unlock()
		return errors.New("indexing is already running")
	}
	for _, r := range s.Resources {
		if r.Status == resFailed {
			r.Status, r.Error = resQueued, ""
		}
		if r.Status == resReady && r.Cut < stashCutNow {
			r.Status = resQueued // its passages stay until the new ones are there
		}
	}
	redo := s.passageCount() > 0 && (s.Model != cur.Name || !s.vectorsOK())
	if redo {
		for _, r := range s.Resources {
			if r.Status == resReady {
				r.Status, r.Done, r.Total = resIndexing, 0, r.Passages
			}
		}
	}
	s.working = true
	s.mu.Unlock()
	go func() {
		if redo {
			if err := c.stashReembed(s); err != nil {
				log.Printf("Artifacts folder %s: re-index failed: %v", s.ID, explainErr(err))
				s.mu.Lock()
				for _, r := range s.Resources {
					if r.Status == resIndexing {
						r.Status, r.Error = resFailed, explainErr(err)
					}
				}
				_ = s.saveLocked()
				s.mu.Unlock()
			}
		}
		c.stashWork(s) // takes over s.working
	}()
	return nil
}

// stashReembed makes new vectors for every passage with the model in use now.
func (c *Controller) stashReembed(s *Stash) error {
	s.mu.RLock()
	ps := append([]Passage(nil), s.idx.ps...)
	s.mu.RUnlock()
	ctx, cancel := context.WithCancel(asUser(context.Background(), s.Owner))
	defer cancel()
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
	var vecs []float32
	model, dim := "", 0
	for i := 0; i < len(ps); i += stashEmbedGroup {
		grp := ps[i:min(i+stashEmbedGroup, len(ps))]
		texts := make([]string, len(grp))
		for j, p := range grp {
			texts[j] = p.searched()
		}
		res, err := c.Embed(ctx, "", "document", texts)
		if err != nil {
			return err
		}
		if model == "" {
			model, dim = res.Model, len(res.Vectors[0])
		}
		if res.Model != model { // vectors of two models cannot be compared
			return errors.New("the embedding model changed while it was being indexed; use Re-index")
		}
		for _, v := range res.Vectors {
			vecs = append(vecs, v...)
		}
		s.mu.Lock()
		for _, r := range s.Resources {
			if r.Status == resIndexing {
				r.Done = min(r.Total, r.Done+len(grp)*r.Total/max(len(ps), 1)+1)
			}
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.idx.ps) != len(ps) {
		return errors.New("the Artifacts folder changed while it was being re-indexed; try again")
	}
	oldModel, oldDim, oldVecs := s.Model, s.Dim, s.idx.vecs
	s.Model, s.Dim, s.idx.dim, s.idx.vecs = model, dim, dim, vecs
	if err := s.saveIndexLocked(); err != nil { // the new vectors are not on disk, so the new model's name must not be either
		s.Model, s.Dim, s.idx.dim, s.idx.vecs = oldModel, oldDim, oldDim, oldVecs
		return err
	}
	for _, r := range s.Resources {
		if r.Status == resIndexing {
			r.Status, r.Done = resReady, r.Passages
		}
	}
	s.Updated = time.Now()
	return s.saveLocked()
}
