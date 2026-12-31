package main

// Upload a model through the web UI. The browser sends each file in chunks (PUT .../upload/{index}?offset=N),
// so a multi-GB file survives a dropped connection or a page reload: the server keeps <file>.part and the
// next request says where it stopped. A split model is uploaded as all its parts at once. The result is a
// normal controller-stored model (Source "upload"): nodes copy it from the controller like any other.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	uploadChunk    = 32 << 20 // what the page sends per request
	maxUploadChunk = 64 << 20 // what the server accepts per request
	maxUploadFiles = 64
	uploadSpare    = 1 << 30 // disk kept free beyond the upload itself
)

var (
	uploadNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.gguf$`)
	splitFileRe  = regexp.MustCompile(`^(.*)-(\d{5})-of-(\d{5})\.gguf$`)
)

type uploadFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// checkUploadFiles validates the list the page sends and returns the files in the order they are stored
// (main files sorted, then the vision projector).
func checkUploadFiles(files []uploadFile) ([]uploadFile, string) {
	if len(files) == 0 || len(files) > maxUploadFiles {
		return nil, "choose between 1 and 64 .gguf files"
	}
	var main, proj []uploadFile
	seen := map[string]bool{}
	for _, f := range files {
		if !uploadNameRe.MatchString(f.Name) || len(f.Name) > 120 {
			return nil, fmt.Sprintf("%q is not a usable file name: letters, digits, dots, dashes and underscores, ending in .gguf", f.Name)
		}
		if f.Size <= 4 {
			return nil, f.Name + " is empty"
		}
		if seen[f.Name] {
			return nil, f.Name + " was chosen twice"
		}
		seen[f.Name] = true
		if isMMProj(f.Name) {
			proj = append(proj, f)
		} else {
			main = append(main, f)
		}
	}
	if len(main) == 0 {
		return nil, "a vision projector alone is not a model: add the model file too"
	}
	if len(proj) > 1 {
		return nil, "at most one vision projector (mmproj) file"
	}
	sort.Slice(main, func(i, j int) bool { return main[i].Name < main[j].Name })
	if len(main) > 1 || splitFileRe.MatchString(main[0].Name) {
		prefix, total := "", 0
		have := map[int]bool{}
		for _, f := range main {
			m := splitFileRe.FindStringSubmatch(f.Name)
			if m == nil {
				return nil, "a split model's files are all named …-00001-of-0000N.gguf; " + f.Name + " is not"
			}
			n, _ := strconv.Atoi(m[3])
			i, _ := strconv.Atoi(m[2])
			if prefix == "" {
				prefix, total = m[1], n
			}
			if m[1] != prefix || n != total {
				return nil, "these files are not parts of the same split model"
			}
			have[i] = true
		}
		if total != len(main) {
			return nil, fmt.Sprintf("a split model needs all %d parts; %d chosen", total, len(main))
		}
		for i := 1; i <= total; i++ {
			if !have[i] {
				return nil, fmt.Sprintf("part %d of %d is missing", i, total)
			}
		}
	}
	return append(main, proj...), ""
}

// uploadHave is how many bytes of each file are on disk (a finished file counts in full).
// It may be called with or without c.mu held (Name, Source, Share and ShareDir never change after a record is made).
func (c *Controller) uploadHave(m *ModelRec) []int64 {
	dir := c.modelFileDir(m)
	out := make([]int64, len(m.Files))
	if dir == "" {
		return out
	}
	for i, f := range m.Files {
		if st, err := os.Stat(filepath.Join(dir, f.Path)); err == nil {
			out[i] = st.Size()
		} else if st, err := os.Stat(filepath.Join(dir, f.Path+".part")); err == nil {
			out[i] = st.Size()
		}
	}
	return out
}

// handleUploadStart creates the library record for an upload, or continues an unfinished one with the
// same files, and says how much of each file the controller already has.
func (c *Controller) handleUploadStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string       `json:"name"`
		Kind  string       `json:"kind"`
		Files []uploadFile `json:"files"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if !validKind(req.Kind) {
		writeJSON(w, 400, map[string]string{"error": msgBadKind})
		return
	}
	files, msg := checkUploadFiles(req.Files)
	if msg != "" {
		writeJSON(w, 400, map[string]string{"error": msg})
		return
	}
	modelFiles := make([]ModelFile, len(files))
	for i, f := range files {
		modelFiles[i] = ModelFile{Path: f.Name}
	}
	if hasCaseCollision(modelFiles) {
		writeJSON(w, 400, map[string]string{"error": "Model rejected: file names differ only in capitalization (e.g. Model.gguf and model.gguf). This causes silent overwrites on case-insensitive filesystems like macOS."})
		return
	}
	name := req.Name
	if name == "" {
		name = modelNameFromFile(files[0].Name)
	}
	if !validName(name) {
		writeJSON(w, 400, map[string]string{"error": "that model name cannot be used: use letters, digits, dots, dashes and underscores"})
		return
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	defer c.modelSavedNow(name) // before the answer leaves, once c.mu is free (asyncwrite.go)
	c.mu.Lock()
	defer c.mu.Unlock()
	if twin := c.modelTwinLocked(name); twin != "" {
		writeJSON(w, 409, map[string]string{"error": twinError(twin)})
		return
	}
	m := c.models[name]
	if m != nil {
		same := m.Source == "upload" && m.Status == "uploading" && len(m.Files) == len(files)
		for i := 0; same && i < len(files); i++ {
			same = m.Files[i].Path == files[i].Name && m.Files[i].Bytes == files[i].Size
		}
		if !same {
			writeJSON(w, 409, map[string]string{"error": "a model with that name is already in the library; give this upload another name"})
			return
		}
	} else {
		m = &ModelRec{Name: name, Label: name + " (uploaded)", Ctx: 8192, Storage: "controller", Source: "upload", Status: "uploading", Kind: req.Kind,
			Added: time.Now(), BytesTotal: total, CheckCopies: true}
		for _, f := range files {
			m.HFFiles = append(m.HFFiles, f.Name)
			m.Files = append(m.Files, ModelFile{Path: f.Name, Bytes: f.Size})
		}
		_ = os.MkdirAll(filepath.Join(c.modelsStoreDir(), name), 0o755)
	}
	have := c.uploadHave(m)
	var got int64
	for _, h := range have {
		got += h
	}
	if free := diskLeft(c.modelsStoreDir()); free > 0 && uint64(total-got)+uploadSpare > free {
		if c.models[name] == nil {
			removeUploadDir(filepath.Join(c.modelsStoreDir(), name))
		}
		writeJSON(w, 409, map[string]string{"error": fmt.Sprintf("not enough disk space on the controller: need %s, have %s", humanBytes(total-got+uploadSpare), humanBytes(int64(diskFree(c.modelsStoreDir()))))})
		return
	}
	m.BytesDone = got
	c.models[name] = m
	c.saveModelLocked(m)
	names := make([]string, len(m.Files))
	for i, f := range m.Files {
		names[i] = f.Path
	}
	writeJSON(w, 200, map[string]any{"name": name, "files": names, "have": have, "chunk": uploadChunk})
}

// handleUploadChunk appends one chunk to a file of an upload.
func (c *Controller) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	idx, err := strconv.Atoi(r.PathValue("index"))
	offset, err2 := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || err2 != nil || offset < 0 {
		writeJSON(w, 400, map[string]string{"error": "the upload is out of step with the controller: start it again, and it continues where it stopped"})
		return
	}
	c.mu.Lock()
	m := c.models[name]
	switch {
	case m == nil || m.Source != "upload":
		c.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("upload")})
		return
	case m.Status != "uploading" || idx < 0 || idx >= len(m.Files):
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this upload has ended or was replaced: start it again"})
		return
	case m.uploading:
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "another part of this upload is still being written: is it open in a second tab? Try again in a minute"})
		return
	}
	m.uploading = true
	m.lastChunk = time.Now() // an upload counts as running for a while after each chunk (restart_hold.go)
	f := m.Files[idx]
	// The SHA-256 is computed while the chunks arrive, so the last chunk of a huge file does not have to
	// read it all again inside one request. A hasher that is not at this offset (after a restart or an
	// error) is dropped; the checksum is then computed in the background once the file is whole.
	if m.hashers == nil {
		m.hashers = map[int]*upHasher{}
	}
	hs := m.hashers[idx]
	if offset == 0 {
		hs = &upHasher{h: sha256.New()}
		m.hashers[idx] = hs
	} else if hs != nil && hs.n != offset {
		hs = nil
		delete(m.hashers, idx)
	}
	c.mu.Unlock()
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("handleUploadChunk", p)()
		}

		c.mu.Lock()
		m.uploading = false
		c.mu.Unlock()
	}()
	dir := filepath.Join(c.modelsStoreDir(), name)
	dst := filepath.Join(dir, f.Path)
	part := dst + ".part"
	if st, err := os.Stat(dst); err == nil && st.Size() == f.Bytes {
		writeJSON(w, 200, map[string]any{"have": f.Bytes, "done": true, "ready": c.finishUploadProgress(m, name)}) // finished earlier
		return
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND
	if offset == 0 {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	} else if st, err := os.Stat(part); err != nil || st.Size() != offset {
		have := int64(0)
		if err == nil {
			have = st.Size()
		}
		writeJSON(w, 409, map[string]any{"error": "the controller has " + humanBytes(have) + " of this file, not " + humanBytes(offset), "have": have})
		return
	}
	if err := roomFor(dir, max(r.ContentLength, 1)); err != nil { // the start checked the whole size; other things may have used the room since
		writeJSON(w, 507, map[string]any{"error": "the upload stopped: " + err.Error() + ". Free some space on the controller, then choose the same file again to continue", "have": offset})
		return
	}
	if offset == 0 {
		markPart(part, 0)
	}
	out, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	var dstW io.Writer = out
	if hs != nil {
		dstW = io.MultiWriter(out, hs.h)
	}
	n, cerr := io.Copy(dstW, io.LimitReader(http.MaxBytesReader(w, untilQuiet(w, r.Body), maxUploadChunk), f.Bytes-offset+1))
	// The page goes on after what is answered here, also when the connection dropped, so it must still be there after a power cut.
	if serr := flushFile(out); serr == nil && offset+n <= f.Bytes {
		markPart(part, offset+n)
	} else if cerr == nil {
		cerr = serr
	}
	if e := out.Close(); cerr == nil {
		cerr = e
	}
	if hs != nil {
		c.mu.Lock()
		if cerr != nil || offset+n > f.Bytes {
			delete(m.hashers, idx)
		} else {
			hs.n = offset + n
		}
		c.mu.Unlock()
	}
	if offset+n > f.Bytes {
		_ = os.Truncate(part, offset)
		writeJSON(w, 400, map[string]string{"error": "more data than the size announced for " + f.Path})
		return
	}
	if cerr != nil { // the connection dropped: what arrived stays, the page asks where to continue
		writeJSON(w, 400, map[string]any{"error": "upload interrupted: " + cerr.Error(), "have": offset + n})
		return
	}
	have, done := offset+n, false
	if have == f.Bytes {
		if !isGGUFFile(part) {
			dropPart(part)
			gone := false
			c.mu.Lock()
			if len(m.Files) == 1 && c.models[name] == m { // nothing to go on with: do not leave "choose the same file again" in the library
				delete(c.models, name)
				gone = true
				c.files.drop(c.modelRecordPath(name))
			}
			c.mu.Unlock()
			if gone {
				c.modelSavedNow(name) // a record being written now would stay
				c.mu.Lock()
				if c.models[name] == nil {
					removeUploadDir(dir)
				}
				c.mu.Unlock()
			}
			writeJSON(w, 400, map[string]string{"error": f.Path + " is not a GGUF model file (it does not start with GGUF)"})
			return
		}
		sum := ""
		c.mu.Lock()
		if hs != nil && hs.n == f.Bytes {
			sum = hex.EncodeToString(hs.h.Sum(nil))
		}
		delete(m.hashers, idx)
		c.mu.Unlock()
		if err := renameSynced(part, dst); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		dropPart(part) // its note
		done = true
		c.mu.Lock()
		m.Files[idx].SHA256 = sum
		if c.models[name] == m {
			c.saveModelLocked(m) // so a restart keeps the checksum of a finished file
		}
		c.mu.Unlock()
	}
	ready := c.finishUploadProgress(m, name)
	c.modelSavedNow(name)
	writeJSON(w, 200, map[string]any{"have": have, "done": done, "ready": ready})
}

