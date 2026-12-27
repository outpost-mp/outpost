package main

// The controller's side of the optional vLLM engine (node_vllm.go, docs/plans/optional-engines.md).
// A node says in Hello.Engines whether its hardware can run vLLM and whether it is installed. An
// admin installs or removes it per node; nothing installs it automatically. A library model
// with Format "hf" (a Hugging Face folder) loads through vLLM and only on a node that has it;
// every other model keeps loading through llama.cpp.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"outpost/internal/netguard"
)

const modelFormatHF = "hf"

// nodeEngine returns what the node reported about an engine, or nil.
func nodeEngine(h *Hello, name string) *EngineInfo {
	if h == nil {
		return nil
	}
	for i := range h.Engines {
		if h.Engines[i].Name == name {
			return &h.Engines[i]
		}
	}
	return nil
}

// vllmFit says whether a folder model fits the node's NVIDIA cards: on the largest one, or split
// evenly across 2, 4 or 8 of them (vllmCards). vLLM cannot put part of a model in system RAM,
// so a model that almost fits does not load at all.
func vllmFit(files []ModelFile, gpus []GPUInfo) (need, have int64, ok bool) {
	n, per := vllmCardShare(gpus)
	for _, k := range []int{1, 2, 4, 8} { // the most memory any allowed split offers
		if k <= n {
			have = int64(float64(k) * float64(per) * vllmUsable)
		}
	}
	need = hfWeightBytes(files) + vllmKVFloor
	return need, have, vllmCards(need, gpus, vllmUsable) > 0
}

// vllmLoadCheck says why model m cannot be loaded with vLLM on node id (nil when it can).
func (c *Controller) vllmLoadCheck(id string, m *ModelRec) error {
	c.mu.Lock()
	n := c.nodes[id]
	var h *Hello
	if n != nil {
		h = n.Hello
	}
	attached := c.attachedLocked(id)
	files := append([]ModelFile(nil), m.Files...)
	c.mu.Unlock()
	label := c.nodeLabel(id)
	if attached {
		return errors.New(attachedNodeMsg)
	}
	ei := nodeEngine(h, engineVLLM)
	switch {
	case ei == nil:
		return fmt.Errorf("%s is a vLLM model and %s cannot run vLLM (it needs Linux and an NVIDIA card with 16 GB or more)", m.Name, label)
	case ei.Version == "" && !ei.Eligible:
		return fmt.Errorf("%s is a vLLM model and %s cannot run vLLM: %s", m.Name, label, ei.Why)
	case ei.Version == "":
		return fmt.Errorf("%s is a vLLM model and vLLM is not installed on %s yet; install it from the node's details", m.Name, label)
	}
	if need, have, ok := vllmFit(files, h.GPUs); !ok {
		return fmt.Errorf("%s needs about %s of GPU memory and %s has %s for it; vLLM cannot use system RAM for the rest", m.Name, humanBytes(need), label, humanBytes(have))
	}
	return nil
}

// loadVLLMPipeline is loadPipeline for a Hugging Face folder model: no llama.cpp build, no pool,
// the files straight from their source, then vllm serve on the node.
func (c *Controller) loadVLLMPipeline(ctx context.Context, id string, m *ModelRec, ml ModelLoad) error {
	if err := c.vllmLoadCheck(id, m); err != nil {
		return err
	}
	c.mu.Lock()
	pooled := c.nodes[id] != nil && len(c.nodes[id].Pool) > 0
	c.mu.Unlock()
	if pooled {
		return errors.New("vLLM models cannot use memory pooling")
	}
	if err := c.ensureModelOnNode(ctx, id, m); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ml = ModelLoad{Name: ml.Name, Engine: engineVLLM, Ctx: ml.Ctx, Parallel: ml.Parallel}
	nc, err := c.nodeConnSoon(ctx, id)
	if err != nil {
		return err
	}
	c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "loading"})
	c.loanSent(id)
	if err := nc.send("model.load", ml); err != nil {
		return err
	}
	// Long enough for the folder check and two starts: a new vLLM version that does not start is
	// followed by one try of the version before it (vllmMgr.load).
	return c.waitNodeOp(ctx, id, "model.load", ml.Name, 2*vllmReadyLimit+15*time.Minute)
}

// installEngineOn asks a node to install the pinned vLLM. A node without uv gets it from the
// controller first, in the same message.
func (c *Controller) installEngineOn(ctx context.Context, id, version string) error {
	c.mu.Lock()
	var hello Hello
	if n := c.nodes[id]; n != nil && n.Hello != nil {
		hello = *n.Hello
	}
	nc := c.peekLiveLocked(id).conn
	c.mu.Unlock()
	if nc == nil {
		return fmt.Errorf("%s is offline", c.nodeLabel(id))
	}
	ei := EngineInstall{Engine: engineVLLM, Version: version}
	if !hasTool(hello.Tools, "uv") {
		rec, err := c.ensureToolArchive(ctx, "uv", hello.OS, hello.Arch)
		if err != nil {
			return fmt.Errorf("getting uv, which installs vLLM: %w", err)
		}
		ei.Uv = &ToolInstall{Tool: "uv", Version: rec.Version, Archive: rec.Archive, SHA256: rec.SHA256, Bytes: rec.Bytes}
	}
	return nc.send("engine.install", ei)
}

