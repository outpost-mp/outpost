package main

// vLLM as an optional second engine on a node (docs/plans/optional-engines.md, stage 2).
//
// llama.cpp stays the default. On a Linux node with a large NVIDIA card the controller can ask
// the node to install vLLM: the node builds a Python environment with uv inside its own data
// folder (<data>/engines/vllm/<version>), and nothing is installed system-wide. A model stored
// as a Hugging Face folder (config.json, tokenizer, safetensors) is then served by `vllm serve`
// instead of llama-server. One engine holds the GPU at a time: loading a vLLM model unloads the
// llama.cpp model and the other way round.
//
// The process is supervised like llama-server (one Wait, an exited channel), but it is not
// restarted when it dies: start-up takes minutes and the usual cause is memory, which a restart
// does not fix. Answers go through the same OpenAI-compatible path as an attached server
// (engineChat), so there is no reading progress and no chat cache on the node for these models.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	engineVLLM = "vllm" // EngineInfo.Name, ModelLoad.Engine
	vllmLabel  = "vLLM" // Heartbeat.Engine

	// vllmVersion is the one vLLM version this Outpost release installs. It is never "latest":
	// a newer vLLM arrives with an Outpost release that was checked against it.
	vllmVersion = "0.35.0"
	vllmPython  = "3.12"

	vllmMinVRAM   = 15 << 30 // a "16 GB" card reports a little under 16 GiB
	vllmMinDriver = 580      // NVIDIA driver branch the CUDA 13 wheels need
	vllmMinDisk   = 20 << 30 // room for the environment (about 9 GB) plus the download cache while it installs

	vllmInstallLimit = 90 * time.Minute
	vllmReadyLimit   = 15 * time.Minute
)

var vllmVersionRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// vllmEligible says whether vLLM can run on this hardware, and if not, why not.
func vllmEligible(goos, goarch string, gpus []GPUInfo, driver string) (bool, string) {
	if goos != "linux" {
		return false, "vLLM runs on Linux only"
	}
	if goarch != "amd64" && goarch != "arm64" {
		return false, "vLLM needs a 64-bit x86 or ARM processor"
	}
	var best uint64
	nvidia := false
	for _, g := range gpus {
		if g.Vendor == "nvidia" && !g.Integrated {
			nvidia = true
			best = max(best, g.VRAMBytes)
		}
	}
	if !nvidia {
		return false, "vLLM needs an NVIDIA graphics card"
	}
	if best < vllmMinVRAM {
		return false, fmt.Sprintf("vLLM needs a card with 16 GB or more; the largest here has %s", humanBytes(int64(best)))
	}
	major, _ := strconv.Atoi(strings.SplitN(driver, ".", 2)[0])
	if major == 0 {
		return false, "the NVIDIA driver version could not be read (nvidia-smi)"
	}
	if major < vllmMinDriver {
		return false, fmt.Sprintf("vLLM %s needs NVIDIA driver %d or newer; this node has %s", vllmVersion, vllmMinDriver, driver)
	}
	return true, ""
}

// vllmEligibleHook replaces the hardware check in tests.
var vllmEligibleHook func() (bool, string)

// eligible checks this machine's hardware now.
func (v *vllmMgr) eligible() (bool, string) {
	if vllmEligibleHook != nil {
		return vllmEligibleHook()
	}
	hw := detectHardware()
	return vllmEligible(runtime.GOOS, runtime.GOARCH, hw.GPUs, nvidiaDriverVersion())
}

// vllmAccepts says which version an install request may name: the pinned one (tests widen it).
var vllmAccepts = func(version string) bool { return version == vllmVersion }

// vllmInstalled is the record written last by a finished install (installed.json).
type vllmInstalled struct {
	Version string    `json:"version"`
	Bytes   int64     `json:"bytes"`
	At      time.Time `json:"at"`
}

