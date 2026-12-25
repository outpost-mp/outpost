package main

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestRenderMetrics(t *testing.T) {
	c := &Controller{
		nodes: map[string]*NodeRec{"a": {ID: "a", Name: `we"ird`}, "b": {ID: "b", Name: "off"}},

		lives: withConns(hbLives(map[string]*Heartbeat{"a": {CPUPct: 12.5, GPUUtilPct: []int{40}, LoadedModel: "m", InferenceRdy: true, Agent: &ProcStats{Goroutines: 31, HeapBytes: 4096, Started: 1000}}}), map[string]*nodeConn{"a": {}}),
		tasks: map[string]*Task{"t": {Status: "running"}},
	}
	out := c.renderMetrics()
	for _, want := range []string{
		"outpost_nodes 2", "outpost_nodes_online 1",
		`outpost_tasks{status="running"} 1`,
		`outpost_node_up{node="we\"ird"} 1`, `outpost_node_up{node="off"} 0`,
		`outpost_node_cpu_percent{node="we\"ird"} 12.5`,
		`outpost_node_gpu_util_percent{node="we\"ird",gpu="0"} 40`,
		`outpost_node_model_loaded{node="we\"ird",model="m"} 1`,
		"outpost_controller_goroutines ", "outpost_controller_start_time_seconds ",
		`outpost_node_agent_goroutines{node="we\"ird"} 31`,
		`outpost_node_agent_heap_bytes{node="we\"ird"} 4096`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "# TYPE outpost_node_up "); n != 1 {
		t.Errorf("TYPE written %d times", n)
	}
	if strings.Contains(out, `node="off"} 12`) {
		t.Error("offline node reported heartbeat data")
	}
	if strings.Contains(out, "outpost_node_agent_resident_bytes") {
		t.Error("a number the node did not read is shown as 0")
	}
}

func TestReadProcStats(t *testing.T) {
	p := readProcStats()
	if p.Goroutines < 1 || p.HeapBytes == 0 || p.Started == 0 {
		t.Fatalf("empty reading: %+v", *p)
	}
	if runtime.GOOS != "linux" {
		return
	}
	if p.RSSBytes < 1<<20 || p.OpenFiles < 3 {
		t.Fatalf("Linux reading lacks memory or files: %+v", *p)
	}
	// Many files, since what earlier tests left behind may close a few meanwhile.
	const opened = 100
	for range opened {
		f, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
	}
	if q := readProcStats(); q.OpenFiles < p.OpenFiles+opened/2 {
		t.Errorf("%d opened files are not counted: %d then %d", opened, p.OpenFiles, q.OpenFiles)
	}
}

func TestProcStatsClean(t *testing.T) {
	(*ProcStats)(nil).clean() // older nodes send none
	p := &ProcStats{Goroutines: -4, OpenFiles: 1 << 60, HeapBytes: 1 << 63, Started: -1}
	p.clean()
	if p.Goroutines != 0 || p.OpenFiles > maxReportedCounter || p.HeapBytes > maxReportedBytes || p.Started != 0 {
		t.Errorf("out of range after clean: %+v", *p)
	}
}

// The sample is what an alert on a full disk goes by.
func TestMetricsKeepTheDiskSampleOnAFullDisk(t *testing.T) {
	old := diskFreeNow.get()
	f := func(string) uint64 { return 0 } // what the system says once only the blocks kept for root are left
	diskFreeNow.p.Store(&f)
	defer diskFreeNow.p.Store(&old)
	if out := testController(t).renderMetrics(); !strings.Contains(out, "outpost_controller_disk_free_bytes 0") {
		t.Error("no sample")
	}
}
