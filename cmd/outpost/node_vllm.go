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
// The process is supervised like llama-server (child, node_child.go), but it is not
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

	"outpost/internal/netguard"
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

	// vllmKVFloor is the least GPU memory a model needs beyond its weights (its KV cache), and
	// vllmUsable the share of a card vLLM takes by default.
	vllmKVFloor = 2 << 30
	vllmUsable  = 0.92

	// vllmInstallLimit is for a slow line: 9 GB in 6 hours are 3.3 Mbit/s. A download that stands still, uv ends itself.
	vllmInstallLimit = 6 * time.Hour
	vllmReadyLimit   = 15 * time.Minute
)

// vllmMinDisk is room for the environment (about 9 GB) plus the download cache while it installs. A variable for the
// tests, whose stand-in is small.
var vllmMinDisk uint64 = 20 << 30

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

// vllmEligibleHook replaces the hardware check in tests. Atomic: the node of another test may still be building a hello
// beside the test that sets it.
var vllmEligibleHook atomic.Pointer[func() (bool, string)]

// eligible checks this machine's hardware now.
func (v *vllmMgr) eligible() (bool, string) {
	if h := vllmEligibleHook.Load(); h != nil {
		return (*h)()
	}
	hw := detectHardware()
	return vllmEligible(runtime.GOOS, runtime.GOARCH, hw.GPUs, nvidiaDriverVersion())
}

// vllmAccepts says which version an install request may name: the one this Outpost was checked
// against or a newer one (the controller offers newer ones as updates). Never an older one, so
// nobody can be moved onto a vLLM with known holes.
func vllmAccepts(version string) bool {
	return vllmVersionRe.MatchString(version) && compareVersions(version, vllmVersion) >= 0
}

// vllmInstalled is the record written last by a finished install (installed.json).
type vllmInstalled struct {
	Version string    `json:"version"`
	Bytes   int64     `json:"bytes"`
	At      time.Time `json:"at"`
	Proven  bool      `json:"proven,omitempty"` // it has served a model on this node at least once
}

// vllmMgr installs vLLM and supervises `vllm serve`.
type vllmMgr struct {
	n *Node

	installing atomic.Bool
	opMu       sync.Mutex // one load or stop at a time
	stepMu     sync.Mutex // held while a program of an install runs (stopInstall)

	mu         sync.Mutex
	seq        int                // the newest ticket of a request for this manager (begin; node_gpu.go)
	wants      int                // the newest ticket of a load or an unload, unless that load came to nothing (beginBoth)
	loadSeq    int                // the request number of the load that started the current process
	cancelLoad context.CancelFunc // ends the wait of the load in progress
	cancelInst context.CancelFunc // ends the install in progress
	srv        *child             // the running vllm serve; nil when there is none
	last       lastChild          // the one that was stopped last
	gen        int
	model      string
	port       int
	key        string
	ready      bool
	busy       int
	lastErr    string
	tail       *tailBuf
	opts       ModelLoad  // the load that started the current process
	cold       *ModelLoad // unloaded for idleness: still this node's model, started again on the next request
	lastUsed   time.Time
	idleAfter  time.Duration // 0 = never
	note       string        // what happened to the last update, for the node's details
	wakeMu     sync.Mutex
	taking     bool   // a load is taking the graphics card and may have no program yet (holdsCard)
	forgot     bool   // an explicit load or unload arrived while a wake ran (forget)
	runVer     string // the vLLM version of the process in srv

	pause func(point string) // nil outside tests, as llamaMgr.pause
}

func newVLLMMgr(n *Node) *vllmMgr { return &vllmMgr{n: n} }

func (v *vllmMgr) root() string { return filepath.Join(v.n.dataDir, "engines", engineVLLM) }

// versions lists the finished installs, newest first.
func (v *vllmMgr) versions() []vllmInstalled {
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
		recs = append(recs, rec)
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].At.After(recs[j].At) })
	return recs
}

// installed returns the vLLM that loads use: the one named in the `current` file, else the newest
// finished install, else nil.
func (v *vllmMgr) installed() (*vllmInstalled, string) {
	if v == nil {
		return nil, ""
	}
	recs := v.versions()
	if len(recs) == 0 {
		return nil, ""
	}
	b, _ := os.ReadFile(filepath.Join(v.root(), "current"))
	cur := strings.TrimSpace(string(b))
	for i := range recs {
		if recs[i].Version == cur {
			return &recs[i], filepath.Join(v.root(), cur)
		}
	}
	return &recs[0], filepath.Join(v.root(), recs[0].Version)
}