// vllmMgr installs vLLM and supervises `vllm serve`.
type vllmMgr struct {
	n *Node

	installing atomic.Bool
	opMu       sync.Mutex // one load or stop at a time

	mu         sync.Mutex
	seq        int                // bumped by every request, in arrival order (begin)
	loadSeq    int                // the request number of the load that started the current process
	cancelLoad context.CancelFunc // ends the wait of the load in progress
	cmd        *exec.Cmd
	exited     chan struct{}
	gen        int
	model      string
	port       int
	key        string
	ready      bool
	busy       int
	lastErr    string
	tail       *tailBuf
}

func newVLLMMgr(n *Node) *vllmMgr { return &vllmMgr{n: n} }

func (v *vllmMgr) root() string { return filepath.Join(v.n.dataDir, "engines", engineVLLM) }

// installed returns the vLLM to use: the pinned version when it is installed, else the newest
// other finished install (the one an older Outpost made), else nil.
func (v *vllmMgr) installed() (*vllmInstalled, string) {
	if v == nil {
		return nil, ""
	}
	var recs []vllmInstalled
	entries, _ := os.ReadDir(v.root())
	for _, e := range entries {
		if !e.IsDir() || !vllmVersionRe.MatchString(e.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(v.root(), e.Name(), "installed.json"))
		var rec vllmInstalled
		if err != nil || json.Unmarshal(b, &rec) != nil || rec.Version != e.Name() {
			continue
		}
		if rec.Version == vllmVersion {
			return &rec, filepath.Join(v.root(), rec.Version)
		}
		recs = append(recs, rec)
	}
	if len(recs) == 0 {
		return nil, ""
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].At.After(recs[j].At) })
	return &recs[0], filepath.Join(v.root(), recs[0].Version)
}

// info is what the node tells the controller about vLLM, or nil when there is nothing to say
// (a machine that could never run it and has none installed).
func (v *vllmMgr) info(h *Hello) *EngineInfo {
	if v == nil {
		return nil
	}
	ok, why := vllmEligible(h.OS, h.Arch, h.GPUs, h.NvidiaDriver)
	if vllmEligibleHook != nil {
		ok, why = vllmEligibleHook()
	}
	rec, _ := v.installed()
	if rec == nil && !ok {
		nvidia := false
		for _, g := range h.GPUs {
			nvidia = nvidia || g.Vendor == "nvidia"
		}
		if h.OS != "linux" || !nvidia {
			return nil
		}
	}
	ei := &EngineInfo{Name: engineVLLM, Eligible: ok, Why: why, Installing: v.installing.Load()}
	if rec != nil {
		ei.Version, ei.Bytes = rec.Version, rec.Bytes
	}
	return ei
}

func vllmBin(dir string) string { return filepath.Join(dir, "venv", "bin", "vllm") }

// ---- install and remove ----

// installEnv is the environment of the uv commands: everything uv downloads or builds stays
// inside the engine's own folder.
func vllmInstallEnv(root, dir string) []string {
	return append(os.Environ(),
		"UV_CACHE_DIR="+filepath.Join(root, ".uv-cache"),
		"UV_PYTHON_INSTALL_DIR="+filepath.Join(dir, "python"),
		"UV_NO_CONFIG=1",
		"UV_PYTHON_PREFERENCE=only-managed",
		"VIRTUAL_ENV="+filepath.Join(dir, "venv"),
		"VLLM_NO_USAGE_STATS=1",
		"DO_NOT_TRACK=1",
	)
}

// runStep runs one command of the install and returns the end of its output.
func runStep(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env
	setProcGroup(cmd)
	tail := &tailBuf{}
	cmd.Stdout, cmd.Stderr = tail, tail
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	killProcGroup(cmd)
	return lastLines(tail.String(), 6), err
}

// install builds the vLLM environment for ei.Version and reports the result as node op "engine".
func (v *vllmMgr) install(ei EngineInstall) {
	const op = "engine"
	if err := v.doInstall(ei); err != nil {
		log.Printf("vllm install: %v", err)
		v.n.opStatus(op, engineVLLM, "failed", 0, 0, err.Error())
		return
	}
	v.n.opStatus(op, engineVLLM, "done", 0, 0, "")
}

