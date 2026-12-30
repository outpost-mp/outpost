package main

// `outpost models`, `models load MODEL --node N [--wait]` and `models unload NODE`. Loading picks settings the way
// /load in chat does, with one difference: the node's saved load settings are reused only when they were for the
// same model, otherwise the controller's suggested context size for this node is used and the node decides the rest.

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"
)

type cliModel struct {
	Name       string `json:"name"`
	Label      string `json:"label"`
	Status     string `json:"status"`
	BytesDone  int64  `json:"bytes_done"`
	BytesTotal int64  `json:"bytes_total"`
	Error      string `json:"error"`
	Vision     bool   `json:"vision"`
	Speech     bool   `json:"speech"`
	Rerank     bool   `json:"rerank"`
	Decision   bool   `json:"decision"`
	Embedding  bool   `json:"embedding"`
	Picture    bool   `json:"picture"`
	Format     string `json:"format"`
}

func (c *cliClient) models() ([]cliModel, json.RawMessage, error) {
	var v struct {
		Models []cliModel `json:"models"`
	}
	raw, err := c.getJSON("/api/models", &v)
	return v.Models, raw, err
}

// findModel picks a ready library model by exact name or label, else the shortest name containing the words. A part of a
// name finds only models that chat: an embedding or speech model is not loaded in the place of one by accident.
func findModel(models []cliModel, want string) (*cliModel, error) {
	w := strings.ToLower(strings.TrimSpace(want))
	var ready []*cliModel
	for i := range models {
		if models[i].Status == "ready" {
			ready = append(ready, &models[i])
		}
	}
	for _, m := range ready {
		if strings.ToLower(m.Name) == w || (m.Label != "" && strings.ToLower(m.Label) == w) {
			return m, nil
		}
	}
	var hits []*cliModel
	var other *cliModel
	for _, m := range ready {
		if !strings.Contains(strings.ToLower(m.Name+" "+m.Label), w) {
			continue
		}
		if m.Embedding || m.Speech || m.Rerank || m.Decision || m.Picture {
			other = m
			continue
		}
		hits = append(hits, m)
	}
	if len(hits) == 0 {
		for i := range models {
			if models[i].Status != "ready" && strings.Contains(strings.ToLower(models[i].Name+" "+models[i].Label), w) {
				return nil, fmt.Errorf("%s is in the library but %s, not ready", models[i].Name, firstNonEmpty(models[i].Status, "not ready"))
			}
		}
		if other != nil {
			return nil, fmt.Errorf("only %s matches %q, and it is a model for another job (%s): give its full name if you mean it", other.Name, want, modelKind(other))
		}
		return nil, fmt.Errorf("no model in the library matches %q (see outpost models)", want)
	}
	sort.SliceStable(hits, func(i, j int) bool { return len(hits[i].Name) < len(hits[j].Name) })
	return hits[0], nil
}

func modelKind(m *cliModel) string {
	switch {
	case m.Embedding:
		return "embedding"
	case m.Rerank:
		return "reranker"
	case m.Decision:
		return "decision"
	case m.Speech:
		return "speech"
	case m.Picture:
		return "picture"
	case m.Vision:
		return "vision"
	case m.Format == modelFormatHF:
		return "vllm"
	}
	return "chat"
}

