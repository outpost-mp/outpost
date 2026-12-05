package main

import (
	"encoding/json"
	"sync"
	"testing"
	"time"
)

// A node that still lends memory while pooling is off is told to stop. The message used to be
// logged with c.nodeLabel while c.mu was held, which froze the whole controller.
func TestHeartbeatFromLendingNodeDoesNotFreeze(t *testing.T) {
	c := chatController(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	hb, _ := json.Marshal(Heartbeat{LoadedModel: "m", RPCEndpoint: "192.0.2.10:50052"})
	done := make(chan struct{})
	go func() {
		c.handleNodeMessage("n", &Envelope{Type: "node.heartbeat", Body: hb})
		c.mu.Lock() // and the lock is free again afterwards
		//lint:ignore SA2001 taking the lock is the whole check
		c.mu.Unlock()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the heartbeat of a lending node, with pooling off, froze the controller")
	}
}

// Only the node a job was sent to may report on it.
func TestJobMessagesFromAnotherNodeAreIgnored(t *testing.T) {
	c := chatController(t)
	c.jobs["job_1"] = &JobRec{ID: "job_1", NodeID: "n", Kind: "exec", Status: "running"}
	res, _ := json.Marshal(JobResult{JobID: "job_1", Status: "succeeded"})
	out, _ := json.Marshal(JobOutput{JobID: "job_1", Stream: "stdout", Data: "forged"})
	c.handleNodeMessage("other", &Envelope{Type: "job.output", Body: out})
	c.handleNodeMessage("other", &Envelope{Type: "job.result", Body: res})
	c.mu.Lock()
	j := c.jobs["job_1"]
	status, chunks, result := j.Status, len(j.Chunks), j.Result
	c.mu.Unlock()
	if status != "running" || chunks != 0 || result != nil {
		t.Fatalf("another node changed the job: status %s, %d chunks, result %v", status, chunks, result)
	}
	c.handleNodeMessage("n", &Envelope{Type: "job.result", Body: res})
	c.mu.Lock()
	status = c.jobs["job_1"].Status
	c.mu.Unlock()
	if status != "succeeded" {
		t.Fatalf("the job's own node could not finish it: %s", status)
	}
}