func (v *vllmMgr) doInstall(ei EngineInstall) error {
	n := v.n
	if ei.Engine != engineVLLM || !vllmVersionRe.MatchString(ei.Version) {
		return errors.New("bad engine request")
	}
	if !vllmAccepts(ei.Version) {
		// The node installs the version its own Outpost was checked against, never one a controller names.
		return fmt.Errorf("this node's Outpost installs vLLM %s, not %s; update the node and the controller to the same Outpost version", vllmVersion, ei.Version)
	}
	if !v.installing.CompareAndSwap(false, true) {
		return errors.New("vLLM is already being installed or removed on this node")
	}
	defer func() {
		v.installing.Store(false)
		n.resendHello()
	}()
	n.resendHello() // the controller sees "installing" at once, also after it restarts
	if ok, why := v.eligible(); !ok {
		return errors.New(why)
	}
	root := v.root()
	dir := filepath.Join(root, ei.Version)
	if rec, have := v.installed(); rec != nil && rec.Version == ei.Version && have == dir {
		return nil
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if free := diskFree(root); free > 0 && free < vllmMinDisk {
		return fmt.Errorf("not enough disk space: vLLM needs about %s free while it installs, this node has %s", humanBytes(vllmMinDisk), humanBytes(int64(free)))
	}
	uv, _ := findTool(toolSpecFor("uv"), n.managedToolDirs())
	if uv == "" && ei.Uv != nil && ei.Uv.Tool == "uv" {
		n.installTool(*ei.Uv) // reports its own progress as a toolchain install
		uv, _ = findTool(toolSpecFor("uv"), n.managedToolDirs())
	}
	if uv == "" {
		return errors.New("uv is not on this node and could not be installed; vLLM is installed with it")
	}
	ctx, cancel := context.WithTimeout(context.Background(), vllmInstallLimit)
	defer cancel()
	os.RemoveAll(dir) // an install that did not finish
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	env := vllmInstallEnv(root, dir)
	venv := filepath.Join(dir, "venv")
	step := func(what string, fatal bool, name string, args ...string) error {
		_ = n.send("node.op_status", OpStatus{Op: "engine", Target: engineVLLM, State: "installing", Detail: what})
		log.Printf("vllm install: %s", what)
		out, err := runStep(ctx, dir, env, name, args...)
		if err == nil {
			return nil
		}
		if !fatal {
			log.Printf("vllm install: %s failed (%v), going on: %s", what, err, out)
			return nil
		}
		os.RemoveAll(dir)
		os.RemoveAll(filepath.Join(root, ".uv-cache"))
		if ctx.Err() != nil {
			return fmt.Errorf("%s took too long and was stopped", what)
		}
		return fmt.Errorf("%s failed (%v): %s", what, err, out)
	}
	if err := step("making a Python "+vllmPython+" environment", true, uv, "venv", "--managed-python", "--python", vllmPython, venv); err != nil {
		return err
	}
	if err := step("downloading vLLM "+ei.Version+" and its packages (about 9 GB)", true, uv, "pip", "install", "--python", filepath.Join(venv, "bin", "python"), "vllm=="+ei.Version, "--torch-backend=auto"); err != nil {
		return err
	}
	// The prebuilt kernels are fetched now, because vllm serve runs with downloads switched off.
	_ = step("downloading vLLM's prebuilt kernels", false, vllmBin(dir), "download-kernels")
	if err := step("starting vLLM once", true, vllmBin(dir), "--version"); err != nil {
		return err
	}
	os.RemoveAll(filepath.Join(root, ".uv-cache")) // hard links: the environment keeps its files
	rec := vllmInstalled{Version: ei.Version, Bytes: dirSize(dir), At: time.Now().UTC()}
	b, _ := json.Marshal(rec)
	if err := writeFileAtomic(filepath.Join(dir, "installed.json"), b, 0o644); err != nil {
		os.RemoveAll(dir)
		return err
	}
	v.pruneOld(ei.Version)
	log.Printf("vLLM %s installed at %s (%s)", ei.Version, dir, humanBytes(rec.Bytes))
	return nil
}

// pruneOld keeps the version just installed and the newest finished one before it (for a
// rollback of Outpost), and removes the rest.
func (v *vllmMgr) pruneOld(current string) {
	type old struct {
		name string
		at   time.Time
	}
	var olds []old
	inUse := ""
	if rec, _ := v.installed(); rec != nil {
		inUse = rec.Version // the pinned version when it is installed: loads use it, so it is never pruned
	}
	entries, _ := os.ReadDir(v.root())
	for _, e := range entries {
		if !e.IsDir() || e.Name() == current || e.Name() == inUse || !vllmVersionRe.MatchString(e.Name()) {
			continue
		}
		var rec vllmInstalled
		b, _ := os.ReadFile(filepath.Join(v.root(), e.Name(), "installed.json"))
		_ = json.Unmarshal(b, &rec) // an unfinished one has the zero time and goes first
		olds = append(olds, old{e.Name(), rec.At})
	}
	sort.Slice(olds, func(i, j int) bool { return olds[i].at.After(olds[j].at) })
	for i, o := range olds {
		if i == 0 && !o.at.IsZero() && (inUse == "" || inUse == current) {
			continue // one earlier version stays, unless the pinned one is already kept beside the new one
		}
		os.RemoveAll(filepath.Join(v.root(), o.name))
	}
}

// remove unloads a vLLM model and deletes every installed version.
func (v *vllmMgr) remove() {
	const op = "engine"
	if !v.installing.CompareAndSwap(false, true) { // also keeps an install from starting meanwhile
		v.n.opStatus(op, engineVLLM, "failed", 0, 0, "vLLM is being installed; wait for that to finish")
		return
	}
	defer v.installing.Store(false)
	v.begin()
	v.opMu.Lock() // held across the delete: no load starts vllm from a folder that is going away
	v.stopLocked(true)
	if saved := v.n.savedAutoload(); saved != nil && saved.Engine == engineVLLM {
		v.n.saveAutoload(nil)
	}
	err := os.RemoveAll(v.root())
	v.opMu.Unlock()
	if err != nil {
		v.n.opStatus(op, engineVLLM, "failed", 0, 0, err.Error())
		return
	}
	log.Printf("vLLM removed")
	v.n.opStatus(op, engineVLLM, "done", 0, 0, "")
	v.n.resendHello()
}

// ---- the server ----

// active reports whether vLLM holds this node's model (loading or ready).
func (v *vllmMgr) active() bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.model != ""
}

