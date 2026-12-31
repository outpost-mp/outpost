package main

// Model folders on the network (Settings → Models): folders where someone already keeps GGUF models, usually
// an NFS or SMB share that the controller's operating system has mounted. Outpost does not mount anything
// itself (the confined Linux service may not, and the OS keeps the share's password, not Outpost). It only
// reads these folders: a background scan lists the models in them under "Found, not in the library", and
// "Add to library" records a model whose files stay on the share (ModelRec.Source "share"). Nodes get such a
// model as any controller-stored one: the controller streams the files to them, or another node does.
//
// A share can stop answering (a hung NFS mount blocks every call into it), so nothing here touches a share
// while holding c.mu or inside a request: one scan per folder runs in its own goroutine, the loop waits a
// limited time for it, and everything else reads the cached result. Lock order: c.mu, then shareState.mu;
// never take c.mu while holding shareState.mu.

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// ModelShare is a model folder on the network, as kept in settings.json.
type ModelShare struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	AutoAdd   bool   `json:"auto_add,omitempty"`  // add every model found here to the library without asking
	Downloads bool   `json:"downloads,omitempty"` // models stored on the controller are downloaded here instead (one folder at most)

	// Skip holds the files (first file of a model, relative to Path) of models that a person removed from the library
	// while AutoAdd was on: they are not added by themselves again. Lists are replaced, never changed in place.
	Skip []string `json:"skip,omitempty"`
}

const (
	maxModelShares  = 16
	shareScanEvery  = 2 * time.Minute
	shareWatchEvery = 10 * time.Second // how often a folder that was not found is looked for again (a share mounted just now)
	shareScanWait   = 20 * time.Second // how long a scan may take before the folder counts as not responding
	shareScanDepth  = 4                // folder levels below the share's root that are searched
	shareScanMaxEnt = 20000            // entries read per scan; a bigger tree is cut short (and says so)
)

// shareFind is one model found in a share.
type shareFind struct {
	Dir   string      `json:"dir"` // relative to the share's root, with "/" separators; "" is the root
	Name  string      `json:"name"`
	Bytes int64       `json:"bytes"`
	Files []ModelFile `json:"files"`

	mark   string // size and date of each file
	moving bool   // new or changed since the scan before: it may still be on its way into the folder
}

// shareStatus is what the last scan of one folder found.
type shareStatus struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Path      string      `json:"path"`
	State     string      `json:"state"` // checking | ok | missing | slow | error
	Error     string      `json:"error,omitempty"`
	Checked   time.Time   `json:"checked"`
	Free      uint64      `json:"free,omitempty"`
	Total     uint64      `json:"total,omitempty"`
	Models    int         `json:"models"`
	Truncated bool        `json:"truncated,omitempty"`
	Offline   int         `json:"offline_models,omitempty"` // library models from this folder that cannot be read now
	AutoAdd   bool        `json:"auto_add"`
	Downloads bool        `json:"downloads"`
	finds     []shareFind // models in the folder
	sizes     map[string]int64
	unread    []string // folders in it that could not be read
	busy      bool
	started   time.Time         // when the running scan began
	scanned   time.Time         // when the scan that filled finds and sizes began
	marks     map[string]string // shareFind.mark by folder and name, as the last scan that worked saw them; nil before one
}

// shareState is the controller's view of its network folders. The zero value is ready to use.
type shareState struct {
	mu     sync.Mutex
	roots  map[string]ModelShare // by ID, copied from the settings
	status map[string]*shareStatus
	kick   chan struct{}
}

func (s *shareState) init() {
	if s.roots == nil {
		s.roots, s.status, s.kick = map[string]ModelShare{}, map[string]*shareStatus{}, make(chan struct{}, 1)
	}
}

// setShares replaces the folder list (after loading or changing the settings).
func (c *Controller) setShares(list []ModelShare) {
	s := &c.modelShares
	s.mu.Lock()
	s.init()
	s.roots = map[string]ModelShare{}
	for _, sh := range list {
		s.roots[sh.ID] = sh
		st := s.status[sh.ID]
		if st == nil || st.Path != sh.Path {
			s.status[sh.ID] = &shareStatus{ID: sh.ID, Name: sh.Name, Path: sh.Path, State: "checking"}
		} else {
			st.Name = sh.Name
		}
	}
	for id, st := range s.status {
		if _, ok := s.roots[id]; !ok && !st.busy {
			delete(s.status, id)
		}
	}
	s.mu.Unlock()
}

// kickShareScan asks the scan loop to look at every folder now.
func (c *Controller) kickShareScan() {
	s := &c.modelShares
	s.mu.Lock()
	s.init()
	k := s.kick
	s.mu.Unlock()
	select {
	case k <- struct{}{}:
	default:
	}
}

// shareRoot is the folder of a share on this controller, "" when no such share is set.
func (c *Controller) shareRoot(id string) string {
	s := &c.modelShares
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.roots[id].Path
}

// shareName is the name of a share for messages, the ID when it is gone.
func (c *Controller) shareName(id string) string {
	s := &c.modelShares
	s.mu.Lock()
	defer s.mu.Unlock()
	if sh, ok := s.roots[id]; ok {
		return sh.Name
	}
	return "a removed network folder"
}

// modelFileDir is the folder that holds a library model's files: its folder in the controller's store, or
// for a model kept in a network folder (found there, or downloaded there), its place in that folder ("" when
// the folder is no longer set). It reads only fields that never change after a record is made, so it may be
// called with or without c.mu held, except for a record that may still get a download folder (placeDownloadLocked sets Share under c.mu before its download starts).
func (c *Controller) modelFileDir(m *ModelRec) string {
	if m.Share == "" {
		return filepath.Join(c.modelsStoreDir(), m.Name)
	}
	root := c.shareRoot(m.Share)
	if root == "" || !shareRelOK(m.ShareDir) {
		return ""
	}
	return filepath.Join(root, filepath.FromSlash(m.ShareDir))
}

