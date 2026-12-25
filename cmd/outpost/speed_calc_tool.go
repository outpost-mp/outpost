package main

import (
	"fmt"
	"strings"
)

// estimate_speed: the chat tool in front of calcSpeed (speed_calc.go). The model names a model and
// hardware; the numbers come from code, never from the model's memory.

const estimateSpeedDesc = "Calculates how fast a model generates (tokens/s) and whether it fits in memory, for a cluster node or for hardware the person names. Use when: asked how fast a model would run, even on a machine outside the cluster. Not for: what is loaded now (use cluster_status). Report its numbers and the bandwidth it assumed; never state a speed yourself."

func num(a map[string]any, k string) float64 {
	switch v := a[k].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case string:
		var f float64
		fmt.Sscan(strings.TrimSpace(v), &f)
		return f
	}
	return 0
}

var estimateSpeedDef = agentTool{Name: "estimate_speed", Description: estimateSpeedDesc,
	Params: objSchema(nil, map[string]any{
		"model":           str("model name as the person wrote it, e.g. qwen3.6 35b-a3b (optional when size_gb is given)"),
		"node":            str("cluster node name (optional): uses its memory and measured speed"),
		"bandwidth_gbs":   map[string]any{"type": "number", "description": "memory bandwidth in GB/s of hardware that is not a cluster node: from the person or a web look-up; say where you got it"},
		"memory_gb":       map[string]any{"type": "number", "description": "memory in GB the model may use on that hardware (optional)"},
		"size_gb":         map[string]any{"type": "number", "description": "file size in GB of a model that is in neither the library nor the catalog (use it with active_gb or active_params_b and total_params_b for a mixture of experts)"},
		"active_gb":       map[string]any{"type": "number", "description": "GB read per token, for a mixture-of-experts model not in the catalog (optional)"},
		"active_params_b": map[string]any{"type": "number", "description": "active parameters in billions, e.g. 3 for a 35B-A3B (optional)"},
		"total_params_b":  map[string]any{"type": "number", "description": "total parameters in billions (optional, with active_params_b)"},
		"context_tokens":  map[string]any{"type": "integer", "description": "context size to leave room for (optional, default 8192)"},
	})}

// modelSpeedInfo finds a model's size and active cost from the library, then the catalog.
func (c *Controller) modelSpeedInfo(name string) (label string, file int64, shape *ModelShape, ctx int, why string) {
	if m, _ := c.findReadyModel(name); m != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		return modelName(m), m.BytesTotal, pickShape(m.Shape, c.catShapes[m.Name]), m.Ctx, ""
	}
	want := strings.ToLower(strings.TrimSpace(name))
	norm := func(s string) string {
		return strings.NewReplacer(" ", "", "-", "", "_", "", ".", "").Replace(strings.ToLower(s))
	}
	var hits []CatalogEntry
	for _, e := range catalogNow() {
		if e.Embedding || e.Speech || e.Rerank || e.Decision {
			continue
		}
		if strings.ToLower(e.ID) == want || strings.ToLower(e.Label) == want {
			hits = []CatalogEntry{e}
			break
		}
		if strings.Contains(norm(e.ID+e.Label), norm(want)) {
			hits = append(hits, e)
		}
	}
	if len(hits) == 0 {
		return "", 0, nil, 0, "no library or catalog model matches \"" + name + "\". Give size_gb (and active_gb for a mixture of experts) instead."
	}
	if len(hits) > 1 {
		var n []string
		for _, e := range hits[:min(len(hits), 6)] {
			n = append(n, e.Label)
		}
		return "", 0, nil, 0, "several models match \"" + name + "\": " + strings.Join(n, "; ") + ". Ask which one."
	}
	e := hits[0]
	c.mu.Lock()
	defer c.mu.Unlock()
	return e.Label, e.Bytes, c.catShapes[e.ID], e.Ctx, ""
}