// modelName is the model vLLM holds (loading or ready), or "".
func (v *vllmMgr) modelName() string {
	if v == nil {
		return ""
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.model
}

// isHFModel reports whether a stored model is a Hugging Face folder (for vLLM) and not GGUF files.
func isHFModel(files []ModelFile) bool {
	config := false
	for _, f := range files {
		if strings.HasSuffix(strings.ToLower(f.Path), ".gguf") {
			return false
		}
		config = config || f.Path == "config.json"
	}
	return config
}

// busyNow is the number of answers vLLM is writing.
func (v *vllmMgr) busyNow() int {
	if v == nil {
		return 0
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.busy
}

// vllmGPUFraction is --gpu-memory-utilization: the share of each card vLLM may take, so that
// keep bytes (the node's "kept free for other programs") stay free across nGPU cards of total bytes.
func vllmGPUFraction(keep int64, total uint64, nGPU int) float64 {
	const def = 0.92
	if keep <= 0 || total == 0 || nGPU <= 0 {
		return def
	}
	f := 1 - float64(keep)/float64(total)
	return min(def, max(0.30, f))
}

func vllmArgs(dir string, ml ModelLoad, port int, frac float64) []string {
	args := []string{"serve", dir, "--host", "127.0.0.1", "--port", strconv.Itoa(port),
		"--served-model-name", ml.Name,
		"--load-format", "safetensors", // never a pickle file (.bin, .pt), which can run code when it is read
		"--gpu-memory-utilization", strconv.FormatFloat(frac, 'f', 2, 64)}
	if ml.Ctx > 0 {
		args = append(args, "--max-model-len", strconv.Itoa(ml.Ctx))
	}
	if ml.Parallel > 0 {
		args = append(args, "--max-num-seqs", strconv.Itoa(ml.Parallel))
	}
	// Nothing else comes from the controller: llama.cpp's extra arguments mean nothing here, and
	// vLLM has switches (--trust-remote-code) that run code shipped inside a model folder.
	return args
}

// vllmEnv is the environment of vllm serve. The key is in the environment, not on the command
// line, for the same reason as llama-server's (llamaServerEnv). Downloads are off: vLLM serves
// the folder Outpost fetched and checked, and never fetches anything itself.
func vllmEnv(engineDir, key string) []string {
	return append(os.Environ(),
		"VLLM_API_KEY="+key,
		"VLLM_NO_USAGE_STATS=1",
		"DO_NOT_TRACK=1",
		"HF_HUB_OFFLINE=1",
		"TRANSFORMERS_OFFLINE=1",
		"HF_HOME="+filepath.Join(engineDir, "hf"),
		"VLLM_CACHE_ROOT="+filepath.Join(engineDir, "cache"),
	)
}

// begin gives a request its number, in the order requests arrive, and ends the wait of a load in
// progress: that load, and any older request still queued, sees a newer number and gives way. So
// a newer load or an unload never waits behind a start-up that can take minutes, and a request
// that arrived earlier never undoes one that arrived later.
func (v *vllmMgr) begin() int {
	if v == nil {
		return 0
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.seq++
	if v.cancelLoad != nil {
		v.cancelLoad()
	}
	return v.seq
}

func (v *vllmMgr) newest(ticket int) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.seq == ticket
}

// stop ends vllm serve, whatever is queued. It returns true when a model was loaded or loading.
func (v *vllmMgr) stop() bool {
	if v == nil {
		return false
	}
	return v.stopIf(v.begin())
}

// stopIf ends vllm serve for the request holding ticket (an unload), unless a load that arrived
// after that request has started the model that is there now.
func (v *vllmMgr) stopIf(ticket int) bool {
	if v == nil {
		return false
	}
	v.opMu.Lock()
	defer v.opMu.Unlock()
	v.mu.Lock()
	newer := v.loadSeq > ticket
	v.mu.Unlock()
	if newer {
		return false
	}
	return v.stopLocked(true)
}

// stopLocked needs opMu. clearErr forgets the last failure too (an unload, or another model's load).
func (v *vllmMgr) stopLocked(clearErr bool) bool {
	v.mu.Lock()
	cmd, exited, had := v.cmd, v.exited, v.model != ""
	v.cmd, v.exited, v.model, v.ready, v.loadSeq = nil, nil, "", false, 0
	v.gen++
	if clearErr {
		v.lastErr = ""
	}
	v.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		v.n.pushHeartbeat()
		termProcGroup(cmd)
		select {
		case <-exited:
		case <-time.After(20 * time.Second):
		}
		killProcGroup(cmd) // workers that outlived the parent, or everything after the wait
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			// Stuck in the kernel (a GPU driver call): do not hold every other load on this node for it.
			log.Printf("vllm serve (pid %d) did not exit after being killed; going on without it", cmd.Process.Pid)
		}
	}
	return had
}

