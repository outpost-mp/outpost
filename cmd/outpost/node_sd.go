package main

// Node side of image generation: install stable-diffusion.cpp, run its sd-server
// on demand, and turn a "generate" job into a file the controller collects. The
// node keeps the runtime and the model files, never the pictures: the job's
// workspace is deleted once the controller has the result.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sdIdleAfter   = 3 * time.Minute // the server stops (freeing GPU memory) after this long without a job
	sdMaxResponse = 256 << 20
	sdInlineMax   = 16 << 20 // results up to this size travel inside the job result; bigger ones need the peer download
)

func (n *Node) sdDir() string { return filepath.Join(n.dataDir, "sd") }

type sdRuntimeRecord struct {
	RuntimeInfo
	ServerPath string `json:"server_path"`
}

// sweepSDKeys deletes the key files (ensureOnce) of picture servers that an earlier node left when it crashed or was
// killed. Call it with the node's lock held and before a picture server may start.
func sweepSDKeys(dataDir string) {
	entries, _ := os.ReadDir(dataDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), sdKeyPrefix) {
			_ = os.Remove(filepath.Join(dataDir, e.Name()))
		}
	}
}

const sdKeyPrefix = "sd-key-"

func (n *Node) currentSD() *sdRuntimeRecord {
	var r sdRuntimeRecord
	if !readRuntimeRecord(filepath.Join(n.sdDir(), "current.json"), &r) || r.ServerPath == "" {
		return nil
	}
	if _, err := os.Stat(r.ServerPath); err != nil {
		return nil
	}
	return &r
}

