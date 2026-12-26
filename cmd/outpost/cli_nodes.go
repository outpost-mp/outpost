package main

// Command line client, part two: `outpost nodes ...` and the helpers the newer commands share (flags mixed with
// positional arguments, the cluster state, finding a node by name). Like cli.go it uses only existing routes, so the
// controller decides what a token may do (most node actions need an admin's Full access token).

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"
)

// parseArgs parses flags that may come before, between or after positional arguments ("nodes logs n1 --lines 50").
// A lone "--" ends the flags; everything after it is positional.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, nil
		}
		// fs.Parse stops at the first non-flag, or after "--" (which it consumes). Tell the two apart.
		if consumed := len(args) - len(rest); consumed > 0 && args[consumed-1] == "--" {
			return append(pos, rest...), nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

// cliStart parses a subcommand's flags and builds the client. It returns the positional arguments; a nil client
// means the caller returns code.
func cliStart(name, usage string, fs *flag.FlagSet, cc *cliCommon, args []string, minPos, maxPos int, out, errOut io.Writer) ([]string, *cliClient, int) {
	pos, ok, code := cliParse(name, usage, fs, cc, args, minPos, maxPos, out, errOut)
	if !ok {
		return nil, nil, code
	}
	c, code := newCLIClient(*cc, out, errOut)
	return pos, c, code
}

// cliNode is the part of a node in /api/state that the CLI reads.
type cliNode struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Online      bool       `json:"online"`
	RunningJobs int        `json:"running_jobs"`
	ExecEnabled bool       `json:"exec_enabled"`
	Waking      bool       `json:"waking"`
	AsleepSince *time.Time `json:"asleep_since"`
	Health      string     `json:"health"`
	LendingTo   string     `json:"lending_to"`
	Hello       *struct {
		AgentVersion string    `json:"agent_version"`
		Container    bool      `json:"container"`
		Hostname     string    `json:"hostname"`
		OS           string    `json:"os"`
		Arch         string    `json:"arch"`
		CPU          CPUInfo   `json:"cpu"`
		RAMBytes     uint64    `json:"ram_bytes"`
		GPUs         []GPUInfo `json:"gpus"`
		Shell        string    `json:"shell"`
	} `json:"hello"`
	Heartbeat *struct {
		LoadedModel   string `json:"loaded_model"`
		InferenceRdy  bool   `json:"inference_ready"`
		InferenceBusy int    `json:"inference_busy"`
		LlamaError    string `json:"llama_error"`
		Paused        bool   `json:"paused"`
		IdleUnloaded  bool   `json:"idle_unloaded"`
		Engine        string `json:"engine"`
	} `json:"heartbeat"`
	LoadPrefs *ModelLoad `json:"load_prefs"`
	Pool      []string   `json:"pool"`      // the nodes that lend it memory for LoadPrefs
	UpdateTo  string     `json:"update_to"` // a newer version that can be sent to it
	ImageTo   string     `json:"image_to"`  // a newer version that comes with its container image
}

func (n *cliNode) label() string {
	if n.Name != "" {
		return n.Name
	}
	if n.Hello != nil && n.Hello.Hostname != "" {
		return n.Hello.Hostname
	}
	return n.ID
}

// state is one word for the NODES table: offline, asleep, waking, paused, loading, busy, idle.
func (n *cliNode) state() string {
	switch {
	case n.Waking:
		return "waking"
	case !n.Online && n.AsleepSince != nil:
		return "asleep"
	case !n.Online:
		return "offline"
	case n.Heartbeat == nil:
		return "online"
	case n.Heartbeat.Paused:
		return "paused"
	case n.Heartbeat.LlamaError != "":
		return "error"
	case n.Heartbeat.LoadedModel != "" && !n.Heartbeat.InferenceRdy && !n.Heartbeat.IdleUnloaded:
		return "loading"
	case n.Heartbeat.InferenceBusy+n.RunningJobs > 0:
		return "busy"
	}
	return "idle"
}

type cliState struct {
	Version string    `json:"version"`
	Nodes   []cliNode `json:"nodes"`
}

func sortNodes(nodes []cliNode) {
	sort.SliceStable(nodes, func(i, j int) bool {
		return strings.ToLower(nodes[i].label()) < strings.ToLower(nodes[j].label())
	})
}

// nodeTroubles says under a table of nodes why a node is in the state error. It goes to stderr: the table stays a table.
func (st *cliState) nodeTroubles(errOut io.Writer) {
	for i := range st.Nodes {
		if n := &st.Nodes[i]; n.state() == "error" {
			fmt.Fprintf(errOut, "%s: %s\n", cliLine(n.label()), cliLine(n.Heartbeat.LlamaError))
		}
	}
}