// estimateSpeedTool runs the tool. It reads only; nothing changes.
func (c *Controller) estimateSpeedTool(a map[string]any) (string, bool) {
	var in speedInput
	label := argStr(a, "model")
	var shape *ModelShape
	if gb := num(a, "size_gb"); gb > 0 {
		in.FileBytes = int64(gb * 1e9)
		if label == "" {
			label = fmt.Sprintf("a %.1f GB model", gb)
		}
	} else {
		l, file, s, ctx, why := c.modelSpeedInfo(label)
		if why != "" {
			return why, false
		}
		label, in.FileBytes, shape, in.Ctx = l, file, s, ctx
	}
	if n := int(num(a, "context_tokens")); n > 0 {
		in.Ctx = n
	}
	// Active bytes: the header when known, else what the person gave, else the name.
	switch {
	case shape != nil && shape.ActiveFrac > 0 && (shape.ActiveFrac < 1 || shape.WeightBytes > 0):
		in.ActiveBytes, in.Sparse = shape.ActiveBytes(in.FileBytes), shape.ExpertBytes > 0
		in.ActiveNote = fmt.Sprintf("%.0f%% of the weights are read per token, from the model's header", shape.ActiveFrac*100)
	case num(a, "active_gb") > 0 && num(a, "active_gb")*1e9 < float64(in.FileBytes):
		in.ActiveBytes, in.Sparse = int64(num(a, "active_gb")*1e9), true
		in.ActiveNote = "active size as given"
	case num(a, "active_params_b") > 0 && num(a, "total_params_b") > num(a, "active_params_b"):
		f := num(a, "active_params_b") / num(a, "total_params_b")
		in.ActiveBytes, in.Sparse = int64(float64(in.FileBytes)*f), true
		in.ActiveNote = fmt.Sprintf("%.0f%% of the parameters are active, as given", f*100)
	default:
		if f, ok := activeFromName(label + " " + argStr(a, "model")); ok && shape == nil {
			in.ActiveBytes, in.Sparse = int64(float64(in.FileBytes)*f), true
			in.ActiveNote = fmt.Sprintf("about %.0f%% of the weights are active, read from the name; the header is not known yet, so this is rough", f*100)
		}
	}
	if shape != nil {
		ctx := in.Ctx
		if ctx <= 0 {
			ctx = 8192
		}
		in.NeedBytes = needOf("", in.FileBytes, ctx, shape).Total
	}
	// Hardware.
	if mem := num(a, "memory_gb"); mem > 0 {
		in.MemoryBytes = int64(mem * 1e9)
	}
	nodeName := argStr(a, "node")
	if nodeName != "" {
		id, why := c.findOnlineNode(nodeName)
		if id == "" {
			return why, false
		}
		if out, ok := c.speedOnNode(id, label, &in, a); out != "" {
			return out, ok
		}
	}
	if bw := num(a, "bandwidth_gbs"); bw > 0 && in.BenchTPS == 0 {
		in.BandwidthGB, in.BandwidthBy = bw, "given for this question"
	}
	r := calcSpeed(in)
	where := ""
	if nodeName != "" {
		where = " on " + nodeName
	}
	return r.text(label+where, in), r.OK
}

// speedOnNode fills the hardware part from a cluster node. It returns a finished answer when the
// node needs no further input (a CPU node with a measured memory read).
func (c *Controller) speedOnNode(id, label string, in *speedInput, a map[string]any) (string, bool) {
	c.mu.Lock()
	n := c.nodes[id]
	if n == nil || n.Hello == nil {
		c.mu.Unlock()
		return "", false
	}
	h, bench := n.Hello, n.Bench
	vram, ram, _ := n.loadableMemory()
	if in.MemoryBytes == 0 {
		// What the loader and the Models page count on (keepfree.go), so all three say the same about the fit.
		uv, ur := n.usableMemory(vram, ram)
		in.MemoryBytes, in.UsableBytes = ram, ur
		if vram > 0 {
			in.MemoryBytes, in.UsableBytes = vram, uv
		}
		in.UsableBytes = max(in.UsableBytes, 1) // a reserve that takes it all is not "not given"
	}
	var benchFile int64
	var benchShape *ModelShape
	if bench != nil {
		if m := c.models[bench.Model]; m != nil {
			benchFile, benchShape = m.BytesTotal, pickShape(m.Shape, c.catShapes[m.Name])
		} else {
			for _, e := range catalogNow() {
				if e.ID == bench.Model {
					benchFile, benchShape = e.Bytes, c.catShapes[e.ID]
					break
				}
			}
		}
	}
	c.mu.Unlock()
	name := c.nodeLabel(id)
	if bench != nil && benchFile >= minCalibrateBytes {
		if got := max(bench.GenTPS, bench.TokPerSec); got > 0 {
			bc := costOf(benchFile, benchShape)
			in.BenchTPS, in.BenchActive, in.BenchSparse, in.BenchModel = got, bc.Active, bc.Sparse, bench.Model
			return "", false // calcSpeed uses the measurement
		}
	}
	if vram == 0 && !isAppleSilicon(h) && h.MemBWGBs > 0 {
		cost := modelCost{Active: in.ActiveBytes, Sparse: in.Sparse}
		if cost.Active <= 0 {
			cost.Active = in.FileBytes
		}
		tps := estimateCPUTokPerSec(h, cost)
		r := speedResult{OK: true, Low: tps * (1 - calibratedSpread), High: tps * (1 + calibratedSpread),
			Basis: fmt.Sprintf("the memory read speed measured on %s (%.0f GB/s) x %.0f%% efficiency", name, h.MemBWGBs, cpuEfficiency*100)}
		if in.Sparse {
			r.Basis += fmt.Sprintf(", reading only the active experts (%.1f GB of %.1f GB per token)", float64(cost.Active)/1e9, float64(in.FileBytes)/1e9)
		}
		if in.MemoryBytes > 0 {
			r.Fit = calcSpeed(speedInput{FileBytes: in.FileBytes, NeedBytes: in.NeedBytes, ActiveBytes: in.ActiveBytes, Sparse: in.Sparse, BandwidthGB: 1, MemoryBytes: in.MemoryBytes, UsableBytes: in.UsableBytes, Ctx: in.Ctx}).Fit
		}
		return r.text(label+" on "+name, *in), true
	}
	if num(a, "bandwidth_gbs") <= 0 {
		return label + " on " + name + ": this node has no speed measurement for a GPU or unified-memory estimate. Run its benchmark in the Nodes page, or give bandwidth_gbs for it.", false
	}
	return "", false
}
