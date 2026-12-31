package main

// Persistence, the UI API (state, tokens, node settings) and one-off jobs. Split out of controller.go.

import (
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/coder/websocket"

	"outpost/internal/store"
)

// ---- persistence ----

func (c *Controller) nodesPath() string { return filepath.Join(c.dataDir, "nodes.json") }

func (c *Controller) loadNodes() error {
	_, err := os.Stat(c.nodesPath())
	_, berr := os.Stat(c.nodesPath() + ".bak")
	if errors.Is(err, os.ErrNotExist) && berr != nil {
		return nil
	}
	var list []*NodeRec
	// With both copies gone the controller starts all the same: the nodes keep their keys and go on trying, and the web UI is
	// where the owner finds out what is wrong.
	_ = c.loadList("the node list", c.nodesPath(), "Every node waits until the file is back; without a backup, use Add node on each.", decodeList(&list))
	for _, n := range list {
		if n.Hello != nil {
			n.Hello.clean() // saved before a check was added, or edited by hand: as when it arrives
		}
		c.nodes[n.ID] = n
	}
	return nil
}

// saveNodesLocked must be called with c.mu held.
func (c *Controller) saveNodesLocked() { c.saveNodesHowLocked(keepBackup) }

func (c *Controller) saveNodesHowLocked(how store.Kept) {
	c.nodesDue = false
	list := make([]*NodeRec, 0, len(c.nodes))
	for _, n := range c.nodes {
		list = append(list, n)
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err == nil {
		c.files.write(c.nodesPath(), b, 0o600, how) // asyncwrite.go: written outside c.mu
	}
	if err != nil {
		// Losing this file loses every node's key: say so instead of failing silently.
		log.Printf("saving the node list failed (the last saved copy is kept): %v", explainErr(err))
	}
}

// nodesSaveDelay is how long saveNodesSoonLocked waits before it saves the node list.
var nodesSaveDelay = 2 * time.Second

// saveNodesSoonLocked saves the node list within nodesSaveDelay, once however often it is asked. It is for changes that
// are cheap to lose in a crash (last seen times, a reconnecting node's hello, which it sends again on its next
// connect): when many nodes connect or drop at once (a controller restart, a network blip) the list is encoded once
// instead of once per node while c.mu is held, which with 100 or more nodes froze the controller for seconds. A change
// that must not be lost, such as a new node's key, calls saveNodesLocked. flushNodes writes a booked save at once.
// c.mu must be held.
func (c *Controller) saveNodesSoonLocked() {
	if !asyncStateWrites.get() || controllerClosing.Load() { // tests save in place; after the last flush on exit a timer may never fire
		c.saveNodesLocked()
		return
	}
	if c.nodesDue {
		return
	}
	c.nodesDue = true
	time.AfterFunc(nodesSaveDelay, c.flushNodes)
}

// flushNodes writes a booked node list save now (shutdown, backup, or the timer of saveNodesSoonLocked).
func (c *Controller) flushNodes() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nodesDue {
		c.saveNodesLocked()
	}
}

func hashSecret(salt, secret string) string {
	h := sha256.Sum256([]byte(salt + ":" + secret))
	return hex.EncodeToString(h[:])
}

// writeJSONGzip is writeJSON compressed for a browser that takes gzip. It is for the big answers the pages fetch
// often (/api/state, /api/models), which are 10 to 25 times smaller compressed with many nodes.
func writeJSONGzip(w http.ResponseWriter, r *http.Request, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "the controller could not write its answer: see its log for the reason"})
		return
	}
	writeBytesGzip(w, r, code, b)
}

var answerSeed = maphash.MakeSeed()

// writeJSONIfNew is writeJSONGzip for a big answer that a page asks for again and again: one that is what the page already
// has (If-None-Match) is not sent again.
func writeJSONIfNew(w http.ResponseWriter, r *http.Request, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		writeJSONGzip(w, r, 200, v) // says so
		return
	}
	tag := fmt.Sprintf(`"%016x"`, maphash.Bytes(answerSeed, b))
	w.Header().Set("ETag", tag)
	if strings.TrimPrefix(r.Header.Get("If-None-Match"), "W/") == tag { // W/: a proxy that compresses marks it so
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeBytesGzip(w, r, 200, b)
}

