package main

// Wire protocol v1 — see "Cluster Controller–Node Protocol Spec".

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const ProtocolVersion = 1

// MinProtocolVersion is the oldest protocol this build still speaks. Nodes advertise every
// version from MinProtocolVersion to ProtocolVersion and the controller picks the highest it
// shares, so a protocol bump can overlap one release instead of locking out older nodes.
const MinProtocolVersion = 1

// supportedProtocols lists the protocol versions this build speaks, oldest first.
func supportedProtocols() []int {
	var v []int
	for i := MinProtocolVersion; i <= ProtocolVersion; i++ {
		v = append(v, i)
	}
	return v
}

// negotiateProtocol returns the highest protocol both sides speak.
func negotiateProtocol(theirs []int) (int, bool) {
	best, ok := 0, false
	for _, v := range theirs {
		if v >= MinProtocolVersion && v <= ProtocolVersion && v > best {
			best, ok = v, true
		}
	}
	return best, ok
}

// Version is a constant so buildInfo lands in the binary as one literal the controller
// can find when you upload a release.
const Version = "1.0.0"

const buildInfo = "OUTPOST_BUILD_INFO|" + Version + "|"

type Envelope struct {
	V       int             `json:"v"`
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	ReplyTo string          `json:"reply_to,omitempty"`
	TS      time.Time       `json:"ts"`
	Seq     int64           `json:"seq,omitempty"` // numbers a node's reports that must arrive (link.go)
	Body    json.RawMessage `json:"body"`
}

func newEnvelope(typ string, body any) ([]byte, error) {
	env, err := makeEnvelope(typ, body)
	if err != nil {
		return nil, err
	}
	return json.Marshal(env)
}

func makeEnvelope(typ string, body any) (Envelope, error) {
	b, err := json.Marshal(body)
	return Envelope{V: ProtocolVersion, Type: typ, ID: newID("msg"), TS: time.Now().UTC(), Body: b}, err
}

