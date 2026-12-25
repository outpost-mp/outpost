package main

import (
	"encoding/json"
	"testing"
	"time"
)

// What a job answered is kept with its record; a late or foreign answer changes nothing.
func TestJobAnswersReachTheRightJob(t *testing.T) {
	c := fuzzNodeController(t)
	result := func(node, job, output string) {
		b, _ := json.Marshal(JobResult{JobID: job, Status: "succeeded", Output: json.RawMessage(output)})
		c.handleNodeMessage(node, &Envelope{Type: "job.result", Body: b})
	}
	result("n", "j_other", `{"exit_code":0,"stdout_tail":"forged"}`)
	if j := c.jobs["j_other"]; j.Ended != nil || j.ExecOutput != nil {
		t.Errorf("a node ended another node's job: %+v", j)
	}
	result("n", "j_exec", `{"exit_code":3,"stdout_tail":"hello"}`)
	if j := c.jobs["j_exec"]; j.Ended == nil || j.ExecOutput == nil || j.ExecOutput.ExitCode != 3 || j.ExecOutput.StdoutTail != "hello" || j.Inference != nil {
		t.Errorf("a command: %+v", j)
	}
	result("n", "j_inf", `{"text":"hi","output_tokens":2}`)
	if j := c.jobs["j_inf"]; j.Ended == nil || j.Inference == nil || j.Inference.Text != "hi" || j.ExecOutput != nil {
		t.Errorf("a model's answer: %+v", j)
	}
	result("n", "j_exec", `{"exit_code":0,"stdout_tail":"again"}`)
	if j := c.jobs["j_exec"]; j.ExecOutput.ExitCode != 3 {
		t.Error("a second answer replaced the first")
	}
}

// A job is only given up when its node has been away for a minute; one on a connected node goes on however long.
func TestWhenAJobIsGivenUp(t *testing.T) {
	c := fuzzNodeController(t)
	c.liveLocked("n").conn = &nodeConn{}
	c.liveLocked("n").lastSeen = time.Now()
	c.liveLocked("other").lastSeen = time.Now().Add(-50 * time.Second)
	c.sweepOnce(time.Now())
	if c.jobs["j_exec"].Ended != nil || c.jobs["j_other"].Ended != nil {
		t.Fatalf("given up too early: %+v, %+v", c.jobs["j_exec"], c.jobs["j_other"])
	}
	c.liveLocked("other").lastSeen = time.Now().Add(-61 * time.Second)
	c.sweepOnce(time.Now())
	if j := c.jobs["j_other"]; j.Ended == nil || j.Status != "lost" {
		t.Errorf("a job on a node that is gone: %+v", j)
	}
	if c.jobs["j_exec"].Ended != nil {
		t.Error("the job on the connected node was given up")
	}
}

// One "update failed" message per node in ten minutes, however often the node reports it.
func TestUpdateFailuresAreToldNowAndThen(t *testing.T) {
	c := fuzzNodeController(t)
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, tc := range []struct {
		node  string
		after time.Duration
		want  bool
	}{{"n", 0, true}, {"n", time.Minute, false}, {"other", time.Minute, true}, {"n", updateNoteEvery - time.Second, false}, {"n", updateNoteEvery, true}, {"n", updateNoteEvery + time.Minute, false}} {
		if got := c.updateNoteDueLocked(tc.node, now.Add(tc.after)); got != tc.want {
			t.Errorf("step %d: %v, want %v", i+1, got, tc.want)
		}
	}
}

// Joining again is in the node's history.
func TestJoiningAgainIsInTheHistory(t *testing.T) {
	c := fuzzNodeController(t)
	key := randHex(32)
	c.nodes["n"].KeyHash = hashSecret("node", key)
	c.joinCodes["code"] = joinCode{Expires: time.Now().Add(time.Minute)}
	b, _ := json.Marshal(JoinRequest{Secret: "code", Hostname: "one", NodeID: "n", Proof: rejoinProof(key, "code", "n", c.fingerprint)})
	if w := post(c, c.handleJoin, "", string(b)); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if ev := c.nodeEventsStore().events["n"]; len(ev) != 1 || ev[0].Kind != "joined" {
		t.Errorf("history: %+v", ev)
	}
}