// writeBytesGzip sends b, already JSON, compressed when the client takes gzip.
func writeBytesGzip(w http.ResponseWriter, r *http.Request, code int, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	var out io.Writer = w
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		defer zw.Close()
		out = zw
	}
	w.WriteHeader(code)
	_, _ = out.Write(b)
	_, _ = out.Write([]byte("\n"))
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(explainBody(v))
}

// ---- UI API ----

type nodeView struct {
	*NodeRec
	KeyHash     string        `json:"key_hash,omitempty"` // shadows NodeRec.KeyHash: never sent to the UI
	Online      bool          `json:"online"`
	Addr        string        `json:"addr,omitempty"`
	LastSeen    *time.Time    `json:"last_seen,omitempty"`
	Heartbeat   *Heartbeat    `json:"heartbeat,omitempty"`
	MaxJobs     int           `json:"max_jobs"`
	RunningJobs int           `json:"running_jobs"`
	UpdateTo    string        `json:"update_to,omitempty"`
	ImageTo     string        `json:"image_to,omitempty"` // a newer version for a node in a container, which gets it by its image
	Restarting  bool          `json:"restarting,omitempty"`
	LendingTo   string        `json:"lending_to,omitempty"`  // name of the node this one lends memory to
	PoolNames   []string      `json:"pool_names,omitempty"`  // names of nodes lending memory to this one
	IdleNow     string        `json:"idle_unload_effective"` // the idle unload wait that applies, as text ("1h", "never")
	OffHours    bool          `json:"off_hours,omitempty"`   // outside its working hours now (hours.go)
	CanWake     bool          `json:"can_wake,omitempty"`    // offline with a known MAC (wol.go)
	Waking      bool          `json:"waking,omitempty"`      // asleep, a wake packet is out and it has not connected yet (sleep.go)
	VersionGap  *versionGap   `json:"version_gap,omitempty"` // on another version than the controller (node_behind.go)
	Update      *UpdateStatus `json:"update,omitempty"`
	Health      string        `json:"health,omitempty"` // amber or red when unreliable this week (node_health.go)
	HealthNote  string        `json:"health_note,omitempty"`
	ExeUpdate   *exeUpdate    `json:"exe_update,omitempty"` // the program typed commands start there is old: how to update it (typed_command.go)
	ClockOff    int64         `json:"clock_off,omitempty"`  // seconds its clock is ahead (or behind, below 0), when that is worth a word (clockwatch.go)
}

type jobSummary struct {
	ID       string     `json:"id"`
	NodeID   string     `json:"node_id"`
	NodeName string     `json:"node_name"`
	Command  string     `json:"command"`
	Status   string     `json:"status"`
	Created  time.Time  `json:"created"`
	Ended    *time.Time `json:"ended,omitempty"`
}

// jobsViewLocked is the cluster's newest 50 jobs, newest first, and apart from them the older jobs that a quiet node
// needs for its newest 6 to be known (at most maxJobsKept are kept in all).
func (c *Controller) jobsViewLocked() (newest, older []jobSummary) {
	newest, older = []jobSummary{}, []jobSummary{}
	has := map[string]int{}
	for i := len(c.jobOrder) - 1; i >= 0; i-- {
		j := c.jobs[c.jobOrder[i]]
		s := jobSummary{j.ID, j.NodeID, j.NodeName, j.Command, j.Status, j.Created, j.Ended}
		switch {
		case len(newest) < 50:
			newest = append(newest, s)
		case has[j.NodeID] < 6 && c.nodes[j.NodeID] != nil:
			older = append(older, s)
		}
		has[j.NodeID]++
	}
	return newest, older
}

func (c *Controller) effectiveMaxLocked(n *NodeRec) int {
	if n.MaxJobs > 0 {
		return n.MaxJobs
	}
	if n.Hello != nil && n.Hello.MaxConcurrentJobs > 0 {
		return n.Hello.MaxConcurrentJobs
	}
	return 1
}