// newID returns prefix_ + 13 hex chars of millisecond time + 12 random hex chars,
// so IDs sort roughly by creation time (ULID-like).
func newID(prefix string) string {
	r := make([]byte, 6)
	_, _ = rand.Read(r)
	return fmt.Sprintf("%s_%013x%s", prefix, time.Now().UnixMilli(), hex.EncodeToString(r))
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type ErrInfo struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`

	fault string // llama-server's own words for a 500, on the node only (failsAgain); "" for any other error
}

func (e *ErrInfo) Error() string { return e.Code + ": " + e.Message }

func errf(code string, retry bool, format string, a ...any) *ErrInfo {
	return &ErrInfo{Code: code, Message: advised(fmt.Sprintf(format, a...)), Retryable: retry}
}

// ---- registration ----

type CPUInfo struct {
	Model   string `json:"model"`
	Sockets int    `json:"sockets"`
	Cores   int    `json:"cores"`
	Threads int    `json:"threads"`
}

type GPUInfo struct {
	Vendor    string `json:"vendor"`
	Name      string `json:"name"`
	VRAMBytes uint64 `json:"vram_bytes"`
	Backend   string `json:"backend"`
	// Integrated is an Intel iGPU or AMD APU graphics that shares system RAM. VRAMBytes is only
	// its small carve-out, so it never counts as VRAM; the speed check decides whether it is used.
	Integrated bool `json:"integrated,omitempty"`
}

// GPUCheck is a node's measured generation speed with a small model all on the GPU and all
// on the CPU (llama-bench), for the installed llama.cpp build and GPUs (Key).
type GPUCheck struct {
	Key     string    `json:"key"`
	Model   string    `json:"model,omitempty"`
	GPUTPS  float64   `json:"gpu_tps,omitempty"`
	CPUTPS  float64   `json:"cpu_tps,omitempty"`
	Slower  bool      `json:"slower,omitempty"`  // the GPU is slower: loads run on the CPU
	Skipped string    `json:"skipped,omitempty"` // why no check ran
	Note    string    `json:"note,omitempty"`
	At      time.Time `json:"at"`
	// Older is why this llama.cpp build has no timing of its own: the speeds are those of an earlier build.
	Older string `json:"older,omitempty"`
}

// GPUTrial is one llama.cpp build's timing on this node's GPUs, kept while the node tries
// the Vulkan and CUDA builds (cuda.go). Failed is set when the build did not run.
type GPUTrial struct {
	Variant string  `json:"variant"`
	Build   string  `json:"build,omitempty"` // the llama.cpp build that was timed; older nodes do not say
	GPUTPS  float64 `json:"gpu_tps,omitempty"`
	CPUTPS  float64 `json:"cpu_tps,omitempty"`
	Failed  string  `json:"failed,omitempty"`
}

type ModelInfo struct {
	Name  string      `json:"name"`
	Bytes int64       `json:"bytes"`
	Files []ModelFile `json:"files,omitempty"` // from the manifest: lets the controller record a model the node already holds
}

// StrayModel is a .gguf file or folder in a node's models folder that has no manifest: copied there by
// hand, or left by something else. It is listed so it can be added to the library (model.adopt).
type StrayModel struct {
	Name  string      `json:"name"`  // the folder name, or the file name without .gguf for a loose file
	Files []ModelFile `json:"files"` // path and size (no checksum yet)
	Bytes int64       `json:"bytes"`
	Loose bool        `json:"loose,omitempty"` // a single file directly in the models folder
}

// ModelAdopt asks a node to take a stray model into its library: move a loose file into a folder, compute the
// checksums and write the manifest, so the model counts as stored there.
type ModelAdopt struct {
	Name string `json:"name"`
}

type Hello struct {
	smiSaid           string       // what nvidia-smi said was wrong when this hello was made (node_gpulook.go)
	gpuDirs           []string     // not sent: where the node reads the live figures of GPUs, in their order (statSampler.follow)
	AgentVersion      string       `json:"agent_version"`
	Protocol          []int        `json:"protocol"`
	NodeID            string       `json:"node_id"`
	Hostname          string       `json:"hostname"`
	OS                string       `json:"os"`
	Arch              string       `json:"arch"`
	CPU               CPUInfo      `json:"cpu"`
	RAMBytes          uint64       `json:"ram_bytes"`
	MemBWGBs          float64      `json:"mem_bw_gbs,omitempty"` // measured memory read bandwidth, GB/s (0 = not measured yet)
	GPUs              []GPUInfo    `json:"gpus"`
	Backends          []string     `json:"backends"`
	Models            []ModelInfo  `json:"models"`
	StrayModels       []StrayModel `json:"stray_models,omitempty"`
	WorkFreeBytes     uint64       `json:"work_free_bytes"`
	ModelsFreeBytes   uint64       `json:"models_free_bytes"`
	MaxConcurrentJobs int          `json:"max_concurrent_jobs"`
	ExecEnabled       bool         `json:"exec_enabled"`
	RunningJobs       []string     `json:"running_jobs"`
	Runtime           *RuntimeInfo `json:"runtime,omitempty"`
	SDRuntime         *RuntimeInfo `json:"sd_runtime,omitempty"` // stable-diffusion.cpp build, when installed (image generation)
	VulkanAvailable   bool         `json:"vulkan_available"`
	Glibc             string       `json:"glibc,omitempty"`           // Linux: this machine's glibc version, e.g. "2.35"
	GPUCheck          *GPUCheck    `json:"gpu_check,omitempty"`       // GPU vs CPU speed on the installed build (node_gpucheck.go)
	MoEChecks         []MoECheck   `json:"moe_checks,omitempty"`      // where each big mixture-of-experts model's experts go on this node (node_moecheck.go)
	SpecChecks        []SpecCheck  `json:"spec_checks,omitempty"`     // verdicts on MTP / n-gram drafting per model (node_speccheck.go)
	NvidiaDriver      string       `json:"nvidia_driver,omitempty"`   // installed NVIDIA driver version (Windows), decides whether the CUDA build is tried
	IntegratedGPUs    []GPUInfo    `json:"integrated_gpus,omitempty"` // Intel iGPUs and AMD APUs, also listed next to a discrete GPU (then unused); kept apart from GPUs so they never count as VRAM
	MissingGPUs       []GPUInfo    `json:"missing_gpus,omitempty"`    // the cards this node had when it last saw any, while it finds none (node_gpulook.go)
	GPUTrouble        string       `json:"gpu_trouble,omitempty"`     // why a card in the machine cannot be used (hw_trouble.go)
	MissingDrivers    []GPUInfo    `json:"missing_drivers,omitempty"` // Linux: GPUs (discrete or integrated) with no Vulkan driver installed, so they sit unused
	GPUTrials         []GPUTrial   `json:"gpu_trials,omitempty"`      // Vulkan and CUDA timings on these GPUs (cuda.go)
	CUDABlocked       bool         `json:"-"`                         // controller only: a CUDA install failed here lately
	MetalFailed       string       `json:"metal_failed,omitempty"`    // the Metal build did not start, so the CPU build is used
	NoAVX2            bool         `json:"no_avx2,omitempty"`         // x86-64 CPU without AVX2
	Attach            *AttachInfo  `json:"attach,omitempty"`          // the model server attached to this node, if any (node_engine.go)
	Engines           []EngineInfo `json:"engines,omitempty"`         // optional engines beside llama.cpp that this node could run or has installed (vLLM, node_vllm.go)
	LoadedModel       string       `json:"loaded_model"`
	RollbackTo        string       `json:"rollback_to,omitempty"`  // previous installed Outpost version
	Container         bool         `json:"container,omitempty"`    // runs from the container image, which alone decides its version (container.go)
	TrialFailed       string       `json:"trial_failed,omitempty"` // set once after an update that could not connect rolled itself back (update_trial.go)
	Paused            bool         `json:"paused,omitempty"`
	Features          []string     `json:"features,omitempty"`         // newer messages this node understands (nodeFeatures)
	Tools             []ToolInfo   `json:"tools,omitempty"`            // developer tools found, rescanned hourly
	Shell             string       `json:"shell,omitempty"`            // sh | powershell | cmd: what exec jobs run in
	Peer              *PeerInfo    `json:"peer,omitempty"`             // where this node serves model files to other nodes
	Sandbox           string       `json:"sandbox,omitempty"`          // mode exec jobs run in on this node (empty on nodes older than the sandbox)
	SandboxLayers     []string     `json:"sandbox_layers,omitempty"`   // what that mode enforces here, e.g. landlock-v3, netns, seccomp
	NetLock           string       `json:"net_lock,omitempty"`         // "ok" when this node can lock the network of its model programs, otherwise the reason it cannot; empty on older nodes
	MCPRun            string       `json:"mcp_run,omitempty"`          // "ok" when this node can run MCP servers as programs, otherwise the reason it cannot; empty while that is switched off
	FreedNote         string       `json:"freed_note,omitempty"`       // last automatic disk cleanup, e.g. "Freed 12.0 GB by removing X"
	FreedAt           int64        `json:"freed_at,omitempty"`         // unix seconds of that cleanup
	LimitNote         string       `json:"limit_note,omitempty"`       // last model copy refused by the storage limit
	LimitAt           int64        `json:"limit_at,omitempty"`         // unix seconds of that refusal
	MACs              []string     `json:"macs,omitempty"`             // wired/wireless interfaces with an IPv4 address, for Wake-on-LAN
	CanSleep          bool         `json:"can_sleep,omitempty"`        // the node can suspend the machine and be woken again (node_sleep.go)
	SleepNote         string       `json:"sleep_note,omitempty"`       // why it cannot, or why the last try to sleep failed
	RunID             string       `json:"run_id,omitempty"`           // random, new each time this program starts
	UptimeS           int64        `json:"uptime_s,omitempty"`         // seconds since this program started (node_uptime.go)
	MachineUptimeS    int64        `json:"machine_uptime_s,omitempty"` // seconds since the machine started; 0 = unknown
	Ops               []string     `json:"ops,omitempty"`              // operations under way here (opKey), so a wait for one survives a lost connection (link.go)
	SawLine           string       `json:"saw_line,omitempty"`         // the controller start this node was last welcomed by (Welcome.Line); tells a controller that it is an older copy
	LinkStory         string       `json:"link_story,omitempty"`       // how this run lost its last connection to the controller, in the node's words
}

// PeerInfo is a node's model-sharing endpoint: the port and the fingerprint
// of its own self-signed certificate. The controller hands both to nodes that
// want to download from it, so they can pin the certificate.
type PeerInfo struct {
	Port        int    `json:"port"`
	Fingerprint string `json:"fingerprint"`
	// Stream: the peer server also carries pooling (RPC) streams (transfer.StreamProto), so a pool can use TLS.
	Stream bool `json:"stream,omitempty"`
}

// PeerSource is one node a model can be copied from.
type PeerSource struct {
	Name        string `json:"name"`
	Addr        string `json:"addr"` // host:port
	Fingerprint string `json:"fingerprint"`
}

// PeerGrant lets the holder of Token download from this node until TTLSeconds
// pass. TTLSeconds <= 0 revokes the token.
type PeerGrant struct {
	Token      string `json:"token"`
	TTLSeconds int    `json:"ttl_s"`
}

// NodeRollback asks a node to restart into an older installed version.
type NodeRollback struct {
	Version string `json:"version"`
}

type NodeSettings struct {
	HeartbeatS  int  `json:"heartbeat_s"`
	ExecEnabled bool `json:"exec_enabled"`
	IdleUnloadS int  `json:"idle_unload_s"`       // unload the model after this many idle seconds; 0 = never
	YieldGPU    bool `json:"yield_gpu,omitempty"` // unload while another program uses the GPU (gpu_yield.go)
	// KeepFreeVRAM and KeepFreeRAM are bytes the node leaves for other programs when it loads a model (keepfree.go).
	KeepFreeVRAM int64  `json:"keep_free_vram,omitempty"`
	KeepFreeRAM  int64  `json:"keep_free_ram,omitempty"`
	Sandbox      string `json:"sandbox,omitempty"` // off | basic | strict; empty = the node's default (basic)
	// StorageLimit is the most disk Outpost may use on this node, in bytes
	// (models, caches, runtimes, the agent; not job folders). 0 = no limit.
	StorageLimit int64 `json:"storage_limit,omitempty"`
	// StorageFull says what a model copy that would pass the limit does:
	// "" removes least recently used models the controller offers (Reclaim.Names
	// and Direct), "refuse" fails the copy and deletes nothing.
	StorageFull string `json:"storage_full,omitempty"`
	// LocalOnly turns the node's own local-only guard on: no connection outside the local network (internal/netguard).
	LocalOnly bool `json:"local_only,omitempty"`
	// SleepAfterS suspends the machine after this many idle seconds; 0 = never (sleep.go, node_sleep.go).
	SleepAfterS int `json:"sleep_after_s,omitempty"`
	// EngineNetLock: model programs start behind the network lock (node_quiet.go): no connections of
	// their own outside this machine. A node that cannot do it runs them as before and says why (Hello.NetLock).
	EngineNetLock bool `json:"engine_net_lock,omitempty"`
	// EngineIdle lets the idle unload (IdleUnloadS) stop a vLLM model too. Off unless the owner turns it
	// on for the node: vLLM takes minutes, not seconds, to start again (node_vllm.go).
	EngineIdle bool `json:"engine_idle,omitempty"`
	// MCPRun lets this node run MCP servers as programs in a sealed space (node_mcp.go).
	MCPRun bool `json:"mcp_run,omitempty"`
	// WorkOnBattery: a laptop takes new work also on battery and when very hot (node_rest.go).
	WorkOnBattery bool `json:"work_on_battery,omitempty"`
}

// SleepAnswer is the controller's "not now" to a node.sleep_request.
type SleepAnswer struct {
	Reason string `json:"reason"`
}

type Welcome struct {
	Accepted bool         `json:"accepted"`
	Protocol int          `json:"protocol"`
	Error    *ErrInfo     `json:"error,omitempty"`
	Settings NodeSettings `json:"settings"`
	Mail     bool         `json:"mail,omitempty"` // this controller sends node.alive and confirms reports (link.go)
	Got      int64        `json:"got,omitempty"`  // the last report of this run of the node that has arrived
	Line     string       `json:"line,omitempty"` // this start of the controller; the node says it back in its next hello (SawLine)
}

// NodeAlive is "node.alive", sent to nodes with the feature linkFeature: the connection works, and every numbered report
// up to Got has arrived.
type NodeAlive struct {
	Got int64 `json:"got"`
}

type Heartbeat struct {
	CPUPct            float64     `json:"cpu_pct"`
	RAMUsedBytes      uint64      `json:"ram_used_bytes"`
	RAMTotalBytes     uint64      `json:"ram_total_bytes"`
	SwapUsedBytes     uint64      `json:"swap_used_bytes"`
	GPUUtilPct        []int       `json:"gpu_util_pct"`
	PowerW            float64     `json:"power_w,omitempty"`    // measured draw of the parts that report it (graphics cards, CPU package on Linux); 0 = unknown. Not the wall power
	GPUTempC          []int       `json:"gpu_temp_c,omitempty"` // per GPU, °C; 0 = no sensor (Linux AMD and Intel via hwmon only)
	VRAMUsedBytes     []uint64    `json:"vram_used_bytes"`
	RunningJobs       []string    `json:"running_jobs"`
	Workspaces        int         `json:"workspaces"`
	LoadedModel       string      `json:"loaded_model"`
	InferenceRdy      bool        `json:"inference_ready"`
	InferenceBusy     int         `json:"inference_busy"`
	ModelsBytes       int64       `json:"models_bytes"`
	LlamaError        string      `json:"llama_error,omitempty"`
	EngineManaged     bool        `json:"engine_managed,omitempty"`      // with Engine: Outpost itself runs that engine (vLLM, node_vllm.go), so the controller may load and unload there
	Engine            string      `json:"engine,omitempty"`              // set while a server the node's owner attached, not llama-server, is this node's model: its label, e.g. "vLLM" (node_engine.go)
	RPCEndpoint       string      `json:"rpc_endpoint,omitempty"`        // set while lending memory
	ImageServer       bool        `json:"image_server,omitempty"`        // the picture server (stable-diffusion.cpp, no API key) is running
	Paused            bool        `json:"paused,omitempty"`              // no new work (set from the tray icon or the web UI)
	PausedBy          string      `json:"paused_by,omitempty"`           // tray | web | battery | heat (node_rest.go)
	PausedUntil       *time.Time  `json:"paused_until,omitempty"`        // a timed pause ends on its own then
	PackageStoreBytes int64       `json:"package_store_bytes,omitempty"` // clean package store for exec jobs (node_pkgcache.go)
	GPUYielding       bool        `json:"gpu_yielding,omitempty"`        // the model is unloaded because another program is using the GPU
	GPUGame           bool        `json:"gpu_game,omitempty"`            // with GPUYielding: that program is a game (node_games.go)
	Battery           *LaptopInfo `json:"battery,omitempty"`             // only from laptops
	recv              time.Time   `json:"-"`                             // when the controller stored this report (not sent; lets the update check tell a fresh report from one kept from before a restart)
	LoadedPooled      bool        `json:"loaded_pooled,omitempty"`       // LoadedModel runs with the memory of helpers (nodes with featSaysPooled say so)
	IdleUnloaded      bool        `json:"idle_unloaded,omitempty"`       // LoadedModel was stopped for idleness; the next request loads it again
	LoadedWithoutGPU  bool        `json:"loaded_without_gpu,omitempty"`  // LoadedModel was loaded while no graphics card was found, and there is one now (node_gpulook.go)
	NoPictures        bool        `json:"no_pictures,omitempty"`         // LoadedModel runs without its picture part, which did not load (node_pictures.go)
	RunsWithoutGPU    bool        `json:"runs_without_gpu,omitempty"`    // LoadedModel was loaded while the node's graphics card could not be found or used, and it still cannot
	Storage           *StorageUse `json:"storage,omitempty"`             // disk Outpost uses on this node (node_storage.go)
	OOMKills          uint64      `json:"oom_kills,omitempty"`           // programs the system killed for lack of memory since the machine started (Linux)
	ServerCrashes     int         `json:"server_crashes,omitempty"`      // model servers that died on their own since this program started
	LastCrash         string      `json:"last_crash,omitempty"`          // the last of them
	OldProgram        string      `json:"old_program,omitempty"`         // version of the program typed commands start here, when it is older than the node and cannot say so itself (typed_command.go)
	Agent             *ProcStats  `json:"agent,omitempty"`               // what the node's own process uses, for GET /metrics (procstats.go); nil from older nodes
}

// LaptopInfo is a laptop's battery and heat (node_rest.go).
type LaptopInfo struct {
	Percent   int  `json:"percent"`              // -1 = unknown
	OnBattery bool `json:"on_battery,omitempty"` // it is not plugged in
	Hot       bool `json:"hot,omitempty"`        // it slows itself down hard, or is close to switching itself off
	Bypass    bool `json:"bypass,omitempty"`     // told to work all the same, until it is plugged in or has cooled
}

// StorageUse is what Outpost keeps on a node's disk, by kind, measured every
// few minutes and after a model is added or removed. Job folders are left out:
// they are deleted when each job ends.
type StorageUse struct {
	Models   int64 `json:"models"`
	Packages int64 `json:"packages"` // package store and build caches
	Runtimes int64 `json:"runtimes"` // llama.cpp, stable-diffusion.cpp, toolchains
	Other    int64 `json:"other"`    // agent binaries, config, logs
	// ChatCaches are the sealed prompt caches of chats (node_kvcache.go).
	ChatCaches int64 `json:"chat_caches,omitempty"`
	// PoolCache is the pieces of pooled models a helper's RPC server keeps (rpc-cache, node_rpc.go).
	// Nodes before this field count it under Runtimes.
	PoolCache int64  `json:"pool_cache,omitempty"`
	Total     int64  `json:"total"`
	DiskFree  uint64 `json:"disk_free"`
	DiskTotal uint64 `json:"disk_total"`
	At        int64  `json:"at"` // unix seconds of the measurement
}

// ---- jobs ----

type FileEntry struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	Bytes     int64  `json:"bytes"`
	Mode      string `json:"mode,omitempty"`
	InlineB64 string `json:"inline_b64,omitempty"`
	Blob      bool   `json:"blob,omitempty"`
	Extract   bool   `json:"extract,omitempty"` // with Blob: a .tar.gz of input files to unpack into the workspace (job_pack.go)
}

type JobDispatch struct {
	JobID        string          `json:"job_id"`
	ParentTaskID string          `json:"parent_task_id,omitempty"`
	WorkspaceID  string          `json:"workspace_id,omitempty"`
	CacheScope   string          `json:"cache_scope,omitempty"` // build cache to use: the task's ID; "" = one for this job only
	Kind         string          `json:"kind"`
	TimeoutS     int             `json:"timeout_s"`
	Inputs       []FileEntry     `json:"inputs"`
	Collect      []string        `json:"collect"`
	Spec         json.RawMessage `json:"spec"`
}

type ExecSpec struct {
	Argv    []string          `json:"argv"`
	Env     map[string]string `json:"env,omitempty"`
	Stream  bool              `json:"stream"`
	Network string            `json:"network,omitempty"` // "allow" opens the network for this command in a strict sandbox; "" = the mode's default
	// Self runs the node's own binary with this hidden subcommand in front of Argv (a built-in helper such as
	// "browse-driver"); only the controller's own code sets it, and the node refuses names it does not list.
	Self string `json:"self,omitempty"`
}

type ExecOutput struct {
	ExitCode      int    `json:"exit_code"`
	StdoutTail    string `json:"stdout_tail"`
	StderrTail    string `json:"stderr_tail"`
	Sandbox       string `json:"sandbox,omitempty"`        // mode the command ran in (omitted when off)
	SandboxDenied bool   `json:"sandbox_denied,omitempty"` // the failure looks like the sandbox blocked something
	SandboxNote   string `json:"sandbox_note,omitempty"`   // one line for the fixer about what the sandbox allowed
}

type JobOutput struct {
	JobID  string `json:"job_id"`
	Seq    int    `json:"seq"`
	Stream string `json:"stream"`
	Data   string `json:"data"`
	Tokens int    `json:"tokens,omitempty"` // model tokens in Data (inference jobs)
}

type JobResult struct {
	JobID     string          `json:"job_id"`
	Status    string          `json:"status"` // succeeded | failed | cancelled | timed_out
	Error     *ErrInfo        `json:"error"`
	Output    json.RawMessage `json:"output"`
	Files     []FileEntry     `json:"files"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   time.Time       `json:"ended_at"`
}