func (c *cliClient) state() (*cliState, json.RawMessage, error) {
	var st cliState
	raw, err := c.getJSON("/api/state", &st)
	if err != nil {
		return nil, nil, err
	}
	return &st, raw, nil
}

// findNode matches a node by ID, then by name (any case), then by a unique start of its name or ID.
func findNode(nodes []cliNode, want string) (*cliNode, error) {
	w := strings.ToLower(strings.TrimSpace(want))
	if w == "" {
		return nil, errors.New("name a node: outpost nodes lists them")
	}
	for i := range nodes {
		if nodes[i].ID == want {
			return &nodes[i], nil
		}
	}
	for i := range nodes {
		if strings.ToLower(nodes[i].label()) == w {
			return &nodes[i], nil
		}
	}
	var hits []*cliNode
	for i := range nodes {
		if strings.HasPrefix(strings.ToLower(nodes[i].label()), w) || strings.HasPrefix(strings.ToLower(nodes[i].ID), w) {
			hits = append(hits, &nodes[i])
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		var names []string
		for i := range nodes {
			names = append(names, nodes[i].label())
		}
		sort.Strings(names)
		return nil, fmt.Errorf("no node called %q (nodes: %s)", want, strings.Join(names, ", "))
	}
	var names []string
	for _, n := range hits {
		names = append(names, n.label())
	}
	return nil, fmt.Errorf("%q matches more than one node: %s", want, strings.Join(names, ", "))
}

// cliSize prints a byte count the way the web UI does: GB with one decimal, MB below 1 GB.
func cliSize(b uint64) string {
	switch {
	case b == 0:
		return "-"
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b < 1<<20:
		return "<1 MB"
	default:
		return fmt.Sprintf("%d MB", b>>20)
	}
}

// gpuText is the node's best discrete GPU and its memory, or "-" for none; "+N" counts the others.
func gpuText(gpus []GPUInfo) string {
	var best *GPUInfo
	n := 0
	for i := range gpus {
		if gpus[i].Integrated {
			continue
		}
		n++
		if best == nil || gpus[i].VRAMBytes > best.VRAMBytes {
			best = &gpus[i]
		}
	}
	if best == nil {
		return "-"
	}
	s := best.Name
	if best.VRAMBytes > 0 {
		s += " " + cliSize(best.VRAMBytes)
	}
	if n > 1 {
		s += fmt.Sprintf(" +%d", n-1)
	}
	return s
}

func cliNodes(args []string, out, errOut io.Writer) int {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "list", "ls":
			args = args[1:]
		case "logs":
			return cliNodeLogs(args[1:], out, errOut)
		case "bench":
			return cliNodeBench(args[1:], out, errOut)
		case "pause", "resume", "restart", "wake":
			return cliNodeAct(args[0], args[1:], out, errOut)
		default:
			return cliUnknown("nodes", args[0], errOut)
		}
	}
	var cc cliCommon
	fs := flag.NewFlagSet("nodes", flag.ContinueOnError)
	wide := fs.Bool("wide", false, "also show node IDs and CPUs, and shorten nothing")
	_, c, code := cliStart("nodes", "[--wide] [--json]", fs, &cc, args, 0, 0, out, errOut)
	if c == nil {
		return code
	}
	st, raw, err := c.state()
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if cc.asJSON {
		var v struct {
			Nodes json.RawMessage `json:"nodes"`
		}
		_ = json.Unmarshal(raw, &v)
		fmt.Fprintln(out, string(v.Nodes))
		return cliOK
	}
	sortNodes(st.Nodes)
	rows := [][]string{{"NODE", "STATE", "VERSION", "PLATFORM", "RAM", "GPU", "MODEL"}}
	if *wide {
		rows[0] = append(rows[0], "ID", "CPU")
	}
	for i := range st.Nodes {
		n := &st.Nodes[i]
		ver, plat, ram, gpu, model, cpu := "-", "-", "-", "-", "-", "-"
		if h := n.Hello; h != nil {
			ver = firstNonEmpty(h.AgentVersion, "-")
			plat = h.OS + "/" + h.Arch
			ram = cliSize(h.RAMBytes)
			gpu = gpuText(h.GPUs)
			if h.CPU.Model != "" {
				cpu = fmt.Sprintf("%s (%d cores)", h.CPU.Model, h.CPU.Cores)
			}
		}
		if n.Online && n.Heartbeat != nil && n.Heartbeat.LoadedModel != "" {
			model = n.Heartbeat.LoadedModel
			if n.Heartbeat.IdleUnloaded {
				model += " (idle, unloaded)"
			}
		} else if n.LendingTo != "" {
			model = "lending memory to " + n.LendingTo
		}
		row := []string{n.label(), n.state(), ver, plat, ram, gpu, model}
		if *wide {
			row = append(row, n.ID, cpu)
		}
		rows = append(rows, row)
	}
	if *wide {
		cliTable(struct{ io.Writer }{out}, rows) // not a terminal to cliTable
	} else {
		cliTable(out, rows)
	}
	if len(st.Nodes) == 0 {
		fmt.Fprintln(errOut, "no nodes yet: Add node on the Nodes page of the web UI shows the command for a machine")
	}
	st.nodeTroubles(errOut)
	return cliOK
}

