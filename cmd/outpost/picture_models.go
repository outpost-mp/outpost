package main

import (
	"context"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Picture and video models in the model library.
//
// Nodes used to fetch the files of a picture model from Hugging Face, each node for itself. A model kept in the library
// is downloaded once, into the network folder marked "Download here" or the controller's own store, and copied to nodes
// from there or from each other, by the same code as a chat model. Its record is named like its folder on a node
// ("img-" and the id), and each of its files has a repository of its own (HFRepos). Repo stays empty: such a record is
// never "direct", and the clean-up that frees the controller's copies leaves it alone.

// sourcePicture is ModelRec.Source of a picture or video model.
const sourcePicture = "picture"

// pictureWaitTick is how often a waiting picture looks at the download to the controller (tests shorten it).
var pictureWaitTick = 2 * time.Second

func isPictureName(name string) bool {
	id, ok := strings.CutPrefix(name, "img-")
	return ok && imageModel(id) != nil
}

// repoOf is the repository of the i-th of HFFiles.
func (m *ModelRec) repoOf(i int) string {
	if i < len(m.HFRepos) {
		return m.HFRepos[i]
	}
	return m.Repo
}

// fillPictureRepos puts back the repositories of a record that an older version of Outpost saved without them.
func (m *ModelRec) fillPictureRepos() {
	d := imageModel(strings.TrimPrefix(m.Name, "img-"))
	if m.Source != sourcePicture || d == nil || len(m.HFRepos) == len(m.HFFiles) || len(d.Files) != len(m.HFFiles) {
		return
	}
	m.HFRepos = nil
	for _, f := range d.Files {
		m.HFRepos = append(m.HFRepos, f.Repo)
	}
}

// imageStored is what the New image page says about the library's copy.
type imageStored struct {
	Status     string `json:"status"`
	BytesDone  int64  `json:"bytes_done"`
	BytesTotal int64  `json:"bytes_total"`
	Error      string `json:"error,omitempty"`
	Folder     string `json:"folder,omitempty"` // the network folder it is in
	Offline    bool   `json:"offline,omitempty"`
}

// imageStoredLocked: c.mu must be held.
func (c *Controller) imageStoredLocked(d *ImageModelDef) *imageStored {
	m := c.models[d.Dir()]
	if m == nil {
		return nil
	}
	s := &imageStored{Status: m.Status, BytesDone: m.BytesDone, BytesTotal: m.BytesTotal, Error: m.Error, Offline: m.Offline}
	if m.Share != "" {
		s.Folder = "(removed in Settings)"
	}
	for _, sh := range c.settings.ModelShares {
		if sh.ID == m.Share {
			s.Folder = sh.Name
		}
	}
	return s
}

// downloadShareLocked is the network folder marked "Download here", if there is one. c.mu must be held.
func (c *Controller) downloadShareLocked() *ModelShare {
	for i := range c.settings.ModelShares {
		if c.settings.ModelShares[i].Downloads {
			return &c.settings.ModelShares[i]
		}
	}
	return nil
}

// storePicture puts a picture model in the library and starts its download. A record that is there already is returned
// as it is, but for one that failed or was paused: that one goes on when again is set.
func (c *Controller) storePicture(ctx context.Context, d *ImageModelDef, again bool) (*ModelRec, error) {
	name := d.Dir()
	stopped := func(m *ModelRec) bool { return m.Status == "failed" || m.Status == "paused" }
	c.mu.Lock()
	old := c.models[name]
	keep := old != nil && (!again || !stopped(old))
	c.mu.Unlock()
	if keep {
		return old, nil
	}
	fetch, err := c.resolveImageFiles(ctx, d) // may ask Hugging Face, so not under the lock
	if err != nil {
		return nil, err
	}
	m := &ModelRec{Name: name, Label: d.Label, Storage: "controller", Source: sourcePicture, Added: time.Now(), CheckCopies: true}
	for i, f := range fetch {
		m.HFFiles, m.HFRepos = append(m.HFFiles, f.repoPath), append(m.HFRepos, d.Files[i].Repo)
		m.BytesTotal += f.Bytes
	}
	defer c.modelSavedNow(name) // once c.mu is free
	c.mu.Lock()
	defer c.mu.Unlock()
	old = c.models[name]
	if old != nil && !stopped(old) {
		return old, nil // started by somebody else meanwhile
	}
	if old != nil && slices.Equal(old.HFFiles, m.HFFiles) && slices.Equal(old.HFRepos, m.HFRepos) && c.modelFileDir(old) != "" {
		old.netTries = 0
		c.startModelWorkLocked(old) // goes on from what is there
		return old, nil
	}
	if old != nil { // from another version's list, or in a network folder that is no longer set
		m.Stale, m.running, m.Pinned, m.PinnedAt = staleFiles(old, m), old.running, old.Pinned, old.PinnedAt
	}
	m.setKindFlags()
	c.placeDownloadLocked(m)
	c.models[name] = m
	c.startModelWorkLocked(m)
	return m, nil
}

// pictureFromLibrary is the library's copy of a picture model for a node that needs it, downloaded first if a network
// folder is marked for downloads. nil means that the node has to fetch the files itself: there is no such folder, it is
// away, or the download to it was paused or failed. The error is only that the picture was cancelled.
func (c *Controller) pictureFromLibrary(ctx context.Context, node string, d *ImageModelDef) (*ModelRec, error) {
	name := d.Dir()
	c.mu.Lock()
	m, share := c.models[name], ""
	if sh := c.downloadShareLocked(); sh != nil {
		share = sh.ID
	}
	c.mu.Unlock()
	if m == nil {
		if share == "" || !c.shareAnswers(share) {
			return nil, nil
		}
		var err error
		if m, err = c.storePicture(ctx, d, false); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			log.Printf("%s is not kept in the network folder: %v", d.Label, explainErr(err))
			return nil, nil
		}
	}
	t := time.NewTicker(pictureWaitTick)
	defer t.Stop()
	for {
		c.mu.Lock()
		live := c.models[name] == m
		status, why, done, total, off := m.Status, m.Error, m.BytesDone, m.BytesTotal, m.Offline
		var names []string
		for _, f := range m.Files {
			names = append(names, f.Path)
		}
		c.mu.Unlock()
		switch {
		case !live, off:
			return nil, nil
		case status == "ready":
			if genArgsFrom(names, d) == nil {
				log.Printf("the library's copy of %s has other files than this version of Outpost uses: remove it on the Models page and store it again", d.Label)
				return nil, nil
			}
			return m, nil
		case status != "downloading":
			log.Printf("%s downloads %s itself: the library's copy is %s %s", c.nodeLabel(node), d.Label, status, why)
			return nil, nil
		}
		c.setNodeOp(node, OpStatus{Op: "model.fetch", Target: name, State: "downloading", BytesDone: done, BytesTotal: total})
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

// shareAnswers is false while the last scan of a network folder found it away.
func (c *Controller) shareAnswers(id string) bool {
	s := &c.modelShares
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status[id]
	return st == nil || st.State == "ok" || st.State == "checking"
}

// handleImageStore keeps a picture model in the library: in the network folder marked for downloads, or on the controller.
func (c *Controller) handleImageStore(w http.ResponseWriter, r *http.Request) {
	d := imageModel(r.PathValue("id"))
	if d == nil {
		writeJSON(w, 404, map[string]string{"error": gone("model")})
		return
	}
	if _, err := c.storePicture(r.Context(), d, true); err != nil {
		writeJSON(w, 502, map[string]string{"error": "looking up " + d.Label + ": " + explainErr(err)})
		return
	}
	c.mu.Lock()
	s := c.imageStoredLocked(d)
	c.mu.Unlock()
	writeJSON(w, 202, s)
}
