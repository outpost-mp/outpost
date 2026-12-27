package main

// Background re-check of stored model files. After the node runs a new
// Outpost version, each model's files are hashed once and compared with the
// SHA-256 recorded when they arrived, which catches disk corruption. A model
// is also checked right before it is loaded if the background pass has not got
// to it yet. A model that fails is deleted so the controller can send it again.
//
// Hashing a large model takes minutes, and a node that follows every build gets
// a new version many times a day: each update then held the first load of every
// model until its hash was done (six silent minutes for an 18 GB model on the
// lab). So a model whose files have the same size and modification time as at
// its last check is not hashed again within verifyEvery, whatever the version.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// verifyEvery is how long a check stays good for files that have not changed since (size and modification time).
const verifyEvery = 7 * 24 * time.Hour

// verifyStamp is when a model was last hashed and what its files looked like then.
type verifyStamp struct {
	At  int64  `json:"at"`
	Sig string `json:"sig"`
}

func (n *Node) stampPath() string { return filepath.Join(n.modelsDir(), ".verified-at.json") }

func (n *Node) readStamps() map[string]verifyStamp {
	m := map[string]verifyStamp{}
	if b, err := os.ReadFile(n.stampPath()); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

// modelSig is the size, modification time and recorded SHA-256 of each file of a model, or "" when one cannot be read.
func (n *Node) modelSig(name string) string {
	m, err := n.modelManifest(name)
	if err != nil || len(m.Files) == 0 {
		return ""
	}
	var b strings.Builder
	for _, f := range m.Files {
		if !validName(f.Path) {
			return ""
		}
		st, err := os.Stat(filepath.Join(n.modelsDir(), name, f.Path))
		if err != nil {
			return ""
		}
		fmt.Fprintf(&b, "%s:%d:%d:%s;", f.Path, st.Size(), st.ModTime().UnixNano(), f.SHA256)
	}
	return b.String()
}

// verifiedFresh reports that a model needs no hashing now: its files are as they were at the last check, and that was by
// this version or within verifyEvery.
func (n *Node) verifiedFresh(name string) bool {
	st, ok := n.readStamps()[name]
	if !ok || st.Sig == "" || st.Sig != n.modelSig(name) {
		return false // never checked, or a file is not what it was then: cut short, replaced, gone
	}
	if n.readVerified()[name] == Version {
		return true
	}
	return time.Since(time.Unix(st.At, 0)) <= verifyEvery && !time.Unix(st.At, 0).After(time.Now().Add(time.Hour))
}

// verifyAfterFailure hashes a model that did not start, unless that was done within the last hour: damage that leaves size and
// time as they were is only found this way, and llama.cpp's own message rarely says that the file is bad.
func (n *Node) verifyAfterFailure(name string) error {
	if st, ok := n.readStamps()[name]; !ok || time.Since(time.Unix(st.At, 0)).Abs() < time.Hour {
		return nil // not checked yet, so the load just did, or checked a moment ago
	}
	log.Printf("model %s did not start: checking that its files are not damaged", name)
	n.markVerified(name, false)
	return n.verifyModel(name)
}

// verifiedPath records, per model, the Outpost version that last verified it.
func (n *Node) verifiedPath() string { return filepath.Join(n.modelsDir(), ".verified.json") }

func (n *Node) readVerified() map[string]string {
	m := map[string]string{}
	if b, err := os.ReadFile(n.verifiedPath()); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func (n *Node) markVerified(name string, set bool) {
	m := n.readVerified()
	if set {
		m[name] = Version
	} else {
		delete(m, name)
	}
	b, _ := json.Marshal(m)
	_ = writeFileAtomic(n.verifiedPath(), b, 0o644)
	st := n.readStamps()
	if sig := n.modelSig(name); set && sig != "" {
		st[name] = verifyStamp{At: time.Now().Unix(), Sig: sig}
	} else {
		delete(st, name)
	}
	b, _ = json.Marshal(st)
	_ = writeFileAtomic(n.stampPath(), b, 0o644)
}

var errFileGrew = errors.New("is longer than when it was added to the library, so it was added before its copy was complete. The file was kept: " +
	"move it out of the models folder, remove the model from the library, then put it back and add it again")

// verifyModel hashes the files of one model unless this version already did.
// A mismatch removes the model and returns an error naming the file; a file that only grew is kept.
func (n *Node) verifyModel(name string) error {
	if n.verifiedFresh(name) { // before the lock: a load must not wait behind the background pass hashing another model
		return nil
	}
	n.verifyMu.Lock()
	defer n.verifyMu.Unlock()
	if n.verifiedFresh(name) {
		return nil
	}
	m, err := n.modelManifest(name)
	if err != nil {
		return err
	}
	done := n.markModelBusy(name)
	defer done()
	dir := filepath.Join(n.modelsDir(), name)
	var total, doneBytes int64
	for _, f := range m.Files {
		total += f.Bytes
	}
	log.Printf("checking model %s against its recorded SHA-256 (%.1f GB); a load of it waits for this", name, float64(total)/1e9)
	n.opStatus("model.verify", name, "verifying", 0, total, "")
	for _, f := range m.Files {
		if !validName(f.Path) {
			return fmt.Errorf("bad file name %q", f.Path)
		}
		if f.SHA256 == "" {
			doneBytes += f.Bytes
			continue // nothing trusted to compare with
		}
		sum, size, err := fileSHA256(filepath.Join(dir, f.Path))
		damaged := false
		if err == nil && f.Bytes > 0 && size > f.Bytes {
			// Damage does not make a file longer: it was added to the library while it was being copied in, and can be the only copy.
			n.markVerified(name, false)
			err = fmt.Errorf("%s %w", f.Path, errFileGrew)
			log.Printf("model %s: %v", name, err)
			n.opStatus("model.verify", name, "failed", 0, 0, err.Error())
			return err
		}
		if err == nil && (!strings.EqualFold(sum, f.SHA256) || (f.Bytes > 0 && size != f.Bytes)) {
			damaged = true
			err = fmt.Errorf("%s does not match its recorded SHA-256: the file on disk is damaged, and if it happens again check the disk", f.Path)
		}
		if err != nil && !damaged && !errors.Is(err, fs.ErrNotExist) {
			// The file could not be read just now (too many open files, a disk or network folder that is away for a
			// moment, a changed permission). That says nothing about what is in it: the model stays, the load fails,
			// and the next one checks again. Deleting here cost many GB for a passing fault, and a model adopted
			// from a folder made by hand cannot be fetched again.
			n.markVerified(name, false)
			log.Printf("model %s could not be checked, so it was left as it is: %v", name, explainErr(err))
			err = fmt.Errorf("%s could not be read to check it (%v); the model was left as it is", f.Path, explainErr(err))
			n.opStatus("model.verify", name, "failed", 0, 0, err.Error())
			return err
		}
		if err != nil {
			n.markVerified(name, false)
			os.RemoveAll(dir)
			log.Printf("model %s failed its re-check and was deleted: %v", name, explainErr(err))
			n.opStatus("model.verify", name, "failed", 0, 0, err.Error()+"; the model was deleted, load it again to fetch a fresh copy")
			n.resendHello()
			return err
		}
		doneBytes += f.Bytes
		n.opStatus("model.verify", name, "verifying", doneBytes, total, "")
	}
	n.markVerified(name, true)
	n.opStatus("model.verify", name, "done", total, total, "")
	return nil
}

// verifyModelsBackground checks every stored model once per version.
func (n *Node) verifyModelsBackground() {
	for _, mi := range n.listModels() {
		if n.verifiedFresh(mi.Name) || n.protectedModels()[mi.Name] {
			continue // protected: loaded or copying; load() checks before start
		}
		if err := n.verifyModel(mi.Name); err != nil {
			log.Printf("model %s could not be checked in the background: %v", mi.Name, explainErr(err))
		}
	}
}