// installSDRuntime downloads and unpacks a stable-diffusion.cpp release the controller mirrors.
func (n *Node) installSDRuntime(ri RuntimeInstall) {
	op := "runtime.sd"
	fail := func(format string, a ...any) {
		msg := advised(fmt.Sprintf(format, a...))
		log.Printf("stable-diffusion.cpp %s %s: %s", ri.Build, ri.Variant, msg)
		n.opStatus(op, ri.Variant, "failed", 0, ri.Bytes, msg)
	}
	if !validName(ri.Build) || !validName(ri.Variant) || strings.ContainsAny(ri.Archive, `/\`) {
		fail("bad runtime name")
		return
	}
	if cur := n.currentSD(); cur != nil && cur.Build == ri.Build && cur.Variant == ri.Variant {
		n.opStatus(op, ri.Variant, "done", ri.Bytes, ri.Bytes, "")
		return
	}
	if err := os.MkdirAll(n.sdDir(), 0o755); err != nil {
		fail("%v", err)
		return
	}
	archive := filepath.Join(n.sdDir(), ri.Archive)
	n.opStatus(op, ri.Variant, "downloading", 0, ri.Bytes, "")
	err := n.fetchFile("/v1/runtime/sd-"+ri.Variant, archive, ri.SHA256, ri.Bytes, func(d int64) {
		n.opStatus(op, ri.Variant, "downloading", d, ri.Bytes, "")
	})
	if err != nil {
		fail("%s", withDefenderHint("download: "+err.Error(), n.dataDir))
		return
	}
	n.opStatus(op, ri.Variant, "installing", ri.Bytes, ri.Bytes, "")
	n.sd.stop()
	prev := ""
	if cur := n.currentSD(); cur != nil {
		// The whole folder of that build: the program can be in a folder inside it.
		if rel, err := filepath.Rel(n.sdDir(), cur.ServerPath); err == nil && filepath.IsLocal(rel) {
			prev = filepath.Join(n.sdDir(), strings.Split(filepath.ToSlash(rel), "/")[0])
		}
	}
	dest := filepath.Join(n.sdDir(), ri.Build+"-"+ri.Variant)
	os.RemoveAll(dest)
	err = extractZip(archive, dest)
	os.Remove(archive)
	if err != nil {
		os.RemoveAll(dest)
		fail("extract: %v", err)
		return
	}
	server := findFile(dest, "sd-server"+exeSuffix(runtime.GOOS))
	if server == "" {
		os.RemoveAll(dest)
		fail("sd-server not found in the archive")
		return
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(server, 0o755)
	}
	if msg := checkSDRuns(server); msg != "" {
		os.RemoveAll(dest)
		fail("%s", msg)
		return
	}
	rec := sdRuntimeRecord{RuntimeInfo: RuntimeInfo{Build: ri.Build, Variant: ri.Variant}, ServerPath: server}
	b, _ := json.MarshalIndent(rec, "", "  ")
	if err := writeFileAtomicTwice(filepath.Join(n.sdDir(), "current.json"), b, 0o644); err != nil {
		fail("%v", err)
		return
	}
	if prev != "" && prev != dest {
		os.RemoveAll(prev) // one build is enough; the controller keeps the archive
	}
	log.Printf("stable-diffusion.cpp %s (%s) installed at %s", ri.Build, ri.Variant, server)
	n.opStatus(op, ri.Variant, "done", ri.Bytes, ri.Bytes, "")
	n.resendHello()
}

// checkSDRuns starts sd-server once with --version, the way llama-server is checked,
// supplying bundled libraries (libgomp) the system lacks.
func checkSDRuns(server string) string {
	return checkBinaryRuns(server, "sd-server", "stable-diffusion.cpp", "version")
}

// ---------- the server process ----------

// sdMgr supervises one sd-server. It starts for a job, stays for the next one
// and stops after sdIdleAfter.
type sdMgr struct {
	n        *Node
	mu       sync.Mutex
	srv      *child // the running server; nil when there is none
	port     int
	loaded   string // which model and options the running server has loaded
	tail     *tailBuf
	taken    bool      // the last server ended because another program has its port
	crash    string    // how the last server crashed, "" when it did not (sdCrash)
	ended    string    // how it ended, with its last lines (exitText); "" when it was stopped
	started  time.Time // when the running server was started
	answered bool      // and whether it has answered since: until then it is loading its model
	lastUsed time.Time
	busy     int
	gen      int
	testURL  string // tests: a stand-in server's address
	key      string // random key the running sd-server was started with ("" = this build has no key option)
	keyFile  string // the file it reads that key from, until it has answered
	runMu    sync.Mutex
}

func newSDMgr(n *Node) *sdMgr { return &sdMgr{n: n} }

func genKey(spec GenSpec) string {
	b, _ := json.Marshal(struct {
		D string
		F []GenArg
		O bool
	}{spec.Dir, spec.Files, spec.Offload})
	return string(b)
}

// modelDir is the model folder the running server loaded ("" when it is stopped), for protectedModels.
func (m *sdMgr) modelDir() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.srv == nil || m.loaded == "" {
		return ""
	}
	var k struct{ D string }
	_ = json.Unmarshal([]byte(m.loaded), &k)
	return k.D
}

func (m *sdMgr) running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.srv != nil || m.testURL != ""
}

// newSDCmd builds the sd-server command: its own process group, so stop() can kill
// the whole group (sdStop). setProcGroup also sets a Cancel function on Unix, which Go only
// accepts on a command made with CommandContext; this one is stopped by stop() instead
// (killProcGroup), so Cancel is cleared. Without that, Start fails with "command with a
// non-nil Cancel was not created with CommandContext".
func newSDCmd(server string, args []string) *exec.Cmd {
	cmd := exec.Command(server, args...)
	cmd.Dir = filepath.Dir(server)
	cmd.Env = llamaEnv(filepath.Dir(server))
	setProcGroup(cmd)
	cmd.Cancel = nil
	return cmd
}

// sdStop is how sd-server is stopped: killed at once, with its group. There is nothing it could save.
var sdStop = childStop{group: true, giveUp: 10 * time.Second}

func (m *sdMgr) stop() { m.stopWhen(func() bool { return true }) }

// stopWhen stops the server when allowed says so. A picture counts itself under the same lock before it uses the
// server, so allowed can look at that. It reports whether there was one that was stopped.
func (m *sdMgr) stopWhen(allowed func() bool) bool {
	m.mu.Lock()
	if !allowed() {
		m.mu.Unlock()
		return false
	}
	srv := m.srv
	m.srv, m.loaded, m.key, m.taken = nil, "", "", false // stopped on purpose: not started again
	m.gen++
	m.mu.Unlock()
	if srv == nil {
		return false
	}
	srv.stop()
	m.n.resendHello()
	return true
}

// authorize adds the server's key to a request the node makes to it. Without it a command in the exec
// sandbox on the same node could call the server on 127.0.0.1 (use the GPU, read other people's pictures).
func (m *sdMgr) authorize(req *http.Request) {
	m.mu.Lock()
	k := m.key
	m.mu.Unlock()
	if k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
}

// sdSupportsKeyFile says whether this sd-server build takes --api-key-file (asked once per binary from its
// own -h text, because older builds refuse unknown flags).
var sdKeyFlagCache sync.Map // server path -> bool

func sdSupportsKeyFile(server string) bool {
	if v, ok := sdKeyFlagCache.Load(server); ok {
		return v.(bool)
	}
	help, ok := programHelp(server, "-h")
	if !ok {
		return false // for this start: it is asked again later
	}
	ok = strings.Contains(help, "--api-key-file")
	sdKeyFlagCache.Store(server, ok)
	return ok
}

func (m *sdMgr) baseURL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.testURL != "" {
		return m.testURL
	}
	return fmt.Sprintf("http://127.0.0.1:%d", m.port)
}

// ensure makes the server run with spec's model and returns once it answers.
func (m *sdMgr) ensure(ctx context.Context, spec GenSpec, modelDir string) error {
	for try := 1; ; try++ {
		err := m.ensureOnce(ctx, spec, modelDir)
		if !errors.Is(err, errPortTaken) || try == maxPorts || ctx.Err() != nil {
			return err
		}
		log.Printf("another program took the port chosen for sd-server; trying another one")
	}
}

// ensureOnce is one try of ensure; errPortTaken when the server ended because another program has its port.
func (m *sdMgr) ensureOnce(ctx context.Context, spec GenSpec, modelDir string) error {
	loadedKey := genKey(spec)
	m.mu.Lock()
	if m.testURL != "" {
		m.mu.Unlock()
		return nil
	}
	same := m.srv != nil && m.loaded == loadedKey
	loading, since := !m.answered, time.Since(m.started)
	m.mu.Unlock()
	if same && !loading {
		if err := m.waitReady(ctx, sdAnswerLimit); !errors.Is(err, errSDNotReady) {
			return err
		}
		log.Printf("sd-server runs but has not answered for %s; starting a new one", sdAnswerLimit)
	} else if same { // the picture that started it was stopped before it was ready: it has what is left of its time
		return m.waitLoaded(ctx, max(sdReadyLimit-since, min(sdAnswerLimit, sdReadyLimit)))
	}
	m.stop()
	if err := m.n.leavingErr(); err != nil {
		return err
	}
	rt := m.n.currentSD()
	if rt == nil {
		return errors.New("stable-diffusion.cpp is not installed on this node yet: making an image from the Images page installs it")
	}
	port, err := m.n.newPort()
	if err != nil {
		return err
	}
	args := sdServerArgs(spec, modelDir, port)
	// A random key in a file only this process can read (not on the command line, which a sandboxed
	// command can read); the file is removed once the server answers or has ended, and not when a picture is
	// stopped meanwhile: the server may not have read it yet, and would refuse every request after that.
	var keyFile, key string
	if sdSupportsKeyFile(rt.ServerPath) {
		key = randHex(16)
		keyFile = filepath.Join(m.n.dataDir, sdKeyPrefix+randHex(4))
		if err := os.WriteFile(keyFile, []byte(key+"\n"), 0o600); err != nil {
			return err
		}
		args = append(args, "--api-key-file", keyFile)
	}
	cmd := newSDCmd(rt.ServerPath, args)
	tail := &tailBuf{}
	cmd.Stdout, cmd.Stderr = tail, tail
	m.n.lockEngineNet(cmd)
	srv, err := m.n.startChild(cmd, sdStop)
	if err != nil {
		os.Remove(keyFile)
		return err
	}
	log.Printf("sd-server started (pid %d, port %d): %s", cmd.Process.Pid, port, strings.Join(args, " "))
	m.mu.Lock()
	leaving := srv.keep()
	if leaving == nil {
		m.srv, m.port, m.loaded, m.tail, m.key, m.crash, m.ended = srv, port, loadedKey, tail, key, "", ""
		m.started, m.answered, m.keyFile = time.Now(), false, keyFile
	}
	m.gen++
	gen := m.gen
	m.mu.Unlock()
	if leaving != nil {
		srv.kill()
		os.Remove(keyFile)
		return leaving
	}
	// A vLLM load can have come in since the card was asked for (takeGPU). It says so before it stops the picture
	// server: either it is seen here, or it finds this server and stops it.
	if m.n.vllm.holdsCard() {
		m.stop()
		srv.kill()
		os.Remove(keyFile)
		return errVLLMHolds
	}
	go func() {
		<-srv.exited
		os.Remove(keyFile)
		// It loads the model first and opens the port after that. Not every build says that it could not, so look too.
		taken := strings.Contains(tail.String(), portTakenSD) || !portFree("127.0.0.1", port)
		m.mu.Lock()
		if m.gen == gen {
			m.srv, m.loaded, m.key, m.taken, m.crash = nil, "", "", taken, sdCrash(srv.err, tail.String())
			m.ended = exitText(srv.err, tail.String(), 4)
			log.Printf("sd-server exited%s", m.ended)
		}
		m.mu.Unlock()
		m.n.resendHello()
	}()
	return m.waitLoaded(ctx, sdReadyLimit) // loading a large model from disk can take minutes
}

// waitLoaded is waitReady for a server that has not answered yet.
func (m *sdMgr) waitLoaded(ctx context.Context, timeout time.Duration) error {
	err := m.waitReady(ctx, timeout)
	if errors.Is(err, errSDNotReady) {
		m.stop() // it had its time: left running it keeps the GPU memory, and the next picture would wait for it again
	}
	return err
}

// sdReadyLimit is how long sd-server may take to answer after it was started.
var sdReadyLimit = 15 * time.Minute

// sdAnswerLimit is how long one that has its model loaded may take.
var sdAnswerLimit = 30 * time.Second

// errSDNotReady: sd-server runs but did not answer within the time it was given.
var errSDNotReady = errors.New("timed out waiting for sd-server to load the model: it may be too big for this node, so try a smaller one")

// errSDCrashed: sd-server ended by a fault of its own.
var errSDCrashed = errors.New("sd-server crashed")

// sdCrash says how a program that ended with err crashed, "" when it did not: it was stopped, ended by itself with an
// error, or the machine had no memory left for it, which says nothing about the next, smaller picture.
func sdCrash(err error, output string) string {
	if err == nil || crashOfNoRoom(output) {
		return ""
	}
	how := strings.ToLower(err.Error())
	for _, s := range []string{"segmentation", "illegal instruction", "bus error", "abort", "floating point", "trap", // Linux, macOS
		"0xc0000005", "0xc000001d", "0xc0000094", "0xc00000fd", "0xc0000374", "0xc0000409"} { // Windows
		if strings.Contains(how, s) {
			return err.Error()
		}
	}
	return ""
}

// crashed waits a moment for the end of a server that stopped answering, and says how it crashed ("": it did not).
func (m *sdMgr) crashed() string {
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		m.mu.Lock()
		up, crash := m.srv != nil, m.crash
		m.mu.Unlock()
		if !up || time.Now().After(end) {
			return crash
		}
	}
}

func (m *sdMgr) waitReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 5 * time.Second}
	for time.Now().Before(deadline) {
		m.mu.Lock()
		running, tail, taken, crash, ended := m.srv != nil || m.testURL != "", m.tail, m.taken, m.crash, m.ended
		m.mu.Unlock()
		if !running {
			if ended == "" && tail != nil { // stopped on purpose
				ended = lastSaid(tail.String(), 4)
			}
			msg := "sd-server stopped while loading the model" + ended
			if taken {
				return fmt.Errorf("%w (%s)", errPortTaken, msg)
			}
			if crash != "" {
				return fmt.Errorf("%w while loading the model%s", errSDCrashed, ended)
			}
			return errors.New(msg)
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", m.baseURL()+"/sdcpp/v1/models/status", nil)
		m.authorize(req)
		if resp, err := client.Do(req); err == nil {
			ok := resp.StatusCode == 200
			resp.Body.Close()
			if ok {
				m.mu.Lock()
				m.answered = true
				keyFile := m.keyFile
				m.keyFile = ""
				m.mu.Unlock()
				if keyFile != "" {
					os.Remove(keyFile)
				}
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return errSDNotReady
}

// idleLoop stops the server after sdIdleAfter without work, freeing GPU memory.
func (m *sdMgr) idleLoop(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if m.stopWhen(func() bool { return m.srv != nil && m.busy == 0 && now.Sub(m.lastUsed) >= sdIdleAfter }) {
				log.Printf("sd-server was idle for %s and was stopped to free memory", sdIdleAfter)
			}
		}
	}
}

// ---------- the job ----------

type sdJobStatus struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Started int64  `json:"started"`
	Done    int64  `json:"completed"`
	Result  *struct {
		Images []struct {
			B64 string `json:"b64_json"`
		} `json:"images"`
		// a clip (vid_gen): the whole video file in one field
		OutputFormat string `json:"output_format"`
		B64          string `json:"b64_json"`
	} `json:"result"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Preview *struct {
		Step  int `json:"step"`
		Total int `json:"total_steps"`
	} `json:"preview"`
}

var computeBufRe = regexp.MustCompile(`compute buffer size: ([0-9.]+) (MB|GB)`)

// peakCompute reads the biggest compute buffer sd-server reported in its log, in bytes.
func peakCompute(log string) int64 {
	var best int64
	for _, m := range computeBufRe.FindAllStringSubmatch(log, -1) {
		v, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			continue
		}
		if m[2] == "GB" {
			v *= 1024
		}
		if b := int64(v * (1 << 20)); b > best {
			best = b
		}
	}
	return best
}