// load starts vllm serve for a Hugging Face folder model and waits until it answers. ticket is
// this request's number (begin) and llamaTicket its place among llama-server's requests
// (llamaMgr.begin), both taken when the request arrived.
func (v *vllmMgr) load(ml ModelLoad, ticket, llamaTicket int) {
	const op = "model.load"
	n := v.n
	v.opMu.Lock()
	defer v.opMu.Unlock()
	fail := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		log.Printf("load %s (vLLM): %s", ml.Name, msg)
		v.mu.Lock()
		v.lastErr = msg
		v.mu.Unlock()
		n.opStatus(op, ml.Name, "failed", 0, 0, msg)
		n.pushHeartbeat()
	}
	replaced := func() bool {
		if v.newest(ticket) {
			return false
		}
		log.Printf("load %s (vLLM): replaced by a newer request", ml.Name)
		n.opStatus(op, ml.Name, "failed", 0, 0, opReplaced)
		return true
	}
	if replaced() {
		return
	}
	if !validName(ml.Name) || strings.HasPrefix(ml.Name, "-") {
		fail("bad model name")
		return
	}
	if n.ext.attached() {
		fail("%s", engineAttachedMsg)
		return
	}
	rec, engineDir := v.installed()
	if rec == nil {
		fail("vLLM is not installed on this node")
		return
	}
	m, err := n.modelManifest(ml.Name)
	if err != nil {
		fail("model %s is not on this node", ml.Name)
		return
	}
	if !isHFModel(m.Files) {
		fail("model %s is not a Hugging Face folder model; vLLM cannot serve it", ml.Name)
		return
	}
	if n.tuning() {
		fail("this node is being tuned; try again in a few minutes")
		return
	}
	if _, _, busy, _ := n.llama.status(); busy > 0 || v.busyNow() > 0 {
		fail("inference is running; try again when the node is idle")
		return
	}
	done := n.markModelBusy(ml.Name) // the clean-up leaves the folder alone while vLLM starts from it
	defer done()
	if err := n.verifyModel(ml.Name); err != nil {
		fail("model %s failed its integrity check: %v", ml.Name, err)
		return
	}
	if replaced() { // the check of a large folder takes a while
		return
	}
	// One engine holds the GPU: llama-server's model goes, unless a llama.cpp request that
	// arrived after this one already acted, in which case this load is the stale one.
	if _, ok := n.llama.stopIf(llamaTicket); !ok {
		log.Printf("load %s (vLLM): a newer llama.cpp request came first", ml.Name)
		n.opStatus(op, ml.Name, "failed", 0, 0, opReplaced)
		return
	}
	v.stopLocked(true)
	n.stopSideServers() // vLLM takes nearly the whole card: the picture, embedding and speech servers give theirs back
	n.touchModel(ml.Name)
	port, err := freePort()
	if err != nil {
		fail("%v", err)
		return
	}
	var total uint64
	cards := 0
	for _, g := range detectHardware().GPUs {
		if g.Vendor == "nvidia" && !g.Integrated {
			total += g.VRAMBytes
			cards++
		}
	}
	args := vllmArgs(filepath.Join(n.modelsDir(), ml.Name), ml, port, vllmGPUFraction(n.keepVRAM.Load(), total, cards))
	cmd := exec.Command(vllmBin(engineDir), args...)
	cmd.Dir = engineDir
	key := randHex(16)
	cmd.Env = vllmEnv(engineDir, key)
	setProcGroup(cmd)
	cmd.Cancel = nil // not a CommandContext: stopLocked ends it
	tail := &tailBuf{}
	cmd.Stdout, cmd.Stderr = tail, tail
	cmd.WaitDelay = 5 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), vllmReadyLimit)
	defer cancel()
	v.mu.Lock()
	if v.seq != ticket { // checked in the same locked section that makes this load cancellable
		v.mu.Unlock()
		n.opStatus(op, ml.Name, "failed", 0, 0, opReplaced)
		return
	}
	v.cancelLoad = cancel
	v.mu.Unlock()
	if err := cmd.Start(); err != nil {
		v.mu.Lock()
		v.cancelLoad = nil
		v.mu.Unlock()
		fail("vLLM did not start: %v", err)
		return
	}
	log.Printf("vllm serve started (pid %d, port %d, vLLM %s): %s", cmd.Process.Pid, port, rec.Version, strings.Join(args, " "))
	exited := make(chan struct{})
	v.mu.Lock()
	v.cmd, v.exited, v.model, v.port, v.key, v.ready, v.lastErr, v.tail = cmd, exited, ml.Name, port, key, false, "", tail
	v.loadSeq = ticket
	v.gen++
	gen := v.gen
	v.mu.Unlock()
	go v.watch(cmd, exited, gen)
	n.opStatus(op, ml.Name, "loading", 0, 0, "")
	n.pushHeartbeat()
	err = v.waitReady(ctx, exited, port, key)
	v.mu.Lock()
	v.cancelLoad = nil
	if err == nil && v.gen != gen {
		err = errVLLMExited // it answered once and died before this line
	}
	if err == nil {
		v.ready = true
	}
	v.mu.Unlock()
	switch {
	case err == nil:
		ml.ExtraArgs, ml.RPC, ml.RPCPeers = nil, nil, nil
		n.saveAutoload(&ml)
		n.opStatus(op, ml.Name, "done", 0, 0, "")
		n.resendHello()
		n.pushHeartbeat()
	case errors.Is(err, errVLLMExited):
		v.mu.Lock()
		msg := v.lastErr // set by watch
		v.mu.Unlock()
		if msg == "" {
			msg = "vLLM exited while loading"
		}
		n.opStatus(op, ml.Name, "failed", 0, 0, msg)
	case errors.Is(err, context.Canceled):
		v.stopLocked(true)
		n.opStatus(op, ml.Name, "failed", 0, 0, opReplaced)
	default:
		out := lastLines(tail.String(), 4)
		v.stopLocked(true)
		fail("vLLM did not become ready in %d minutes: %s", int(vllmReadyLimit.Minutes()), out)
	}
}

