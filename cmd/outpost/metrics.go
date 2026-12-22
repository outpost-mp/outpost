package main

// GET /metrics: cluster state in the Prometheus text format, for Grafana and other monitors.
// It needs an admin session or a full-access API token (send it as "Authorization: Bearer ..."),
// because node names and model names are in it. It carries cluster totals and node states only:
// no chats, tasks, prompts or per-person data. Unlike /healthz it is not public.

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// promEscape escapes a label value as the text format requires.
func promEscape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

type promWriter struct {
	b    strings.Builder
	seen map[string]bool
}

// sample writes one line; help and type are written once per metric name.
func (p *promWriter) sample(name, typ, help string, labels string, v float64) {
	if p.seen == nil {
		p.seen = map[string]bool{}
	}
	if !p.seen[name] {
		p.seen[name] = true
		fmt.Fprintf(&p.b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	if labels != "" {
		labels = "{" + labels + "}"
	}
	fmt.Fprintf(&p.b, "%s%s %g\n", name, labels, v)
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// renderMetrics builds the whole page. Samples of one metric are written together, as the format asks.
func (c *Controller) renderMetrics() string {
	type row struct {
		name   string
		online bool
		hb     *Heartbeat
	}
	c.mu.Lock()
	var rows []row
	for id, n := range c.nodes {
		_, on := c.conns[id]
		rows = append(rows, row{n.Name, on, c.lastHB[id]})
	}
	tasks := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock() // never hold c.mu while taking a task's lock
	sort.Slice(rows, func(i, j int) bool { return rows[i].name < rows[j].name })

	byStatus := map[string]int{}
	for _, t := range tasks {
		t.mu.Lock()
		byStatus[t.Status]++
		t.mu.Unlock()
	}

	var p promWriter
	p.sample("outpost_info", "gauge", "Controller version.", `version="`+promEscape(Version)+`"`, 1)
	p.sample("outpost_controller_closing", "gauge", "1 while the controller is shutting down.", "", b2f(controllerClosing.Load()))
	p.procSamples("outpost_controller_", "the controller", []procRow{{"", readProcStats()}})
	online := 0
	for _, r := range rows {
		if r.online {
			online++
		}
	}
	p.sample("outpost_nodes", "gauge", "Nodes known to the controller.", "", float64(len(rows)))
	p.sample("outpost_nodes_online", "gauge", "Nodes connected now.", "", float64(online))
	statuses := make([]string, 0, len(byStatus))
	for s := range byStatus {
		statuses = append(statuses, s)
	}
	sort.Strings(statuses)
	for _, s := range statuses {
		p.sample("outpost_tasks", "gauge", "Tasks by status.", `status="`+promEscape(s)+`"`, float64(byStatus[s]))
	}

	lbl := func(r row) string { return `node="` + promEscape(r.name) + `"` }
	for _, r := range rows {
		p.sample("outpost_node_up", "gauge", "1 when the node is connected.", lbl(r), b2f(r.online))
	}
	// The remaining per-node metrics come from the last heartbeat, so only nodes that are online and have one.
	each := func(f func(r row, hb *Heartbeat)) {
		for _, r := range rows {
			if r.online && r.hb != nil {
				f(r, r.hb)
			}
		}
	}
	each(func(r row, hb *Heartbeat) {
		p.sample("outpost_node_cpu_percent", "gauge", "CPU use, percent.", lbl(r), hb.CPUPct)
	})
	each(func(r row, hb *Heartbeat) {
		p.sample("outpost_node_ram_used_bytes", "gauge", "RAM in use.", lbl(r), float64(hb.RAMUsedBytes))
	})
	each(func(r row, hb *Heartbeat) {
		p.sample("outpost_node_ram_total_bytes", "gauge", "RAM installed.", lbl(r), float64(hb.RAMTotalBytes))
	})
	each(func(r row, hb *Heartbeat) {
		for i, u := range hb.GPUUtilPct {
			p.sample("outpost_node_gpu_util_percent", "gauge", "GPU use, percent.", fmt.Sprintf(`%s,gpu="%d"`, lbl(r), i), float64(u))
		}
	})
	each(func(r row, hb *Heartbeat) {
		for i, u := range hb.VRAMUsedBytes {
			p.sample("outpost_node_vram_used_bytes", "gauge", "GPU memory in use.", fmt.Sprintf(`%s,gpu="%d"`, lbl(r), i), float64(u))
		}
	})
	each(func(r row, hb *Heartbeat) {
		for i, t := range hb.GPUTempC {
			if t > 0 {
				p.sample("outpost_node_gpu_temp_celsius", "gauge", "GPU temperature.", fmt.Sprintf(`%s,gpu="%d"`, lbl(r), i), float64(t))
			}
		}
	})
	each(func(r row, hb *Heartbeat) {
		p.sample("outpost_node_jobs_running", "gauge", "Jobs running on the node.", lbl(r), float64(len(hb.RunningJobs)))
	})
	each(func(r row, hb *Heartbeat) {
		p.sample("outpost_node_inference_busy", "gauge", "Inference requests in flight.", lbl(r), float64(hb.InferenceBusy))
	})
	each(func(r row, hb *Heartbeat) {
		p.sample("outpost_node_paused", "gauge", "1 when the node takes no new work.", lbl(r), b2f(hb.Paused))
	})
	each(func(r row, hb *Heartbeat) {
		if hb.LoadedModel != "" {
			p.sample("outpost_node_model_loaded", "gauge", "1 for the model loaded on the node.", lbl(r)+`,model="`+promEscape(hb.LoadedModel)+`"`, b2f(hb.InferenceRdy))
		}
	})
	var agents []procRow
	each(func(r row, hb *Heartbeat) { agents = append(agents, procRow{lbl(r), hb.Agent}) })
	p.procSamples("outpost_node_agent_", "the node's Outpost process", agents)
	return p.b.String()
}

func (c *Controller) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if u := c.identify(r); u == nil || !u.isAdmin() {
		writeJSON(w, 403, map[string]string{"error": msgAdminOnly})
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, c.renderMetrics())
}