func (v *vllmMgr) setCurrent(version string) error {
	return writeFileAtomic(filepath.Join(v.root(), "current"), []byte(version+"\n"), 0o644)
}

// markProven records that a version served a model here, so a later failure is not blamed on it.
func (v *vllmMgr) markProven(rec vllmInstalled) {
	if rec.Proven {
		return
	}
	rec.Proven = true
	b, _ := json.Marshal(rec)
	_ = writeFileAtomic(filepath.Join(v.root(), rec.Version, "installed.json"), b, 0o644)
}

// previous is the finished install to go back to when version does not start: the newest other one.
func (v *vllmMgr) previous(version string) *vllmInstalled {
	var first *vllmInstalled
	for _, r := range v.versions() {
		if r.Version == version || !vllmAccepts(r.Version) { // never back to one older than Outpost was checked against
			continue
		}
		if r.Proven {
			return &r // one that has served a model here is the one worth going back to
		}
		if first == nil {
			first = &r
		}
	}
	return first
}

// info is what the node tells the controller about vLLM, or nil when there is nothing to say
// (a machine that could never run it and has none installed).
func (v *vllmMgr) info(h *Hello) *EngineInfo {
	if v == nil {
		return nil
	}
	ok, why := vllmEligible(h.OS, h.Arch, h.GPUs, h.NvidiaDriver)
	if h := vllmEligibleHook.Load(); h != nil {
		ok, why = (*h)()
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
		if prev := v.previous(rec.Version); prev != nil {
			ei.Previous = prev.Version
		}
	}
	v.mu.Lock()
	ei.Note = v.note
	v.mu.Unlock()
	return ei
}

func vllmBin(dir string) string { return filepath.Join(dir, "venv", "bin", "vllm") }

// ---- install and remove ----

