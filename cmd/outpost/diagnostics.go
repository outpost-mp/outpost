package main

// Diagnostics: one zip to attach to a bug report, and node logs on demand.
//
// The zip holds the controller's recent log, versions, node hardware,
// state and history, the event logs of recent tasks and Settings with every key, token,
// password and address removed. Node logs are fetched from each online node over
// its existing connection (node_ask.go). Nothing is written to disk.

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ctlLog keeps the end of the controller's own log in memory (on Linux the
// log otherwise only goes to journald). Installed by runController.
var ctlLog = &ringLog{max: 1 << 20}

var ctlStarted = time.Now()

// handleNodeLogs returns the tail of one of a node's logs.
// GET /api/nodes/{id}/logs?source=node|tray|llama&lines=500
func (c *Controller) handleNodeLogs(w http.ResponseWriter, r *http.Request) {
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	var out LogTail
	err := c.ask(r.PathValue("id"), "log.tail", LogTailArgs{Source: r.URL.Query().Get("source"), Lines: lines}, 10*time.Second, &out)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, out)
}

// secretKey matches settings fields that must never leave the controller.
var secretKey = regexp.MustCompile(`(?i)(enc|token|key|secret|pass(word)?|url|hash)$`)

// ownWords are the settings fields that hold text people wrote.
var ownWords = map[string]bool{"instructions": true, "chat_instructions": true, "chat_personas": true}

const removed = "(removed)"

// redact blanks every secret-looking field in a JSON value, and every address in the other ones.
func redact(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if secretKey.MatchString(k) || ownWords[k] {
				if s, ok := x.(string); ok && s == "" {
					continue
				}
				t[k] = removed
				continue
			}
			t[k] = redact(x)
		}
	case []any:
		secret := false // the item before was an argument like --api-key
		for i := range t {
			s, isText := t[i].(string)
			name, _, has := strings.Cut(s, "=")
			arg := isText && strings.HasPrefix(s, "-") && secretKey.MatchString(name)
			switch {
			case arg && has:
				t[i] = name + "=" + removed
			case secret && isText && !strings.HasPrefix(s, "--"): // a key can begin with one "-"
				t[i] = removed
			default:
				t[i] = redact(t[i])
			}
			secret = arg && !has || isText && diagBearerAlone.MatchString(s)
		}
	case string:
		return withoutAddresses(t)
	}
	return v
}

var (
	diagBearer      = regexp.MustCompile(`(?i)\b(bearer\s+)[^\s"',;]+`)
	diagBearerAlone = regexp.MustCompile(`(?i)\bbearer\s*$`) // the token is the next argument
	diagURL         = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"'<>]+`)
	diagShare       = regexp.MustCompile(`(^|[\s"'(])(\\\\|//)[^\s\\/"']+`) // \\server\folder or //server/folder
	diagLookup      = regexp.MustCompile(`\blookup [^\s:]+`)                // Go's "dial tcp: lookup NAME on SERVER"
	diagHost        = regexp.MustCompile(`\b(?:[A-Za-z0-9_-]+\.)+[A-Za-z]{2,}:\d{1,5}\b`)
	diagIPv4        = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)
	diagMAC         = regexp.MustCompile(`(?i)\b[0-9a-f]{2}(?:[:-][0-9a-f]{2}){5}\b`)
	diagIPv6        = regexp.MustCompile(`\w*:[\w:.%]*`) // or anything else with a colon: ParseAddr decides
)

// withoutAddresses takes web, network and hardware addresses, and the token after "Bearer", out of a text: they can
// stand in any field (a proxy list, the address a node connected from, an error). This machine's own (127.0.0.1, 0.0.0.0) say nothing and stay.
func withoutAddresses(s string) string {
	s = diagBearer.ReplaceAllString(s, "${1}"+removed)
	s = diagURL.ReplaceAllString(s, removed)
	s = diagShare.ReplaceAllString(s, "${1}${2}"+removed)
	s = diagLookup.ReplaceAllString(s, "lookup "+removed)
	s = diagHost.ReplaceAllString(s, removed)
	s = diagMAC.ReplaceAllString(s, removed)
	ip := func(m string) string {
		end := strings.TrimRight(m, ":.")
		if a, err := netip.ParseAddr(end); err != nil || a.IsLoopback() || a.IsUnspecified() {
			return m
		}
		return removed + m[len(end):]
	}
	return diagIPv6.ReplaceAllStringFunc(diagIPv4.ReplaceAllStringFunc(s, ip), ip)
}

func redactedJSON(x any) []byte {
	b, _ := json.Marshal(x)
	return redactEncoded(b)
}

// redactEncoded is redactedJSON for a value that is already encoded.
func redactEncoded(b []byte) []byte {
	var v any
	_ = json.Unmarshal(b, &v)
	out, _ := json.MarshalIndent(redact(v), "", "  ")
	return out
}

type diagOptions struct {
	NodeLogs bool `json:"node_logs"`
	TrayLogs bool `json:"tray_logs"`
	Prompts  bool `json:"prompts"`
}