func (c *Controller) runningLocked(nodeID string) int {
	k := 0
	for _, j := range c.jobs {
		if j.NodeID == nodeID && j.active() {
			k++
		}
	}
	return k
}

// runningByNodeLocked is runningLocked for every node at once, for code that asks about each of them.
func (c *Controller) runningByNodeLocked() map[string]int {
	out := map[string]int{}
	for _, j := range c.jobs {
		if j.active() {
			out[j.NodeID]++
		}
	}
	return out
}

func (c *Controller) handleState(w http.ResponseWriter, r *http.Request) {
	writeBytesGzip(w, r, 200, c.stateJSON(c.me(r)))
}

// stateJSON is what /api/state returns (and what the state stream pushes) for u, encoded. It is encoded while c.mu is
// held: the view points into live records (nodes, update and rollout state, templates) that node messages and
// handlers change under c.mu, and encoding it after the unlock was a data race (found by perf_nodes_test.go under
// -race; a map changed while it was encoded can stop the controller).
func (c *Controller) stateJSON(u *User) []byte {
	out := []byte("{}")
	c.withState(u, func(st map[string]any) {
		b, err := json.Marshal(st)
		if err != nil {
			log.Printf("encoding the cluster state failed: %v", explainErr(err))
			return
		}
		out = b
	})
	return out
}

// withState builds the state view as u may see it and hands it to encode, under c.mu: the view holds pointers to live records.
func (c *Controller) withState(u *User, encode func(map[string]any)) {
	// Read before c.mu is taken: a slow or hung data disk must not hold up everything that waits for c.mu.
	disk := stateDisk{rollbackTo: previousVersion(c.agentDir()), warning: c.diskWarning(), oldProgram: oldTypedProgram()}
	snaps := c.templateTaskSnaps() // task locks are never taken under c.mu, so the saved tasks' statuses are read first
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.stateFor(u, c.stateViewLocked(snaps, disk))
	if lost := c.lostChatsLocked(u); len(lost) > 0 {
		st["lost_chats"] = lost // each person's own (lost_chats.go)
	}
	encode(st)
}

// stateDisk is the part of the state view that is read from the controller's disk.
type stateDisk struct {
	rollbackTo string // the version a rollback would go to
	warning    string // the disk is low, or saving fails
	oldProgram string // typed_command.go
}

