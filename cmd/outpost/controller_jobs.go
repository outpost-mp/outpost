package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"time"
)

// active reports whether the job was sent and has not ended.
func (j *JobRec) active() bool { return j.Status == "dispatched" || j.Status == "running" }

// newJobLocked records a job that is about to be sent to a node.
func (c *Controller) newJobLocked(nodeID string, job *JobDispatch, command string) *JobRec {
	j := &JobRec{ID: job.JobID, NodeID: nodeID, NodeName: displayName(c.nodes[nodeID]), Kind: job.Kind, Command: command, Status: "dispatched", Created: time.Now()}
	j.due = monoNow() + int64(jobDueAfter(job.TimeoutS))
	c.addJobLocked(j)
	return j
}

// addJobLocked keeps j and drops the oldest ended jobs past maxJobsKept.
func (c *Controller) addJobLocked(j *JobRec) {
	c.jobs[j.ID] = j
	c.jobOrder = append(c.jobOrder, j.ID)
	for i := 0; i < len(c.jobOrder) && len(c.jobOrder) > maxJobsKept; {
		if old := c.jobs[c.jobOrder[i]]; old != nil && old.active() {
			i++ // a command that runs for days must not keep every job after it, each with up to a megabyte of output
			continue
		}
		c.dropJobLocked(c.jobOrder[i])
	}
}

// dispatchJob sends a job to a node and records it for the UI. The returned
// channel receives the result once (or a "lost"/"failed" result if the node
// disappears).
func (c *Controller) dispatchJob(nodeID string, job *JobDispatch, command string, item ...string) (<-chan *JobResult, error) {
	return c.dispatchJobFiles(nodeID, job, nil, command, item...)
}

// dispatchJobFiles is dispatchJob for a job whose node downloads some inputs: srcs is input path -> file here.
func (c *Controller) dispatchJobFiles(nodeID string, job *JobDispatch, srcs map[string]string, command string, item ...string) (<-chan *JobResult, error) {
	c.mu.Lock()
	_, ok := c.nodes[nodeID]
	nc := c.peekLiveLocked(nodeID).conn
	if !ok || nc == nil {
		c.mu.Unlock()
		return nil, errors.New(msgNodeOffline)
	}
	if job.JobID == "" {
		job.JobID = newID("job")
	}
	rec := c.newJobLocked(nodeID, job, command)
	if len(item) > 0 {
		rec.item = item[0] // what the job is for, so that deleting it drops this record (forget.go)
		_, rec.dropped = c.forgotten[rec.item]
	}
	ch := make(chan *JobResult, 1)
	rec.wait, rec.srcs = ch, srcs
	c.mu.Unlock()
	if err := nc.send("job.dispatch", job); err != nil {
		c.mu.Lock()
		rec.wait = nil // the caller gets the error itself
		info := errf("send_failed", true, "%v", err)
		c.finishJobLocked(rec, "failed", info)
		c.mu.Unlock()
		return nil, info // with its code, so that a task waits for the node instead of failing (isNodeProblem)
	}
	return ch, nil
}

// jobLateGrace is how long after a job's own time limit the controller still waits for the node's report. The node ends
// the job at the limit by itself and then reports; the grace covers what comes after the limit there (hashing and sending
// the files a command left, a minute away with the report kept for later) and a slow link.
var jobLateGrace = 10 * time.Minute

// jobNoLimit is the limit a node gives a job that was sent without one (acceptJob in node.go).
const jobNoLimit = 10 * time.Minute

// jobDueAfter is how long the controller waits for a job with this time limit before it takes it for lost. A node keeps
// the limit by itself, so this only ends the wait for a job the node never reports: its program for the job hangs where no
// limit reaches, or the node lost track of the job, while its heartbeats still arrive. Without it whoever waited for the
// result waited for good, with the node's turn, the task's place in its project or the "indexing" mark held.
func jobDueAfter(timeoutS int) time.Duration {
	limit := time.Duration(timeoutS) * time.Second
	if limit <= 0 {
		limit = jobNoLimit
	}
	return limit + jobLateGrace
}

// sweepOverdueJobsLocked ends the jobs whose node is connected but has not reported their end in time (jobDueAfter), and
// returns what to tell the nodes afterwards, outside the lock: the node may still be able to stop the job. c.mu held.
func (c *Controller) sweepOverdueJobsLocked() (tell []func()) {
	now := monoNow()
	for _, j := range c.jobs {
		if !j.active() || j.due == 0 || now < j.due {
			continue
		}
		log.Printf("job %s (%s) on %s: no report of its end %s after its time limit; given up as lost", j.ID, j.Kind, nodeInLog(j.NodeName, j.NodeID), jobLateGrace)
		if nc, id := c.peekLiveLocked(j.NodeID).conn, j.ID; nc != nil {
			tell = append(tell, func() { _ = nc.send("job.cancel", JobCancel{JobID: id, Reason: "no report in time"}) })
		}
		c.finishJobLocked(j, "lost", errf("lost", true, "the node did not report the end of this job in time: it may be stuck on it, so restart the node if this happens again"))
	}
	return tell
}

// notifyWaiter delivers a job's result to whoever dispatched it; c.mu held.
func (j *JobRec) notifyWaiter() {
	ch := j.wait
	if ch == nil {
		return
	}
	j.wait = nil
	res := j.Result
	if res == nil {
		res = &JobResult{JobID: j.ID, Status: j.Status}
	}
	ch <- res
}