type JobCancel struct {
	JobID  string `json:"job_id"`
	Reason string `json:"reason"`
}

type WSClose struct {
	WorkspaceID string `json:"workspace_id"`
}

type WSClosed struct {
	WorkspaceID string `json:"workspace_id"`
	Reason      string `json:"reason"`
	BytesFreed  int64  `json:"bytes_freed"`
}

// ---- join ----

type JoinToken struct {
	URL         string `json:"u"`
	Fingerprint string `json:"f"`
	Secret      string `json:"s"`
}

type JoinRequest struct {
	Secret   string `json:"secret"`
	Hostname string `json:"hostname"`
	// A node that already belongs to the controller and joins again (its address changed) keeps its identity:
	// its id, and a proof that it holds that node's key (rejoinProof in controller_move.go). Never the key.
	NodeID string `json:"node_id,omitempty"`
	Proof  string `json:"proof,omitempty"`
}

type JoinResponse struct {
	NodeID  string `json:"node_id"`
	NodeKey string `json:"node_key"`
	Kept    bool   `json:"kept,omitempty"`  // the node is the one it was: it goes on with the key it has, and none is sent
	Proof   string `json:"proof,omitempty"` // with Kept: the controller holds this node's key hash too (keptProof)
}

// ---- self-update ----

// NodeUpdate asks a node to install a release from GET /v1/releases/<platform>.
type NodeUpdate struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
	SHA256   string `json:"sha256"`
	Bytes    int64  `json:"bytes"`
}