// installEnv is the environment of the uv commands: everything uv downloads or builds stays
// inside the engine's own folder.
func vllmInstallEnv(root, dir string) []string {
	return append(uvBaseEnv(),
		"UV_CACHE_DIR="+filepath.Join(root, ".uv-cache"),
		"UV_PYTHON_INSTALL_DIR="+filepath.Join(dir, "python"),
		"UV_NO_CONFIG=1",
		"UV_PYTHON_PREFERENCE=only-managed",
		"VIRTUAL_ENV="+filepath.Join(dir, "venv"),
		"VLLM_NO_USAGE_STATS=1",
		"DO_NOT_TRACK=1",
		"HF_HUB_DISABLE_TELEMETRY=1",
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
		log.Printf("vLLM was not installed: %v", explainErr(err))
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
		return fmt.Errorf("this node's Outpost installs vLLM %s or newer, not %s", vllmVersion, ei.Version)
	}
	if netguard.On() {
		return errors.New("local-only mode is on, and vLLM is downloaded from the internet (PyPI); turn local-only mode off for the install")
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
	before, _ := v.installed() // what loads use now; kept beside the new one to go back to
	if before != nil && before.Version == ei.Version {
		return nil
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if free := diskLeft(root); free > 0 && free < vllmMinDisk {
		return fmt.Errorf("not enough disk space: vLLM needs about %s free while it installs, this node has %s", humanBytes(int64(vllmMinDisk)), humanBytes(int64(free)))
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
	v.mu.Lock()
	v.cancelInst = cancel
	v.mu.Unlock()
	os.RemoveAll(dir) // an install that did not finish
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	env := vllmInstallEnv(root, dir)
	venv := filepath.Join(dir, "venv")
	step := func(what string, fatal bool, name string, args ...string) error {
		_ = n.send("node.op_status", OpStatus{Op: "engine", Target: engineVLLM, State: "installing", Detail: what})
		log.Printf("vllm install: %s", what)
		v.stepMu.Lock()
		if n.leavingErr() != nil {
			v.stepMu.Unlock()
			return errInstallCut
		}
		out, err := runStep(ctx, dir, env, name, args...)
		v.stepMu.Unlock()
		if err == nil {
			return nil
		}
		if n.leavingErr() != nil {
			return errInstallCut // clearUnfinished deletes it
		}
		if !fatal {
			log.Printf("vllm install: %s failed (%v), going on: %s", what, explainErr(err), out)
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
	if err := v.setCurrent(ei.Version); err != nil {
		os.RemoveAll(dir)
		return err
	}
	keep := ""
	if before != nil {
		keep = before.Version
	}
	v.pruneOld(ei.Version, keep)
	v.mu.Lock()
	v.note = ""
	v.mu.Unlock()
	log.Printf("vLLM %s installed at %s (%s)", ei.Version, dir, humanBytes(rec.Bytes))
	return nil
}

var errInstallCut = errors.New("Outpost restarted on this node in the middle of it. What it left is deleted: start it again")

// stopInstall ends the program an install runs, and returns once it has ended: the process that replaces this one
// (relaunch) would not know of it, and uv would go on filling the folder that clearUnfinished has just deleted.
func (v *vllmMgr) stopInstall() {
	if v == nil {
		return
	}
	v.mu.Lock()
	cancel := v.cancelInst
	v.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	v.stepMu.Lock()
	defer v.stepMu.Unlock()
}

// clearUnfinished deletes what is left of an install (or a removal) that ended with the process, up to 18 GB, and tells
// the controller, which still shows it as going on. runNode calls it once.
func (v *vllmMgr) clearUnfinished() {
	left := func() (paths []string) {
		entries, _ := os.ReadDir(v.root())
		for _, e := range entries {
			p := filepath.Join(v.root(), e.Name())
			if e.IsDir() && vllmVersionRe.MatchString(e.Name()) {
				if _, err := os.Lstat(filepath.Join(p, "installed.json")); errors.Is(err, os.ErrNotExist) { // written last
					paths = append(paths, p)
				}
			} else if e.Name() == ".uv-cache" {
				paths = append(paths, p)
			}
		}
		return paths
	}
	if len(left()) == 0 || !v.installing.CompareAndSwap(false, true) { // a new install clears up for itself
		return
	}
	defer func() {
		v.installing.Store(false)
		v.n.resendHello()
	}()
	for _, p := range left() { // again: an install can have ended in between
		if err := os.RemoveAll(p); err != nil {
			log.Printf("vllm: %s of an install that was cut off could not be deleted: %v", p, explainErr(err))
		}
	}
	log.Printf("vllm: deleted what an install that was cut off had left")
	v.n.opStatus("engine", engineVLLM, "failed", 0, 0, errInstallCut.Error())
}

// pruneOld removes every version folder but the two named: the one in use and the one before it.
func (v *vllmMgr) pruneOld(current, previous string) {
	v.mu.Lock()
	running := ""
	if v.srv != nil {
		running = v.runVer // a model may stay loaded for days: its vLLM is never deleted under it
	}
	v.mu.Unlock()
	entries, _ := os.ReadDir(v.root())
	for _, e := range entries {
		if e.IsDir() && e.Name() != current && e.Name() != previous && e.Name() != running && vllmVersionRe.MatchString(e.Name()) {
			os.RemoveAll(filepath.Join(v.root(), e.Name()))
		}
	}
}

// remove unloads a vLLM model and deletes every installed version.
func (v *vllmMgr) remove() {
	const op = "engine"
	if !v.installing.CompareAndSwap(false, true) { // also keeps an install from starting meanwhile
		v.n.opStatus(op, engineVLLM, "failed", 0, 0, "vLLM is being installed; wait for that to finish")
		return
	}
	defer func() { // the hello after the mark is gone, or the controller shows "installing" until the next one
		v.installing.Store(false)
		v.n.resendHello()
	}()
	v.begin()
	v.opMu.Lock() // held across the delete: no load starts vllm from a folder that is going away
	v.stopLocked(true)
	v.mu.Lock()
	v.cold, v.note = nil, ""
	v.mu.Unlock()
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
}

// ---- the server ----

// active reports whether vLLM holds this node's model: loading, ready, or unloaded for idleness
// and started again on the next request.
func (v *vllmMgr) active() bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.model != "" || v.cold != nil
}

func (v *vllmMgr) setTaking(on bool) {
	v.mu.Lock()
	v.taking = on
	v.mu.Unlock()
}

// holdsCard is active, or a load that is just taking the graphics card: a picture must not be made beside either.
func (v *vllmMgr) holdsCard() bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.taking || v.model != "" || v.cold != nil
}

// running reports whether vllm serve itself is up or starting (not merely idle-unloaded).
func (v *vllmMgr) running() bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.model != ""
}

// modelName is the model vLLM holds (loading, ready or idle-unloaded), or "".
func (v *vllmMgr) modelName() string {
	if v == nil {
		return ""
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.model == "" && v.cold != nil {
		return v.cold.Name
	}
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

// vllmCards is how many NVIDIA cards a model of need bytes (weights plus the KV floor) is split
// across: 1 when the largest card holds it, else 2, 4 or 8 equal shares (vLLM's tensor
// parallelism wants a power of two). 0 = it does not fit. vLLM takes the first cards in the
// driver's order, which Outpost does not know, so every share is counted as the smallest NVIDIA
// card in the machine: with unequal cards that under-uses the big ones but never promises memory
// the card vLLM lands on does not have.
func vllmCards(need int64, gpus []GPUInfo, frac float64) int {
	n, per := vllmCardShare(gpus)
	for _, k := range []int{1, 2, 4, 8} {
		if k > n {
			break
		}
		if float64(need) <= float64(k)*float64(per)*frac {
			return k
		}
	}
	return 0
}

// vllmCardShare is the number of NVIDIA cards and the memory of the smallest.
func vllmCardShare(gpus []GPUInfo) (n int, smallest uint64) {
	for _, g := range gpus {
		if g.Vendor == "nvidia" && !g.Integrated {
			if n == 0 || g.VRAMBytes < smallest {
				smallest = g.VRAMBytes
			}
			n++
		}
	}
	return n, smallest
}

// hfWeightBytes is the size of the weights of a Hugging Face folder model.
func hfWeightBytes(files []ModelFile) int64 {
	var n int64
	for _, f := range files {
		if strings.HasSuffix(strings.ToLower(f.Path), ".safetensors") {
			n += f.Bytes
		}
	}
	return n
}

func vllmArgs(dir string, ml ModelLoad, port int, frac float64, cards int) []string {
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
	if cards > 1 {
		args = append(args, "--tensor-parallel-size", strconv.Itoa(cards))
	}
	// Nothing else comes from the controller: llama.cpp's extra arguments mean nothing here, and
	// vLLM has switches (--trust-remote-code) that run code shipped inside a model folder.
	return args
}

// vllmEnv is the environment of vllm serve. The key is in the environment, not on the command
// line, for the same reason as llama-server's (llamaServerEnv). Downloads are off: vLLM serves
// the folder Outpost fetched and checked, and never fetches anything itself.
func vllmEnv(engineDir, key string) []string {
	return append(append(envNoSecrets(os.Environ()), engineQuietEnv...),
		"VLLM_API_KEY="+key,
		"VLLM_NO_USAGE_STATS=1",
		"HF_HUB_OFFLINE=1",
		"HF_DATASETS_OFFLINE=1",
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
	t := nextTicket()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.arrivedLocked(t)
	return t
}

// arrived puts the ticket of a load or an unload down as the newest, unless one with a newer ticket was quicker.
func (v *vllmMgr) arrived(ticket int) {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.wants = max(v.wants, ticket)
	v.arrivedLocked(ticket)
}

// cameToNothing is said at the end of a load: one that was refused or failed is no reason for an older llama.cpp load
// to give way (makeWay). What a load that got as far as the card did to that one, llama-server's manager knows.
func (v *vllmMgr) cameToNothing(ticket int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.wants == ticket && v.loadSeq != ticket {
		v.wants = 0
	}
}

func (v *vllmMgr) arrivedLocked(ticket int) {
	if ticket <= v.seq {
		return
	}
	v.seq = ticket
	if v.cancelLoad != nil {
		v.cancelLoad()
	}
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
	v.mu.Lock()
	wasCold := v.cold != nil
	v.cold = nil
	v.mu.Unlock()
	return v.stopLocked(true) || wasCold
}

// vllmStop is how vllm serve is stopped: with its workers, which can outlive it. One that is stuck in the kernel (a GPU
// driver call) must not hold every other load on this node, so the wait for a killed one ends.
var vllmStop = childStop{ask: 20 * time.Second, group: true, giveUp: 15 * time.Second}

// makeWay is stop for another model that takes this one's place (takeGPU): it does nothing while a request is being
// answered (errAnswering), or when a load or an unload for vLLM came in after the one that holds ticket (errLoadReplaced). A load
// that came in before it gives way. It reports whether there was a model.
func (v *vllmMgr) makeWay(ticket int) (bool, error) {
	if v == nil {
		return false, nil
	}
	v.mu.Lock()
	err := v.wayFreeLocked(ticket)
	if err == nil {
		v.arrivedLocked(ticket)
	}
	v.mu.Unlock()
	if err != nil {
		return false, err
	}
	v.opMu.Lock()
	defer v.opMu.Unlock()
	return v.stopUnless(ticket)
}

// wayFreeLocked says why the model has to stay for the request that holds ticket. mu must be held.
func (v *vllmMgr) wayFreeLocked(ticket int) error {
	switch {
	case v.wants > ticket:
		return errLoadReplaced
	case v.busy > 0:
		return errAnswering
	}
	return nil
}

// stopUnless is the end of makeWay, for a caller that holds opMu. The look and the taking away are one locked step, and
// a request counts itself under the same lock (chat), so that none is cut off.
func (v *vllmMgr) stopUnless(ticket int) (had bool, err error) {
	cold := false
	had = v.stopWhen(func() bool {
		if err = v.wayFreeLocked(ticket); err == nil {
			cold, v.cold = v.cold != nil, nil
		}
		return err == nil
	}, true)
	return had || cold, err
}

// stopLocked needs opMu. clearErr forgets the last failure too (an unload, or another model's load).
func (v *vllmMgr) stopLocked(clearErr bool) bool {
	return v.stopWhen(func() bool { return true }, clearErr)
}

// stopWhen is stopLocked when allowed, asked in the same locked step, says so.
func (v *vllmMgr) stopWhen(allowed func() bool, clearErr bool) bool {
	v.mu.Lock()
	if !allowed() {
		v.mu.Unlock()
		return false
	}
	srv, had := v.srv, v.model != ""
	v.last.set(srv)
	v.srv, v.model, v.ready, v.loadSeq = nil, "", false, 0
	v.gen++
	if clearErr {
		v.lastErr = ""
	}
	v.mu.Unlock()
	if srv != nil {
		defer v.n.noteGPUStop()
		v.n.pushHeartbeat()
		if !srv.stop() {
			v.last.forget(srv)
			log.Printf("vllm serve (pid %d) did not exit after being killed; going on without it", srv.cmd.Process.Pid)
		}
	}
	return had
}

// load starts vllm serve for a Hugging Face folder model and waits until it answers. ticket was taken when the
// request arrived (Node.beginBoth).
func (v *vllmMgr) load(ml ModelLoad, ticket int) {
	const op = "model.load"
	n := v.n
	// Before opMu: an unload must not have to wait for this.
	n.waitAnswered(time.Now().Add(answerPatience), func() bool { return !v.newest(ticket) || n.llama.actedSince(ticket) })
	v.opMu.Lock()
	defer v.opMu.Unlock()
	defer v.cameToNothing(ticket)
	fail := func(format string, a ...any) {
		msg := advised(fmt.Sprintf(format, a...))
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
		fail("%v", errAttached)
		return
	}
	rec, engineDir := v.installed()
	if rec == nil {
		fail("vLLM is not installed on this node: install it from the node's details")
		return
	}
	m, err := n.modelManifest(ml.Name)
	if err != nil {
		fail("model %s is not on this node: load it from the Models page, which copies it there", ml.Name)
		return
	}
	if !isHFModel(m.Files) {
		fail("model %s is not a Hugging Face folder model; vLLM cannot serve it", ml.Name)
		return
	}
	if n.tuning() {
		fail("%v", errTuning)
		return
	}
	if _, _, busy, _ := n.llama.status(); busy > 0 || v.busyNow() > 0 {
		fail("%v", errAnswering)
		return
	}
	done := n.markModelBusy(ml.Name) // the clean-up leaves the folder alone while vLLM starts from it
	defer done()
	if err := n.verifyModel(ml.Name); err != nil {
		fail("model %s failed its integrity check: %v. Load it again to copy a good one", ml.Name, err)
		return
	}
	if replaced() { // the check of a large folder takes a while
		return
	}
	v.setTaking(true) // from before the picture server is stopped until this load has a program or has ended
	defer v.setTaking(false)
	err = n.takeGPUForVLLM(ticket)
	if errors.Is(err, errLoadReplaced) {
		log.Printf("load %s (vLLM): a newer request came first", ml.Name)
		n.opStatus(op, ml.Name, "failed", 0, 0, opReplaced)
		return
	}
	if err != nil {
		fail("%v", err)
		return
	}
	n.touchModel(ml.Name)
	hw := detectHardware()
	var total uint64
	nv := 0
	for _, g := range hw.GPUs {
		if g.Vendor == "nvidia" && !g.Integrated {
			total += g.VRAMBytes
			nv++
		}
	}
	frac := vllmGPUFraction(n.keepVRAM.Load(), total, nv)
	cards := max(1, vllmCards(hfWeightBytes(m.Files)+vllmKVFloor, hw.GPUs, frac)) // when it fits nowhere, vLLM says so itself
	err = v.run(ml, ticket, *rec, engineDir, frac, cards)
	// A version that never served a model here and does not start: try the one before it once. When
	// that starts, the new version was the cause and goes. When it fails too, the model or the
	// machine is the likelier cause, so the new version stays and the first error stands.
	if prev := v.previous(rec.Version); prev != nil && !rec.Proven && !errors.Is(err, errPortTaken) && (errors.Is(err, errVLLMExited) || errors.Is(err, context.DeadlineExceeded)) && v.newest(ticket) {
		first := v.lastError()
		log.Printf("vLLM %s did not start (%s); trying %s, the version before it", rec.Version, first, prev.Version)
		if v.run(ml, ticket, *prev, filepath.Join(v.root(), prev.Version), frac, cards) == nil {
			_ = v.setCurrent(prev.Version)
			os.RemoveAll(engineDir)
			note := fmt.Sprintf("vLLM %s did not start on this node (%s), so it went back to %s", rec.Version, first, prev.Version)
			v.mu.Lock()
			v.note = note
			v.mu.Unlock()
			log.Print(note)
			rec, err = prev, nil
		} else {
			v.mu.Lock()
			v.lastErr = first
			v.mu.Unlock()
		}
	}
	switch {
	case err == nil:
		v.markProven(*rec)
		ml.ExtraArgs, ml.RPC, ml.RPCPeers = nil, nil, nil
		n.saveAutoload(&ml)
		n.opStatus(op, ml.Name, "done", 0, 0, "")
		n.resendHello()
		n.pushHeartbeat()
	case errors.Is(err, context.Canceled) || errors.Is(err, errSuperseded):
		n.opStatus(op, ml.Name, "failed", 0, 0, opReplaced)
	default:
		msg := v.lastError()
		if msg == "" {
			msg = err.Error()
		}
		n.opStatus(op, ml.Name, "failed", 0, 0, msg)
		n.pushHeartbeat()
	}
}

func (v *vllmMgr) lastError() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.lastErr
}

// run starts vllm serve from one installed version and waits until it answers. It needs opMu. On
// failure nothing is left running and lastErr says why (except when a newer request replaced it).
func (v *vllmMgr) run(ml ModelLoad, ticket int, rec vllmInstalled, engineDir string, frac float64, cards int) error {
	for try := 1; ; try++ {
		err := v.runOnce(ml, ticket, rec, engineDir, frac, cards)
		if !errors.Is(err, errPortTaken) || try == maxPorts {
			return err
		}
		log.Printf("%s: another program took the port chosen for vLLM; trying another one", ml.Name)
	}
}

// runOnce is one try of run; the error is errPortTaken too when vLLM ended because another program has its port.
func (v *vllmMgr) runOnce(ml ModelLoad, ticket int, rec vllmInstalled, engineDir string, frac float64, cards int) error {
	n := v.n
	setErr := func(format string, a ...any) error {
		msg := advised(fmt.Sprintf(format, a...))
		log.Printf("load %s (vLLM %s): %s", ml.Name, rec.Version, msg)
		v.mu.Lock()
		v.lastErr = msg
		v.mu.Unlock()
		return errors.New(msg)
	}
	v.mu.Lock()
	v.runVer = rec.Version
	v.mu.Unlock()
	port, err := n.newPort()
	if err != nil {
		return setErr("%v", err)
	}
	args := vllmArgs(filepath.Join(n.modelsDir(), ml.Name), ml, port, frac, cards)
	cmd := exec.Command(vllmBin(engineDir), args...)
	cmd.Dir = engineDir
	key := randHex(16)
	cmd.Env = vllmEnv(engineDir, key)
	setProcGroup(cmd)
	cmd.Cancel = nil // not a CommandContext: stopLocked ends it
	tail := &tailBuf{}
	cmd.Stdout, cmd.Stderr = tail, tail
	ctx, cancel := context.WithTimeout(context.Background(), vllmReadyLimit)
	defer cancel()
	v.mu.Lock()
	if v.seq != ticket { // checked in the same locked section that makes this load cancellable
		v.mu.Unlock()
		return errSuperseded
	}
	v.cancelLoad = cancel
	v.mu.Unlock()
	notStarted := func(err error) error {
		v.mu.Lock()
		v.cancelLoad = nil
		v.mu.Unlock()
		if errors.Is(err, errLeaving) {
			return setErr("%v", err)
		}
		return setErr("vLLM did not start: %v", err)
	}
	srv, err := n.startChild(cmd, vllmStop)
	if err != nil {
		return notStarted(err)
	}
	log.Printf("vllm serve started (pid %d, port %d, vLLM %s): %s", cmd.Process.Pid, port, rec.Version, strings.Join(args, " "))
	v.mu.Lock()
	if err := srv.keep(); err != nil {
		v.mu.Unlock()
		srv.kill()
		return notStarted(err)
	}
	v.srv, v.model, v.port, v.key, v.ready, v.lastErr, v.tail = srv, ml.Name, port, key, false, "", tail
	v.opts, v.loadSeq = ml, ticket
	v.gen++
	gen := v.gen
	v.mu.Unlock()
	noted := make(chan struct{}) // closed once watch has written down how it ended
	go v.watch(srv, noted, gen)
	n.opStatus("model.load", ml.Name, "loading", 0, 0, "")
	n.pushHeartbeat()
	err = v.waitReady(ctx, noted, port, key)
	v.mu.Lock()
	v.cancelLoad = nil
	if err == nil && v.gen != gen {
		err = errVLLMExited // it answered once and died before this line
	}
	if err == nil {
		v.ready, v.lastUsed = true, time.Now()
	}
	v.mu.Unlock()
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errVLLMExited):
		v.mu.Lock()
		if v.lastErr == "" { // watch sets it
			v.lastErr = "vLLM exited while loading"
		}
		v.mu.Unlock()
		if vllmPortTaken(tail.String()) {
			return fmt.Errorf("%w: %w", err, errPortTaken)
		}
		return err
	case errors.Is(err, context.Canceled):
		v.stopLocked(true)
		return err
	default:
		out := lastSaid(tail.String(), 4)
		v.stopLocked(true)
		_ = setErr("vLLM did not become ready in %d minutes%s", int(vllmReadyLimit.Minutes()), out)
		return err
	}
}

// ---- idle unload ----

// setIdle sets how long a ready, unused vLLM model stays loaded; 0 = for ever. vLLM takes minutes
// to start, so this is its own switch (NodeSettings.EngineIdle), off unless the owner turns it on.
func (v *vllmMgr) setIdle(d time.Duration) {
	if v == nil {
		return
	}
	v.mu.Lock()
	if v.idleAfter != d {
		v.idleAfter, v.lastUsed = d, time.Now() // a changed setting starts a fresh wait
	}
	v.mu.Unlock()
}

// idleCheck stops vllm serve when the model has been unused long enough. The model stays this
// node's model (cold) and starts again on the next request for it.
func (v *vllmMgr) idleCheck(now time.Time) bool {
	var name string
	var idle time.Duration
	due := func() bool {
		return v.idleAfter > 0 && v.srv != nil && v.ready && v.busy == 0 && now.Sub(v.lastUsed) >= v.idleAfter
	}
	v.mu.Lock()
	ok := due()
	v.mu.Unlock()
	if !ok || !v.opMu.TryLock() { // a load or stop is running: look again next time
		return false
	}
	defer v.opMu.Unlock()
	if !v.stopWhen(func() bool {
		if !due() {
			return false
		}
		ml := v.opts
		v.cold, name, idle = &ml, v.model, v.idleAfter
		return true
	}, true) {
		return false
	}
	log.Printf("vLLM model %s was idle for %s and was unloaded (it starts again on the next request, which takes a few minutes)", name, formatIdleDuration(idle))
	v.n.resendHello()
	return true
}

// forget drops the idle-unloaded model: an explicit load or unload arrived, so a request or a
// keystroke must not start the old model again in front of it.
func (v *vllmMgr) forget() {
	if v == nil {
		return
	}
	v.mu.Lock()
	v.forgot, v.cold = true, nil
	v.mu.Unlock()
}

func (v *vllmMgr) idleLoop(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			v.idleCheck(now)
		}
	}
}

