package main

import (
	"slices"
	"testing"
)

func TestMeasuredAs(t *testing.T) {
	for name, want := range map[string]string{
		"qwen4-35b-a3b-q4km": "qwen4-35b-a3b", "qwen4-35b-a3b-iq2m": "qwen4-35b-a3b", "unsloth/Qwen4-35B-A3B-UD-Q4_K_M.gguf": "qwen4-35b-a3b", "qwen4-35b-a3b": "qwen4-35b-a3b",
		"qwen3-coder-next-q4km": "qwen3-coder-next", "Qwen3-Coder-Next-GGUF": "qwen3-coder-next", "qwen3-coder-next-80b-a3b-q4km": "qwen3-coder-next",
		"qwen3.6-35b-a3b-q4km": "qwen3.6-35b-a3b",
		// not what was measured
		"qwen4-35b-a3b-uncensored-heretic-q4km": "", "qwen3.6-27b-q4km": "", "Qwen3-Coder-30B-A3B-Instruct-Q4_K_M": "", "my-qwen4-35b-a3b-q4km": "", "gpt-oss-120b-mxfp4": "", "": "",
	} {
		got := ""
		if m := measuredAs(name); m != nil {
			got = m.base
		}
		if got != want {
			t.Errorf("%q is %q, want %q", name, got, want)
		}
	}
}

// The catalog's own builds: the measured models stand in the order of their results, and that order has to be one line
// together with models nobody measured, whatever is loaded.
func TestPlannerWeightsFollowTheResults(t *testing.T) {
	size := map[string]int64{}
	for _, m := range modelCatalog {
		size[m.ID] = m.Bytes
	}
	order := []string{"gpt-oss-120b-mxfp4", "qwen4-35b-a3b-q4km", "qwen3.6-35b-a3b-q4km", "qwen3-coder-next-q4km", "qwen3-coder-30b-a3b-q4km", "qwen3.5-9b-q4km"}
	for i, id := range order {
		if size[id] == 0 {
			t.Fatalf("%s is not in the catalog", id)
		}
		if i > 0 && plannerWeight(order[i-1], size[order[i-1]]) <= plannerWeight(id, size[id]) {
			t.Errorf("%s does not go before %s", order[i-1], id)
		}
	}
	for i := 1; i < len(measuredPlanners); i++ {
		a, b := measuredPlanners[i-1], measuredPlanners[i]
		if a.right*b.done < b.right*a.done {
			t.Errorf("%s is listed before %s with a worse result", a.base, b.base)
		}
	}
}

func TestAutoPlansWithTheBestPlannerNotTheBiggest(t *testing.T) {
	hb := func(model string) *Heartbeat { return &Heartbeat{InferenceRdy: true, LoadedModel: model} }
	c := &Controller{
		lives: withConns(hbLives(map[string]*Heartbeat{"a": hb("qwen3-coder-next-q4km"), "b": hb("qwen4-35b-a3b-q4km"), "c": hb("qwen3.5-9b-q4km")}), map[string]*nodeConn{"a": {}, "b": {}, "c": {}}),
		models: map[string]*ModelRec{"qwen3-coder-next-q4km": {Files: []ModelFile{{Bytes: 49 << 30}}}, "qwen4-35b-a3b-q4km": {Files: []ModelFile{{Bytes: 34 << 30}}},
			"qwen3.5-9b-q4km": {Files: []ModelFile{{Bytes: 6 << 30}}}},
		nodes: map[string]*NodeRec{},
	}
	if p, err := c.autoPlanner(); err != nil || p != "node:b" {
		t.Errorf("Auto took %q, %v", p, err)
	}
	if got := c.workerNodes(); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("the order of workers changed too: %v", got)
	}
}