// UpdateStatus reports progress: downloading | installing | restarting | failed.
type UpdateStatus struct {
	Version    string    `json:"version"`
	State      string    `json:"state"`
	Error      string    `json:"error,omitempty"`
	BytesDone  int64     `json:"bytes_done,omitempty"`
	BytesTotal int64     `json:"bytes_total,omitempty"`
	Updated    time.Time `json:"updated"`
}

// ---- models and llama.cpp runtime ----

// RuntimeInfo identifies an installed llama.cpp build on a node.
type RuntimeInfo struct {
	Build   string `json:"build"`   // e.g. b11669
	Variant string `json:"variant"` // e.g. linux-x64-vulkan
}

// RuntimeInstall asks a node to install a llama.cpp build from GET /v1/runtime/<variant>.
type RuntimeInstall struct {
	Runtime string `json:"runtime,omitempty"` // "" = llama.cpp, "sd" = stable-diffusion.cpp (image and video generation)
	Build   string `json:"build"`
	Variant string `json:"variant"`
	Archive string `json:"archive"` // file name, decides tar.gz vs zip
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
}

type ModelFile struct {
	Path   string `json:"path"` // file name inside the model directory
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// EngineInfo is an optional engine on a node (Hello.Engines). Only "vllm" exists.
type EngineInfo struct {
	Name       string `json:"name"`
	Version    string `json:"version,omitempty"`    // installed version; empty = not installed
	Bytes      int64  `json:"bytes,omitempty"`      // disk space of the installed version
	Eligible   bool   `json:"eligible,omitempty"`   // this hardware can run it
	Why        string `json:"why,omitempty"`        // when not eligible: the reason, in plain words
	Installing bool   `json:"installing,omitempty"` // an install is running
	Previous   string `json:"previous,omitempty"`   // the version kept beside the one in use, to go back to
	Note       string `json:"note,omitempty"`       // what happened to the last update, e.g. that it went back
}

// EngineInstall asks a node to install an engine (engine.install); EngineRemove to delete it (engine.remove).
type EngineInstall struct {
	Engine  string       `json:"engine"`
	Version string       `json:"version"`
	Uv      *ToolInstall `json:"uv,omitempty"` // how to get uv from the controller, used when the node has none
}

// EngineAttach asks a node to use a model server running on that same machine (engine.attach), as
// `outpost engine attach` does on the node itself; an empty URL detaches (engine.detach has no body).
// The key travels to the node once, over the pinned link, and is kept only there.
type EngineAttach struct {
	URL   string `json:"url"`
	Key   string `json:"key,omitempty"`
	Label string `json:"label,omitempty"`
	Model string `json:"model,omitempty"`
}

// AttachInfo is what a node says about the server attached to it (Hello.Attach). Never the key.
type AttachInfo struct {
	URL    string `json:"url"`
	Label  string `json:"label"`
	Model  string `json:"model,omitempty"`   // the model asked for; empty = the first the server lists
	HasKey bool   `json:"has_key,omitempty"` // a key is set
	Remote bool   `json:"remote,omitempty"`  // the address is another machine (set up on the node with --allow-remote)
}

type EngineRemove struct {
	Engine string `json:"engine"`
}

// ModelPush asks a node to fetch a model from GET /v1/models/<name>/files/<index>.
type ModelPush struct {
	Name  string      `json:"name"`
	Files []ModelFile `json:"files"`
	// Peers, when set, replace the controller as the source: the node copies
	// the files from them and checks each against File.SHA256. If that fails the
	// controller falls back to its normal route.
	Peers     []PeerSource `json:"peers,omitempty"`
	PeerToken string       `json:"peer_token,omitempty"`
	Reclaim   *Reclaim     `json:"reclaim,omitempty"`
}

// Reclaim lets a node free disk space for an incoming model by deleting stored
// models the controller can copy back. Nil or Enabled false: never delete.
type Reclaim struct {
	Enabled bool     `json:"enabled"`
	Names   []string `json:"names"`            // tier 1: stored models the controller holds a ready copy of
	Direct  []string `json:"direct,omitempty"` // tier 2: stored models the node can re-download from Hugging Face; used only after tier 1
}

// ModelLoad starts llama-server with a model. Zero values mean llama.cpp defaults.
// ModelFetch asks a node to download a model straight from Hugging Face.
type ModelFetch struct {
	Name    string           `json:"name"`
	Files   []ModelFetchFile `json:"files"`
	Base    string           `json:"base,omitempty"`  // the address the file URLs start with (Settings: Download models from); empty = Hugging Face
	Token   string           `json:"token,omitempty"` // Hugging Face token, only for gated models
	Reclaim *Reclaim         `json:"reclaim,omitempty"`
}

// ModelFetchStop asks a node to stop (pause) its download of a model; the partial files stay, and the
// next model.fetch of the same name continues from them. Nodes that do not know it ignore it.
type ModelFetchStop struct {
	Name string `json:"name"`
}

type ModelFetchFile struct {
	ModelFile
	URL      string `json:"url"`
	repoPath string // where it is in its repository (controller only, never sent)
}

type ModelLoad struct {
	Name string `json:"name"`
	// Engine is "" (llama.cpp) or "vllm": a Hugging Face folder model served by the vLLM the node
	// installed (node_vllm.go). Of the fields below vLLM uses Ctx and Parallel only.
	Engine    string   `json:"engine,omitempty"`
	Ctx       int      `json:"ctx"`
	Parallel  int      `json:"parallel"`
	Threads   int      `json:"threads"`
	GPULayers string   `json:"gpu_layers"` // "", "auto", "all" or a number
	ExtraArgs []string `json:"extra_args"`
	RPC       []string `json:"rpc,omitempty"` // helper nodes' RPC servers (host:port) to pool memory from
	// RPCPeers are the helpers that lend over pinned TLS: each is reached through its peer server with
	// a pool token, via a loopback forwarder (node_rpc_forward.go). RPC lists the plain ones only.
	RPCPeers []RPCPeer `json:"rpc_peers,omitempty"`
	MMProj   string    `json:"mmproj,omitempty"` // set by the node: vision projector file of the model, passed as --mmproj
	// noPictures: set by the node when the projector did not load and the model runs without it (node_pictures.go).
	noPictures bool
	// CacheType quantises the KV cache: "" (16-bit), "q8_0", "f8_e4m3" (8-bit floating point, llama.cpp 1.0 and
	// later; a node whose build lacks it uses q8_0) or "q4_0".
	CacheType string `json:"cache_type,omitempty"`
	// FlashAttn is "" (llama.cpp decides), "on" or "off".
	FlashAttn string `json:"flash_attn,omitempty"`
	// Draft is a small library model of the same family used for speculative
	// decoding (-md); the node fetches it like the main model.
	Draft string `json:"draft,omitempty"`
	// CPUMoe keeps mixture-of-experts weights in system RAM: "" (off), "all"
	// (--cpu-moe) or a layer count N (--n-cpu-moe N: the experts of the first N layers).
	// "off" is an explicit no: the node neither adds the argument nor chooses a split itself.
	CPUMoe string `json:"cpu_moe,omitempty"`
	// MoECacheMiB is set by the node only (node_moecheck.go): the GPU cache for experts kept in RAM
	// (--moe-cache-mib), once a speed check showed it is faster. Never taken from the controller.
	MoECacheMiB int `json:"moe_cache_mib,omitempty"`
	// MoECacheFit is set by the node only (node_moecheck.go): --cpu-moe with llama.cpp's --moe-cache-fit, which
	// sizes the expert cache (and the threads, batch and load mode it was not given) from the memory free at load,
	// once a speed check showed it is faster here. Never taken from the controller.
	MoECacheFit bool `json:"moe_cache_fit,omitempty"`
	// LoadNone is set by the node only (node_loadmode.go): -lm none, the weights read into RAM instead of a memory map,
	// for a GPU run that keeps experts in RAM when they fit the free RAM. Never taken from the controller.
	LoadNone bool `json:"load_none,omitempty"`
	// BigBatch is set by the node only (node_loadmode.go): prompts are read in batches of 2048 tokens, with LoadNone.
	BigBatch bool `json:"big_batch,omitempty"`
	// FitTargetMiB is set by the node only (node_keepfree.go): llama-server --fit-target, the memory it leaves free on each GPU.
	FitTargetMiB int `json:"fit_target_mib,omitempty"`
	// SplitMode is how a node with two or more GPUs divides the model between them: "" (llama.cpp's
	// default, by layers) or "tensor" (every layer split across the GPUs, experimental; opt-in).
	SplitMode string `json:"split_mode,omitempty"`
	DraftPath string `json:"draft_path,omitempty"` // set by the node
	// GPUFailed: a load on the graphics card just failed, and this one (0 GPU layers) stands in for it until the card is
	// tried again (gpu_unused.go).
	GPUFailed bool `json:"gpu_failed,omitempty"`
	// SpecType is set by the node only (node_speccheck.go): "draft-mtp" or "ngram-mod" once a
	// speed check showed it is faster for this model here. Never taken from the controller.
	SpecType string `json:"spec_type,omitempty"`
	// Loan is kept by the controller only, in the node's saved load settings (task_loans.go): the node runs this model
	// for a task, and this is what it ran before. It is taken off before the settings go to a node.
	Loan *TaskLoan `json:"loan,omitempty"`
}

// MoECheck is a node's verdict on where one mixture-of-experts model's experts go (node_moecheck.go).
type MoECheck struct {
	Model   string  `json:"model"`
	Winner  string  `json:"winner"` // "split" (Outpost's --n-cpu-moe), "fit" (llama.cpp's own placement) or "cache"
	TPS     float64 `json:"tps,omitempty"`
	BaseTPS float64 `json:"base_tps,omitempty"` // the split Outpost would choose without the check
	Note    string  `json:"note,omitempty"`
}

// SpecCheck is a node's verdict on drafting without a draft model for one model (node_speccheck.go).
type SpecCheck struct {
	Model    string  `json:"model"`
	Type     string  `json:"type"`
	Keep     bool    `json:"keep"`
	SpecTPS  float64 `json:"spec_tps,omitempty"`
	PlainTPS float64 `json:"plain_tps,omitempty"`
	Note     string  `json:"note,omitempty"`
}

// pooled says the model's memory is pooled from other nodes.
func (ml ModelLoad) pooled() bool { return len(ml.RPC)+len(ml.RPCPeers) > 0 }

// RPCPeer is one helper of a TLS pool, as the main node reaches it.
type RPCPeer struct {
	Addr        string `json:"addr"`        // the helper's peer server, host:port
	Fingerprint string `json:"fingerprint"` // its pinned certificate
	Token       string `json:"token"`       // the pool's stream token
	Name        string `json:"name,omitempty"`
}

// RPCStart asks a node to lend its memory: run llama.cpp's RPC server.
type RPCStart struct {
	Host    string   `json:"host"`  // address the node is reached at on the LAN
	Port    int      `json:"port"`  // 0 = choose
	Allow   []string `json:"allow"` // only these IPs (the main node) may connect
	Threads int      `json:"threads"`
	// TLS: lend through the peer server instead of a LAN port. The RPC server listens on loopback
	// only, and the main node must present Token over a pinned TLS stream. Allow and Port are unused.
	TLS   bool   `json:"tls,omitempty"`
	Token string `json:"token,omitempty"`
}

type ModelRemove struct {
	Name string `json:"name"`
}

// ModelCleanup asks a node to delete stored models. The node keeps any model
// that is loaded, set to reload, or being copied, whatever the list says.
type ModelCleanup struct {
	Names      []string `json:"names"`
	Incomplete bool     `json:"incomplete,omitempty"` // also delete folders left by interrupted downloads
}

// OpStatus reports progress of a long node operation (runtime, model push, load).
type OpStatus struct {
	Op         string   `json:"op"`     // runtime | model.push | model.load | model.unload | model.remove
	Target     string   `json:"target"` // model name or runtime variant
	State      string   `json:"state"`  // downloading | verifying | installing | loading | ready | done | failed
	Progress   float64  `json:"progress"`
	BytesDone  int64    `json:"bytes_done"`
	BytesTotal int64    `json:"bytes_total"`
	Error      string   `json:"error,omitempty"`
	Detail     string   `json:"detail,omitempty"`    // e.g. the RPC endpoint once ready
	BadPeers   []string `json:"bad_peers,omitempty"` // nodes that served data failing its hash check
	Hint       string   `json:"hint,omitempty"`      // "libs": a toolchain was unpacked but needs system libraries (node_toolinstall.go)
}

// InferenceSpec is the spec of a job with kind "inference".
type InferenceSpec struct {
	Model    string          `json:"model,omitempty"`
	Messages []ChatMessage   `json:"messages"`
	Params   InferenceParams `json:"params"`
	Stream   bool            `json:"stream"`
	Tools    []ToolDef       `json:"tools,omitempty"` // agent mode: tools the model may call
	// StreamTools asks the node to send each tool-call fragment as it arrives (job.output
	// stream "tools", one ToolDelta JSON per line). Only the /v1 streaming path sets it; nodes
	// from before this field ignore it and the call list still comes with the final output.
	StreamTools bool `json:"stream_tools,omitempty"`
	// KV names the chat's saved prompt cache on the node and carries its key (node_kvcache.go).
	// Only a chat's own calls set it, and only for nodes with the "kv.offload" feature.
	KV *KVRef `json:"kv,omitempty"`
}

// ToolDelta is one streamed fragment of a tool call, in llama-server's (and OpenAI's) delta shape:
// Name and Args are pieces to append, ID arrives with the first piece.
type ToolDelta struct {
	Index int    `json:"i"`
	ID    string `json:"id,omitempty"`
	Name  string `json:"name,omitempty"`
	Args  string `json:"args,omitempty"`
}

type ChatMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content"`
	Images     []string       `json:"images,omitempty"`       // data: URIs, for vision models; held in memory only
	ToolCalls  []WireToolCall `json:"tool_calls,omitempty"`   // assistant turn that called tools
	ToolCallID string         `json:"tool_call_id,omitempty"` // tool turn answering one call
	Reasoning  string         `json:"reasoning,omitempty"`    // assistant turn: its thinking, passed on as reasoning_content (chat auto-continue)
	// own is for the controller's chat cache check only (kvMarks) and is never
	// sent: 0 means the whole message is the person's or the instructions' own
	// text; above 0, only that many bytes at the start are, and the rest was
	// added by Outpost for this one request (web search results, named files);
	// below 0, the whole message is Outpost's own (the memory question).
	// ownAt is where the person's text starts when Outpost put text in front
	// of it (a search brief, a project's state).
	own, ownAt int
	// typed is what the person typed, without the documents and the quoted message the content also holds. Only
	// this may go to a search engine (searchOnce). Never sent; empty when the message was not made from a chat's.
	typed string
	// codeDoc: a program is among the attached files (classifyNeed).
	codeDoc bool
	// carried: the person attached a document or a picture to this message, or Outpost put passages of their
	// saved documents with it. Text they brought in but did not type (webStats.carried). Never sent.
	carried bool
	// auto: a user message the person did not write: Outpost's report of a finished task, or a brief or report
	// from another conversation of the project. Its addresses are not the person's. Never sent.
	auto bool
	// reported: the same, or a message whose words a model wrote although the person sent it: a choice they clicked, a report
	// they edited. The notes and the memory question take it for a report. Never sent.
	reported bool
	// ownURLs are the addresses in an auto message that the person gave all the same (ChatMsg.OwnURLs), notOwnURLs the ones
	// that an edited message had before and that are not theirs (ChatMsg.NotOwnURLs). Never sent.
	ownURLs, notOwnURLs []string
	// quote is the earlier message of the chat that Content starts with when the person used Reply (quoteReply).
	// Its addresses are that message's, not this one's. Never sent on its own.
	quote string
	// excerpt is the part of Content that Outpost brought back from the conversation's older messages (chat_summary.go).
	// Its addresses are not counted as the person's: it may quote an answer or a page. Never sent on its own.
	// excerptRoom is what the history was cut for: the most the excerpt could have taken, so that the cut does not move with it.
	excerpt     string
	excerptRoom int
	// advice is the part of Content with a second opinion and the answer it is about (chat_opinion.go): not the person's words either.
	advice string
}