// sdRequestBody is the POST /sdcpp/v1/img_gen body for a spec.
func sdRequestBody(spec GenSpec) map[string]any {
	sp := map[string]any{"sample_steps": spec.Steps, "guidance": map[string]any{"txt_cfg": spec.CFG}}
	if spec.Sampler != "" {
		sp["sample_method"] = spec.Sampler
	}
	t := spec.Tune
	if t.FlowShift > 0 {
		sp["flow_shift"] = t.FlowShift
	}
	if t.Scheduler != "" {
		sp["scheduler"] = t.Scheduler
	}
	if len(t.Sigmas) > 0 {
		sp["custom_sigmas"] = t.Sigmas
	}
	if t.Guidance > 0 {
		sp["guidance"].(map[string]any)["distilled_guidance"] = t.Guidance
	}
	if spec.Kind == genVideo {
		body := map[string]any{
			"prompt": spec.Prompt, "negative_prompt": spec.Negative,
			"width": spec.Width, "height": spec.Height, "seed": spec.Seed,
			"video_frames": spec.Frames, "fps": spec.FPS,
			"sample_params": sp, "output_format": "webm",
		}
		if slices.ContainsFunc(spec.Files, func(f GenArg) bool { return f.Flag == highNoiseFlag }) {
			// The other model of the pair takes the noisy first part of the same steps (-1) with the same settings.
			high := map[string]any{"sample_steps": -1, "guidance": sp["guidance"]}
			if spec.Sampler != "" {
				high["sample_method"] = spec.Sampler
			}
			body["high_noise_sample_params"] = high
		}
		if t.VAETiling {
			body["vae_tiling_params"] = map[string]any{"enabled": true}
		}
		return addInput(body, spec)
	}
	body := map[string]any{
		"prompt": spec.Prompt, "negative_prompt": spec.Negative,
		"width": spec.Width, "height": spec.Height, "seed": spec.Seed, "batch_count": 1,
		"sample_params": sp, "output_format": "png", "preview": "proj", "preview_interval": 1,
	}
	if t.VAETiling {
		body["vae_tiling_params"] = map[string]any{"enabled": true}
	}
	return addInput(body, spec)
}