func cliModels(args []string, out, errOut io.Writer) int {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "list", "ls":
			args = args[1:]
		case "load":
			return cliModelLoad(args[1:], out, errOut)
		case "unload":
			return cliModelUnload(args[1:], out, errOut)
		case "catalog":
			return cliModelCatalog(args[1:], out, errOut)
		case "add":
			return cliModelAdd(args[1:], out, errOut)
		default:
			return cliUnknown("models", args[0], errOut)
		}
	}
	var cc cliCommon
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	_, c, code := cliStart("models", "[--json]", fs, &cc, args, 0, 0, out, errOut)
	if c == nil {
		return code
	}
	models, raw, err := c.models()
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if cc.asJSON {
		var v struct {
			Models json.RawMessage `json:"models"`
		}
		_ = json.Unmarshal(raw, &v)
		fmt.Fprintln(out, string(v.Models))
		return cliOK
	}
	st, _, err := c.state()
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	on := map[string][]string{}
	for i := range st.Nodes {
		if n := &st.Nodes[i]; n.Online && n.Heartbeat != nil && n.Heartbeat.LoadedModel != "" && !n.Heartbeat.IdleUnloaded {
			on[n.Heartbeat.LoadedModel] = append(on[n.Heartbeat.LoadedModel], n.label())
		}
	}
	rows := [][]string{{"MODEL", "STATUS", "SIZE", "KIND", "LOADED ON"}}
	for i := range models {
		m := &models[i]
		status := m.Status
		if status == "downloading" && m.BytesTotal > 0 {
			status = fmt.Sprintf("%d%%", m.BytesDone*100/m.BytesTotal)
		}
		where := "-"
		if l := on[m.Name]; len(l) > 0 {
			sort.Strings(l)
			where = strings.Join(l, ", ")
		}
		rows = append(rows, []string{m.Name, status, cliSize(uint64(max(m.BytesTotal, 0))), modelKind(m), where})
	}
	cliTable(out, rows)
	for i := range models {
		if m := &models[i]; m.Status == "failed" && m.Error != "" {
			fmt.Fprintf(errOut, "%s: %s\n", m.Name, cliLine(m.Error))
		}
	}
	if len(models) == 0 {
		fmt.Fprintln(errOut, "the library is empty: outpost models catalog lists models to add")
	}
	return cliOK
}

func cliModelLoad(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("models load", flag.ContinueOnError)
	nodeArg := fs.String("node", "", "the `node` to load it on (needed when more than one node is online)")
	ctx := fs.Int("ctx", 0, "context size in `tokens` (default: the size the controller suggests for this node)")
	wait := fs.Bool("wait", false, "wait until the model answers")
	timeout := fs.Duration("timeout", 15*time.Minute, "with --wait: stop waiting after this long")
	pos, c, code := cliStart("models load", "MODEL [--node NODE] [--ctx N] [--wait] [--timeout 15m]", fs, &cc, args, 1, 1, out, errOut)
	if c == nil {
		return code
	}
	if *ctx < 0 {
		fmt.Fprintln(errOut, "error: --ctx must be a number of tokens, like 32768")
		return 2
	}
	st, raw, err := c.state()
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	var node *cliNode
	if *nodeArg != "" {
		if node, err = findNode(st.Nodes, *nodeArg); err != nil {
			fmt.Fprintln(errOut, "error:", explainErr(err))
			return cliFailed
		}
	} else {
		var online []string
		for i := range st.Nodes {
			if st.Nodes[i].Online {
				online = append(online, st.Nodes[i].label())
				node = &st.Nodes[i]
			}
		}
		if len(online) != 1 {
			if len(online) == 0 {
				fmt.Fprintln(errOut, "error: no node is online")
			} else {
				sort.Strings(online)
				fmt.Fprintf(errOut, "error: pick a node with --node (online: %s)\n", strings.Join(online, ", "))
			}
			return 2
		}
	}
	if !node.Online {
		fmt.Fprintf(errOut, "error: %s is offline\n", node.label())
		return cliFailed
	}
	models, _, err := c.models()
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	m, err := findModel(models, pos[0])
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliFailed
	}
	req := map[string]any{"name": m.Name, "ctx": *ctx, "gpu_layers": "", "threads": 0, "extra_args": "", "pool": []string{}}
	if p := node.LoadPrefs; p != nil && p.Name == m.Name {
		// The same model again: reuse what was chosen for it last time, as the web UI's dialog would.
		req["gpu_layers"], req["threads"], req["extra_args"] = p.GPULayers, p.Threads, strings.Join(p.ExtraArgs, " ")
		req["cache_type"], req["flash_attn"], req["draft"], req["parallel"], req["cpu_moe"] = p.CacheType, p.FlashAttn, p.Draft, p.Parallel, p.CPUMoe
		req["split_mode"] = p.SplitMode
		if len(node.Pool) > 0 { // without it the controller takes the pool apart
			req["pool"] = node.Pool
		}
		if *ctx == 0 {
			req["ctx"] = p.Ctx
		}
	} else if *ctx == 0 {
		// The controller's suggestion for this node and model: the context that fits next to the weights.
		var lo struct {
			Options []LoadOption `json:"options"`
		}
		if _, err := c.getJSON("/api/nodes/"+url.PathEscape(node.ID)+"/load-options", &lo); err == nil {
			for _, o := range lo.Options {
				if o.Name == m.Name {
					req["ctx"] = o.Ctx
					if o.SpeedNote != "" {
						fmt.Fprintln(errOut, o.SpeedNote)
					}
					break
				}
			}
		}
	}
	before, wasReady := "", false
	if h := node.Heartbeat; h != nil {
		before, wasReady = h.LlamaError, h.LoadedModel == m.Name && h.InferenceRdy
	}
	var ops struct {
		Ops map[string]struct {
			Updated string `json:"updated"`
		} `json:"ops"`
	}
	_ = json.Unmarshal(raw, &ops)
	c.oldOp = ops.Ops[node.ID].Updated
	body, _ := json.Marshal(req)
	b, status, err := c.do("POST", "/api/nodes/"+url.PathEscape(node.ID)+"/load", strings.NewReader(string(body)), "application/json")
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
	fmt.Fprintf(errOut, "loading %s on %s\n", m.Name, node.label())
	if !*wait {
		return cliOK
	}
	return c.waitLoaded(node.ID, m.Name, before, wasReady, *timeout, 3*time.Second, out, errOut)
}

