package main

// Files over inlineMax that a command run by hand (Run command) brought back. They are not in the job's result: the
// controller copies them from the node as soon as the command ends, and the node then deletes the job's folder, so that
// nothing readable stays there. They are kept for a day, in a folder beside the data that the next start removes, as it
// forgets the jobs themselves (dropOldPacks).

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"time"
)

const (
	jobFilesComing = "fetching"
	jobFilesHere   = "here"
	jobFilesGone   = "gone"

	jobFilesKeep  = 24 * time.Hour
	jobFilesTotal = 4 * int64(maxJobFiles) // of all commands together; the oldest go first
	jobFilesLimit = time.Hour              // for one command's copy; the node's permission to read them lasts as long
)

func (c *Controller) jobFilesDir(id string) string {
	return filepath.Join(c.dataDir, ".inputs-job-"+id)
}

// bringJobFilesLocked starts the copy of the big files of a command run by hand that just ended. c.mu held.
func (c *Controller) bringJobFilesLocked(j *JobRec) {
	if !j.bring || j.Result == nil {
		return
	}
	var big []FileEntry
	var total int64
	for _, f := range j.Result.Files {
		if !f.Blob {
			continue
		}
		big = append(big, f)
		if f.Bytes < 0 || f.Bytes > maxJobFiles || total > maxJobFiles { // sizes come from the node; fetchJobFiles refuses these
			total = maxJobFiles
			continue
		}
		total += f.Bytes
	}
	if len(big) == 0 {
		return
	}
	if j.Result.Status != "succeeded" { // the node deleted them with the job's folder
		j.Files, j.FilesNote = jobFilesGone, "Files over 1 MB are kept only when the command runs to its end."
		return
	}
	j.Files, j.filesBytes = jobFilesComing, total
	go c.bringJobFiles(j.ID, j.NodeID, big, total)
}

func (c *Controller) bringJobFiles(id, node string, files []FileEntry, total int64) {
	dir := c.jobFilesDir(id)
	err := c.copyJobFiles(id, node, files, total, dir)
	c.mu.Lock()
	j := c.jobs[id]
	if err == nil && j != nil {
		j.Files, j.filesUntil = jobFilesHere, monoNow()+int64(jobFilesKeep)
		c.trimJobFilesLocked() // only now: a copy that fails must not cost the files of other commands
		c.mu.Unlock()
		return
	}
	if j != nil {
		j.Files, j.filesBytes = jobFilesGone, 0
		j.FilesNote = "Files over 1 MB could not be copied to the controller, and the node does not keep them: " + explainErr(err)
	}
	c.mu.Unlock()
	os.RemoveAll(dir)
	if err != nil {
		log.Printf("job %s: its files were not copied from the node: %v", id, explainErr(err))
	}
}

