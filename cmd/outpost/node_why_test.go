package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func history(c *Controller, id string) []nodeEvent {
	e := c.nodeEventsStore()
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]nodeEvent(nil), e.events[id]...)
}

func lastOf(t *testing.T, c *Controller, id, kind string) nodeEvent {
	t.Helper()
	list := history(c, id)
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Kind == kind {
			return list[i]
		}
	}
	t.Fatalf("no %q in %+v", kind, list)
	return nodeEvent{}
}

func heartbeat(t *testing.T, c *Controller, id string, hb Heartbeat) {
	t.Helper()
	b, _ := json.Marshal(hb)
	c.handleNodeMessage(id, &Envelope{Type: "node.heartbeat", Body: b})
}

// A node that drops out over a real connection leaves its last report in the history.
func TestDropKeepsLastReport(t *testing.T) {
	c, key := hubController(t)
	connectAndDrop(t, c, key, func(conn *websocket.Conn) {
		b, _ := newEnvelope("node.heartbeat", Heartbeat{RAMUsedBytes: 98, RAMTotalBytes: 100, SwapUsedBytes: 1 << 30, LoadedModel: "qwen", InferenceBusy: 1})
		_ = conn.Write(context.Background(), websocket.MessageText, b)
		// Drop only once the controller has the report: on Windows an abrupt close throws away what is still unread.
		for end := time.Now().Add(testPatience); ; time.Sleep(5 * time.Millisecond) {
			c.mu.Lock()
			got := c.peekLiveLocked("n1").hb != nil
			c.mu.Unlock()
			if got {
				return
			}
			if time.Now().After(end) {
				t.Error("the controller never got the report")
				return
			}
		}
	}, 0)
	ev := lastOf(t, c, "n1", "disconnected")
	if !strings.Contains(ev.Text, "nearly out of memory") || !strings.HasPrefix(ev.Text, "Connection lost: it was cut") {
		t.Errorf("event %+v", ev)
	}
	for _, want := range []string{"RAM 98%", "1.0 GB swapped out", "1 answer running on qwen"} {
		if !strings.Contains(ev.Detail, want) {
			t.Errorf("detail %q lacks %q", ev.Detail, want)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if w := c.peekLiveLocked("n1").why; w.drops[dropClosed] != 1 || !strings.Contains(w.lastDrop, "nearly out of memory") {
		t.Errorf("counts %+v", w)
	}
}

func TestPlannedDropIsCountedApart(t *testing.T) {
	c, key := hubController(t)
	connectAndDrop(t, c, key, nil, websocket.StatusServiceRestart)
	c.mu.Lock()
	defer c.mu.Unlock()
	if w := c.peekLiveLocked("n1").why; w.drops[dropPlanned] != 1 || w.drops[dropClosed] != 0 || w.lastDrop != "" {
		t.Errorf("counts %+v", w)
	}
}

func TestMarkDrop(t *testing.T) {
	now := time.Now()
	c := &Controller{nodes: map[string]*NodeRec{"n": {ID: "n"}},
		lives: map[string]*nodeLive{"n": {lastSeen: now.Add(-31 * time.Second), hb: &Heartbeat{CPUPct: 50, recv: now.Add(-time.Hour)}}}}
	nc := &nodeConn{since: now.Add(-time.Minute)}
	c.markDropLocked("n", nc, dropTimeout, now)
	if nc.drop.text != "Connection lost: no heartbeat for 31s" || nc.drop.detail != "" { // the report is older than this connection
		t.Errorf("timeout: %+v", nc.drop)
	}
	c.markDropLocked("n", nc, dropClosed, now)
	if nc.drop.reason != dropTimeout {
		t.Error("a second reason replaced the first")
	}
	nc = &nodeConn{since: now.Add(-time.Minute)}
	c.markDropLocked("n", nc, dropReplaced, now)
	if !nc.drop.at.Equal(c.peekLiveLocked("n").lastSeen) {
		t.Errorf("replaced: at %v", nc.drop.at)
	}
}

func TestAwaySaysWhatRestarted(t *testing.T) {
	now := time.Now()
	for _, x := range []struct {
		name  string
		h     Hello
		slept bool
		want  string
	}{
		{"machine", Hello{RunID: "new", UptimeS: 20, MachineUptimeS: 60}, false, "the machine restarted"},
		{"program", Hello{RunID: "new", UptimeS: 20, MachineUptimeS: 9000}, false, "Outpost restarted there"},
		{"program, machine unknown", Hello{RunID: "new", UptimeS: 20}, false, "Outpost restarted there"},
		{"network", Hello{RunID: "old", UptimeS: 8000, MachineUptimeS: 9000}, false, "kept running"},
		{"suspended", Hello{RunID: "old", UptimeS: 20, MachineUptimeS: 9000}, false, "kept running"},
		{"old node", Hello{}, false, "back after 5m0s"},
		{"slept", Hello{UptimeS: 8000}, true, ""},
	} {
		c := &Controller{lives: map[string]*nodeLive{"n": {lastSeen: now.Add(-5 * time.Minute)}}}
		c.whyLocked("n").runID = "old"
		if got := c.awayLocked("n", &x.h, x.slept, now); !strings.Contains(got, x.want) || (x.want == "") != (got == "") {
			t.Errorf("%s: %q, want %q", x.name, got, x.want)
		}
	}
	// A restart asked for in the web UI: the old connection closes last, so the new run is older than the gap.
	quick := &Controller{lives: map[string]*nodeLive{"n": {lastSeen: now.Add(-100 * time.Millisecond)}}}
	quick.whyLocked("n").runID = "old"
	if got := quick.awayLocked("n", &Hello{RunID: "new", UptimeS: 1, MachineUptimeS: 9000}, false, now); !strings.Contains(got, "Outpost restarted there") {
		t.Errorf("quick restart: %q", got)
	}
	// The controller restarted: it was the one away.
	c := &Controller{}
	if got := c.awayLocked("n", &Hello{UptimeS: 5}, false, now); got != "" {
		t.Errorf("after a controller restart: %q", got)
	}
}

func TestCrashAndMemoryEvents(t *testing.T) {
	defer func(d time.Duration) { troubleEvery = d }(troubleEvery)
	troubleEvery = 0
	c, _ := hubController(t)
	c.mu.Lock()
	c.whyLocked("n1").runID = "first"
	c.mu.Unlock()
	heartbeat(t, c, "n1", Heartbeat{OOMKills: 7, ServerCrashes: 2, LastCrash: "old news"})
	if h := history(c, "n1"); len(h) != 0 {
		t.Fatalf("counts from before the controller started were reported: %+v", h)
	}
	heartbeat(t, c, "n1", Heartbeat{OOMKills: 7, ServerCrashes: 3, LastCrash: "qwen: exit status 1"})
	if ev := lastOf(t, c, "n1", "crash"); ev.Text != "The model server crashed" || ev.Error != "qwen: exit status 1" {
		t.Errorf("crash: %+v", ev)
	}
	heartbeat(t, c, "n1", Heartbeat{OOMKills: 8, ServerCrashes: 4, LastCrash: "qwen: signal: killed", RAMUsedBytes: 99, RAMTotalBytes: 100})
	if ev := lastOf(t, c, "n1", "out_of_memory"); !strings.Contains(ev.Text, "stopped the model server") || !strings.Contains(ev.Detail, "RAM 99%") {
		t.Errorf("memory: %+v", ev)
	}
	heartbeat(t, c, "n1", Heartbeat{OOMKills: 8, ServerCrashes: 4})
	if h := history(c, "n1"); len(h) != 2 {
		t.Errorf("an unchanged count was reported again: %+v", h)
	}

	// Outpost itself was killed: its own counter starts again, the machine's goes on.
	c.mu.Lock()
	c.liveLocked("n1").lastSeen = time.Now().Add(-time.Minute)
	c.awayLocked("n1", &Hello{RunID: "second", UptimeS: 5, MachineUptimeS: 9000}, false, time.Now())
	c.mu.Unlock()
	heartbeat(t, c, "n1", Heartbeat{OOMKills: 9, ServerCrashes: 1, LastCrash: "again"})
	c.mu.Lock()
	w := c.peekLiveLocked("n1").why
	if w.oomTotal != 2 || w.crashTotal != 3 {
		t.Errorf("totals %d %d, want 2 3", w.oomTotal, w.crashTotal)
	}
	// The machine restarted: both start again, and nothing is new.
	c.liveLocked("n1").lastSeen = time.Now().Add(-time.Minute)
	c.awayLocked("n1", &Hello{RunID: "third", UptimeS: 5, MachineUptimeS: 20}, false, time.Now())
	c.mu.Unlock()
	heartbeat(t, c, "n1", Heartbeat{OOMKills: 10})
	c.mu.Lock()
	defer c.mu.Unlock()
	if w.oomTotal != 2 {
		t.Errorf("after a reboot: total %d, want 2", w.oomTotal)
	}
}

// An update from a version without these counts must not report every kill since the machine started, and the
// same run coming back must not have its crashes counted again.
func TestCountsNeedAStartingPoint(t *testing.T) {
	c, _ := hubController(t)
	again := func(h Hello) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.liveLocked("n1").lastSeen = time.Now().Add(-time.Hour)
		c.awayLocked("n1", &h, false, time.Now())
	}
	again(Hello{})
	heartbeat(t, c, "n1", Heartbeat{})
	again(Hello{RunID: "a", UptimeS: 5, MachineUptimeS: 9000})
	heartbeat(t, c, "n1", Heartbeat{OOMKills: 4, ServerCrashes: 3})
	again(Hello{RunID: "a", UptimeS: 60, MachineUptimeS: 9000})
	heartbeat(t, c, "n1", Heartbeat{OOMKills: 4, ServerCrashes: 3})
	if h := history(c, "n1"); len(h) != 0 {
		t.Errorf("reported as new: %+v", h)
	}
}

// A burst makes one entry; the rest is added to the next.
func TestTroubleIsNotAFlood(t *testing.T) {
	c, _ := hubController(t)
	for i := range 5 {
		heartbeat(t, c, "n1", Heartbeat{ServerCrashes: i, LastCrash: "x\r\n2026/01/01 forged"})
	}
	if h := history(c, "n1"); len(h) != 1 {
		t.Errorf("entries: %+v", h)
	}
	c.mu.Lock()
	c.peekLiveLocked("n1").why.troubled = time.Now().Add(-time.Hour)
	c.mu.Unlock()
	heartbeat(t, c, "n1", Heartbeat{ServerCrashes: 4})
	if ev := lastOf(t, c, "n1", "crash"); ev.Text != "The model server crashed 3 times" {
		t.Errorf("held back: %+v", ev)
	}
	if s := c.nodeHistoryText(map[string]string{"n1": "box"}); strings.Contains(s, "\r") || strings.Count(s, "\n") != 4 {
		t.Errorf("one line for each entry: %q", s)
	}
}

func TestJobResultsCountedOnce(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{"n": {ID: "n"}}}
	j := &JobRec{ID: "j", NodeID: "n", Kind: "exec"}
	c.finishJobLocked(j, "failed", nil)
	c.finishJobLocked(j, "failed", nil)
	c.finishJobLocked(&JobRec{ID: "k", NodeID: "n", Kind: "exec"}, "x\"} 1\nmade_up", nil)
	c.finishJobLocked(&JobRec{ID: "l", NodeID: "gone", Kind: "exec"}, "failed", nil)
	if got := c.peekLiveLocked("n").why.jobs; got[[2]string{"exec", "failed"}] != 1 || got[[2]string{"exec", "other"}] != 1 || len(got) != 2 {
		t.Errorf("counts %v", got)
	}
	if c.peekLiveLocked("gone").why != nil {
		t.Error("a node without a record is counted")
	}
}