// waitLoaded polls the cluster state until the node serves the model, the load fails (a model-server error, or a
// failed download, copy or runtime install that the controller reports in its ops), or the timeout passes. When the
// model was already loaded and ready, "ready" counts only after the reload was seen (or after a short grace period,
// in case the node kept it as it was).
func (c *cliClient) waitLoaded(nodeID, model, oldErr string, wasReady bool, timeout, poll time.Duration, out, errOut io.Writer) int {
	deadline := time.Now().Add(timeout)
	grace := time.Now().Add(10 * poll)
	seen := !wasReady
	var lost cliLost
	defer cliStopNote(errOut, fmt.Sprintf("stopped waiting; %s goes on loading: outpost nodes shows it", model))()
	for {
		time.Sleep(poll)
		var ops struct {
			Ops map[string]*struct {
				Op      string `json:"op"`
				Target  string `json:"target"`
				State   string `json:"state"`
				Error   string `json:"error"`
				Updated string `json:"updated"`
			} `json:"ops"`
		}
		st, raw, err := c.state()
		if err == nil {
			_ = json.Unmarshal(raw, &ops)
		}
		if err != nil {
			if stop, _ := lost.giveUp(); stop || time.Now().Add(poll).After(deadline) {
				fmt.Fprintln(errOut, "error:", explainErr(err))
				return cliConnError
			}
		} else {
			lost.ok()
			if op := ops.Ops[nodeID]; op != nil && op.Target == model && (op.Updated == "" || op.Updated != c.oldOp) {
				if op.State == "failed" {
					fmt.Fprintf(errOut, "error: %s failed: %s\n", firstNonEmpty(op.Op, "load"), firstNonEmpty(op.Error, "no reason given"))
					return cliFailed
				}
				if op.State != "ready" && op.State != "done" {
					seen = true
				}
			}
			for i := range st.Nodes {
				n := &st.Nodes[i]
				if n.ID != nodeID || n.Heartbeat == nil {
					continue
				}
				h := n.Heartbeat
				if h.LoadedModel != model || !h.InferenceRdy {
					seen = true
				}
				if h.LoadedModel == model && h.InferenceRdy && (seen || time.Now().After(grace)) {
					fmt.Fprintf(out, "%s is ready on %s\n", model, n.label())
					return cliOK
				}
				if h.LlamaError != "" && h.LlamaError != oldErr {
					fmt.Fprintf(errOut, "error: %s could not load %s: %s\n", n.label(), model, h.LlamaError)
					return cliFailed
				}
			}
		}
		if time.Now().Add(poll).After(deadline) {
			fmt.Fprintf(errOut, "timeout: %s is not ready yet (it keeps loading)\n", model)
			return cliTimeout
		}
	}
}

func cliModelUnload(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("models unload", flag.ContinueOnError)
	pos, c, code := cliStart("models unload", "NODE", fs, &cc, args, 1, 1, out, errOut)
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
	b, status, err := c.do("POST", "/api/nodes/"+url.PathEscape(n.ID)+"/unload", strings.NewReader("{}"), "application/json")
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
	fmt.Fprintf(out, "%s: unloading\n", n.label())
	return cliOK
}
