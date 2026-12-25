package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// A node can fetch a job's files until the job ends or whoever wanted its result gives up, and not after.
func TestJobFilesGoWithTheJob(t *testing.T) {
	f := filepath.Join(t.TempDir(), "data.bin")
	os.WriteFile(f, []byte("payload"), 0o644)
	for name, end := range map[string]func(*Controller, *JobRec){
		"ended":     func(c *Controller, j *JobRec) { c.mu.Lock(); c.finishJobLocked(j, "succeeded", nil); c.mu.Unlock() },
		"cancelled": func(c *Controller, j *JobRec) { c.cancelJob(j.ID) },
	} {
		c := fuzzNodeController(t)
		c.nodes["n"].KeyHash = hashSecret("node", "key")
		c.mu.Lock()
		j := c.newJobLocked("n", &JobDispatch{JobID: "j1", Kind: "exec"}, "")
		j.srcs = map[string]string{"a": f}
		c.mu.Unlock()
		get := func() int {
			r := httptest.NewRequest("GET", "/v1/jobs/j1/inputs?path=a", nil)
			r.SetPathValue("id", "j1")
			r.Header.Set("Authorization", "Bearer key")
			w := httptest.NewRecorder()
			c.handleServeJobInput(w, r)
			return w.Code
		}
		if code := get(); code != 200 {
			t.Fatalf("%s: while it runs: %d", name, code)
		}
		if end(c, j); get() != 404 {
			t.Errorf("%s: the file is still served", name)
		}
	}
}