// withoutExcerpt is the message without what Outpost brought back from older ones, or a second opinion it put with it.
func (m ChatMessage) withoutExcerpt() string {
	t := m.Content
	for _, added := range []string{m.excerpt, m.advice} {
		if added != "" {
			t = strings.Replace(t, added, "", 1)
		}
	}
	return t
}

// ownAddressText is the message for the count of the person's own addresses: without what Outpost brought back
// and without the earlier message a reply quotes.
func (m ChatMessage) ownAddressText() string {
	t := m.withoutExcerpt()
	if m.quote != "" {
		t = strings.Replace(t, m.quote, "", 1)
		t = strings.Replace(t, bgDefang(m.quote), "", 1) // as it reads after the notes were added (chatAnswer)
	}
	return t
}

// addFront puts text Outpost adds for one request in front of a message.
func (m *ChatMessage) addFront(extra string) {
	if m.own > 0 {
		m.own += len(extra)
	}
	m.ownAt += len(extra)
	m.Content = extra + m.Content
}

// ownPart is the person's own text in a message, and whether Outpost added anything around it.
func (m ChatMessage) ownPart() (string, bool) {
	from, to := m.ownAt, len(m.Content)
	if m.own > 0 && m.own < to {
		to = m.own
	}
	if from < 0 || from > to {
		return m.Content, false
	}
	return m.Content[from:to], from > 0 || to < len(m.Content)
}