func (c *Controller) copyJobFiles(id, node string, files []FileEntry, total int64, dir string) error {
	refuse := func(err error) error {
		c.releaseJobFiles(node, &JobResult{JobID: id, Files: files})
		return err
	}
	peer, _, err := c.peerFor(node)
	if err != nil {
		return refuse(err)
	}
	conn, err := net.DialTimeout("tcp", peer.Addr, runFetchDial) // a fetch tries a closed port for a minute and a half
	if err != nil {
		return refuse(errors.New("the controller cannot reach the node's file port: open port 8444 on the node to the controller, then run the command again"))
	}
	conn.Close()
	if err := roomFor(c.dataDir, total); err != nil {
		return refuse(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return refuse(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), jobFilesLimit)
	defer cancel()
	if _, err = c.fetchJobFiles(ctx, node, id, files, dir, nil); err != nil {
		return refuse(err) // it may have refused them before it asked the node for anything
	}
	return nil
}

// jobFilesComingLocked: the files of a command are being copied from the node. A restart of the node would delete them
// there. c.mu held.
func (c *Controller) jobFilesComingLocked(node string) bool {
	for _, j := range c.jobs {
		if j.NodeID == node && j.Files == jobFilesComing {
			return true
		}
	}
	return false
}

// dropJobFilesLocked deletes the files kept for a job, or leaves that to the copy that is still running when the job
// itself goes. c.mu held.
func (c *Controller) dropJobFilesLocked(j *JobRec, why string) {
	if j.Files != jobFilesHere {
		return
	}
	j.Files, j.FilesNote, j.filesBytes = jobFilesGone, why, 0
	go os.RemoveAll(c.jobFilesDir(j.ID)) // gigabytes can take a while on a slow disk
}

// trimJobFilesLocked deletes the files of the oldest commands until all together fit in jobFilesTotal. c.mu held.
func (c *Controller) trimJobFilesLocked() {
	var sum int64
	for _, j := range c.jobs {
		sum += j.filesBytes
	}
	for sum > jobFilesTotal {
		var old *JobRec // by when they came, not by when the command started: one may run for a day
		for _, j := range c.jobs {
			if j.Files == jobFilesHere && (old == nil || j.filesUntil < old.filesUntil) {
				old = j
			}
		}
		if old == nil {
			return
		}
		sum -= old.filesBytes
		c.dropJobFilesLocked(old, "Files over 1 MB were deleted to make room for those of newer commands. Run the command again to get them.")
	}
}

// sweepJobFilesLocked deletes the files that were kept long enough. c.mu held.
func (c *Controller) sweepJobFilesLocked() {
	now := monoNow()
	for _, j := range c.jobs {
		if j.Files == jobFilesHere && now >= j.filesUntil {
			c.dropJobFilesLocked(j, "Files over 1 MB are deleted a day after the command. Run the command again to get them.")
		}
	}
}

// handleJobFile downloads one file that a command brought back (Run command): a small one from the job's result, a big
// one from the folder it was copied to.
func (c *Controller) handleJobFile(w http.ResponseWriter, r *http.Request) {
	id, want := r.PathValue("id"), r.URL.Query().Get("path")
	var f FileEntry
	var found bool
	var state, note string
	c.mu.Lock()
	j := c.jobs[id]
	if j != nil && j.Result != nil {
		state, note = j.Files, j.FilesNote
		for _, e := range j.Result.Files {
			if e.Path == want {
				f, found = e, true
				break
			}
		}
	}
	c.mu.Unlock()
	switch {
	case j == nil:
		writeJSON(w, 404, map[string]string{"error": gone("job")})
		return
	case !found:
		writeJSON(w, 404, map[string]string{"error": gone("file")})
		return
	case f.Blob && state == jobFilesComing:
		writeJSON(w, 409, map[string]string{"error": "the file is still being copied from the node: try again in a moment"})
		return
	case f.Blob && state != jobFilesHere:
		if note == "" {
			note = "this file was not kept: only Run command keeps files over 1 MB for a download"
		}
		writeJSON(w, 410, map[string]string{"error": note})
		return
	}
	var content io.ReadSeeker
	if f.Blob {
		p, err := safeJoin(c.jobFilesDir(id), f.Path)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": gone("file")})
			return
		}
		file, err := os.Open(p)
		if errors.Is(err, os.ErrNotExist) { // deleted since the look above
			writeJSON(w, 410, map[string]string{"error": "the file was just deleted: run the command again to get it"})
			return
		}
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": explainErr(err)})
			return
		}
		defer file.Close()
		content = file
	} else {
		data, err := base64.StdEncoding.DecodeString(f.InlineB64)
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": "the file arrived damaged from the node: run the command again"})
			return
		}
		content = bytes.NewReader(data)
	}
	if r.URL.Query().Get("check") != "" { // the page asks first: a browser shows no reason for a download that fails
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	setDownload(w, path.Base(f.Path))
	http.ServeContent(w, r, "", time.Time{}, content)
}