// handleInstallEngine: POST /api/nodes/{id}/engine {"engine":"vllm"}. Admins only; the node
// downloads about 9 GB from PyPI into its own data folder.
func (c *Controller) handleInstallEngine(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Engine  string `json:"engine"`
		Version string `json:"version"` // empty = the version this Outpost was checked against
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req) != nil || req.Engine != engineVLLM {
		writeJSON(w, 400, map[string]string{"error": "the only engine Outpost can install is vllm"})
		return
	}
	version := req.Version
	if version == "" {
		version = vllmVersion
	}
	if _, latest := c.vllmVersions(); version != vllmVersion && version != latest {
		// Only what the controller itself read from PyPI, never a version the browser names.
		writeJSON(w, 400, map[string]string{"error": "Outpost installs vLLM " + vllmVersion + " or the newest version it found; check for a newer version first"})
		return
	}
	c.mu.Lock()
	n, nc := c.nodes[id], c.peekLiveLocked(id).conn
	var ei *EngineInfo
	if n != nil {
		ei = nodeEngine(n.Hello, engineVLLM)
	}
	op := c.peekLiveLocked(id).op
	switch {
	case n == nil:
		c.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("node")})
		return
	case nc == nil:
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
		return
	case ei == nil:
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this node cannot run vLLM: it needs Linux and an NVIDIA card with 16 GB or more"})
		return
	case !ei.Eligible:
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this node cannot run vLLM: " + ei.Why})
		return
	case ei.Installing || c.peekLiveLocked(id).engineAsk || (op != nil && op.Op == "engine" && op.State == "preparing" && op.conn == nc): // on an earlier connection it was lost with that, or the hello since then says Installing
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "vLLM is already being installed on this node"})
		return
	case ei.Version == version:
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "vLLM " + version + " is already installed on this node"})
		return
	case ei.Version != "" && compareVersions(version, ei.Version) < 0:
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this node already has the newer vLLM " + ei.Version})
		return
	}
	// Claimed in the same locked section as the check above, so two requests cannot both pass.
	c.recordNodeOpLocked(id, OpStatus{Op: "engine", Target: engineVLLM, State: "preparing"})
	c.liveLocked(id).engineAsk = true
	c.mu.Unlock()
	go func() {
		defer func() {
			if p := recover(); p != nil { // running after a fault (crash.go)
				defer crashAfterCleanup("handleInstallEngine", p)()
			}
			c.mu.Lock()
			if c.nodes[id] != nil { // it can have been removed meanwhile
				c.liveLocked(id).engineAsk = false
			}
			c.mu.Unlock()
		}()
		if err := c.installEngineOn(context.Background(), id, version); err != nil {
			c.setNodeOp(id, OpStatus{Op: "engine", Target: engineVLLM, State: "failed", Error: explainErr(err)})
		}
	}()
	writeJSON(w, 202, map[string]bool{"ok": true})
}

// handleRemoveEngine: DELETE /api/nodes/{id}/engine/{engine}. The node unloads a vLLM model and
// deletes the engine's folder.
func (c *Controller) handleRemoveEngine(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.PathValue("engine") != engineVLLM {
		writeJSON(w, 400, map[string]string{"error": "unknown engine: only vllm can be installed or updated here"})
		return
	}
	c.mu.Lock()
	n, nc := c.nodes[id], c.peekLiveLocked(id).conn
	busy := c.pipelines[id] != nil
	c.mu.Unlock()
	switch {
	case n == nil:
		writeJSON(w, 404, map[string]string{"error": gone("node")})
		return
	case nc == nil:
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
		return
	case busy:
		writeJSON(w, 409, map[string]string{"error": "this node is setting up a model; try again when it has finished"})
		return
	}
	if err := nc.send("engine.remove", EngineRemove{Engine: engineVLLM}); err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	c.mu.Lock()
	if hb := c.peekLiveLocked(id).hb; hb != nil && hb.EngineManaged {
		n.LoadPrefs = nil // the vLLM model goes with the engine
		c.saveNodesLocked()
	}
	c.mu.Unlock()
	c.nodesSavedNow()
	writeJSON(w, 202, map[string]bool{"ok": true})
}

// ---- newer vLLM versions, without waiting for an Outpost release ----

