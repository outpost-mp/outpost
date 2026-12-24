package main

// Why a node misbehaves, controller side: what a node's last report said when it dropped out, whether its
// machine or only Outpost restarted while it was away, and counts of drops, crashes and jobs per node. The
// words go to the node's History (node_events.go), the log and the offline notification; the counts go to
// /metrics. Everything here is guarded by c.mu and kept in memory: counts start at 0 when the controller does.

import (
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// Why a connection ended, as the "reason" label of outpost_node_disconnects_total.
const (
	dropTimeout  = "timeout"  // no heartbeat: the machine froze, lost power or lost its network
	dropClosed   = "closed"   // the connection broke at once: the node's program or machine stopped, or a device in between cut it
	dropReplaced = "replaced" // the node connected again before the old connection was seen to be dead
	dropPlanned  = "planned"  // an update or restart someone asked for
	dropSleep    = "sleep"
)

var dropReasons = []string{dropTimeout, dropClosed, dropReplaced, dropPlanned, dropSleep}

// nodeWhy is what the controller remembers about one node since the controller started.
type nodeWhy struct {
	started, booted time.Time // when the node's program and its machine started, by the controller's clock; zero = not reported

	runID    string    // the run of the node's program that said hello last; "" = a node too old to say
	troubled time.Time // when noteTroubleLocked last reported something

	seen    bool   // ooms and crashes below are from a report, so the next one can be compared with them
	ooms    uint64 // the node's own counters, as last reported
	crashes int

	lastDrop string // the sentence for the offline notification

	drops        map[string]uint64
	oomTotal     uint64
	crashTotal   uint64
	loadFailures uint64
	jobs         map[[2]string]uint64 // kind and result
	calls        uint64               // finished model calls that measured a first token
	firstToken   float64              // seconds, summed over calls
}

// nodeDrop is set on a connection when the controller gives it up, with what was known at that moment: by the
// time the read loop notices, the node may be back and its last report replaced.
type nodeDrop struct {
	reason string
	at     time.Time
	text   string // for people: what was seen
	detail string // the last report
}

func (c *Controller) whyLocked(id string) *nodeWhy {
	w := c.peekLiveLocked(id).why
	if w == nil {
		w = &nodeWhy{drops: map[string]uint64{}, jobs: map[[2]string]uint64{}}
		c.liveLocked(id).why = w
	}
	return w
}

// Levels at which the last report before a drop is worth naming as the likely cause.
const (
	nearlyFullRAMPct = 95
	swapWorthNaming  = 256 << 20
	diskWorthNaming  = 5 << 30
	tempWorthNaming  = 85
)

func ramPct(hb *Heartbeat) float64 {
	if hb == nil || hb.RAMTotalBytes == 0 {
		return 0
	}
	return 100 * float64(hb.RAMUsedBytes) / float64(hb.RAMTotalBytes)
}

// troubleEvery is the least time between two trouble entries for a node; what happens in between is added up.
var troubleEvery = 30 * time.Second

// vitals is a node's last report in one line: memory, heat, disk and what it was doing.
func vitals(hb *Heartbeat, hello *Hello) string {
	if hb == nil {
		return ""
	}
	var p []string
	model := cleanText(hb.LoadedModel, nodeEventsTextMax)
	if hb.RAMTotalBytes > 0 {
		p = append(p, fmt.Sprintf("RAM %.0f%% of %s", ramPct(hb), humanBytes(int64(hb.RAMTotalBytes))))
	}
	if hb.SwapUsedBytes >= swapWorthNaming {
		p = append(p, humanBytes(int64(hb.SwapUsedBytes))+" swapped out")
	}
	p = append(p, fmt.Sprintf("CPU %.0f%%", hb.CPUPct))
	if s := histSample(hello, hb, nil); s.VRAM >= 0 {
		p = append(p, fmt.Sprintf("GPU memory %.0f%%", s.VRAM))
	}
	for i, t := range hb.GPUTempC {
		if t >= tempWorthNaming {
			p = append(p, fmt.Sprintf("GPU %d at %d °C", i, t))
		}
	}
	if s := hb.Storage; s != nil && s.DiskTotal > 0 && s.DiskFree < diskWorthNaming {
		p = append(p, humanBytes(int64(s.DiskFree))+" of disk left")
	}
	switch {
	case hb.InferenceBusy > 0 && model != "":
		p = append(p, countOf(hb.InferenceBusy, "answer")+" running on "+model)
	case model != "":
		p = append(p, model+" loaded")
	}
	if n := len(hb.RunningJobs) - hb.InferenceBusy; n > 0 { // an answer is a job too
		p = append(p, countOf(n, "job")+" running")
	}
	return strings.Join(p, ", ")
}

// markDropLocked notes why the controller is giving up a connection, once.
func (c *Controller) markDropLocked(id string, nc *nodeConn, reason string, now time.Time) {
	if nc.drop != nil {
		return
	}
	if main := c.lendingToLocked(id); main != "" && !controllerClosing.Load() && !c.nodes[main].PoolDue {
		c.nodes[main].PoolDue = true // a helper is gone while the controller runs: its pool needs a new start (poolLoaded)
		c.saveNodesSoonLocked()
	}
	d := &nodeDrop{reason: reason, at: now}
	hb := c.peekLiveLocked(id).hb
	switch reason {
	case dropTimeout:
		d.text = fmt.Sprintf("Connection lost: no heartbeat for %s", now.Sub(c.peekLiveLocked(id).lastSeen).Round(time.Second))
	case dropReplaced:
		d.text = "Connection lost; the node was back before that was noticed"
		if t := c.peekLiveLocked(id).lastSeen; !t.IsZero() {
			d.at = t // the last sign of life on the old connection: the history shows it before the new "connected"
		}
	default:
		d.text = "Connection lost: it was cut"
	}
	// A report kept from before this connection says nothing about how it ended.
	if hb != nil && !hb.recv.IsZero() && hb.recv.After(nc.since) {
		var hello *Hello
		if n := c.nodes[id]; n != nil {
			hello = n.Hello
		}
		if ramPct(hb) >= nearlyFullRAMPct && (hello == nil || hello.OS != "darwin") { // macOS fills its memory on purpose
			d.text += "; the machine was nearly out of memory"
		}
		if v := vitals(hb, hello); v != "" {
			d.detail = fmt.Sprintf("Last report, %s before: %s", max(0, d.at.Sub(hb.recv)).Round(time.Second), v)
		}
	}
	nc.drop = d
}

// awayLocked says how long a node that connects now was gone and what restarted meanwhile. It is empty when
// the controller itself was away (it has not seen the node since it started). It must run before
// c.lastSeen[id] is moved. slept: it was asleep, which is no puzzle.
func (c *Controller) awayLocked(id string, h *Hello, slept bool, now time.Time) string {
	w := c.whyLocked(id)
	w.started, w.booted = time.Time{}, time.Time{}
	up, machineUp := time.Duration(h.UptimeS)*time.Second, time.Duration(h.MachineUptimeS)*time.Second
	if up > 0 {
		w.started = now.Add(-up)
	}
	if machineUp > 0 {
		w.booted = now.Add(-machineUp)
	}
	restarted := h.RunID != w.runID
	known := w.runID != "" // the node named its last run, so a new name alone proves the restart
	if restarted {
		w.crashes = 0 // counted by the program; the machine's own counter goes on
	}
	if w.runID == "" {
		w.seen = false // it reported no counts until now, so the first ones are a starting point
	}
	w.runID = h.RunID
	last := c.peekLiveLocked(id).lastSeen
	if last.IsZero() || slept {
		return ""
	}
	gone := now.Sub(last)
	text := "back after " + gone.Round(time.Second).String()
	switch {
	case h.RunID == "":
		return text // a node too old to say
	case restarted && machineUp > 0 && machineUp < gone:
		w.seen = false // the machine's counter started again too
		return text + ": the machine restarted"
	case restarted && (known || up < gone): // an update from a version without run ids: only the time tells
		return text + ": Outpost restarted there, the machine did not"
	default:
		return text + ": Outpost kept running there, so look at the network or a machine that froze or slept for a while"
	}
}

// noteTroubleLocked compares a heartbeat's crash counters with the last ones and puts what is new in the
// node's history. The first report after the controller starts only sets the starting point.
func (c *Controller) noteTroubleLocked(id string, hb *Heartbeat) {
	if c.nodes[id] == nil { // removed while this was on its way
		return
	}
	w := c.whyLocked(id)
	oom, crash := uint64(0), 0
	if w.seen {
		if hb.OOMKills > w.ooms {
			oom = hb.OOMKills - w.ooms
		}
		if hb.ServerCrashes > w.crashes {
			crash = hb.ServerCrashes - w.crashes
		}
	}
	if (oom > 0 || crash > 0) && time.Since(w.troubled) < troubleEvery {
		return // the counts stay as they were, so a later report brings it all
	}
	w.seen, w.ooms, w.crashes = true, hb.OOMKills, hb.ServerCrashes
	if oom == 0 && crash == 0 {
		return
	}
	w.troubled = time.Now()
	oom, crash = min(oom, 1000), min(crash, 1000) // no machine loses more in a moment
	w.oomTotal += oom
	w.crashTotal += uint64(crash)
	name, text, errText := id, "", ""
	if n := c.nodes[id]; n != nil {
		name = displayName(n)
	}
	switch {
	case oom > 0 && crash > 0 && strings.Contains(hb.LastCrash, "killed"):
		text, errText = "The machine ran out of memory and its system stopped the model server", hb.LastCrash
	case oom > 0 && crash > 0:
		text, errText = "The machine ran out of memory and the model server crashed", hb.LastCrash
	case oom > 0:
		text = "The machine ran out of memory and its system stopped a program"
	default:
		text, errText = "The model server crashed", hb.LastCrash
		if crash > 1 {
			text = fmt.Sprintf("The model server crashed %d times", crash)
		}
	}
	kind := "crash"
	if oom > 0 {
		kind = "out_of_memory"
	}
	c.recordNodeEventAt(id, nodeEvent{T: time.Now(), Kind: kind, Text: text, Error: errText, Detail: vitals(hb, nil)})
	log.Printf("node %s: %s", nodeInLog(name, id), joinParts(text, cleanLine(errText)))
}

// nodeInLog names a node in a log line: the name people know, and the id the API uses.
func nodeInLog(name, id string) string {
	if name == "" || name == id {
		return id
	}
	return name + " (" + id + ")"
}

// linkErr is a broken connection's error without the websocket library's own steps in front.
func linkErr(err error) string {
	s := err.Error()
	for _, p := range []string{"failed to get reader: ", "failed to read frame header: "} {
		s = strings.TrimPrefix(s, p)
	}
	return s
}

// joinParts joins the parts that say something.
func joinParts(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "; ")
}

// jobResults are the job results counted under their own name; a node could report any text.
var jobResults = map[string]bool{"succeeded": true, "failed": true, "cancelled": true, "timed_out": true, "lost": true}

func (c *Controller) countJobLocked(j *JobRec, status string) {
	if c.nodes[j.NodeID] == nil {
		return
	}
	if !jobResults[status] {
		status = "other"
	}
	c.whyLocked(j.NodeID).jobs[[2]string{j.Kind, status}]++
}