// addOwn appends text Outpost adds to a message for one request, and
// remembers where the person's own text ended.
func (m *ChatMessage) addOwn(extra string) {
	if m.own == 0 {
		m.own = len(m.Content)
	}
	m.Content += extra
}

type InferenceParams struct {
	Temperature *float64 `json:"temperature,omitempty"`
	MaxTokens   int      `json:"max_tokens,omitempty"`
	Stop        []string `json:"stop,omitempty"`
	// Pass-through sampling and tool settings from the OpenAI-compatible API.
	TopP             *float64        `json:"top_p,omitempty"`
	TopK             *int            `json:"top_k,omitempty"` // llama-server extensions; the controller fills them from the model's sampler settings
	MinP             *float64        `json:"min_p,omitempty"`
	Seed             *int            `json:"seed,omitempty"`
	PresencePenalty  *float64        `json:"presence_penalty,omitempty"`
	FrequencyPenalty *float64        `json:"frequency_penalty,omitempty"`
	ToolChoice       json.RawMessage `json:"tool_choice,omitempty"`
	ResponseFormat   json.RawMessage `json:"response_format,omitempty"`
	// JSONSchema, when set, makes llama-server constrain the answer to JSON of
	// this shape (response_format json_schema). Used only for a retry after a
	// local model's answer could not be parsed.
	JSONSchema json.RawMessage `json:"json_schema,omitempty"`
	// ThinkBudget stops a thinking model that has written this many thinking
	// tokens and no answer yet: the call ends with finish reason "think_limit"
	// and the caller asks again with NoThink. NoThink asks the chat template
	// not to think at all (enable_thinking false; builds that ignore it just think).
	ThinkBudget int  `json:"think_budget,omitempty"`
	NoThink     bool `json:"no_think,omitempty"`
}