// stateViewLocked builds the state view. It holds pointers to live records, so encode it before c.mu is released
// (stateJSON). c.mu must be held. snaps is templateTaskSnaps, and disk what is read from the disk, both taken before c.mu.
func (c *Controller) stateViewLocked(snaps map[string]tplTaskSnap, disk stateDisk) map[string]any {
	nodes := make([]nodeView, 0, len(c.nodes))
	clockWarning := c.clockWarningLocked(time.Now())
	publicUpdates := c.updSourceLocked() == defaultSource()
	lenders, running := c.lendersLocked(), c.runningByNodeLocked()
	for id, n := range c.nodes {
		v := nodeView{NodeRec: n, MaxJobs: c.effectiveMaxLocked(n), RunningJobs: running[id],
			IdleNow: formatIdleDuration(idleUnloadFor(c.settings.IdleUnload, n.IdleUnload))}
		if nc := c.peekLiveLocked(id).conn; nc != nil {
			v.Online, v.Addr = true, nc.addr
		}
		if t, ok := c.lastSeenOfLocked(id); ok {
			t := t
			v.LastSeen = &t
		}
		v.Heartbeat = c.peekLiveLocked(id).hb
		if v.Online {
			v.ExeUpdate = nodeExeUpdate(n.Hello, v.Heartbeat, publicUpdates)
		}
		v.OffHours = !n.Hours.open(time.Now())
		if clockWarning == "" { // else it is the controller's clock that is off
			v.ClockOff = c.clockOffLocked(id)
		}
		if _, col, note := c.healthOf(id); col != "green" {
			v.Health, v.HealthNote = col, note
		}
		v.CanWake = !v.Online && n.Hello != nil && len(n.Hello.MACs) > 0
		v.Waking = !c.peekLiveLocked(id).wakeTry.IsZero()
		if rel := c.updateCandidateLocked(n); rel != nil {
			v.UpdateTo = rel.Version
		} else if rel := c.newerReleaseLocked(n); rel != nil {
			v.ImageTo = imageVersion(rel)
		}
		v.VersionGap = c.versionGapLocked(n)
		v.Update = c.peekLiveLocked(id).update
		if l := lenders[id]; l != "" {
			v.LendingTo = displayName(c.nodes[l])
		}
		for _, h := range n.Pool {
			if hn := c.nodes[h]; hn != nil {
				v.PoolNames = append(v.PoolNames, displayName(hn))
			}
		}
		if t := c.peekLiveLocked(id).restarts; !t.IsZero() && time.Since(t) < 3*time.Minute {
			v.Restarting = true
		}
		nodes = append(nodes, v)
	}
	slices.SortFunc(nodes, func(a, b nodeView) int { return cmp.Or(a.Added.Compare(b.Added), cmp.Compare(a.ID, b.ID)) })
	jobs, older := c.jobsViewLocked()
	releases := []*Release{}
	for _, r := range c.releases {
		releases = append(releases, r)
	}
	sort.Slice(releases, func(i, j int) bool { return releases[i].Platform < releases[j].Platform })
	ctlUpdate, ctlImage := "", ""
	if r := c.controllerReleaseLocked(); r != nil {
		ctlUpdate = r.Version
	} else if r := c.newerOwnReleaseLocked(); r != nil {
		ctlImage = imageVersion(r)
	}
	var ctlExe *exeUpdate
	if disk.oldProgram != "" {
		ctlExe = exeUpdateFor(disk.oldProgram, Version, runtime.GOOS, runtime.GOARCH, publicUpdates)
	}
	return map[string]any{
		"settings_rev": textRev(c.settingsSaved), // open Settings pages load again when it changes
		"version":      Version, "platform": thisPlatform(), "controller_update_to": ctlUpdate, "users_multi": len(c.users) > 1,
		"controller_exe_update":  ctlExe,
		"controller_rollback_to": disk.rollbackTo,
		"controller_container":   inContainer(), "controller_image_to": ctlImage, // container.go
		"fingerprint": c.fingerprint, "advertise": c.advertise,
		"nodes": nodes, "jobs": jobs, "node_jobs": older, "releases": releases, "ops": c.opsViewLocked(), "tool_recs": c.toolRecsLocked(), "vllm": c.vllmViewLocked(),
		"speech_ready":   c.speechReadyLocked(),
		"has_claude_key": c.settings.AnthropicKeyEnc != "", "default_planner": c.settings.DefaultPlanner, "local_only": c.settings.LocalOnly, "apps": c.sealedForStateLocked(),
		"default_cap_usd": c.settings.DefaultCapUSD, "claude_model": c.settings.ClaudeModel,
		"default_fix_rounds": maxFixRounds, "default_test_minutes": int(testTimeout / time.Minute),
		"has_openrouter_key": c.settings.OpenRouterKeyEnc != "", "openrouter_model": c.settings.OpenRouterModel,
		"openrouter_label":      openRouterLabel(c.settings.OpenRouterModel),
		"advisor":               advisorName(c.settings.Advisor), // "" = off or Auto
		"advisor_picks":         c.advisorPicksLocked(),
		"advisor_paid":          advisorPaid(c.settings.Advisor),
		"pooling_enabled":       c.poolingOnLocked(),
		"github_updates":        c.ghViewLocked(),
		"recovered":             c.recoveredList(),
		"notices":               c.moveNotesLocked(),
		"disk_warning":          disk.warning,
		"clock_warning":         clockWarning,
		"rollout":               c.rollout,
		"update_everything":     c.everything,
		"restart_hold":          c.restartHold,
		"transfers":             c.transfersLocked(),
		"labels":                c.allLabelsLocked(),
		"templates":             c.templateViewsLocked(snaps),
		"schedules_paused":      c.settings.SchedulesPaused,
		"controller_utc_offset": utcOffsetMinutes(),
	}
}

