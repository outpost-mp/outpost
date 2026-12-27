package main

// Models that are on a node's disk but not in its library: copied into the models folder by hand. listStrays
// reports them in the hello; adoptModel (model.adopt) makes one a normal stored model by writing its manifest.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"outpost/internal/gguf"
)

// listStrays finds .gguf files without a manifest: in folders of the models folder, and loose files in it.
func (n *Node) listStrays() []StrayModel {
	root := n.modelsDir()
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	n.mu.Lock()
	busy := map[string]bool{}
	for k := range n.busyModels {
		busy[k] = true
	}
	n.mu.Unlock()
	var out []StrayModel
	var loose []ModelFile
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			if !validName(name) || busy[name] {
				continue
			}
			if _, err := n.modelManifest(name); err == nil {
				continue
			}
			files := ggufFilesIn(filepath.Join(root, name))
			if len(files) == 0 {
				continue
			}
			sm := StrayModel{Name: name, Files: files}
			for _, f := range files {
				sm.Bytes += f.Bytes
			}
			out = append(out, sm)
		} else if strings.HasSuffix(strings.ToLower(name), ".gguf") && validName(name) {
			if st, err := e.Info(); err == nil && st.Size() > 0 {
				loose = append(loose, ModelFile{Path: name, Bytes: st.Size()})
			}
		}
	}
	out = append(out, looseModels(loose)...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// looseModels makes models of the .gguf files that lie directly in the models folder. The parts of a split model
// (big-00001-of-00003.gguf) are one model together, listed once every part is there: without one it cannot be loaded.
// A vision projector is no model by itself and is left out: it belongs in a folder with its model.
func looseModels(files []ModelFile) []StrayModel {
	var out []StrayModel
	type set struct {
		sm   StrayModel
		want int
		have map[int]bool
	}
	sets := map[string]*set{}
	var order []string
	for _, f := range files {
		if isMMProj(f.Path) {
			continue
		}
		m := splitGGUFRe.FindStringSubmatch(f.Path)
		if m == nil {
			out = append(out, StrayModel{Name: modelNameFromFile(f.Path), Loose: true, Bytes: f.Bytes, Files: []ModelFile{f}})
			continue
		}
		k := m[1] + "/" + m[3]
		s := sets[k]
		if s == nil {
			s = &set{sm: StrayModel{Name: modelNameFromFile(f.Path), Loose: true}, have: map[int]bool{}}
			s.want, _ = strconv.Atoi(m[3])
			sets[k], order = s, append(order, k)
		}
		if i, _ := strconv.Atoi(m[2]); i >= 1 && i <= s.want && !s.have[i] {
			s.have[i] = true
			s.sm.Bytes += f.Bytes
			s.sm.Files = append(s.sm.Files, f)
		}
	}
	for _, k := range order {
		if s := sets[k]; s.want > 0 && len(s.have) == s.want {
			sort.Slice(s.sm.Files, func(i, j int) bool { return s.sm.Files[i].Path < s.sm.Files[j].Path })
			out = append(out, s.sm)
		}
	}
	return out
}

// moveModelFiles moves files from one folder into another, all or none: after an error those that were moved are put back.
func moveModelFiles(files []ModelFile, from, to string) error {
	for i, f := range files {
		err := os.Rename(filepath.Join(from, f.Path), filepath.Join(to, f.Path))
		if err == nil {
			continue
		}
		for _, g := range files[:i] {
			if back := os.Rename(filepath.Join(to, g.Path), filepath.Join(from, g.Path)); back != nil {
				log.Printf("%s could not be moved back to %s: %v", g.Path, from, explainErr(back))
			}
		}
		return err
	}
	return nil
}

// downloadingFile is in a model's folder while Outpost fetches the model's files, and names them, one a
// line. A download that stopped between two files leaves no .part file, and without this it would look
// like a model someone copied in.
const downloadingFile = ".downloading"

// markDownloading puts the mark in dir for the files about to be fetched and returns the call that removes
// it once the model is complete. Files that somebody copied in before are left out: they are not ours to delete.
func markDownloading(dir string, files []string) (done func()) {
	p := filepath.Join(dir, downloadingFile)
	resumed := interruptedDownload(dir)
	var ours []string
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(dir, f)); resumed || err != nil {
			ours = append(ours, f)
		}
	}
	_ = os.WriteFile(p, []byte(strings.Join(ours, "\n")), 0o644)
	return func() { _ = os.Remove(p) }
}

var splitGGUFRe = regexp.MustCompile(`(?i)^(.*)-(\d{5})-of-(\d{5})\.gguf$`)

// interruptedDownload says whether a model folder without a manifest is a download that did not finish.
// With the mark: files it names are missing, and nothing else is there. Without it (a download by an older
// version): a .part file, a missing part of a split model, or an empty folder. Anything else in the models
// folder was put there by hand, perhaps the only copy.
func interruptedDownload(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	mark, err := os.ReadFile(filepath.Join(dir, downloadingFile))
	marked := err == nil
	missing := map[string]bool{} // named in the mark and not here
	for _, f := range strings.Split(string(mark), "\n") {
		if f != "" {
			missing[f] = true
		}
	}
	files, part := 0, false
	parts := map[string]int{} // number of parts and split model -> parts here
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".part") || strings.HasSuffix(name, ".part.done") || strings.HasSuffix(name, ".part.ok") { // .ok: store.MarkPart
			part = true
			continue
		}
		if strings.HasPrefix(name, ".") {
			continue
		}
		if marked && !missing[name] {
			return false // not from the download: copied in by hand
		}
		delete(missing, name)
		files++
		if m := splitGGUFRe.FindStringSubmatch(name); m != nil {
			parts[m[3]+m[1]]++
		}
	}
	if marked {
		return part || len(missing) > 0 || files == 0
	}
	for k, have := range parts {
		if want, _ := strconv.Atoi(k[:5]); have < want {
			return true
		}
	}
	return part || files == 0
}