func (n *Node) runGenerate(ctx context.Context, jd JobDispatch, res *JobResult, dir string) {
	var spec GenSpec
	if err := json.Unmarshal(jd.Spec, &spec); err != nil {
		res.Status, res.Error = "failed", errf("bad_request", false, "bad generation spec")
		return
	}
	if err := spec.validate(); err != nil {
		res.Status, res.Error = "failed", errf("bad_request", false, "%v", err)
		return
	}
	if spec.Kind != genImage && spec.Kind != genVideo {
		res.Status, res.Error = "failed", errf("bad_request", false, "this node's Outpost cannot make a %q: update it on the Nodes page", spec.Kind)
		return
	}
	if !strings.HasPrefix(spec.Dir, "img-") || !validName(spec.Dir) {
		res.Status, res.Error = "failed", errf("bad_request", false, "bad model folder")
		return
	}
	man, err := n.modelManifest(spec.Dir)
	if err != nil {
		res.Status, res.Error = "failed", errf("model_missing", true, "model %s is not on this node: load it from the Models page, which copies it there", spec.Dir)
		return
	}
	have := map[string]bool{}
	for _, f := range man.Files {
		have[f.Path] = true
	}
	for _, f := range spec.Files {
		if !have[f.File] {
			res.Status, res.Error = "failed", errf("model_missing", true, "%s is missing from %s on this node", f.File, spec.Dir)
			return
		}
	}
	n.sd.runMu.Lock() // one picture at a time: a GPU does not share well
	defer n.sd.runMu.Unlock()
	n.sd.mu.Lock()
	n.sd.busy++
	n.sd.mu.Unlock()
	defer func() {
		n.sd.mu.Lock()
		n.sd.busy--
		n.sd.lastUsed = time.Now()
		n.sd.mu.Unlock()
	}()

	if !n.sd.running() || n.sd.loadedKey() != genKey(spec) {
		if _, err := n.takeGPU(gpuPicture, 0); errors.Is(err, errVLLMHolds) {
			res.Status, res.Error = "failed", errf("busy", true, "%v", err)
			return
		} else if err != nil {
			res.Status, res.Error = "failed", errf("busy", true, "the graphics memory could not be freed (%v): unload the node's model, then try again", err)
			return
		}
		if err := n.verifyModel(spec.Dir); err != nil {
			res.Status, res.Error = "failed", errf("model_corrupt", false, "model %s failed its integrity check: %v. Load it again to copy a good one", spec.Dir, err)
			return
		}
	}
	n.touchModel(spec.Dir)
	n.sd.mu.Lock()
	output, from := n.sd.tail, int64(0) // of the server that runs, with what earlier pictures needed
	n.sd.mu.Unlock()
	if output != nil {
		from = output.mark()
	}
	started := time.Now()
	if err := n.sd.ensure(ctx, spec, filepath.Join(n.modelsDir(), spec.Dir)); err != nil {
		if ctx.Err() != nil {
			res.Status = ctxStatus(ctx)
			return
		}
		code := "load_failed"
		if errors.Is(err, errVLLMHolds) {
			code = "busy"
		} else if errors.Is(err, errSDCrashed) {
			code = sdCrashCode
		}
		res.Status, res.Error = "failed", errf(code, true, "%v", err)
		return
	}
	img, ext, e := n.sd.generateExt(ctx, jd.JobID, n, spec)
	switch {
	case ctx.Err() != nil:
		res.Status = ctxStatus(ctx)
		return
	case e != nil:
		if e.Retryable {
			if crash := n.sd.crashed(); crash != "" {
				e = errf(sdCrashCode, true, "%v while making the picture (%s)", errSDCrashed, crash)
			}
		}
		res.Status, res.Error = "failed", e
		return
	}
	if err := os.WriteFile(filepath.Join(dir, "out."+ext), img, 0o600); err != nil {
		res.Status, res.Error = "failed", errf("disk_full", true, "%v", err)
		return
	}
	out := GenOutput{Seed: spec.Seed, Seconds: time.Since(started).Seconds(), Format: ext}
	n.sd.mu.Lock()
	if n.sd.tail != output {
		output, from = n.sd.tail, 0 // a new server was started for this one
	}
	if output != nil {
		out.ComputeBytes = peakCompute(output.since(from))
	}
	n.sd.mu.Unlock()
	res.Output, _ = json.Marshal(out)
	res.Status = "succeeded"
}