func (c *Controller) handleNewToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Replace string `json:"replace"` // id of an unused code to cancel
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)
	secret := randHex(24)
	exp := time.Now().Add(joinTokenTTL)
	c.mu.Lock()
	if req.Replace != "" {
		maps.DeleteFunc(c.joinCodes, func(s string, j joinCode) bool { return j.Used.IsZero() && tokenID(s) == req.Replace })
	}
	c.joinCodes[secret] = joinCode{Expires: exp}
	c.mu.Unlock()
	tok := encodeJoinToken(c.advertise, c.fingerprintNow(), secret)
	c.fetchForAddNode()
	c.mu.Lock()
	fetching := c.addNodeFetchingLocked()
	c.mu.Unlock()
	cmds := c.installCommands(tok)
	plats, newer := c.addNodeOffer()
	writeJSON(w, 200, map[string]any{
		"id":        tokenID(secret),
		"token":     tok,
		"expires":   exp,
		"linux":     "outpost install node --join " + tok,
		"windows":   "outpost.exe install node --join " + tok,
		"macos":     "outpost install node --join " + tok,
		"curl_unix": cmds["curl_unix"],
		"curl_win":  cmds["curl_win"],
		"platforms": plats,
		"newer":     newer, // platform -> stored version that is newer than this controller, so not handed out
		"version":   Version,
		"fetching":  fetching,
	})
}

// handleTokenStatus tells the Add node dialog whether its code is still
// usable, so it can show a fresh one once a node has joined with it.
func (c *Controller) handleTokenStatus(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	plats, newer := c.addNodeOffer() // the dialog shows which programs are still missing
	c.mu.Lock()
	defer c.mu.Unlock()
	busy := c.addNodeFetchingLocked() // the other systems' programs are being fetched
	out := map[string]any{"status": "expired", "platforms": plats, "newer": newer, "fetching": busy}
	for s, j := range c.joinCodes {
		if tokenID(s) != id {
			continue
		}
		if !j.Used.IsZero() {
			out["status"], out["node"], out["at"] = "used", j.Node, j.Used
		} else if j.good(time.Now()) {
			out["status"], out["expires"] = "valid", j.Expires
		}
	}
	writeJSON(w, 200, out)
}

// nodeSettingsLocked is what a node is told: the exec switch, the heartbeat and
// the effective idle unload wait. c.mu must be held.
func (c *Controller) nodeSettingsLocked(n *NodeRec) NodeSettings {
	idle := idleUnloadFor(c.settings.IdleUnload, n.IdleUnload)
	if !n.Hours.open(time.Now()) {
		idle = minIdleUnload // outside working hours: free the memory soon after the last call
	}
	return NodeSettings{HeartbeatS: heartbeatSeconds, ExecEnabled: n.ExecEnabled,
		IdleUnloadS: int(idle / time.Second), YieldGPU: n.yieldOn(),
		Sandbox:      effectiveSandbox(c.settings.Sandbox, n.Sandbox),
		StorageLimit: int64(n.StorageLimitGB * (1 << 30)), StorageFull: n.StorageFull, LocalOnly: c.settings.LocalOnly,
		EngineNetLock: normOwnNet(c.settings.OwnNet) != ownNetOff,
		SleepAfterS:   int(sleepAfterOf(n) / time.Second),
		KeepFreeVRAM:  n.keepFreeVRAM(), KeepFreeRAM: n.keepFreeRAM(), EngineIdle: n.EngineIdle, WorkOnBattery: n.WorkOnBattery, MCPRun: c.settings.MCPPrograms && !n.Local}
}

