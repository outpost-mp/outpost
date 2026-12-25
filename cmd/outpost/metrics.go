package main

// GET /metrics: cluster state in the Prometheus text format, for Grafana and other monitors.
// It needs an admin session or a full-access API token (send it as "Authorization: Bearer ..."),
// because node names and model names are in it. It carries cluster totals, node states and counts only:
// no chats, tasks, prompts or per-person data. Unlike /healthz it is not public.

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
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
	fmt.Fprintf(&p.b, "%s%s %s\n", name, labels, strconv.FormatFloat(v, 'g', -1, 64))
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
		id, name string
		online   bool
		hb       *Heartbeat
		seen     time.Time
		skew     time.Duration
		hasSkew  bool
		version  string
		platform string
		asleep   bool
		why      nodeWhy // a copy, its maps included
	}
	asked := time.Now()
	c.mu.Lock()
	lockWait := time.Since(asked)
	var rows []row
	names := map[string]int{}
	for id, n := range c.nodes {
		on := c.peekLiveLocked(id).conn != nil
		r := row{id: id, name: displayName(n), online: on, hb: c.peekLiveLocked(id).hb}
		r.seen, _ = c.lastSeenOfLocked(id)
		r.asleep = n.AsleepSince != nil
		r.skew, r.hasSkew = c.peekLiveLocked(id).skew()
		if n.Hello != nil {
			r.version, r.platform = n.Hello.AgentVersion, n.Hello.OS+"/"+n.Hello.Arch
		}
		if w := c.peekLiveLocked(id).why; w != nil {
			r.why = *w
			r.why.drops, r.why.jobs = maps.Clone(w.drops), maps.Clone(w.jobs)
		}
		names[r.name]++
		rows = append(rows, r)
	}
	tasks := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock() // never hold c.mu while taking a task's lock
	for i := range rows {
		if names[rows[i].name] > 1 { // two samples with the same labels would make a monitor refuse the whole page
			rows[i].name += " (" + rows[i].id + ")"
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].name < rows[j].name })

	byStatus := map[string]int{}
	for _, t := range tasks {
		t.mu.Lock()
		byStatus[t.Status]++
		t.mu.Unlock()
	}

	now := time.Now()
	var p promWriter
	p.sample("outpost_info", "gauge", "Controller version.", `version="`+promEscape(Version)+`"`, 1)
	p.sample("outpost_controller_closing", "gauge", "1 while the controller is shutting down.", "", b2f(controllerClosing.Load()))
	p.sample("outpost_controller_start_time_seconds", "gauge", "When the controller started, unix time. The counters below start at 0 then.", "", unixSeconds(ctlStarted))
	own := readProcStats()
	own.Started = 0 // given just above
	p.procSamples("outpost_controller_", "the controller", []procRow{{"", own}})
	p.sample("outpost_controller_lock_wait_seconds", "gauge", "How long this page waited for the controller's main lock.", "", lockWait.Seconds())
	if free := diskFree(c.dataDir); c.dataDir != "" && (free > 0 || diskTotal(c.dataDir) > 0) { // 0 free of a known disk is a full one
		p.sample("outpost_controller_disk_free_bytes", "gauge", "Free space where the controller keeps its data.", "", float64(free))
	}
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
	for _, r := range rows {
		p.sample("outpost_node_asleep", "gauge", "1 while the node sleeps on purpose.", lbl(r), b2f(r.asleep))
	}
	for _, r := range rows {
		p.sample("outpost_node_info", "gauge", "Version and platform the node last reported.", lbl(r)+`,version="`+promEscape(r.version)+`",platform="`+promEscape(r.platform)+`"`, 1)
	}
	for _, r := range rows {
		if !r.seen.IsZero() {
			p.sample("outpost_node_last_seen_timestamp_seconds", "gauge", "When the node was last heard from, unix time.", lbl(r), unixSeconds(r.seen))
		}
	}
	for _, r := range rows {
		score, _, _ := c.healthOf(r.id)
		p.sample("outpost_node_health_points", "gauge", "Trouble in the last 7 days: 1 per lost connection, 2 per piece of work it could not take or finish.", lbl(r), float64(score))
	}
	for _, r := range rows {
		for _, reason := range dropReasons {
			p.sample("outpost_node_disconnects_total", "counter", "Connections that ended, by reason: timeout (no heartbeat), closed (cut at once), replaced (it was back before that was noticed), planned (update or restart), sleep.", lbl(r)+`,reason="`+reason+`"`, float64(r.why.drops[reason]))
		}
	}
	for _, r := range rows {
		p.sample("outpost_node_out_of_memory_total", "counter", "Programs the node's system killed for lack of memory (Linux).", lbl(r), float64(r.why.oomTotal))
	}
	for _, r := range rows {
		p.sample("outpost_node_model_server_crashes_total", "counter", "Model servers that died on their own while in use.", lbl(r), float64(r.why.crashTotal))
	}
	for _, r := range rows {
		p.sample("outpost_node_load_failures_total", "counter", "Model loads that failed.", lbl(r), float64(r.why.loadFailures))
	}
	for _, r := range rows {
		if r.why.jobs == nil {
			r.why.jobs = map[[2]string]uint64{}
		}
		for _, kind := range []string{"exec", "inference"} { // start at 0, or a monitor does not see the first failure as a rise
			for result := range jobResults {
				r.why.jobs[[2]string{kind, result}] += 0
			}
		}
		keys := slices.SortedFunc(maps.Keys(r.why.jobs), func(a, b [2]string) int { return strings.Compare(a[0]+" "+a[1], b[0]+" "+b[1]) })
		for _, k := range keys {
			p.sample("outpost_node_jobs_total", "counter", "Finished jobs by kind (inference, exec, ...) and result.", lbl(r)+`,kind="`+promEscape(k[0])+`",result="`+k[1]+`"`, float64(r.why.jobs[k]))
		}
	}
	for _, r := range rows {
		p.sample("outpost_node_model_calls_total", "counter", "Model calls whose wait for the first token was measured.", lbl(r), float64(r.why.calls))
	}
	for _, r := range rows {
		p.sample("outpost_node_first_token_seconds_total", "counter", "Those waits added up; divide its rate by the rate of outpost_node_model_calls_total for the average.", lbl(r), r.why.firstToken)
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
	each(func(r row, hb *Heartbeat) {
		p.sample("outpost_node_swap_used_bytes", "gauge", "Memory moved out to disk.", lbl(r), float64(hb.SwapUsedBytes))
	})
	each(func(r row, hb *Heartbeat) {
		if s := hb.Storage; s != nil && s.DiskTotal > 0 {
			p.sample("outpost_node_disk_free_bytes", "gauge", "Free space where the node keeps its models.", lbl(r), float64(s.DiskFree))
		}
	})
	each(func(r row, hb *Heartbeat) {
		p.sample("outpost_node_model_error", "gauge", "1 while the node reports that its model server failed.", lbl(r), b2f(hb.LlamaError != ""))
	})
	each(func(r row, hb *Heartbeat) {
		if !hb.recv.IsZero() {
			p.sample("outpost_node_heartbeat_age_seconds", "gauge", "Time since the last report; it comes every 10 seconds.", lbl(r), now.Sub(hb.recv).Seconds())
		}
	})
	each(func(r row, hb *Heartbeat) {
		if r.hasSkew {
			p.sample("outpost_node_clock_skew_seconds", "gauge", "The node's clock minus the controller's.", lbl(r), r.skew.Seconds())
		}
	})
	each(func(r row, hb *Heartbeat) {
		if !r.why.started.IsZero() {
			p.sample("outpost_node_process_start_time_seconds", "gauge", "When Outpost started on the node, unix time.", lbl(r), unixSeconds(r.why.started))
		}
	})
	each(func(r row, hb *Heartbeat) {
		if !r.why.booted.IsZero() {
			p.sample("outpost_node_boot_time_seconds", "gauge", "When the node's machine started, unix time.", lbl(r), unixSeconds(r.why.booted))
		}
	})
	var agents []procRow
	each(func(r row, hb *Heartbeat) { agents = append(agents, procRow{lbl(r), hb.Agent}) })
	p.procSamples("outpost_node_agent_", "the node's Outpost process", agents)
	return p.b.String()
}

func unixSeconds(t time.Time) float64 { return float64(t.UnixMilli()) / 1000 }

func (c *Controller) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if u := c.identify(r); u == nil || !u.isAdmin() {
		writeJSON(w, 403, map[string]string{"error": msgAdminOnly})
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, c.renderMetrics())
}