// vllmUpdates is the newest vLLM release the controller found on PyPI. It is looked up only
// while some node has vLLM installed, at most every 12 hours, and never in local-only mode.
type vllmUpdates struct {
	mu      sync.Mutex
	latest  string
	checked time.Time
	busy    bool
	err     string

	unreached bool // the last look never got to PyPI: looked up again sooner
}

const vllmCheckEvery = 12 * time.Hour

func pypiBase() string {
	if u := os.Getenv("OUTPOST_PYPI_URL"); u != "" { // for testing against a stub
		return strings.TrimRight(u, "/")
	}
	return "https://pypi.org"
}

// newestVLLM picks the highest final release (x.y.z, no pre-release) that has a file which was
// not withdrawn, from PyPI's JSON for the package.
func newestVLLM(body []byte) string {
	var doc struct {
		Releases map[string][]struct {
			Yanked bool `json:"yanked"`
		} `json:"releases"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return ""
	}
	best := ""
	for ver, files := range doc.Releases {
		if !vllmVersionRe.MatchString(ver) {
			continue
		}
		ok := false
		for _, f := range files {
			ok = ok || !f.Yanked
		}
		if ok && (best == "" || compareVersions(ver, best) > 0) {
			best = ver
		}
	}
	return best
}

func (c *Controller) checkVLLM(ctx context.Context) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", pypiBase()+"/pypi/vllm/json", nil)
	req.Header.Set("Accept", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req) // the default transport: refused in local-only mode
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("PyPI: %s", httpSays(resp.StatusCode))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return "", err
	}
	v := newestVLLM(b)
	if v == "" {
		return "", errors.New("PyPI listed no vLLM release: try again later")
	}
	return v, nil
}

// refreshVLLM looks the newest version up now (force) or when the last look is old.
func (c *Controller) refreshVLLM(force bool) {
	u := &c.vllmUp
	u.mu.Lock()
	every := vllmCheckEvery
	if u.unreached {
		every = ghUnreachedWait
	}
	if u.busy || (!force && time.Since(u.checked) < every) {
		u.mu.Unlock()
		return
	}
	u.busy = true
	u.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	v, err := c.checkVLLM(ctx)
	u.mu.Lock()
	u.busy, u.checked, u.err, u.unreached = false, time.Now(), "", netguard.Unreachable(err)
	if err != nil {
		u.err = err.Error()
	} else {
		u.latest = v
	}
	u.mu.Unlock()
}

// vllmVersions returns the version this Outpost was checked against and the newest one found
// that is newer than it ("" when none is, or none was looked up yet).
func (c *Controller) vllmVersions() (tested, latest string) {
	u := &c.vllmUp
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.latest != "" && compareVersions(u.latest, vllmVersion) > 0 {
		latest = u.latest
	}
	return vllmVersion, latest
}

// vllmViewLocked is the "vllm" part of /api/state. It starts a background look-up when a node
// has vLLM installed and the last one is old. c.mu must be held.
func (c *Controller) vllmViewLocked() map[string]any {
	used := false
	for _, n := range c.nodes {
		if ei := nodeEngine(n.Hello, engineVLLM); ei != nil && ei.Version != "" {
			used = true
		}
	}
	if used {
		go c.refreshVLLM(false)
	}
	tested, latest := c.vllmVersions()
	c.vllmUp.mu.Lock()
	checked, errMsg := c.vllmUp.checked, c.vllmUp.err
	c.vllmUp.mu.Unlock()
	out := map[string]any{"tested": tested, "latest": latest, "error": errMsg}
	if !checked.IsZero() {
		out["checked"] = checked
	}
	return out
}

// handleCheckEngine: POST /api/engines/vllm/check looks for a newer vLLM now.
func (c *Controller) handleCheckEngine(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("engine") != engineVLLM {
		writeJSON(w, 400, map[string]string{"error": "unknown engine: only vllm can be installed or updated here"})
		return
	}
	c.refreshVLLM(true)
	c.mu.Lock()
	v := c.vllmViewLocked()
	c.mu.Unlock()
	if e, _ := v["error"].(string); e != "" {
		writeJSON(w, 502, map[string]string{"error": "could not look for a newer vLLM: " + e})
		return
	}
	writeJSON(w, 200, v)
}

// ---- Hugging Face folder models in the library ----

func (c *Controller) anyNodeHasVLLM() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.nodes {
		if ei := nodeEngine(n.Hello, engineVLLM); ei != nil && ei.Version != "" {
			return true
		}
	}
	return false
}

// hfFolderFiles picks the files of a folder model from a repo listing: what sits at the top
// level and vLLM reads (config, tokenizer, chat template, safetensors weights). Pickle weights
// (.bin, .pt), code (.py) and everything in sub-folders are left out, so nothing in the folder
// can run code when it is loaded.
func hfFolderFiles(tree []hfTreeEntry, repo string) ([]string, error) {
	var files []string
	config, weights := false, false
	for _, e := range tree {
		if e.Type != "file" || strings.Contains(e.Path, "/") || !validName(e.Path) {
			continue
		}
		low := strings.ToLower(e.Path)
		switch {
		case strings.HasSuffix(low, ".safetensors"):
			weights = true
		case strings.HasSuffix(low, ".json"), strings.HasSuffix(low, ".jinja"), strings.HasSuffix(low, ".txt"), strings.HasSuffix(low, ".model"):
		default:
			continue
		}
		config = config || e.Path == "config.json"
		files = append(files, e.Path)
	}
	switch {
	case !config || !weights:
		return nil, fmt.Errorf("%s is not a model folder vLLM can serve: it needs config.json and .safetensors weights at its top level (GGUF repos are added as llama.cpp models)", repo)
	case len(files) > 200:
		return nil, fmt.Errorf("%s has too many files to be a model folder: check the repo name", repo)
	}
	sort.Strings(files)
	return files, nil
}

// vllmDefaultCtx is the context a folder model starts with when its own limit is larger: vLLM
// reserves memory for the whole context of every parallel request.
const vllmDefaultCtx = 32768

// hfFolderConfig reads the repo's config.json: the context to start with, the most the model takes (0 = not said), and whether the
// model needs code from its repo, which Outpost never runs.
func (c *Controller) hfFolderConfig(ctx context.Context, base, repo string) (start, limit int, err error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", hfURLAt(base, repo, "config.json"), nil)
	if t := c.hfTokenFor(base); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", srcName(base), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return 0, 0, fmt.Errorf("%s refused config.json (%s); the model may be gated: accept its license on huggingface.co and add a token in Settings", srcName(base), resp.Status)
	}
	if resp.StatusCode != 200 {
		return 0, 0, fmt.Errorf("%s: %s for config.json", srcName(base), httpSays(resp.StatusCode))
	}
	var cfg struct {
		AutoMap map[string]any `json:"auto_map"`
		MaxPos  int            `json:"max_position_embeddings"`
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil { // the connection ended first, which says nothing about the repo
		return 0, 0, fmt.Errorf("%s: %w", srcName(base), err)
	}
	if json.Unmarshal(b, &cfg) != nil {
		return 0, 0, fmt.Errorf("%s: its config.json could not be read, so vLLM cannot serve it: pick another repo", repo)
	}
	if len(cfg.AutoMap) > 0 {
		return 0, 0, fmt.Errorf("%s needs code from its own repo to load (trust_remote_code), which Outpost does not run", repo)
	}
	if cfg.MaxPos <= 0 {
		return vllmDefaultCtx, 0, nil
	}
	return min(cfg.MaxPos, vllmDefaultCtx), cfg.MaxPos, nil
}

// vllmOptionsLocked lists the library's folder models for one node's Load dialog. Only a node
// with vLLM installed gets any. c.mu must be held.
func (c *Controller) vllmOptionsLocked(id string) []LoadOption {
	n := c.nodes[id]
	if n == nil || n.Hello == nil {
		return nil
	}
	if ei := nodeEngine(n.Hello, engineVLLM); ei == nil || ei.Version == "" {
		return nil
	}
	onNode := map[string]bool{}
	for _, m := range n.Hello.Models {
		onNode[m.Name] = true
	}
	var out []LoadOption
	for _, m := range c.models {
		if m.Format != modelFormatHF || m.Status != "ready" {
			continue
		}
		need, have, ok := vllmFit(m.Files, n.Hello.GPUs)
		o := LoadOption{Name: m.Name, Label: m.Label, Bytes: m.BytesTotal, Ctx: m.Ctx, InLibrary: true, Direct: true,
			OnNode: onNode[m.Name], Engine: engineVLLM, Group: engineVLLM, Need: need, Fit: fitVRAM}
		if !ok {
			o.Fit = fitNo
			o.Reason = fmt.Sprintf("needs about %s of GPU memory, this node has %s for it", humanBytes(need), humanBytes(have))
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

// vllmFitsLocked says, for a folder model with these files, which nodes with vLLM could hold
// it. Nodes without vLLM are left out: the model cannot run there at all.
func (c *Controller) vllmFitsLocked(files []ModelFile) []NodeFit {
	out := []NodeFit{}
	for id, n := range c.nodes {
		if ei := nodeEngine(n.Hello, engineVLLM); ei == nil || ei.Version == "" {
			continue
		}
		need, _, ok := vllmFit(files, n.Hello.GPUs)
		f := NodeFit{NodeID: id, Name: displayName(n), Fit: fitNo, Online: c.peekLiveLocked(id).conn != nil, Need: need}
		if ok {
			f.Fit = fitVRAM
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}