// pushNodeSettings sends every connected node its settings again.
func (c *Controller) pushNodeSettings() {
	type send struct {
		nc *nodeConn
		s  NodeSettings
	}
	var out []send
	c.mu.Lock()
	for id, n := range c.nodes {
		if nc := c.peekLiveLocked(id).conn; nc != nil {
			out = append(out, send{nc, c.nodeSettingsLocked(n)})
		}
	}
	c.mu.Unlock()
	for _, x := range out {
		_ = x.nc.send("node.settings", x.s)
	}
}

func (c *Controller) handleNodeSettings(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Name         *string    `json:"name"`
		ExecEnabled  *bool      `json:"exec_enabled"`
		OpenExec     *bool      `json:"open_exec"` // plain users' commands may run without a file sandbox here
		MaxJobs      *int       `json:"max_jobs_override"`
		IdleUnload   *string    `json:"idle_unload"` // "" = use the global setting
		Sandbox      *string    `json:"sandbox"`     // "" = use the global setting; off | basic | strict
		Labels       *[]string  `json:"labels"`
		YieldGPU     *bool      `json:"yield_gpu"`
		EngineIdle   *bool      `json:"engine_idle"`
		Hours        *WorkHours `json:"hours"` // {} or from == to... see hours.go; "clear_hours" removes them
		ClearHours   bool       `json:"clear_hours"`
		StorageGB    *float64   `json:"storage_limit_gb"`  // 0 = no limit
		TargetTPS    *float64   `json:"target_tps"`        // 0 = default
		StorageFull  *string    `json:"storage_full"`      // "" (remove old models) or "refuse"
		SleepAfter   *string    `json:"sleep_after"`       // "" or 0 = never; at least 5m (sleep.go)
		ChatSwitch   *bool      `json:"chat_switch"`       // chat may load and download models here (chat_switch.go)
		TaskModels   *bool      `json:"task_models"`       // tasks may switch this node's model (tasks_models.go)
		KeepFreeVRAM *float64   `json:"keep_free_vram_gb"` // GiB left for other programs; 0 = none (keepfree.go)
		KeepFreeRAM  *float64   `json:"keep_free_ram_gb"`
		OnBattery    *bool      `json:"work_on_battery"` // a laptop also takes work on battery (node_rest.go)
		ModelControl *string    `json:"model_control"`   // "auto" or "manual": sets chat_switch and task_models together (placement.go)
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if req.Hours != nil {
		if err := req.Hours.check(); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.IdleUnload != nil && strings.TrimSpace(*req.IdleUnload) != "" {
		if _, err := parseIdleDuration(*req.IdleUnload); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.SleepAfter != nil {
		if _, err := parseSleepAfter(*req.SleepAfter); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.Sandbox != nil && strings.TrimSpace(*req.Sandbox) != "" && normSandbox(*req.Sandbox) == "" {
		writeJSON(w, 400, map[string]string{"error": "sandbox must be off, basic, strict or empty"})
		return
	}
	if req.StorageGB != nil && (*req.StorageGB < 0 || *req.StorageGB > 1<<20 || (*req.StorageGB > 0 && *req.StorageGB < 1)) {
		writeJSON(w, 400, map[string]string{"error": "storage limit must be at least 1 GB, or empty for no limit"})
		return
	}
	if req.TargetTPS != nil && *req.TargetTPS != 0 && (*req.TargetTPS < targetMin || *req.TargetTPS > targetMax) {
		writeJSON(w, 400, map[string]string{"error": "target speed must be between 1 and 100 tok/s, or empty for the default"})
		return
	}
	for _, v := range []*float64{req.KeepFreeVRAM, req.KeepFreeRAM} {
		if v != nil && (*v < 0 || *v > keepFreeMaxGB || *v != *v) {
			writeJSON(w, 400, map[string]string{"error": "memory to keep free must be between 0 and 1024 GB"})
			return
		}
	}
	if req.StorageFull != nil && *req.StorageFull != "" && *req.StorageFull != "refuse" {
		writeJSON(w, 400, map[string]string{"error": "storage_full must be empty or refuse"})
		return
	}
	c.mu.Lock()
	n, ok := c.nodes[id]
	if !ok {
		c.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("node")})
		return
	}
	if req.StorageGB != nil {
		n.StorageLimitGB = *req.StorageGB
	}
	if req.TargetTPS != nil {
		n.TargetTPS = *req.TargetTPS
	}
	if req.KeepFreeVRAM != nil {
		n.KeepFreeVRAMGB = *req.KeepFreeVRAM
	}
	if req.KeepFreeRAM != nil {
		n.KeepFreeRAMGB = *req.KeepFreeRAM
	}
	if req.StorageFull != nil {
		n.StorageFull = *req.StorageFull
	}
	if req.SleepAfter != nil {
		if d, _ := parseSleepAfter(*req.SleepAfter); d == 0 {
			n.SleepAfter = ""
		} else {
			n.SleepAfter = strings.TrimSpace(*req.SleepAfter)
		}
	}
	if req.Sandbox != nil {
		n.Sandbox = normSandbox(*req.Sandbox)
	}
	if req.IdleUnload != nil {
		n.IdleUnload = strings.TrimSpace(*req.IdleUnload)
	}
	if req.Name != nil {
		n.Name = strings.TrimSpace(*req.Name)
	}
	if req.ExecEnabled != nil {
		n.ExecEnabled = *req.ExecEnabled
	}
	if req.OpenExec != nil {
		n.OpenExec = *req.OpenExec
	}
	if req.MaxJobs != nil && *req.MaxJobs >= 0 {
		n.MaxJobs = *req.MaxJobs
	}
	if req.Labels != nil {
		n.Labels = normLabels(*req.Labels)
	}
	if req.EngineIdle != nil {
		n.EngineIdle = *req.EngineIdle
	}
	if req.OnBattery != nil {
		n.WorkOnBattery = *req.OnBattery
	}
	if req.YieldGPU != nil {
		n.YieldGPU = req.YieldGPU
	}
	if req.ModelControl != nil && (*req.ModelControl == "auto" || *req.ModelControl == "manual") {
		n.setModelControl(*req.ModelControl)
	}
	if req.ChatSwitch != nil {
		n.ChatSwitch = req.ChatSwitch
	}
	if req.TaskModels != nil {
		n.TaskModels = req.TaskModels
	}
	if req.ClearHours {
		n.Hours = nil
	} else if req.Hours != nil {
		n.Hours = req.Hours
	}
	c.saveNodesLocked()
	nc := c.peekLiveLocked(id).conn
	settings := c.nodeSettingsLocked(n)
	c.mu.Unlock()
	if nc != nil { // before the wait: two changes at once would reach the node in any order after it
		_ = nc.send("node.settings", settings)
	}
	c.nodesSavedNow()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) handleNodeDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.mu.Lock()
	rec, ok := c.nodes[id]
	if !ok {
		c.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("node")})
		return
	}
	wasLocal := rec.Local
	if wasLocal {
		c.settings.LocalNode = false
		c.saveSettingsKeptLocked()
	}
	nc := c.peekLiveLocked(id).conn
	delete(c.nodes, id)
	delete(c.lives, id) // everything in its nodeLive record at once
	for main, other := range c.nodes {
		if !slices.Contains(other.Pool, id) {
			continue
		}
		if kept := slices.DeleteFunc(slices.Clone(other.Pool), func(h string) bool { return h == id }); len(kept) > 0 {
			other.Pool = kept
		} else {
			c.poolEndsLocked(main) // its last helper is gone: no pool, and no note of one
		}
	}
	// Its other records too. They cannot come back: its messages and its disconnect are ignored
	// once it is out of c.nodes (handleNodeMessage, handleNodeWS).
	c.nt.mu.Lock()
	delete(c.nt.offlined, id)
	c.nt.mu.Unlock()
	c.saveNodesHowLocked(keepNoOld) // its key must not stay readable in the copy of the save before
	c.mu.Unlock()
	c.settingsSavedNow()
	c.nodesSavedNow()
	c.forgetNodeEvents(id)
	if nc != nil {
		_ = nc.send("node.remove", map[string]string{"reason": "removed in UI"})
		time.AfterFunc(2*time.Second, func() { nc.conn.Close(websocket.StatusNormalClosure, "removed") })
	}
	if wasLocal {
		go c.stopLocalNode() // the node wipes its own folders on the remove message
	}
	log.Printf("node %s removed", id)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) handleNewJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Command   string `json:"command"`
		InputName string `json:"input_name"`
		InputText string `json:"input_text"`
		Collect   string `json:"collect"`
		TimeoutS  int    `json:"timeout_s"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil || strings.TrimSpace(req.Command) == "" {
		writeJSON(w, 400, map[string]string{"error": "type a command to run"})
		return
	}
	c.mu.Lock()
	n, ok := c.nodes[id]
	nc := c.peekLiveLocked(id).conn
	if !ok || nc == nil {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
		return
	}
	if !n.ExecEnabled {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this node does not allow commands: turn on Allow commands in its details on the Nodes page first"})
		return
	}
	if n.Local && !c.nodeConfinesLocked(n) {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "the built-in node runs commands only when its sandbox keeps them out of the controller's files (Linux with Landlock, sandbox not off): run the command on another node"})
		return
	}
	if c.runningLocked(id) >= c.effectiveMaxLocked(n) {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "the node is busy (at its job limit): try again when a job ends, or raise the limit in its details"})
		return
	}
	argv := shellArgv(n.Hello, req.Command)
	timeout := req.TimeoutS
	if timeout <= 0 || timeout > 24*3600 {
		timeout = 600
	}
	job := &JobDispatch{JobID: newID("job"), Kind: "exec", TimeoutS: timeout}
	if req.InputText != "" {
		name := strings.TrimSpace(req.InputName)
		if name == "" {
			name = "input.txt"
		}
		job.Inputs = []FileEntry{inlineFile(name, []byte(req.InputText))}
	}
	for _, p := range strings.Split(req.Collect, ",") {
		if p = strings.TrimSpace(p); p != "" {
			job.Collect = append(job.Collect, p)
		}
	}
	job.Spec, _ = json.Marshal(ExecSpec{Argv: argv, Stream: true, Network: "allow"}) // typed by the owner: trusted
	rec := c.newJobLocked(id, job, req.Command)
	rec.bring = true
	c.mu.Unlock()

	if err := nc.send("job.dispatch", job); err != nil {
		c.mu.Lock()
		c.finishJobLocked(rec, "failed", errf("send_failed", true, "%v", err))
		c.mu.Unlock()
		writeJSON(w, 502, map[string]string{"error": "could not reach node: " + err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"job_id": job.JobID})
}

func displayName(n *NodeRec) string {
	if n.Name != "" {
		return n.Name
	}
	if n.Hello != nil && n.Hello.Hostname != "" {
		return n.Hello.Hostname
	}
	return n.ID
}

// handleGetJob answers with one job. The record is live and can carry a megabyte of output, so it is
// encoded while c.mu is held and written after the unlock: a client that stops reading must not hold c.mu.
func (c *Controller) handleGetJob(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	j, ok := c.jobs[r.PathValue("id")]
	var b []byte
	var err error
	if ok {
		b, err = json.Marshal(j)
	}
	c.mu.Unlock()
	if !ok {
		writeJSON(w, 404, map[string]string{"error": gone("job")})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "the controller could not write its answer: see its log for the reason"})
		return
	}
	writeBytesGzip(w, r, 200, b)
}

func (c *Controller) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	j, ok := c.jobs[r.PathValue("id")]
	var nc *nodeConn
	if ok {
		if nc = c.peekLiveLocked(j.NodeID).conn; nc != nil {
			j.stop = true
		}
	}
	c.mu.Unlock()
	if !ok || nc == nil {
		writeJSON(w, 409, map[string]string{"error": "the job has ended or its node is offline, so it cannot be stopped"})
		return
	}
	_ = nc.send("job.cancel", JobCancel{JobID: j.ID, Reason: "user"})
	writeJSON(w, 200, map[string]bool{"ok": true})
}