// runInferenceJob runs one chat completion on a node and waits for the answer.
func (c *Controller) runInferenceJob(ctx context.Context, nodeID string, spec InferenceSpec, label string, timeout time.Duration) (*InferenceOutput, error) {
	return c.runInferenceJobLive(ctx, nodeID, spec, label, timeout, nil)
}

// runInferenceJobLive is runInferenceJob with the streamed text also going to a live handle.
func (c *Controller) runInferenceJobLive(ctx context.Context, nodeID string, spec InferenceSpec, label string, timeout time.Duration, live *liveHandle) (*InferenceOutput, error) {
	spec.Stream = true
	c.applyModelSampling(nodeID, &spec)
	b, _ := json.Marshal(spec)
	out, err := c.runInferenceSpec(ctx, nodeID, b, label, timeout, live)
	c.recordCapture(ctx, nodeID, label, spec, out, err) // call captures (callcapture.go): nothing unless an admin turned them on
	return out, err
}

// runInferenceSpec dispatches an inference job whose spec is already encoded and waits for its answer.
func (c *Controller) runInferenceSpec(ctx context.Context, nodeID string, b []byte, label string, timeout time.Duration, live *liveHandle) (*InferenceOutput, error) {
	job := &JobDispatch{Kind: "inference", TimeoutS: int(timeout.Seconds()), Spec: b}
	if live != nil {
		job.JobID = newID("job")
		live.bindJob(job.JobID)
	}
	ch, err := c.dispatchJob(nodeID, job, label, itemOf(ctx))
	if err != nil {
		return nil, err
	}
	select {
	case res := <-ch:
		if res.Status != "succeeded" {
			if res.Error != nil {
				c.restBroken(nodeID, res.Error)
				return nil, res.Error
			}
			return nil, errors.New("inference " + res.Status)
		}
		var out InferenceOutput
		if err := json.Unmarshal(res.Output, &out); err != nil {
			return nil, err
		}
		tidyOutput(&out)
		if out.PromptTokens+out.OutputTokens > 0 { // before recordLocal, which saves both
			c.recordTokenUse(ctx, tokenUse{Calls: 1, In: out.PromptTokens, Cached: out.CachedTokens, Out: out.OutputTokens})
		}
		c.recordLocal(&out)
		c.recordCallSpeed(nodeID, &out, time.Time{})
		c.newBuildAnswered(nodeID)
		return &out, nil
	case <-ctx.Done():
		c.cancelJob(job.JobID)
		return nil, ctx.Err()
	}
}

// brokenRest is how long a node whose model server just failed a call gets no new one: until about its next status report.
const brokenRest = 5 * time.Second

// restBroken keeps new calls off a node whose model server just failed one. The node's last report still says that the model is
// ready, and a node that fails at once is always the free one: every waiting call went there and failed too.
func (c *Controller) restBroken(node string, e *ErrInfo) {
	switch e.Code {
	case "inference_unavailable", "model_missing", "model_hung":
	default:
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if until := time.Now().Add(brokenRest); c.peekLiveLocked(node).cooldown.Before(until) {
		c.liveLocked(node).cooldown = until
	}
}

// runExecJob runs a command on a node with the given input files.
func (c *Controller) runExecJob(ctx context.Context, nodeID string, argv []string, inputs []FileEntry, label string, timeout time.Duration) (*ExecOutput, string, error) {
	spec, _ := json.Marshal(ExecSpec{Argv: argv, Stream: true, Network: execNetwork(argv)})
	job := &JobDispatch{Kind: "exec", TimeoutS: int(timeout.Seconds()), Inputs: inputs, Spec: spec, CacheScope: cacheScopeOf(ctx)}
	ch, err := c.dispatchJob(nodeID, job, label, itemOf(ctx))
	if err != nil {
		return nil, "", err
	}
	select {
	case res := <-ch:
		if res.Status != "succeeded" {
			if res.Error != nil {
				return nil, res.Status, res.Error
			}
			return nil, res.Status, jobEndedErr(res.Status)
		}
		var out ExecOutput
		_ = json.Unmarshal(res.Output, &out)
		return &out, res.Status, nil
	case <-ctx.Done():
		c.cancelJob(job.JobID)
		return nil, "cancelled", ctx.Err()
	}
}

func (c *Controller) cancelJob(jobID string) {
	c.mu.Lock()
	j := c.jobs[jobID]
	var nc *nodeConn
	if j != nil {
		nc = c.peekLiveLocked(j.NodeID).conn
		j.stop = true
		j.srcs = nil // whoever wanted the result has gone, and may remove the files
	}
	c.mu.Unlock()
	if nc != nil {
		_ = nc.send("job.cancel", JobCancel{JobID: jobID, Reason: "task cancelled"})
	}
}

func inlineFile(path string, data []byte) FileEntry {
	sum := sha256.Sum256(data)
	return FileEntry{Path: path, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data)), Mode: "0644", InlineB64: base64.StdEncoding.EncodeToString(data)}
}

// orphanJobsLocked lists the jobs a reconnecting node reports as running
// that the controller does not track as running: after a controller restart
// nobody waits for their result. Caller holds c.mu.
func orphanJobsLocked(jobs map[string]*JobRec, running []string) []string {
	var out []string
	for _, id := range running {
		if j := jobs[id]; j == nil || !j.active() {
			out = append(out, id)
		}
	}
	return out
}