// shareRelOK says whether a stored relative folder stays inside its share.
func shareRelOK(rel string) bool {
	return rel == "" || (filepath.IsLocal(filepath.FromSlash(rel)) && !strings.Contains(rel, "\\"))
}

// cleanShare checks a folder the admin added and returns it as stored. others are the folders already set.
func cleanShare(p, name, dataDir string, others []ModelShare) (ModelShare, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return ModelShare{}, errors.New("enter the folder's path on the controller")
	}
	if len(p) > 1024 || strings.ContainsRune(p, 0) {
		return ModelShare{}, errors.New("that path is too long")
	}
	if !filepath.IsAbs(p) {
		return ModelShare{}, errors.New("use the full path of the folder on the controller, such as /mnt/nas/models or \\\\nas\\models")
	}
	p = filepath.Clean(p)
	if filepath.Dir(p) == p {
		return ModelShare{}, errors.New("choose a folder, not the whole disk")
	}
	if dataDir != "" {
		if inside(p, dataDir) || inside(dataDir, p) {
			return ModelShare{}, errors.New("that folder is or holds Outpost's own data folder")
		}
	}
	for _, o := range others {
		if inside(p, o.Path) || inside(o.Path, p) {
			return ModelShare{}, fmt.Errorf("that folder is or overlaps %s (%s)", o.Name, o.Path)
		}
	}
	if len(others) >= maxModelShares {
		return ModelShare{}, fmt.Errorf("at most %d network folders", maxModelShares)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = filepath.Base(p)
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	if r := []rune(name); len(r) > 40 {
		name = string(r[:40])
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	return ModelShare{ID: hex.EncodeToString(b[:]), Name: name, Path: p}, nil
}

// inside says whether p is dir or a folder below it.
func inside(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

var splitNumRe = regexp.MustCompile(`-(\d{5})-of-(\d{5})\.gguf$`)

// groupGGUF turns the GGUF files of one folder into models: split parts together (only when every part is
// there), and the folder's vision projector (an "mmproj" file; F16 preferred when there are several) added to
// each model, as a Hugging Face repo lays them out.
func groupGGUF(dir string, files []ModelFile) []shareFind {
	var proj []ModelFile
	groups := map[string][]ModelFile{}
	for _, f := range files {
		if isMMProj(f.Path) {
			proj = append(proj, f)
			continue
		}
		n := modelNameFromFile(f.Path)
		if validName(n) {
			groups[n] = append(groups[n], f)
		}
	}
	sort.Slice(proj, func(i, j int) bool {
		f16 := func(p string) bool {
			p = strings.ToLower(p)
			return strings.Contains(p, "f16") && !strings.Contains(p, "bf16")
		}
		fi, fj := f16(proj[i].Path), f16(proj[j].Path)
		if fi != fj {
			return fi
		}
		return proj[i].Path < proj[j].Path
	})
	var out []shareFind
	for n, fs := range groups {
		sort.Slice(fs, func(i, j int) bool { return fs[i].Path < fs[j].Path })
		if m := splitNumRe.FindStringSubmatch(strings.ToLower(fs[0].Path)); m != nil {
			want, _ := strconv.Atoi(m[2])
			if len(fs) != want {
				continue // parts missing (or two different sets with one name)
			}
		} else if len(fs) != 1 {
			continue
		}
		if len(proj) > 0 {
			fs = append(fs, proj[0])
		}
		sf := shareFind{Dir: dir, Name: n, Files: fs}
		for _, f := range fs {
			sf.Bytes += f.Bytes
		}
		out = append(out, sf)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// shareReadDir lists a folder of a share (changed by tests).
var shareReadDir = os.ReadDir

// scanShareTree walks a share and returns its models, the size of every GGUF file by relative path, the folders below
// the root that could not be read (nothing is known about what is in them), and whether the walk was cut short. Hidden folders, symbolic links and anything that is not a .gguf file are
// skipped; a folder with a .part file is still being written and is skipped too.
func scanShareTree(root string) (finds []shareFind, sizes map[string]int64, unread []string, truncated bool, err error) {
	st, err := os.Stat(root)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if !st.IsDir() {
		return nil, nil, nil, false, errors.New("that is not a folder: give the path of a folder")
	}
	sizes = map[string]int64{}
	dates := map[string]int64{}
	seen := 0
	var walk func(rel string, depth int) error
	walk = func(rel string, depth int) error {
		if truncated {
			return nil
		}
		entries, err := shareReadDir(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		var files []ModelFile
		var subs []string
		partial, ours := false, false
		for _, e := range entries {
			if seen++; seen > shareScanMaxEnt {
				truncated = true
				return nil
			}
			name := e.Name()
			if name == shareDownloadMark {
				ours = true // a model Outpost downloaded here: already in the library, not a find
			}
			if strings.HasPrefix(name, ".") || e.Type()&fs.ModeSymlink != 0 || strings.Contains(name, modelTrashMark) {
				continue // the last: what is left of a removed download (dropRemovedShareFolder)
			}
			if e.IsDir() {
				if depth < shareScanDepth {
					subs = append(subs, path.Join(rel, name))
				}
				continue
			}
			if strings.HasSuffix(name, ".part") {
				partial = true
			}
			picture := isPictureName(path.Base(rel)) // never a model to add; files of any kind count, also of a model that is no longer listed
			if !e.Type().IsRegular() || !strings.HasPrefix(path.Base(rel), "img-") && !strings.HasSuffix(strings.ToLower(name), ".gguf") || !validName(name) {
				continue
			}
			if info, err := e.Info(); err != nil { // not known to be gone: a server that goes away gives this too
				partial = true
				unread = append(unread, rel)
			} else if info.Size() > 0 {
				if !picture && strings.HasSuffix(strings.ToLower(name), ".gguf") {
					files = append(files, ModelFile{Path: name, Bytes: info.Size()})
				}
				sizes[path.Join(rel, name)] = info.Size()
				dates[path.Join(rel, name)] = info.ModTime().UnixNano()
			}
		}
		if !partial && !ours {
			for _, f := range groupGGUF(rel, files) {
				for _, mf := range f.Files {
					f.mark += fmt.Sprintf("%s:%d:%d;", mf.Path, mf.Bytes, dates[path.Join(rel, mf.Path)])
				}
				finds = append(finds, f)
			}
		}
		sort.Strings(subs)
		for _, s := range subs {
			if walk(s, depth+1) != nil {
				unread = append(unread, s)
			}
		}
		return nil
	}
	if err := walk("", 0); err != nil {
		return nil, nil, nil, false, err
	}
	return finds, sizes, unread, truncated, nil
}

// errShareAwaitsMount: only the empty mount point is there. Counting it as reachable would offer the
// controller's own disk as the share.
var errShareAwaitsMount = errors.New("the share is set up on the controller but not mounted; check that its server is on, and the address, path and login")

// scanShare reads one folder and stores the result. It may block for as long as the share does.
func (c *Controller) scanShare(sh ModelShare) {
	began := time.Now()
	finds, sizes, unread, truncated, err := scanShareTree(sh.Path) // reading the folder also sets off its automount
	if err == nil && shareAwaitsMount(sh.Path) {
		err = errShareAwaitsMount
	}
	var free, total uint64
	if err == nil {
		free, total = diskFree(sh.Path), diskTotal(sh.Path)
		adoptShareRootMark(sh)
	}
	s := &c.modelShares
	s.mu.Lock()
	st := s.status[sh.ID]
	if st != nil && st.Path == sh.Path {
		st.busy, st.Checked, st.Error, st.Truncated = false, time.Now(), "", truncated
		switch {
		case err == nil:
			marks := map[string]string{}
			for i := range finds {
				f := &finds[i]
				k := path.Join(f.Dir, f.Name)
				marks[k], f.moving = f.mark, st.marks[k] != f.mark
			}
			st.marks = marks
			st.State, st.finds, st.sizes, st.unread, st.Free, st.Total, st.Models, st.scanned = "ok", finds, sizes, unread, free, total, len(finds), began
		case errors.Is(err, errShareAwaitsMount):
			st.State, st.finds, st.sizes, st.Models, st.Error = "missing", nil, nil, 0, err.Error()
		case errors.Is(err, fs.ErrNotExist):
			st.State, st.finds, st.sizes, st.Models, st.Error = "missing", nil, nil, 0, "the folder does not exist; is the share mounted?"
		default:
			st.State, st.finds, st.sizes, st.Models, st.Error = "error", nil, nil, 0, explainErr(err)
		}
	}
	s.mu.Unlock()
	c.applyShareState()
}

// scanAllShares starts a scan of every folder that is not already being scanned and waits up to
// shareScanWait for them. A folder whose scan is still running then counts as not responding.
func (c *Controller) scanAllShares() {
	s := &c.modelShares
	s.mu.Lock()
	s.init()
	var started []ModelShare
	for id, sh := range s.roots {
		st := s.status[id]
		if st == nil || st.busy {
			continue
		}
		st.busy, st.started = true, time.Now()
		started = append(started, sh)
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, sh := range started {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.scanShare(sh)
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(shareScanWait):
	}
	s.mu.Lock()
	for _, st := range s.status {
		if st.busy && st.State != "slow" && time.Since(st.started) >= shareScanWait {
			st.State, st.Error = "slow", "the folder is not responding: check that its server is on and the share is mounted on the controller"
		}
	}
	s.mu.Unlock()
	c.applyShareState()
}

// shareScanLoop scans the network folders now, every shareScanEvery, and when kicked.
func (c *Controller) shareScanLoop() {
	s := &c.modelShares
	s.mu.Lock()
	s.init()
	k := s.kick
	s.mu.Unlock()
	for {
		c.scanAllShares()
		next := time.After(shareScanEvery)
	wait:
		for {
			select {
			case <-k:
				break wait
			case <-next:
				break wait
			case <-time.After(shareWatchEvery):
				if c.missingShareAppeared() {
					break wait
				}
			}
		}
	}
}

// missingShareAppeared reports whether a folder last seen as not found exists now, so a share mounted
// after it was added is read within seconds instead of at the next full scan. Each stat runs in its own
// goroutine and is given up on after a few seconds: an automount point can hang while it mounts.
func (c *Controller) missingShareAppeared() bool {
	s := &c.modelShares
	s.mu.Lock()
	var paths []string
	for id, sh := range s.roots {
		if st := s.status[id]; st != nil && !st.busy && st.State == "missing" {
			paths = append(paths, sh.Path)
		}
	}
	s.mu.Unlock()
	found := make(chan bool, len(paths))
	for _, p := range paths {
		go func() {
			fi, err := os.Stat(p)
			found <- err == nil && fi.IsDir()
		}()
	}
	limit := time.After(5 * time.Second)
	for range paths {
		select {
		case ok := <-found:
			if ok {
				return true
			}
		case <-limit:
			return false
		}
	}
	return false
}

// applyShareState marks the library's network folder models offline or back, from the latest scans, and
// fails a ready model whose file changed or went away while its folder answers. A folder below the root that could not be
// read says nothing about its models.
func (c *Controller) applyShareState() {
	s := &c.modelShares
	type view struct {
		ok      bool
		sizes   map[string]int64
		unread  []string
		cut     bool
		scanned time.Time
	}
	views := map[string]view{}
	s.mu.Lock()
	for id := range s.roots {
		if st := s.status[id]; st != nil {
			views[id] = view{ok: st.State == "ok", sizes: st.sizes, unread: st.unread, cut: st.Truncated, scanned: st.scanned}
		}
	}
	s.mu.Unlock()
	offline := map[string]int{}
	var recheck []*ModelRec
	now := time.Now()
	c.mu.Lock()
	for _, m := range c.models {
		if m.Share == "" {
			continue
		}
		v, set := views[m.Share]
		m.Offline = !set || !v.ok
		if m.Offline {
			offline[m.Share]++
			continue
		}
		if modelCheckBackground && shareCheckDue(m, now) {
			recheck = append(recheck, m) // its file check found the folder away (at start, before the mount): try again
		}
		if m.Status != "ready" || v.cut || underAny(m.ShareDir, v.unread) || m.readyAt.After(v.scanned) {
			continue // readyAt: its files were finished after this scan began reading, so the scan may not have seen them
		}
		for _, f := range m.Files {
			if got, ok := v.sizes[path.Join(m.ShareDir, f.Path)]; !ok || got != f.Bytes {
				m.Status, m.Error = "failed", "the file "+f.Path+" on the network folder changed or is gone; click Check again"
				c.saveModelLocked(m)
				break
			}
		}
	}
	forgot := false
	for i := range c.settings.ModelShares { // a removed model whose file left the folder: one that appears there later is new
		sh := &c.settings.ModelShares[i]
		v := views[sh.ID]
		if len(sh.Skip) == 0 || !v.ok || v.cut || v.sizes == nil {
			continue
		}
		keep := slices.DeleteFunc(slices.Clone(sh.Skip), func(f string) bool {
			_, there := v.sizes[f]
			return !there && !underAny(path.Dir(f), v.unread)
		})
		if len(keep) != len(sh.Skip) {
			sh.Skip, forgot = keep, true
		}
	}
	if forgot {
		c.saveSettingsKeptLocked()
	}
	c.mu.Unlock()
	for _, m := range recheck {
		go c.checkModelFiles(m)
	}
	s.mu.Lock()
	for id, st := range s.status {
		st.Offline = offline[id]
	}
	s.mu.Unlock()
	c.autoAddShares()
}

// underAny says whether dir (relative, with "/"; "" or "." is the root) is one of dirs or below one.
func underAny(dir string, dirs []string) bool {
	dir = path.Clean(dir)
	return slices.ContainsFunc(dirs, func(d string) bool {
		d = path.Clean(d)
		return d == "." || dir == d || strings.HasPrefix(dir, d+"/")
	})
}

// skipShareModelLocked remembers that a person removed m from the library, when its folder adds models by itself: the
// next scan would bring it back, or add another copy of it in the folder under the same name. c.mu must be held.
func (c *Controller) skipShareModelLocked(m *ModelRec) {
	if m.Source != "share" || len(m.Files) == 0 {
		return
	}
	for i := range c.settings.ModelShares {
		if sh := &c.settings.ModelShares[i]; sh.ID == m.Share && sh.AutoAdd {
			skip := appendUnique(slices.Clone(sh.Skip), path.Join(m.ShareDir, m.Files[0].Path))
			for _, f := range c.shareCopies(sh.ID, m.Name) {
				skip = appendUnique(skip, f)
			}
			c.setSkipLocked(sh, skip)
			return
		}
	}
}

// shareCopies are the models of that name in a network folder, as ModelShare.Skip names them.
func (c *Controller) shareCopies(share, name string) (out []string) {
	s := &c.modelShares
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.status[share]; st != nil {
		for _, f := range st.finds {
			if f.Name == name {
				out = append(out, path.Join(f.Dir, f.Files[0].Path))
			}
		}
	}
	return out
}

// unskipShareModelLocked forgets that: a person added the model again. c.mu must be held.
func (c *Controller) unskipShareModelLocked(m *ModelRec) {
	for i := range c.settings.ModelShares {
		sh := &c.settings.ModelShares[i]
		if f := path.Join(m.ShareDir, m.Files[0].Path); sh.ID == m.Share && slices.Contains(sh.Skip, f) {
			c.setSkipLocked(sh, slices.DeleteFunc(slices.Clone(sh.Skip), func(s string) bool { return s == f }))
			return
		}
	}
}

func (c *Controller) setSkipLocked(sh *ModelShare, skip []string) {
	sh.Skip = skip
	c.saveSettingsKeptLocked()
}

// sharePlace is the key of one model file in a network folder, for knownModelPlacesLocked.
func sharePlace(share, dir, file string) string { return share + "\x00" + path.Join(dir, file) }

// shareFindKnown says whether the library already holds a find: a model of its name, or one made of its files.
// A folder's vision projector goes with every model in it, so it does not count.
func shareFindKnown(known map[string]bool, share string, f shareFind) bool {
	if known[f.Name] {
		return true
	}
	for _, mf := range f.Files {
		if !isMMProj(mf.Path) && known[sharePlace(share, f.Dir, mf.Path)] {
			return true
		}
	}
	return false
}

// shareFoundModels lists the models in network folders that are not in the library.
// known holds the library's names and the network folder files its models use (knownModelPlacesLocked).
func (c *Controller) shareFoundModels(known map[string]bool) []foundModel {
	s := &c.modelShares
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []foundModel
	for id, st := range s.status {
		sh, ok := s.roots[id]
		if !ok || st.State != "ok" {
			continue
		}
		for _, f := range st.finds {
			if shareFindKnown(known, id, f) {
				continue
			}
			out = append(out, foundModel{Where: "share", Share: id, ShareName: sh.Name, Dir: f.Dir, Name: f.Name, Bytes: f.Bytes, Files: f.Files, moving: f.moving})
		}
	}
	return out
}

// shareNames maps each network folder's ID to its name, for the Models page (paths stay on the Settings page).
func (c *Controller) shareNames() map[string]string {
	s := &c.modelShares
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for id, sh := range s.roots {
		out[id] = sh.Name
	}
	return out
}

// shareStatuses is the folder list with the latest scan of each, for the Settings page.
func (c *Controller) shareStatuses() []shareStatus {
	s := &c.modelShares
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []shareStatus{}
	for id, sh := range s.roots {
		st := shareStatus{ID: id, Name: sh.Name, Path: sh.Path, State: "checking"}
		if cur := s.status[id]; cur != nil {
			st = *cur
			st.finds, st.sizes = nil, nil
		}
		st.Name, st.AutoAdd, st.Downloads = sh.Name, sh.AutoAdd, sh.Downloads
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// adoptFromShare records a model found in a network folder. Nothing is copied: the files are checked in
// the background and the model turns ready when every checksum is known.
func (c *Controller) adoptFromShare(fm *foundModel) string {
	m := &ModelRec{Name: fm.Name, Label: fm.Name, Ctx: 8192, Storage: "controller", Source: "share", Share: fm.Share, ShareDir: fm.Dir,
		CheckCopies: true, Status: "uploading", Added: time.Now(), BytesTotal: fm.Bytes}
	for _, f := range fm.Files {
		m.HFFiles = append(m.HFFiles, f.Path)
		m.Files = append(m.Files, ModelFile{Path: f.Path, Bytes: f.Bytes})
	}
	c.mu.Lock()
	if c.models[m.Name] != nil {
		c.mu.Unlock()
		return msgModelTaken
	}
	if twin := c.modelTwinLocked(m.Name); twin != "" {
		c.mu.Unlock()
		return twinError(twin)
	}
	m.Hashing = true
	c.models[m.Name] = m
	c.saveModelLocked(m)
	c.unskipShareModelLocked(m)
	c.mu.Unlock()
	c.modelSavedNow(m.Name)
	c.settingsSavedNow() // that it may be added again
	go c.checkShareModel(m)
	return ""
}

// shareHashing lets one model per network folder be checked at a time, so adding a whole folder does not read
// every file over the network at once, and a folder that hangs holds up only its own models.
var shareHashing sync.Map // share ID -> chan struct{} (capacity 1)

func shareTurn(id string) chan struct{} {
	ch, _ := shareHashing.LoadOrStore(id, make(chan struct{}, 1))
	return ch.(chan struct{})
}

// shareDownloadMark is the file Outpost puts in a folder it makes in a network folder for a download. Only a
// folder with it is ever deleted (removeShareDownload), and the scan does not offer its files as finds.
const shareDownloadMark = ".outpost-download"

// shareRootMark is the file Outpost puts in the root of the network folder marked "Download here". A download
// starts only while it is there. Without it, a share that is not mounted at that moment (a mount made by hand,
// with no automount) is just an empty folder on the controller's own disk: the download would fill that disk,
// and the files would be hidden under the share once it mounts.
const shareRootMark = ".outpost-download-folder"

const shareRootMarkText = "Outpost downloads models into this folder (Settings → Models → Model folders on the network).\nA download starts only while this file is here, so it cannot land on the controller's own disk when the share is not mounted. Leave it in place.\n"

// shareWithin runs f, giving up after limit: a share that has stopped answering blocks every call into it.
func shareWithin(limit time.Duration, f func() error) error {
	res := make(chan error, 1)
	go func() { res <- f() }()
	select {
	case err := <-res:
		return err
	case <-time.After(limit):
		return errors.New("the folder is not responding: check that its server is on and the share is mounted on the controller")
	}
}

// shareMarkRoot writes the mark into a folder's root.
func shareMarkRoot(root string) error {
	return os.WriteFile(filepath.Join(root, shareRootMark), []byte(shareRootMarkText), 0o644)
}

// shareRootMarked says whether the folder's root holds the mark.
func shareRootMarked(root string) bool {
	st, err := os.Lstat(filepath.Join(root, shareRootMark))
	return err == nil && st.Mode().IsRegular()
}

// shareHasOurDownloads says whether a folder's root holds a model folder Outpost downloaded there.
func shareHasOurDownloads(root string) bool {
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for i, e := range entries {
		if i >= 2000 {
			break
		}
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			if _, err := os.Lstat(filepath.Join(root, e.Name(), shareDownloadMark)); err == nil {
				return true
			}
		}
	}
	return false
}

// adoptShareRootMark gives the mark to a "Download here" folder from before the mark existed: one that
// already holds a model Outpost downloaded there is the share itself, not an empty mount point. Called by the
// scan, in its own goroutine, after the folder answered.
func adoptShareRootMark(sh ModelShare) {
	if !sh.Downloads || shareRootMarked(sh.Path) || !shareHasOurDownloads(sh.Path) {
		return
	}
	if err := shareMarkRoot(sh.Path); err != nil {
		log.Printf("network folder %s: could not write %s: %v", sh.Name, shareRootMark, explainErr(err))
		return
	}
	log.Printf("network folder %s: marked as the download folder (%s)", sh.Name, shareRootMark)
}

// errShareNotMounted is why a download into a network folder did not start.
func errShareNotMounted(name, root string) error {
	return fmt.Errorf("the network folder %s (%s) does not hold Outpost's mark file %s, so it does not look mounted and nothing was downloaded: a download there now would land on the controller's own disk. Check that the share is mounted on the controller, then click Retry. If it is mounted, untick and tick Download here for it under Settings → Models to write the mark again", name, root, shareRootMark)
}

// knownModelPlacesLocked is the library's model names plus every network folder file its models use
// (sharePlace), so the same files are not offered again under another name. The key is the file, not its
// folder: a folder often holds many models, and adding one must not hide the others. c.mu must be held.
func (c *Controller) knownModelPlacesLocked() map[string]bool {
	known := map[string]bool{}
	for n, m := range c.models {
		known[n] = true
		if m.Share != "" {
			for _, f := range m.Files {
				known[sharePlace(m.Share, m.ShareDir, f.Path)] = true
			}
		}
	}
	return known
}

// shareFileInside resolves symbolic links and says whether p is still inside the share's root.
func shareFileInside(root, p string) bool {
	rr, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	rp, err := filepath.EvalSymlinks(p)
	return err == nil && inside(rp, rr)
}

// checkShareModel reads a network folder model's files again: size, the GGUF mark and the SHA-256 of each.
// Used when it is added and by Check again; the model turns ready when every file is checked.
func (c *Controller) checkShareModel(m *ModelRec) {
	turn := shareTurn(m.Share)
	turn <- struct{}{}
	defer func() { <-turn }()
	c.mu.Lock()
	dir, files := c.modelFileDir(m), append([]ModelFile{}, m.Files...)
	live := c.models[m.Name] == m
	c.mu.Unlock()
	if !live {
		return
	}
	fail := func(msg string) {
		c.mu.Lock()
		m.Hashing, m.Status, m.Error = false, "failed", msg
		if c.models[m.Name] == m {
			c.saveModelLocked(m)
		}
		c.mu.Unlock()
	}
	if dir == "" {
		fail("its network folder is no longer set under Settings → Models")
		return
	}
	var total, done int64
	for i, f := range files {
		p := filepath.Join(dir, f.Path)
		st, err := os.Stat(p)
		if err != nil {
			fail("cannot read " + f.Path + " in the network folder: " + err.Error())
			return
		}
		if !shareFileInside(c.shareRoot(m.Share), p) {
			fail(f.Path + " leads outside the network folder (a symbolic link)")
			return
		}
		if !isGGUFFile(p) {
			fail(f.Path + " is not a GGUF file")
			return
		}
		files[i].Bytes = st.Size()
		total += st.Size()
	}
	c.mu.Lock()
	m.BytesTotal, m.BytesDone, m.Hashing = total, 0, true
	c.mu.Unlock()
	for i, f := range files {
		sum, n, err := fileSHA256(filepath.Join(dir, f.Path))
		if err != nil {
			fail("could not check " + f.Path + ": " + err.Error())
			return
		}
		if n != files[i].Bytes {
			fail(f.Path + " changed while it was being checked; click Check again")
			return
		}
		files[i].SHA256 = sum
		done += n
		c.mu.Lock()
		m.BytesDone = done
		c.mu.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.models[m.Name] != m {
		return
	}
	m.filesChange(files)
	m.Files, m.BytesTotal, m.BytesDone, m.Status, m.Error, m.Hashing, m.readyAt = files, total, total, "ready", "", false, time.Now()
	c.saveModelLocked(m)
	go c.fillModelShape(m)
}

// autoAddShares adds what the folders marked "Add new models automatically" hold and the library does not, but for models
// that a person removed from it (ModelShare.Skip).
func (c *Controller) autoAddShares() {
	c.mu.Lock()
	known := c.knownModelPlacesLocked()
	auto := map[string]bool{}
	for _, sh := range c.settings.ModelShares {
		auto[sh.ID] = sh.AutoAdd
		for _, f := range sh.Skip {
			known[sharePlace(sh.ID, "", f)] = true
		}
	}
	c.mu.Unlock()
	seen := map[string]bool{}
	for _, f := range c.shareFoundModels(known) {
		if f.moving {
			continue // a big model takes minutes to copy into the folder: the next scan sees whether it still changes
		}
		if !auto[f.Share] || seen[f.Name] { // the same name in two places: the first one wins
			continue
		}
		seen[f.Name] = true
		f := f
		var names []string
		for _, ff := range f.Files {
			names = append(names, ff.Path)
		}
		if collide, msg := hasCaseCollision(names); collide {
			log.Printf("skipping share model %s: %s", f.Name, msg)
			continue
		}
		if msg := c.adoptFromShare(&f); msg == "" {
			log.Printf("added %s from network folder %s", f.Name, f.ShareName)
		}
	}
}

// placeDownloadLocked sends a new controller-stored download to the network folder marked for downloads,
// if there is one. c.mu must be held.
func (c *Controller) placeDownloadLocked(m *ModelRec) {
	if m.Storage != "controller" || m.Share != "" {
		return
	}
	for _, sh := range c.settings.ModelShares {
		if sh.Downloads {
			m.Share, m.ShareDir = sh.ID, m.Name
			return
		}
	}
}

// shareDropHook is called when a removed model's folder in a network folder is about to be deleted (tests only).
var shareDropHook func()

// dropRemovedShareFolder deletes the download of a model that left the library. The files go one by one over the
// network, so the folder is moved aside first: a model added again under that name meanwhile gets a folder of its own.
// c.mu is not held for the move, because a share can hang, so the library is looked at once more after it.
func (c *Controller) dropRemovedShareFolder(dir string, m *ModelRec) {
	if _, err := os.Lstat(filepath.Join(dir, shareDownloadMark)); err != nil {
		return // not a folder Outpost made: leave it alone
	}
	aside := dir + modelTrashMark + randHex(4)
	moved := os.Rename(dir, aside) == nil
	if !moved {
		aside = dir // a file in it is still open: its files are deleted where they are
	}
	if shareDropHook != nil {
		shareDropHook()
	}
	c.mu.Lock()
	again := c.models[m.Name] != nil
	c.mu.Unlock()
	if again && (!moved || os.Rename(aside, dir) == nil) {
		return // the new download goes on from these files
	}
	c.dropShareFolder(aside, m)
	if moved && !again {
		if _, err := os.Lstat(aside); err == nil { // it holds somebody's own files: they keep the name they had
			if err := os.Rename(aside, dir); err != nil {
				log.Printf("%s could not be renamed back to %s: %v", aside, dir, explainErr(err))
			}
		}
	}
}

// removeShareDownload deletes the folder Outpost made in a network folder for a model it downloaded there.
// Models found in a network folder are never deleted from it.
// run is the model's download run: the files are removed after it has stopped, and not at all if the name is
// back in the library by then.
func (c *Controller) removeShareDownload(m *ModelRec, run chan struct{}) {
	if m.Share == "" || m.Source == "share" || m.ShareDir != m.Name || !validName(m.Name) {
		return
	}
	root := c.shareRoot(m.Share)
	if root == "" {
		return
	}
	go func() {
		select {
		case <-runDone(run):
		case <-time.After(30 * time.Second):
		}
		time.Sleep(200 * time.Millisecond)
		c.mu.Lock()
		again := c.models[m.Name] != nil
		c.mu.Unlock()
		if !again {
			c.dropRemovedShareFolder(filepath.Join(root, m.Name), m)
		}
	}()
}

// dropShareFolder deletes a download of m from dir, a folder in a network folder, if Outpost made that folder.
func (c *Controller) dropShareFolder(dir string, m *ModelRec) {
	c.mu.Lock()
	files, hf := append([]ModelFile{}, m.Files...), append([]string{}, m.HFFiles...)
	c.mu.Unlock()
	if _, err := os.Lstat(filepath.Join(dir, shareDownloadMark)); err != nil {
		return // not a folder Outpost made: leave it alone
	}
	for _, f := range files {
		os.Remove(filepath.Join(dir, f.Path))
		dropPart(filepath.Join(dir, f.Path+".part"))
	}
	for _, f := range hf {
		os.Remove(filepath.Join(dir, path.Base(f)))
		dropPart(filepath.Join(dir, path.Base(f)+".part"))
	}
	os.Remove(filepath.Join(dir, shareDownloadMark))
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("removing %s from network folder: %v (other files are left there)", m.Name, explainErr(err))
	}
}

// shareWritable checks that the controller can create a file in a folder, without waiting on a hung share
// for more than a few seconds.
func shareWritable(dir string) error {
	res := make(chan error, 1)
	go func() {
		f, err := os.CreateTemp(dir, ".outpost-write-check-*")
		if err == nil {
			name := f.Name()
			f.Close()
			err = os.Remove(name)
		}
		res <- err
	}()
	select {
	case err := <-res:
		return err
	case <-time.After(10 * time.Second):
		return errors.New("the folder is not responding: check that its server is on and the share is mounted on the controller")
	}
}

// shareRoundTrip writes a small file in a folder, reads it back and removes it.
func shareRoundTrip(dir string) error {
	want := make([]byte, 1<<20)
	_, _ = rand.Read(want)
	f, err := os.CreateTemp(dir, ".outpost-write-check-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(want)
	if err == nil {
		err = flushFile(f) // on a share this is when the server has really taken it
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	got, err := os.ReadFile(f.Name())
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return errors.New("the test file came back different from what was written")
	}
	return nil
}

// handleShareTest is Test connection: reads the folder again, then writes and reads back a small file. The
// answer is 200 with read and write true or false, and in error what is wrong and how to fix it.
func (c *Controller) handleShareTest(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	root := c.shareRoot(id)
	if root == "" {
		writeJSON(w, 404, map[string]string{"error": gone("folder")})
		return
	}
	c.scanAllShares() // waits at most shareScanWait
	out := map[string]any{"read": false, "write": false}
	for _, st := range c.shareStatuses() {
		if st.ID != id {
			continue
		}
		if st.State != "ok" {
			msg := st.Error
			if msg == "" {
				msg = "the folder is still being read; try again in a moment"
			}
			out["error"] = msg
			break
		}
		out["read"] = true
		if err := shareWithin(20*time.Second, func() error { return shareRoundTrip(root) }); err != nil {
			out["error"] = err.Error() + ". " + shareWriteHint(root)
		} else {
			out["write"] = true
		}
	}
	out["shares"] = c.shareStatuses()
	writeJSON(w, 200, out)
}

// handleShareUpdate changes a folder's two choices: add new models automatically, and download here.
func (c *Controller) handleShareUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AutoAdd   *bool `json:"auto_add"`
		Downloads *bool `json:"downloads"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	id := r.PathValue("id")
	root := c.shareRoot(id)
	if root == "" {
		writeJSON(w, 404, map[string]string{"error": gone("folder")})
		return
	}
	if req.Downloads != nil && *req.Downloads {
		err := shareWritable(root)
		if err == nil {
			err = shareWithin(10*time.Second, func() error { return shareMarkRoot(root) }) // downloads start only while it is there
		}
		if err != nil {
			writeJSON(w, 409, map[string]string{"error": "the controller cannot write to " + root + ": " + err.Error() + ". " + shareWriteHint(root)})
			return
		}
	}
	var list []ModelShare
	if err := c.saveSettings(func(s *Settings) error {
		for i := range s.ModelShares {
			sh := &s.ModelShares[i]
			if req.Downloads != nil && *req.Downloads && sh.ID != id {
				sh.Downloads = false // one download folder at most
			}
			if sh.ID != id {
				continue
			}
			if req.AutoAdd != nil {
				if *req.AutoAdd && !sh.AutoAdd {
					sh.Skip = nil // switched on anew: every model in the folder is wanted
				}
				sh.AutoAdd = *req.AutoAdd
			}
			if req.Downloads != nil {
				sh.Downloads = *req.Downloads
			}
		}
		return nil
	}, func() { list = append([]ModelShare{}, c.settings.ModelShares...) }); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.setShares(list)
	if req.AutoAdd != nil && *req.AutoAdd {
		c.kickShareScan()
	}
	writeJSON(w, 200, map[string]any{"shares": c.shareStatuses()})
}

// shareWriteHint says how to let the controller write to a folder.
func shareWriteHint(dir string) string {
	switch runtime.GOOS {
	case "linux":
		if d := filepath.Clean(dir); strings.HasPrefix(d, "/mnt/") || strings.HasPrefix(d, "/media/") {
			return "The folder is under /" + strings.SplitN(d, "/", 3)[1] + ", which the controller's service may write to, so the share itself refuses the controller's user (root). On NFS the server maps root to nobody (root_squash): let root write in the share's settings (on TrueNAS: edit the NFS share, Advanced, Maproot User root and Maproot Group wheel), or map every user to one that owns the folder. On SMB the share's user needs write access (the mount uses uid=0)."
		}
		return "The controller's service may write only to its data folder, /mnt, /media and folders it was installed with: mount the share under /mnt or /media, or run sudo outpost install controller --allow-write " + dir + " once. The share must also let the controller's user (root) write, e.g. no root_squash on NFS, or uid=0 in the SMB mount options."
	case "windows":
		return "The Outpost service runs as Local System, which reaches a share through the controller computer's own account (DOMAIN\\COMPUTER$): give that account write access on the share, or run the service as a user who has it."
	default:
		return "The controller runs as root: check that the share is mounted read-write and lets root write."
	}
}

// handleShares lists the network folders (GET), adds one (POST) or removes one (DELETE ?id=).
func (c *Controller) handleShares(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		var req struct {
			Path string `json:"path"`
			Name string `json:"name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
			writeJSON(w, 400, map[string]string{"error": msgBadRequest})
			return
		}
		var sh ModelShare
		var list []ModelShare
		code := 500
		if err := c.saveSettings(func(s *Settings) (err error) {
			if sh, err = cleanShare(req.Path, req.Name, c.dataDir, s.ModelShares); err != nil {
				code = 400
				return err
			}
			if i := slices.IndexFunc(s.ModelSharesGone, func(g ModelShare) bool { return g.Path == sh.Path }); i >= 0 {
				sh.ID = s.ModelSharesGone[i].ID // its models in the library name the folder by its ID
				s.ModelSharesGone = slices.Delete(s.ModelSharesGone, i, i+1)
			}
			s.ModelShares = append(s.ModelShares, sh)
			return nil
		}, func() { list = append([]ModelShare{}, c.settings.ModelShares...) }); err != nil {
			writeJSON(w, code, map[string]string{"error": err.Error()})
			return
		}
		log.Printf("network model folder added: %s (%s)", sh.Name, sh.Path)
		c.setShares(list)
		c.kickShareScan()
	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		var keep []ModelShare
		var removed ModelShare
		uses := func(share string) bool { // c.mu is held
			for _, m := range c.models {
				if m.Share == share {
					return true
				}
			}
			return false
		}
		code := 500
		if err := c.saveSettings(func(s *Settings) error {
			keep = nil
			var kept []ModelShare // only those that a model still needs
			for _, g := range s.ModelSharesGone {
				if uses(g.ID) {
					kept = append(kept, g)
				}
			}
			found := false
			for _, sh := range s.ModelShares {
				if sh.ID == id {
					found = true
					if removed = (ModelShare{ID: sh.ID, Name: sh.Name, Path: sh.Path}); uses(id) {
						kept = append(kept, removed)
					}
					continue
				}
				keep = append(keep, sh)
			}
			if !found {
				code = 404
				return errors.New(gone("folder"))
			}
			s.ModelShares, s.ModelSharesGone = keep, kept
			return nil
		}, func() {
			gone := c.settings.ModelSharesGone
			if uses(id) && !slices.ContainsFunc(gone, func(g ModelShare) bool { return g.ID == id }) { // a scan added a model from it just now
				c.settings.ModelSharesGone = append(gone, removed)
				c.saveSettingsKeptLocked()
			}
		}); err != nil {
			writeJSON(w, code, map[string]string{"error": err.Error()})
			return
		}
		c.settingsSavedNow()
		c.setShares(keep)
		c.applyShareState()
	}
	writeJSON(w, 200, map[string]any{"shares": c.shareStatuses(), "os": runtime.GOOS, "mount_base": shareMountBase(), "exe": installedBinary, "exe_update": c.adminExeUpdate()})
}

// handleSharesRescan scans every network folder now and returns the result (it waits at most shareScanWait).
func (c *Controller) handleSharesRescan(w http.ResponseWriter, r *http.Request) {
	c.scanAllShares()
	writeJSON(w, 200, map[string]any{"shares": c.shareStatuses()})
}