// stopSideServers stops the picture server and the embedding, speech and reranking servers; each
// starts again when it is next needed.
func (n *Node) stopSideServers() {
	for _, e := range []*embedMgr{n.embed, n.speech, n.rerank} {
		if e != nil {
			e.stop()
		}
	}
	if n.sd != nil {
		n.sd.stop()
	}
}

var errVLLMExited = errors.New("vllm exited")

// waitReady polls /health until vLLM answers, the process exits or ctx ends.
func (v *vllmMgr) waitReady(ctx context.Context, exited chan struct{}, port int, key string) error {
	client := engineHTTP(3 * time.Second)
	url := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	t := time.NewTicker(vllmPollEvery)
	defer t.Stop()
	for {
		req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
		}
		select {
		case <-exited:
			return errVLLMExited
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

var vllmPollEvery = 2 * time.Second

// watch makes the one Wait call for a vllm serve process.
func (v *vllmMgr) watch(cmd *exec.Cmd, exited chan struct{}, gen int) {
	err := cmd.Wait()
	v.mu.Lock()
	mine := v.gen == gen
	if mine { // not stopped on purpose
		v.cmd, v.exited, v.ready = nil, nil, false
		v.lastErr = fmt.Sprintf("vLLM exited (%v): %s", err, lastLines(v.tail.String(), 4))
		log.Printf("%s: %s", v.model, v.lastErr)
		v.model = ""
		v.gen++
	}
	v.mu.Unlock()
	close(exited)
	if mine {
		killProcGroup(cmd) // workers the parent left behind still hold GPU memory
		v.n.pushHeartbeat()
	}
}

// observe fills the heartbeat while vLLM holds this node's model, or reports why it stopped.
func (v *vllmMgr) observe(hb *Heartbeat) {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.model == "" {
		if v.lastErr != "" && hb.LoadedModel == "" && hb.LlamaError == "" {
			hb.LlamaError = v.lastErr
		}
		return
	}
	hb.LoadedModel, hb.InferenceRdy, hb.InferenceBusy, hb.LlamaError = v.model, v.ready, v.busy, ""
	hb.Engine, hb.EngineManaged = vllmLabel, true
	hb.IdleUnloaded, hb.GPUYielding = false, false
}

// chat answers one request on vllm serve, with the standard OpenAI fields only.
func (v *vllmMgr) chat(ctx context.Context, spec InferenceSpec, emit func(reasoning bool, text string), prog func(promptProgress), tool func(ToolDelta)) (*InferenceOutput, *ErrInfo) {
	v.mu.Lock()
	model, ready, port, key := v.model, v.ready, v.port, v.key
	if model == "" || !ready {
		v.mu.Unlock()
		return nil, errf("inference_unavailable", true, "the vLLM model is not ready")
	}
	if spec.Model != "" && spec.Model != model {
		v.mu.Unlock()
		return nil, errf("model_missing", true, "node serves %s, not %s", model, spec.Model)
	}
	v.busy++
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		v.busy--
		v.mu.Unlock()
	}()
	cfg := &engineConfig{URL: fmt.Sprintf("http://127.0.0.1:%d", port), Label: vllmLabel}
	return engineChat(ctx, cfg, key, model, spec, true, emit, prog, tool)
}
