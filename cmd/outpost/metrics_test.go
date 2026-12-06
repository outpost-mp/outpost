package main

import (
	"strings"
	"testing"
)

func TestRenderMetrics(t *testing.T) {
	c := &Controller{
		nodes:  map[string]*NodeRec{"a": {ID: "a", Name: `we"ird`}, "b": {ID: "b", Name: "off"}},
		conns:  map[string]*nodeConn{"a": {}},
		lastHB: map[string]*Heartbeat{"a": {CPUPct: 12.5, GPUUtilPct: []int{40}, LoadedModel: "m", InferenceRdy: true}},
		tasks:  map[string]*Task{"t": {Status: "running"}},
	}
	out := c.renderMetrics()
	for _, want := range []string{
		"outpost_nodes 2", "outpost_nodes_online 1",
		`outpost_tasks{status="running"} 1`,
		`outpost_node_up{node="we\"ird"} 1`, `outpost_node_up{node="off"} 0`,
		`outpost_node_cpu_percent{node="we\"ird"} 12.5`,
		`outpost_node_gpu_util_percent{node="we\"ird",gpu="0"} 40`,
		`outpost_node_model_loaded{node="we\"ird",model="m"} 1`,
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
}