// removeUploadDir removes the folder of an upload that came to nothing. The folder may be older than the upload and hold
// files somebody copied there by hand (model_found.go): then it stays, with them.
func removeUploadDir(dir string) {
	forgetUnsaved(dir) // or a record that a full disk held back brings the upload back
	os.Remove(filepath.Join(dir, "model.json.bak"))
	os.Remove(filepath.Join(dir, "model.json"))
	os.Remove(dir) // fails, as it should, when anything is left in it
}

// upHasher is the running SHA-256 of one upload file; n is how many bytes it has seen.
type upHasher struct {
	h hash.Hash
	n int64
}

// hashUploads computes the checksum of every whole file that has none (the chunk hasher was lost to a
// restart or an error), one file at a time in the background, then lets the upload finish.
func (c *Controller) hashUploads(m *ModelRec, name string) {
	for {
		// The files are looked at without c.mu held: a network folder (model_share.go) can block.
		c.mu.Lock()
		dir, files, live := c.modelFileDir(m), append([]ModelFile{}, m.Files...), c.models[name] == m
		c.mu.Unlock()
		idx := -1
		for i, f := range files {
			if f.SHA256 == "" && live && dir != "" {
				if st, err := os.Stat(filepath.Join(dir, f.Path)); err == nil && st.Size() == f.Bytes {
					idx = i
					break
				}
			}
		}
		c.mu.Lock()
		if idx < 0 {
			m.Hashing = false
			c.mu.Unlock()
			c.finishUploadProgress(m, name)
			return
		}
		f := m.Files[idx]
		c.mu.Unlock()
		sum, _, err := fileSHA256(filepath.Join(dir, f.Path))
		c.mu.Lock()
		if err != nil {
			m.Hashing, m.Status, m.Error = false, "failed", "could not check "+f.Path+": "+explainErr(err)
			if c.models[name] == m { // a removed model must not be saved: that would bring its folder back
				c.saveModelLocked(m)
			}
			c.mu.Unlock()
			return
		}
		m.Files[idx].SHA256 = sum
		if c.models[name] == m {
			c.saveModelLocked(m)
		}
		c.mu.Unlock()
	}
}