type InferenceOutput struct {
	Text         string         `json:"text"`
	FinishReason string         `json:"finish_reason"`
	PromptTokens int            `json:"prompt_tokens"`
	CachedTokens int            `json:"cached_tokens,omitempty"` // prompt tokens llama-server reused instead of reading again
	OutputTokens int            `json:"output_tokens"`
	TokensPerSec float64        `json:"tokens_per_s"`
	Model        string         `json:"model"`
	ToolCalls    []WireToolCall `json:"tool_calls,omitempty"`
	shortened    bool           // on the controller: earlier messages were left out after all (context_full.go)
	Reasoning    string         `json:"reasoning,omitempty"`      // a thinking model's thinking text (sent back only as notes for a task's second try, thinkingAsNotes)
	ThinkSecs    int            `json:"think_s,omitempty"`        // about how long it thought
	FirstTokenMS int            `json:"first_token_ms,omitempty"` // from sending the request to the first streamed token (thinking, text or a tool call); 0 = not measured
	PromptTPS    float64        `json:"prompt_tps,omitempty"`     // prompt reading speed llama-server reported, when it read enough new tokens to mean something
}

// NodePause is "node.pause": the web UI's Pause menu on a node card.
type NodePause struct {
	Mode    string `json:"mode"`              // drain (running work finishes) | now (running work moves to other nodes) | resume
	Minutes int    `json:"minutes,omitempty"` // a timed pause; 0 means until resumed
}

// nodeFeatures lists the controller-to-node messages added after 0.8.0, so the
// controller can tell an older node apart instead of waiting for no answer.
var nodeFeatures = append([]string{"node.ask", "node.pause", "node.gen", "node.video", featGenTune, featGenInput, "cache.scope", "storage.limit", "exec.self", "model.tune", "link.test", "job.transcribe", "job.rerank", "job.decide", "engine.attach", "mcp.run", linkFeature, featInputsPack, featSaysPooled}, kvFeatures()...)