// wake starts the idle-unloaded model again when a request for it (or the user starting to
// type) arrives. It returns once the model answers.
func (v *vllmMgr) wake(model string) *ErrInfo {
	if v == nil {
		return nil
	}
	cold := func() *ModelLoad {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.cold == nil || v.model != "" || (model != "" && model != v.cold.Name) {
			return nil
		}
		ml := *v.cold
		return &ml
	}
	if cold() == nil {
		return nil
	}
	v.wakeMu.Lock()
	defer v.wakeMu.Unlock()
	ml := cold()
	if ml == nil {
		return nil // another request already started it
	}
	log.Printf("request for idle-unloaded vLLM model %s; starting it again", ml.Name)
	v.mu.Lock()
	v.forgot = false
	v.mu.Unlock()
	ticket := v.n.beginBoth()
	v.load(*ml, ticket)
	v.mu.Lock()
	ok, why := v.model == ml.Name && v.ready, v.lastErr
	if !ok && v.srv == nil && v.cold == nil && v.seq == ticket && !v.forgot {
		v.cold = ml // the start failed (say the GPU was taken meanwhile): still this node's model, tried again on the next request
	}
	v.forgot = false
	v.mu.Unlock()
	if !ok {
		if why == "" {
			why = "another load or an unload came first"
		}
		return errf("inference_unavailable", true, "starting %s again did not work: %s", ml.Name, why)
	}
	return nil
}