func ctxStatus(ctx context.Context) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "timed_out"
	}
	return "cancelled"
}

func (m *sdMgr) loadedKey() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loaded
}

// generateExt submits one image or clip job to sd-server, reports the step to the
// controller and returns the bytes and which file type they are (png, or webm,
// avi or webp for a clip).
func (m *sdMgr) generateExt(ctx context.Context, jobID string, n *Node, spec GenSpec) ([]byte, string, *ErrInfo) {
	client := &http.Client{Timeout: 30 * time.Second}
	endpoint, ext := "/sdcpp/v1/img_gen", "png"
	if spec.Kind == genVideo {
		endpoint, ext = "/sdcpp/v1/vid_gen", "webm"
	}
	submit := func(body map[string]any) (*http.Response, []byte, error) {
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(ctx, "POST", m.baseURL()+endpoint, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		m.authorize(req)
		resp, err := client.Do(req)
		if err != nil {
			return nil, nil, err
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return resp, b, nil
	}
	reqBody := sdRequestBody(spec)
	resp, b, err := submit(reqBody)
	if err == nil && resp.StatusCode == 400 && spec.Kind == genVideo {
		// A build without WebM support refuses the default container; AVI is always there.
		reqBody["output_format"], ext = "avi", "avi"
		resp, b, err = submit(reqBody)
	}
	if err != nil {
		return nil, "", errf("gen_failed", true, "sd-server: %v", err)
	}
	if resp.StatusCode != 202 && resp.StatusCode != 200 {
		return nil, "", errf("gen_failed", resp.StatusCode >= 500, "sd-server refused the job (%s): %s", resp.Status, strings.TrimSpace(string(b)))
	}
	var sub struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(b, &sub) != nil || sub.ID == "" {
		return nil, "", errf("gen_failed", true, "sd-server gave no answer Outpost can use: try again")
	}
	seq, lastStep := 0, -1
	cancel := func() {
		r, _ := http.NewRequest("POST", m.baseURL()+"/sdcpp/v1/jobs/"+sub.ID+"/cancel", nil)
		m.authorize(r)
		if resp, err := client.Do(r); err == nil {
			resp.Body.Close()
		}
	}
	for {
		select {
		case <-ctx.Done():
			cancel()
			return nil, "", errf("cancelled", false, "cancelled")
		case <-time.After(500 * time.Millisecond):
		}
		r, _ := http.NewRequestWithContext(ctx, "GET", m.baseURL()+"/sdcpp/v1/jobs/"+sub.ID, nil)
		m.authorize(r)
		resp, err := client.Do(r)
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			return nil, "", errf("gen_failed", true, "sd-server: %v", err)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, sdMaxResponse))
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, "", errf("gen_failed", true, "sd-server job status %s", resp.Status)
		}
		var st sdJobStatus
		if json.Unmarshal(raw, &st) != nil {
			return nil, "", errf("gen_failed", true, "sd-server gave an answer that cannot be read: try again")
		}
		switch st.Status {
		case "completed":
			if spec.Kind == genVideo {
				if st.Result == nil || st.Result.B64 == "" {
					return nil, "", errf("gen_failed", true, "sd-server returned no video: try again, or a smaller size or fewer frames")
				}
				vid, err := base64.StdEncoding.DecodeString(st.Result.B64)
				if err != nil || len(vid) == 0 {
					return nil, "", errf("gen_failed", true, "sd-server returned a video that cannot be read: try again")
				}
				if f := st.Result.OutputFormat; f != "" {
					ext = genExt(genVideo, f)
				}
				return vid, ext, nil
			}
			if st.Result == nil || len(st.Result.Images) == 0 {
				return nil, "", errf("gen_failed", true, "sd-server returned no image: try again, or a smaller size")
			}
			img, err := base64.StdEncoding.DecodeString(st.Result.Images[0].B64)
			if err != nil || len(img) == 0 {
				return nil, "", errf("gen_failed", true, "sd-server returned an image that cannot be read: try again")
			}
			return img, ext, nil
		case "failed", "cancelled":
			msg := st.Status
			if st.Error != nil {
				msg = st.Error.Message
			}
			return nil, "", errf("gen_failed", false, "%s", msg)
		}
		if st.Preview != nil && st.Preview.Total > 0 && st.Preview.Step != lastStep {
			lastStep = st.Preview.Step
			_ = n.send("job.output", JobOutput{JobID: jobID, Seq: seq, Stream: "progress", Data: fmt.Sprintf("%d %d\n", st.Preview.Step, st.Preview.Total)})
			seq++
		}
	}
}

// collectGenerated lists the picture or clip a generate job wrote. Up to sdInlineMax it
// travels inside the result (no peer server needed); bigger files use the blob route.
func (n *Node) collectGenerated(dir, jobID string) ([]FileEntry, *ErrInfo) {
	var name string
	var st os.FileInfo
	for ext := range genExts {
		if fi, err := os.Stat(filepath.Join(dir, "out."+ext)); err == nil {
			name, st = "out."+ext, fi
			break
		}
	}
	if st == nil {
		return nil, errf("collect_failed", true, "no result was written: check the node's free disk space, then try again")
	}
	if st.Size() <= sdInlineMax {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, errf("collect_failed", true, "%v", err)
		}
		return []FileEntry{inlineFile(name, data)}, nil
	}
	return n.collectFiles(dir, jobID, []string{name})
}