// ggufFilesIn lists the .gguf files directly in dir, none when they are a download that did not finish.
func ggufFilesIn(dir string) []ModelFile {
	if interruptedDownload(dir) {
		return nil
	}
	entries, _ := os.ReadDir(dir)
	var files []ModelFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".gguf") || !validName(e.Name()) {
			continue
		}
		if st, err := e.Info(); err == nil && st.Size() > 0 {
			files = append(files, ModelFile{Path: e.Name(), Bytes: st.Size()})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files
}

// strayQuiet is how long a file must have been left alone before it counts as completely copied: copies pause.
var strayQuiet = 30 * time.Second

// waitCopied waits until nothing has written to the files for strayQuiet and returns how they are then, in the same order.
// copying names a file that is not complete.
func waitCopied(dir string, files []ModelFile) (now []os.FileInfo, copying string, err error) {
	var last time.Duration = -1 // since the newest write
	for _, f := range files {
		st, err := os.Stat(filepath.Join(dir, f.Path))
		if err != nil {
			return nil, "", err
		}
		if age := time.Since(st.ModTime()); age >= 0 && (last < 0 || age < last) { // a date to come is no use here
			last = age
		}
		now = append(now, st)
	}
	if last >= 0 && last < strayQuiet {
		time.Sleep(strayQuiet - last)
	}
	for i, f := range files {
		p := filepath.Join(dir, f.Path)
		if !sameFile(p, now[i], f.Bytes) {
			return nil, f.Path, nil
		}
		r, err := os.Open(p)
		if err != nil {
			return nil, "", err
		}
		short := gguf.CutShort(r, f.Bytes)
		r.Close()
		if short {
			return nil, f.Path, nil
		}
	}
	return now, "", nil
}

// sameFile says whether the file has this size and was not written to since before.
func sameFile(p string, before os.FileInfo, size int64) bool {
	st, err := os.Stat(p)
	return err == nil && st.Size() == size && st.ModTime().Equal(before.ModTime())
}

// adoptModel takes a stray model into the library: checksums, manifest, new hello.
func (n *Node) adoptModel(name string) {
	op := "model.adopt"
	fail := func(format string, a ...any) {
		msg := advised(fmt.Sprintf(format, a...))
		log.Printf("adopt %s: %s", name, msg)
		n.opStatus(op, name, "failed", 0, 0, msg)
	}
	if !validName(name) {
		fail("bad model name")
		return
	}
	defer n.oneCopy("adopt " + name)() // asked twice: the second waits for the first, and has nothing left to do
	var stray *StrayModel
	for _, s := range n.listStrays() {
		if s.Name == name {
			s := s
			stray = &s
		}
	}
	if stray == nil {
		if _, err := n.modelManifest(name); err == nil { // the first request did it
			n.opStatus(op, name, "done", 0, 0, "")
			return
		}
		fail("%s is not a loose model in this node's models folder", name)
		return
	}
	defer n.markModelBusy(name)()
	dir := filepath.Join(n.modelsDir(), name)
	from := dir
	if stray.Loose {
		from = n.modelsDir()
	}
	var total, done int64
	for _, f := range stray.Files {
		total += f.Bytes
	}
	n.opStatus(op, name, "checking", 0, total, "")
	// Half a file in the manifest would make the whole one look damaged at its first load, and that deletes it.
	const stillCopied = "%s is not complete: it is still being copied to this node, or its copy was cut short. Add it when the copy is complete"
	before, copying, err := waitCopied(from, stray.Files)
	if err != nil {
		fail("%v", err)
		return
	}
	if copying != "" {
		fail(stillCopied, copying)
		return
	}
	if stray.Loose {
		if _, err := os.Stat(dir); err == nil {
			fail("a folder called %s is already in the models folder", name)
			return
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fail("%v", err)
			return
		}
		// An empty mark: a move that is cut off must not look like a download that stopped, which a clean-up deletes.
		mark := filepath.Join(dir, downloadingFile)
		if err := os.WriteFile(mark, nil, 0o644); err != nil {
			os.Remove(dir)
			fail("%v", err)
			return
		}
		if err := moveModelFiles(stray.Files, n.modelsDir(), dir); err != nil {
			if len(ggufFilesIn(dir)) == 0 { // a part that could not be moved back keeps its mark
				os.Remove(mark)
			}
			os.Remove(dir)
			fail("%v", err)
			return
		}
	}
	files := make([]ModelFile, 0, len(stray.Files))
	for i, f := range stray.Files {
		p := filepath.Join(dir, f.Path)
		sum, size, err := fileSHA256(p)
		if err != nil {
			fail("reading %s: %v", f.Path, err)
			return
		}
		if size != f.Bytes || !sameFile(p, before[i], size) {
			fail(stillCopied, f.Path)
			return
		}
		done += size
		n.opStatus(op, name, "checking", done, total, "")
		files = append(files, ModelFile{Path: f.Path, SHA256: sum, Bytes: size})
	}
	b, _ := json.MarshalIndent(modelManifest{Name: name, Files: files}, "", "  ")
	if err := writeFileAtomic(filepath.Join(dir, "manifest.json"), b, 0o644); err != nil {
		fail("%v", err)
		return
	}
	_ = os.Remove(filepath.Join(dir, downloadingFile))
	n.markVerified(name, true)
	n.touchModel(name)
	log.Printf("model %s adopted (%s)", name, humanBytes(total))
	n.resendHello() // before "done": the controller reads the model list next
	n.opStatus(op, name, "done", total, total, "")
}