// handleDiagnostics streams the zip. POST /api/diagnostics
func (c *Controller) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	opt := diagOptions{NodeLogs: true, TrayLogs: true}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&opt)
	name := "outpost-diagnostics-" + time.Now().Format("2006-01-02-1504") + ".zip"
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	if err := c.writeDiagnostics(w, opt); err != nil {
		log.Printf("the diagnostics file is incomplete: %v", explainErr(err))
	}
}

func (c *Controller) writeDiagnostics(w io.Writer, opt diagOptions) error {
	z := zip.NewWriter(w)
	add := func(name string, b []byte) {
		if f, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now()}); err == nil {
			_, _ = f.Write(b)
		}
	}

	c.mu.Lock()
	settings := c.settings
	type nodeDiag struct {
		Name      string        `json:"name"`
		ID        string        `json:"id"`
		Online    bool          `json:"online"`
		LastSeen  *time.Time    `json:"last_seen,omitempty"`
		Rec       *NodeRec      `json:"record"`
		Heartbeat *Heartbeat    `json:"heartbeat,omitempty"`
		Update    *UpdateStatus `json:"update,omitempty"`
		version   string        // agent version and platform, for the summary
	}
	var nodes []nodeDiag
	var online []string
	for id, n := range c.nodes {
		d := nodeDiag{Name: displayName(n), ID: id, Rec: n, Heartbeat: c.peekLiveLocked(id).hb, Update: c.peekLiveLocked(id).update}
		if ok := c.peekLiveLocked(id).conn != nil; ok {
			d.Online = true
			online = append(online, id)
		}
		if t, ok := c.lastSeenOfLocked(id); ok {
			t := t
			d.LastSeen = &t
		}
		if n.Hello != nil {
			d.version = n.Hello.AgentVersion + " " + n.Hello.OS + "/" + n.Hello.Arch
		}
		nodes = append(nodes, d)
	}
	names := map[string]string{}
	for _, n := range nodes {
		names[n.ID] = n.Name
	}
	models := make([]*ModelRec, 0, len(c.models))
	for _, m := range c.models {
		models = append(models, m)
	}
	tasks := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	// The settings, node and model records are live: handlers and node messages change them under c.mu
	// (settings.Notify.Events is a map shared with c.settings). So they are encoded here, before the
	// unlock, as stateJSON does; encoding them later was a data race that could stop the controller.
	settingsJSON, _ := json.Marshal(settings)
	nodesJSON, _ := json.Marshal(nodes)
	modelsJSON, _ := json.Marshal(models)
	nModels := len(models)
	c.mu.Unlock()

	var sum strings.Builder
	fmt.Fprintf(&sum, "Outpost diagnostics, %s\n\n", time.Now().Format(time.RFC1123))
	fmt.Fprintf(&sum, "Controller version: %s (%s, %s)\n", Version, thisPlatform(), runtime.Version())
	fmt.Fprintf(&sum, "Up since: %s (%s)\n", ctlStarted.Format(time.RFC3339), time.Since(ctlStarted).Round(time.Second))
	fmt.Fprintf(&sum, "Data folder free: %s\n", humanBytes(int64(diskFree(c.dataDir))))
	fmt.Fprintf(&sum, "Nodes: %d (%d online)\nModels: %d\nTasks: %d\n\n", len(nodes), len(online), nModels, len(tasks))
	for _, n := range nodes {
		st := "offline"
		if n.Online {
			st = "online"
		}
		fmt.Fprintf(&sum, "  %-24s %-8s %s\n", n.Name, st, n.version)
	}
	// Programs the controller itself runs: git problems are the most common "works on one machine" report.
	fmt.Fprintf(&sum, "\nPrograms on the controller:\n  git: %s\n  ssh: %s\n", toolVersionLine("git", "--version"), toolVersionLine("ssh", "-V"))
	if ents, _ := os.ReadDir(c.agentDir()); len(ents) > 0 {
		var kept []string
		for _, e := range ents {
			if e.IsDir() && strings.HasPrefix(e.Name(), "state-before-") {
				kept = append(kept, strings.TrimPrefix(e.Name(), "state-before-"))
			}
		}
		if len(kept) > 0 {
			fmt.Fprintf(&sum, "State copies kept from before updates to: %s\n", strings.Join(kept, ", "))
		}
	}
	if notes := c.recoveredList(); len(notes) > 0 {
		fmt.Fprintf(&sum, "\nRecovered at start-up:\n  %s\n", strings.Join(notes, "\n  "))
	}
	add("summary.txt", []byte(sum.String()))
	add("controller.log", []byte(ctlLog.String()))
	// Reports the freeze watchdog wrote before restarting the controller (watchdog.go).
	// And the reports of runs that ended with an internal error (crash.go).
	if freezes, _ := filepath.Glob(filepath.Join(c.dataDir, "freeze-*.txt")); len(freezes) > 0 || len(crashReports(c.dataDir)) > 0 {
		for _, f := range append(freezes, crashReports(c.dataDir)...) {
			if b, err := os.ReadFile(f); err == nil {
				add(filepath.Base(f), b)
			}
		}
	}
	add("settings.json", redactEncoded(settingsJSON))
	add("nodes.json", redactEncoded(nodesJSON))
	add("node-history.txt", []byte(c.nodeHistoryText(names)))
	add("metrics.txt", []byte(c.renderMetrics()))
	add("models.json", redactEncoded(modelsJSON))

	// Recent tasks: status and event log (prompts only when asked).
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].Created.After(tasks[j].Created) })
	if len(tasks) > 20 {
		tasks = tasks[:20]
	}
	for _, t := range tasks {
		t.mu.Lock()
		var b strings.Builder
		fmt.Fprintf(&b, "Task %s\nTitle: %s\nStatus: %s\nPlanner: %s\nCreated: %s\nTests: %s  Build: %s  Fix rounds: %d\n",
			t.ID, t.Title, t.Status, t.Planner, t.Created.Format(time.RFC3339), t.TestStatus, t.BuildStatus, t.FixRounds)
		if t.Error != "" {
			fmt.Fprintf(&b, "Error: %s\n", t.Error)
		}
		if opt.Prompts {
			fmt.Fprintf(&b, "\nPrompt:\n%s\n", t.Prompt)
		}
		b.WriteString("\nSubtasks:\n")
		for _, s := range t.Subtasks {
			fmt.Fprintf(&b, "  %s %-10s node=%s %s\n", s.ID, s.Status, firstNonEmpty(s.NodeName, names[s.Node]), s.Error)
		}
		b.WriteString("\nEvents:\n")
		for _, e := range t.Events {
			fmt.Fprintf(&b, "  %s %-5s %s\n", e.Time.Format("01-02 15:04:05"), e.Level, e.Text)
		}
		if t.TestOutput != "" {
			fmt.Fprintf(&b, "\nLast test output:\n%s\n", t.TestOutput)
		}
		t.mu.Unlock()
		add("tasks/"+t.ID+".txt", []byte(b.String()))
	}

	// Node logs, fetched in parallel.
	if opt.NodeLogs || opt.TrayLogs {
		type got struct {
			name string
			b    []byte
		}
		var mu sync.Mutex
		var files []got
		var wg sync.WaitGroup
		folder := map[string]string{} // node id -> its folder in the zip: two nodes can have the same name
		used := map[string]bool{}
		for _, id := range online {
			f := safeName(names[id])
			if used[f] {
				f += "-" + id
			}
			used[f], folder[id] = true, f
		}
		for _, id := range online {
			var srcs []string
			if opt.NodeLogs {
				srcs = append(srcs, "node", "llama")
			}
			if opt.TrayLogs {
				srcs = append(srcs, "tray")
			}
			for _, src := range srcs {
				wg.Add(1)
				go func(id, src string) {
					defer wg.Done()
					var lt LogTail
					text := ""
					if err := c.ask(id, "log.tail", LogTailArgs{Source: src, Lines: 2000}, 10*time.Second, &lt); err != nil {
						text = "(could not read: " + err.Error() + ")\n"
					} else {
						text = lt.Text
						if lt.Note != "" {
							text = "(" + lt.Note + ")\n" + text
						}
					}
					mu.Lock()
					files = append(files, got{"nodes/" + folder[id] + "/" + src + ".log", []byte(text)})
					mu.Unlock()
				}(id, src)
			}
		}
		wg.Wait()
		sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
		for _, f := range files {
			add(f.name, f.b)
		}
	}
	return z.Close()
}