var errVLLMExited = errors.New("vllm exited")

// waitReady polls /health until vLLM answers, its end is noted (watch) or ctx ends.
func (v *vllmMgr) waitReady(ctx context.Context, noted chan struct{}, port int, key string) error {
	client := engineHTTP(3 * time.Second)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	t := time.NewTicker(vllmPollEvery)
	defer t.Stop()
	for {
		req, _ := http.NewRequestWithContext(ctx, "GET", base+"/health", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 && !answersAnyone(client, base+"/v1/models") {
				return nil
			}
		}
		select {
		case <-noted:
			return errVLLMExited
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

var vllmPollEvery = 2 * time.Second

// watch writes down the end of a vllm serve process that nobody stopped, and then closes noted: a load that waits for
// this process reads lastErr next.
func (v *vllmMgr) watch(srv *child, noted chan struct{}, gen int) {
	<-srv.exited
	err := srv.err
	v.mu.Lock()
	mine := v.gen == gen
	crash, again := "", false
	if mine { // not stopped on purpose
		wasUp := v.ready
		again = !wasUp && vllmPortTaken(v.tail.String()) // run tries another port, or load reports the end of it
		v.srv, v.ready = nil, false
		v.lastErr = "vLLM exited" + exitText(err, v.tail.String(), 4)
		log.Printf("%s: %s", v.model, v.lastErr)
		if wasUp {
			crash = fmt.Sprintf("%s: vLLM exited (%v)%s", v.model, err, cpuNote(err)) // not its output: some versions log prompts
		}
		v.model = ""
		v.gen++
	}
	v.mu.Unlock()
	close(noted)
	if mine {
		srv.kill() // workers the parent left behind still hold GPU memory
		if crash != "" {
			v.n.noteCrash(crash)
		}
		if !again {
			v.n.pushHeartbeat()
		}
	}
}

// observe fills the heartbeat while vLLM holds this node's model, or reports why it stopped.
func (v *vllmMgr) observe(hb *Heartbeat) {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.model == "" && v.cold != nil { // unloaded for idleness: still this node's model, available, but cold
		hb.LoadedModel, hb.InferenceRdy, hb.InferenceBusy, hb.LlamaError = v.cold.Name, true, 0, ""
		hb.Engine, hb.EngineManaged, hb.IdleUnloaded, hb.GPUYielding = vllmLabel, true, true, false
		return
	}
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
	// The model may be unloaded for idleness between the wake and the look below, which counts the request: it then
	// wakes the model instead of being turned away with "not ready".
	for try := 0; ; try++ {
		if e := v.wake(spec.Model); e != nil {
			return nil, e
		}
		if v.pause != nil {
			v.pause("chat:woke")
		}
		v.mu.Lock()
		if v.cold == nil || (spec.Model != "" && spec.Model != v.cold.Name) || try == 3 {
			break
		}
		v.mu.Unlock()
	}
	model, ready, port, key := v.model, v.ready, v.port, v.key
	if model == "" || !ready {
		v.mu.Unlock()
		return nil, errf("inference_unavailable", true, "the vLLM model is not ready: it may still be loading, so try again in a few minutes")
	}
	if spec.Model != "" && spec.Model != model {
		v.mu.Unlock()
		return nil, errf("model_missing", true, "the node serves %s, not %s: load it there, or pick a node that has it", model, spec.Model)
	}
	v.busy++
	v.lastUsed = time.Now()
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		v.busy--
		v.lastUsed = time.Now()
		v.mu.Unlock()
	}()
	cfg := &engineConfig{URL: fmt.Sprintf("http://127.0.0.1:%d", port), Label: vllmLabel}
	return engineChat(ctx, cfg, key, model, spec, true, emit, prog, tool)
}