// finishUploadProgress updates the progress of an upload and marks the model ready once every file is whole.
func (c *Controller) finishUploadProgress(m *ModelRec, name string) bool {
	have := c.uploadHave(m)
	var got int64
	all, needHash := true, false
	c.mu.Lock()
	for i, h := range have {
		got += h
		if h != m.Files[i].Bytes || m.Files[i].SHA256 == "" {
			all = false
		}
		if h == m.Files[i].Bytes && m.Files[i].SHA256 == "" {
			needHash = true
		}
	}
	if needHash && !m.Hashing && m.Status == "uploading" {
		m.Hashing = true
		go c.hashUploads(m, name)
	}
	m.BytesDone = got
	live := c.models[name] == m
	if all && live && m.Status == "uploading" {
		m.Status, m.Error = "ready", ""
		c.saveModelLocked(m)
		go c.fillModelShape(m)
	}
	ready := m.Status == "ready"
	c.mu.Unlock()
	return ready
}

// hasCaseCollision reports whether any two file names in the list differ
// only in capitalization. It is case-insensitive comparison of basenames.
func hasCaseCollision(files []ModelFile) bool {
	lower := make(map[string]int, len(files))
	for i, f := range files {
		key := strings.ToLower(filepath.Base(f.Path))
		if prev, ok := lower[key]; ok {
			// Found a collision: check they are actually different files
			if f.Path != files[prev].Path {
				return true
			}
		} else {
			lower[key] = i
		}
	}
	return false
}

func isGGUFFile(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	_, err = io.ReadFull(f, magic[:])
	return err == nil && string(magic[:]) == "GGUF"
}