// nodeHistoryText is every node's History (node_events.go), newest first: a node that is offline cannot send
// its own log, so this is what there is about how it went.
func (c *Controller) nodeHistoryText(names map[string]string) string {
	ids := slices.SortedFunc(maps.Keys(names), func(a, b string) int { return strings.Compare(names[a]+a, names[b]+b) })
	e := c.nodeEventsStore()
	e.mu.Lock()
	defer e.mu.Unlock()
	var b strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&b, "%s\n", nodeInLog(names[id], id))
		list := e.events[id]
		for i := len(list) - 1; i >= 0; i-- {
			ev := list[i]
			fmt.Fprintf(&b, "  %s %-13s %s\n", ev.T.Format("01-02 15:04:05"), ev.Kind, joinParts(cleanLine(ev.Text), cleanLine(ev.Error), cleanLine(ev.Detail)))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// safeName makes a node name usable as a folder name in the zip.
func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' || r < 32 {
			return '_'
		}
		return r
	}, s)
	if s == "" || s == "." || s == ".." {
		return "node"
	}
	return s
}

// toolVersionLine runs a program's version command for the diagnostics summary: a short time limit, a bare
// environment (only PATH), and the first line of what it prints.
func toolVersionLine(name string, args ...string) string {
	path, err := exec.LookPath(name)
	if err != nil {
		return "not installed"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput() // ssh -V prints to stderr
	line := firstLine(strings.TrimSpace(string(out)), 200)
	if line == "" && err != nil {
		return "could not run (" + firstLine(err.Error(), 100) + ")"
	}
	return line
}