func TestHistoryKeepsTimeOrder(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	c.recordNodeEvent("n", "load", "a", "")
	c.recordNodeEvent("n", "connected", "b", "")
	c.recordNodeEventAt("n", nodeEvent{T: time.Now().Add(-time.Minute), Kind: "disconnected", Text: "late news"})
	if h := history(c, "n"); len(h) != 3 || h[0].Kind != "disconnected" || h[2].Text != "b" {
		t.Errorf("order: %+v", h)
	}
	if s := c.nodeHistoryText(map[string]string{"n": "box"}); !strings.Contains(s, "box (n)") || strings.Index(s, "late news") < strings.Index(s, " b") {
		t.Errorf("text, newest first:\n%s", s)
	}
}

func TestOfflineNotificationSaysWhy(t *testing.T) {
	c := &Controller{}
	c.notifyNodeOffline("box", "No heartbeat for 31s; the machine was nearly out of memory")
	for range 100 {
		c.nt.mu.Lock()
		got := append([]Notification(nil), c.nt.recent...)
		c.nt.mu.Unlock()
		if len(got) == 1 {
			if got[0].Message != "box has been offline for 5 minutes. No heartbeat for 31s; the machine was nearly out of memory." {
				t.Errorf("message %q", got[0].Message)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no notification")
}

func TestNodeSideRecords(t *testing.T) {
	if got := parseOOMKills("nr_free_pages 5\noom_kill 12\noom_kill_x 9\n"); got != 12 {
		t.Errorf("oom kills %d", got)
	}
	proc, _ := uptimes()
	if proc < 1 {
		t.Errorf("uptime %d", proc)
	}
	n := &Node{}
	n.noteLink(false, errors.New("first try"))
	if n.linkStory() != "first try" {
		t.Errorf("story %q", n.linkStory())
	}
	n.noteLink(true, errors.New("read: EOF"))
	n.noteLink(false, errors.New("no route"))
	if s := n.linkStory(); !strings.HasPrefix(s, "read: EOF; then, trying again: no route") {
		t.Errorf("story %q", s)
	}
	n.noteLink(true, errors.New("cut again"))
	if n.linkStory() != "cut again" {
		t.Errorf("story %q", n.linkStory())
	}
	n.noteCrash("a")
	n.noteCrash("b")
	if n.crashes != 2 || n.lastCrash != "b" {
		t.Errorf("crashes %d %q", n.crashes, n.lastCrash)
	}
}

func TestReportedUptimesAreBounded(t *testing.T) {
	h := Hello{UptimeS: 1 << 62, MachineUptimeS: -5, LinkStory: strings.Repeat("x", 1<<20)}
	h.clean()
	if h.UptimeS != maxReportedUptimeS || h.MachineUptimeS != 0 || len(h.LinkStory) != maxReportedText {
		t.Errorf("%d %d %d", h.UptimeS, h.MachineUptimeS, len(h.LinkStory))
	}
}

func TestMetricsForTrouble(t *testing.T) {
	now := time.Now()
	c := &Controller{
		nodes: map[string]*NodeRec{"a": {ID: "a", Name: "box", Hello: &Hello{AgentVersion: "1.2.3", OS: "linux", Arch: "arm64"}}, "b": {ID: "b", Name: "box"}, "g": {ID: "g", Name: "gone"}},

		lives: withConns(map[string]*nodeLive{"g": {lastSeen: time.Unix(1700000000, 0)},
			"a": {clockSkew: 1500 * time.Millisecond, hasSkew: true, hb: &Heartbeat{RAMUsedBytes: 7987654321, SwapUsedBytes: 4096, recv: now, Storage: &StorageUse{DiskFree: 5, DiskTotal: 9}, LlamaError: "x"}},
			"b": {hb: &Heartbeat{}}}, map[string]*nodeConn{"a": {}, "b": {}}),
	}
	w := c.whyLocked("g")
	w.drops[dropTimeout], w.oomTotal, w.crashTotal, w.loadFailures, w.calls, w.firstToken = 3, 1, 2, 4, 5, 2.5
	w.jobs[[2]string{"exec", "failed"}] = 6
	c.whyLocked("a").booted = time.Unix(1700000001, 0)
	out := c.renderMetrics()
	for _, want := range []string{
		`outpost_node_up{node="box (a)"} 1`, `outpost_node_up{node="box (b)"} 1`, // same name, still two series
		`outpost_node_info{node="box (a)",version="1.2.3",platform="linux/arm64"} 1`,
		`outpost_node_ram_used_bytes{node="box (a)"} 7.987654321e+09`, // every digit
		`outpost_node_swap_used_bytes{node="box (a)"} 4096`, `outpost_node_disk_free_bytes{node="box (a)"} 5`,
		`outpost_node_clock_skew_seconds{node="box (a)"} 1.5`, `outpost_node_model_error{node="box (a)"} 1`,
		`outpost_node_boot_time_seconds{node="box (a)"} 1.700000001e+09`,
		`outpost_node_last_seen_timestamp_seconds{node="gone"} 1.7e+09`,
		`outpost_node_disconnects_total{node="gone",reason="timeout"} 3`, `outpost_node_disconnects_total{node="gone",reason="closed"} 0`,
		`outpost_node_out_of_memory_total{node="gone"} 1`, `outpost_node_model_server_crashes_total{node="gone"} 2`,
		`outpost_node_load_failures_total{node="gone"} 4`, `outpost_node_jobs_total{node="gone",kind="exec",result="failed"} 6`,
		`outpost_node_model_calls_total{node="gone"} 5`, `outpost_node_first_token_seconds_total{node="gone"} 2.5`,
		"outpost_controller_start_time_seconds ", "outpost_controller_lock_wait_seconds ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// The format wants every sample of a metric in one block and no sample twice.
	seen, prev := map[string]bool{}, ""
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		key := line[:strings.LastIndex(line, " ")]
		name, _, _ := strings.Cut(key, "{")
		if seen[key] || (name != prev && seen["#"+name]) {
			t.Errorf("repeated or split: %s", line)
		}
		seen[key], seen["#"+name], prev = true, true, name
	}
}
