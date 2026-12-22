package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

// nodeMsgTypes are the messages a node may send after its hello (handleNodeMessage).
var nodeMsgTypes = []string{
	"node.heartbeat", "node.hello_update", "job.output", "job.result", "node.op_status",
	"node.update_status", "ws.closed", "node.answer", "node.repin_ack", "node.unknown",
}

// fuzzNodeController is a controller with one connected node "n", three jobs sent to it and one job of
// another node, as far as the message handler and the state view need it.
func fuzzNodeController(t *testing.T) *Controller {
	c := &Controller{
		dataDir: t.TempDir(),
		nodes:   map[string]*NodeRec{}, conns: map[string]*nodeConn{},
		lastHB: map[string]*Heartbeat{}, lastSeen: map[string]time.Time{},
		tokens: map[string]time.Time{}, usedTok: map[string]usedToken{}, sessions: map[sessKey]time.Time{}, sessMeta: map[sessKey]sessionMeta{}, loginFails: map[string][]time.Time{},
		jobs: map[string]*JobRec{}, updates: map[string]*UpdateStatus{},
		waiters: map[string]chan *JobResult{}, nodeOps: map[string]*nodeOpView{},
		pipelines: map[string]*pipeline{}, reserved: map[string]int{}, cooldown: map[string]time.Time{}, restarts: map[string]time.Time{}, poolStale: map[string]time.Time{},
		resumeWake: make(chan struct{}, 1),
		models:     map[string]*ModelRec{}, projects: map[string]*Project{}, tasks: map[string]*Task{},
	}
	c.nodes["n"] = &NodeRec{ID: "n", Name: "one", Hello: &Hello{NodeID: "n", Hostname: "one", OS: "linux", Arch: "amd64", AgentVersion: Version}}
	c.nodes["other"] = &NodeRec{ID: "other", Name: "two", Hello: &Hello{NodeID: "other", Hostname: "two"}}
	c.jobs["j_exec"] = &JobRec{ID: "j_exec", NodeID: "n", Kind: "exec", Status: "dispatched"}
	c.jobs["j_inf"] = &JobRec{ID: "j_inf", NodeID: "n", Kind: "inference", Status: "running"}
	c.jobs["j_other"] = &JobRec{ID: "j_other", NodeID: "other", Kind: "exec", Status: "running"}
	return c
}

// FuzzNodeMessage gives the controller broken and hostile messages from a joined node. A node holds a key,
// but it is still another machine: whatever it sends, the controller must not crash, must leave other
// nodes' jobs alone, and must still be able to draw the cluster for the web UI afterwards (one number
// that cannot be written as JSON used to be enough to blank every page).
func FuzzNodeMessage(f *testing.F) {
	typ := func(s string) uint8 {
		for i, x := range nodeMsgTypes {
			if x == s {
				return uint8(i)
			}
		}
		panic(s)
	}
	seed := func(kind string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(typ(kind), b)
	}
	until := time.Unix(1_800_000_000, 0)
	seed("node.heartbeat", Heartbeat{CPUPct: 12.5, RAMUsedBytes: 4 << 30, RAMTotalBytes: 16 << 30, GPUUtilPct: []int{40}, GPUTempC: []int{61},
		VRAMUsedBytes: []uint64{2 << 30}, RunningJobs: []string{"j_inf"}, LoadedModel: "m", InferenceRdy: true, PowerW: 80,
		PausedUntil: &until, Storage: &StorageUse{Models: 1 << 30, Total: 2 << 30, DiskFree: 1 << 40, DiskTotal: 2 << 40}})
	seed("node.hello_update", Hello{Hostname: "one", OS: "linux", Arch: "amd64", AgentVersion: Version, Protocol: []int{ProtocolVersion},
		GPUs: []GPUInfo{{}}, Models: []ModelInfo{{Name: "m", Bytes: 7}}, RunningJobs: []string{"j_exec"}})
	seed("job.output", JobOutput{JobID: "j_exec", Seq: 1, Stream: "stdout", Data: "hello"})
	seed("job.output", JobOutput{JobID: "j_other", Seq: 1, Stream: "stdout", Data: "not mine"})
	seed("job.result", JobResult{JobID: "j_exec", Status: "succeeded", Output: json.RawMessage(`{"exit_code":0}`)})
	seed("job.result", JobResult{JobID: "j_inf", Status: "failed", Output: json.RawMessage(`{"text":"x"}`)})
	seed("job.result", JobResult{JobID: "j_other", Status: "succeeded"})
	seed("node.op_status", OpStatus{Op: "model.load", Target: "m", State: "failed", Error: "no memory"})
	seed("node.update_status", UpdateStatus{Version: "9.9.9", State: "failed", Error: "x"})
	seed("ws.closed", WSClosed{WorkspaceID: "ws_j_exec"})
	seed("node.answer", AskAnswer{Req: "r1"})
	f.Add(typ("node.heartbeat"), []byte(`{"cpu_pct":1e308,"ram_used_bytes":18446744073709551615,"ram_total_bytes":1,"power_w":-1e308,"gpu_util_pct":[2147483647,-5],"gpu_temp_c":[-2147483648],"vram_used_bytes":[18446744073709551615],"inference_busy":-9,"models_bytes":-1,"storage":{"total":-9223372036854775808,"disk_total":0}}`))
	f.Add(typ("node.hello_update"), []byte(`{"hostname":"\u0000\n<b>","gpus":[{}],"models":[{"name":"","bytes":-1}],"protocol":[-1],"runtime":{},"peer":{},"gpu_check":{}}`))
	f.Add(typ("job.result"), []byte(`{"job_id":"j_exec","status":"","output":null}`))
	f.Add(typ("node.heartbeat"), []byte(`null`))
	f.Add(typ("node.heartbeat"), []byte(`[]`))

	f.Fuzz(func(t *testing.T, kind uint8, body []byte) {
		c := fuzzNodeController(t)
		env := &Envelope{Type: nodeMsgTypes[int(kind)%len(nodeMsgTypes)], Body: body}
		c.handleNodeMessage("n", env)
		c.handleNodeMessage("n", env) // a repeat must be as harmless: nodes resend after a reconnect

		c.mu.Lock()
		other := c.jobs["j_other"]
		if other.Status != "running" || other.Result != nil || len(other.Chunks) != 0 || other.Cleaned != nil {
			t.Fatalf("node n changed another node's job: %+v", other)
		}
		for id, j := range c.jobs {
			if j.OutBytes < 0 || j.OutBytes > maxJobOutputBytes {
				t.Fatalf("job %s holds %d bytes of output", id, j.OutBytes)
			}
		}
		if h := c.nodes["n"].Hello; h == nil || h.NodeID != "n" {
			t.Fatalf("the node's record lost its id: %+v", h)
		}
		c.mu.Unlock()

		if b := c.stateJSON(&User{ID: "u_admin", Name: "admin", Role: "admin"}); len(b) < 10 {
			t.Fatalf("the cluster state could not be encoded after %s %s", env.Type, body)
		}
		rec := httptest.NewRecorder()
		c.handleNodeHistory(rec, httptest.NewRequest("GET", "/api/nodes/history", nil))
		if rec.Code != 200 || !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("node history broke after %s %s: %d %s", env.Type, body, rec.Code, rec.Body.String())
		}
	})
}