func cliNodeLogs(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("nodes logs", flag.ContinueOnError)
	source := fs.String("source", "node", "`which` log: node, llama (the model server) or tray")
	lines := fs.Int("lines", 200, "how `many` lines from the end")
	pos, c, code := cliStart("nodes logs", "NODE [--source node|llama|tray] [--lines 200]", fs, &cc, args, 1, 1, out, errOut)
	if c == nil {
		return code
	}
	switch *source {
	case "node", "llama", "tray":
	default:
		fmt.Fprintln(errOut, "error: --source must be node, llama or tray")
		return 2
	}
	if *lines < 1 {
		fmt.Fprintln(errOut, "error: --lines must be 1 or more")
		return 2
	}
	st, _, err := c.state()
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	n, err := findNode(st.Nodes, pos[0])
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliFailed
	}
	if !n.Online {
		fmt.Fprintf(errOut, "error: %s is offline; its logs are on the machine itself\n", n.label())
		return cliFailed
	}
	q := url.Values{"source": {*source}, "lines": {fmt.Sprint(*lines)}}
	var lt LogTail
	raw, err := c.getJSON("/api/nodes/"+url.PathEscape(n.ID)+"/logs?"+q.Encode(), &lt)
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if cc.asJSON {
		fmt.Fprintln(out, string(raw))
		return cliOK
	}
	if lt.Note != "" {
		fmt.Fprintln(errOut, lt.Note)
	}
	fmt.Fprint(out, lt.Text)
	if lt.Text != "" && !strings.HasSuffix(lt.Text, "\n") {
		fmt.Fprintln(out)
	}
	return cliOK
}

// cliNodeAct runs `nodes pause|resume|restart|wake NODE`.
func cliNodeAct(verb string, args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("nodes "+verb, flag.ContinueOnError)
	var now *bool
	var dur *time.Duration
	usage := "NODE"
	if verb == "pause" {
		now = fs.Bool("now", false, "move running work to other nodes instead of letting it finish")
		dur = fs.Duration("for", 0, "resume on its own after this long, e.g. 2h (default: until resumed)")
		usage = "NODE [--now] [--for 2h]"
	}
	pos, c, code := cliStart("nodes "+verb, usage, fs, &cc, args, 1, 1, out, errOut)
	if c == nil {
		return code
	}
	st, _, err := c.state()
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	n, err := findNode(st.Nodes, pos[0])
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliFailed
	}
	path, body, done := "/api/nodes/"+url.PathEscape(n.ID)+"/", "{}", ""
	switch verb {
	case "pause":
		if *dur < 0 || *dur > 7*24*time.Hour {
			fmt.Fprintln(errOut, "error: --for must be between 0 and a week")
			return 2
		}
		p := NodePause{Mode: "drain", Minutes: int((*dur + time.Minute - 1) / time.Minute)}
		if *now {
			p.Mode = "now"
		}
		b, _ := json.Marshal(p)
		path, body, done = path+"pause", string(b), "paused"
		if *dur > 0 {
			done += " for " + dur.String()
		}
	case "resume":
		path, body, done = path+"pause", `{"mode":"resume"}`, "resumed"
	case "restart":
		path, done = path+"restart", "restarting"
	case "wake":
		path, done = path+"wake", "wake packet sent"
	}
	b, status, err := c.do("POST", path, strings.NewReader(body), "application/json")
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if status/100 != 2 {
		fmt.Fprintln(errOut, "error:", apiError(status, b))
		if status == 401 || status == 403 {
			return cliConnError
		}
		return cliFailed
	}
	fmt.Fprintf(out, "%s: %s\n", n.label(), done)
	return cliOK
}
