package main

// Weekly integrity check of the controller's stored model files: each file is
// hashed again and compared with the SHA-256 recorded when it was downloaded.
// Big GGUF files on old disks do rot quietly, and a damaged copy would be
// pushed to every node. A mismatch or a missing file raises a banner and a
// "model_failed" notification; the model's Retry button downloads it again.
// The hash recorded at download time is the reference (the
// download itself was checked against the size and, for large files, the hash that Hugging
// Face publishes), so this finds damage after the download, not a bad download.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"
)

const modelVerifyEvery = 7 * 24 * time.Hour

func (c *Controller) verifyStatePath() string {
	return filepath.Join(c.modelsStoreDir(), "verify.json")
}

// verifyJob is one stored file to hash, as the library listed it when the check began.
type verifyJob struct {
	name string
	f    ModelFile
}

// verifyJobs lists every file of the ready models stored on the controller.
func (c *Controller) verifyJobs() []verifyJob {
	c.mu.Lock()
	defer c.mu.Unlock()
	var jobs []verifyJob
	for _, m := range c.models {
		if m.Status != "ready" || m.Storage != "controller" || m.Share != "" { // network folders: the scan checks sizes (model_share.go)
			continue
		}
		for _, f := range m.Files {
			jobs = append(jobs, verifyJob{m.Name, f})
		}
	}
	return jobs
}

// verifyStillStored says whether the library still stores that file as it was listed. The check takes hours
// on a large store; a model unstored, released, removed or downloaded again meanwhile is not damaged.
func (c *Controller) verifyStillStored(j verifyJob) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.models[j.name]
	if m == nil || m.Status != "ready" || m.Storage != "controller" || m.Share != "" {
		return false
	}
	for _, f := range m.Files {
		if f.Path == j.f.Path {
			return f.SHA256 == j.f.SHA256 && f.Bytes == j.f.Bytes
		}
	}
	return false
}

// verifyFile checks one stored file and returns the problem found, or "".
func (c *Controller) verifyFile(j verifyJob) string {
	p := filepath.Join(c.modelsStoreDir(), j.name, j.f.Path)
	problem := ""
	st, err := os.Stat(p)
	switch {
	case err != nil:
		problem = fmt.Sprintf("%s: file %s is missing from the controller's store", j.name, j.f.Path)
	case j.f.SHA256 == "":
		return ""
	case st.Size() != j.f.Bytes && j.f.Bytes > 0:
		problem = fmt.Sprintf("%s: %s is %d bytes, expected %d", j.name, j.f.Path, st.Size(), j.f.Bytes)
	default:
		sum, _, err := fileSHA256(p)
		if err != nil {
			problem = fmt.Sprintf("%s: %s could not be read: %v", j.name, j.f.Path, err)
		} else if sum != j.f.SHA256 {
			problem = fmt.Sprintf("%s: %s no longer matches its checksum (the disk may be failing)", j.name, j.f.Path)
		}
	}
	if problem != "" && !c.verifyStillStored(j) {
		return "" // its copy was freed or replaced while the check ran
	}
	return problem
}

// verifyStore hashes every stored model file and returns one line per problem.
func (c *Controller) verifyStore() []string {
	var problems []string
	for _, j := range c.verifyJobs() {
		if p := c.verifyFile(j); p != "" {
			problems = append(problems, p)
		}
	}
	return problems
}

// modelVerifyLoop checks the store a few minutes after start-up if the last
// check is older than a week, then keeps checking weekly.
func (c *Controller) modelVerifyLoop() {
	time.Sleep(5 * time.Minute)
	for {
		var st struct {
			Last time.Time `json:"last"`
		}
		if b, err := os.ReadFile(c.verifyStatePath()); err == nil {
			_ = json.Unmarshal(b, &st)
		}
		if isDue(st.Last, time.Now(), modelVerifyEvery) {
			problems := c.verifyStore()
			st.Last = time.Now()
			if b, err := json.Marshal(st); err == nil {
				_ = writeFileAtomic(c.verifyStatePath(), b, 0o644)
			}
			for _, p := range problems {
				c.noteRecovered("Model check: " + p + ". Use Retry on the Models page to download it again.")
			}
			if len(problems) > 0 {
				go c.deliverNotification("model_failed", "Stored model damaged", fmt.Sprintf("%s in the controller's model store; see the banner in the web UI.", countOf(len(problems), "problem")), "")
			}
			log.Printf("model store check: %d problem(s)", len(problems))
		}
		time.Sleep(6 * time.Hour)
	}
}
