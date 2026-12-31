package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"outpost"
)

var webFS = outpost.WebFS

const (
	maxJobOutputBytes  = 1 << 20 // per job, kept on the controller for the UI
	maxJobOutputChunks = 1 << 16 // and in how many pieces: each costs memory of its own
	maxJobsKept        = 200
	joinTokenTTL       = time.Hour
	heartbeatSeconds   = 10
)

type NodeRec struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	KeyHash     string        `json:"key_hash"`
	ExecEnabled bool          `json:"exec_enabled"`
	OpenExec    bool          `json:"open_exec,omitempty"`   // let plain users' commands run here although the node has no file sandbox (Windows, macOS); admin only (unattended.go)
	MaxJobs     int           `json:"max_jobs_override"`     // 0 = use the node's own value
	Sandbox     string        `json:"sandbox,omitempty"`     // this node's sandbox mode; empty = the global setting
	IdleUnload  string        `json:"idle_unload,omitempty"` // idle unload wait typed by the owner ("30m", "0"); empty = the global setting
	Added       time.Time     `json:"added"`
	Hello       *Hello        `json:"hello,omitempty"`
	LoadPrefs   *ModelLoad    `json:"load_prefs,omitempty"`    // last model loaded from the UI
	EngineIdle  bool          `json:"engine_idle,omitempty"`   // the idle unload also stops a vLLM model on this node (off: vLLM takes minutes to start again)
	YieldGPU    *bool         `json:"yield_gpu,omitempty"`     // unload the model while another program uses the GPU (gpu_yield.go); nil = on (yieldOn)
	LoadDue     string        `json:"load_due,omitempty"`      // the model of a person's load that the node was not told of yet; still there after a restart, that load was cut off (load_due.go)
	Profiles    []LoadProfile `json:"load_profiles,omitempty"` // named load settings (load_profiles.go)
	Pool        []string      `json:"pool,omitempty"`          // helper nodes lending memory to this node's model
	PoolDue     bool          `json:"pool_due,omitempty"`      // the pool was being set up, or lost a helper, and has not been loaded since; saved, so a restarted controller knows
	PoolGave    *poolGave     `json:"pool_gave,omitempty"`     // the pool's last try failed, and with what; nil after a good one or a load by a person (pool_retry.go)
	PoolBuild   string        `json:"pool_build,omitempty"`    // the last llama.cpp build this node's pool passed its test on (pool_newbuild.go)
	Bench       *NodeBench    `json:"bench,omitempty"`         // measured speed of the loaded model
	// ReadTPS is the measured prompt reading speed (tokens a second) per model, for slow nodes (chat_slow.go).
	ReadTPS     map[string]float64 `json:"read_tps,omitempty"`
	BenchFail   *BenchFail         `json:"bench_fail,omitempty"`   // why the last benchmark did not finish
	Benching    bool               `json:"benching,omitempty"`     // a benchmark is running
	Copies      copyRecord         `json:"copies,omitzero"`        // how its best-of-N copies fared (copy_record.go)
	Labels      []string           `json:"labels,omitempty"`       // owner's tags ("gpu", "office"); tasks can ask for one (labels.go)
	Hours       *WorkHours         `json:"hours,omitempty"`        // when the node takes work; nil = always (hours.go)
	LastAddr    string             `json:"last_addr,omitempty"`    // address it last connected from, for Wake-on-LAN (wol.go)
	SleepAfter  string             `json:"sleep_after,omitempty"`  // suspend the machine after this long idle ("30m"); empty = never (sleep.go)
	AsleepSince *time.Time         `json:"asleep_since,omitempty"` // the controller let it go to sleep then; cleared when it connects again
	WakeFailed  bool               `json:"wake_failed,omitempty"`  // it was sent a wake packet and did not come back in time
	LastSeenAt  *time.Time         `json:"last_seen_at,omitempty"` // when it was last connected; survives controller restarts (see lastSeenOfLocked)
	// StorageLimitGB is the most disk (GiB) Outpost may use on the node; 0 = no limit (node_storage.go).
	StorageLimitGB float64 `json:"storage_limit_gb,omitempty"`
	// TargetTPS is the generation speed (tok/s) the owner wants from this node; steers Recommended and Pick best. 0 = default (8).
	TargetTPS float64 `json:"target_tps,omitempty"`
	// KeepFreeVRAMGB and KeepFreeRAMGB are memory (GiB) left for other programs on the machine: placement, fit and
	// loads treat the node as that much smaller. 0 = none (keepfree.go).
	KeepFreeVRAMGB float64 `json:"keep_free_vram_gb,omitempty"`
	KeepFreeRAMGB  float64 `json:"keep_free_ram_gb,omitempty"`
	// WorkOnBattery lets a laptop take new work on battery and when very hot too (node_rest.go).
	WorkOnBattery bool   `json:"work_on_battery,omitempty"`
	Local         bool   `json:"local,omitempty"`        // the built-in node run by this controller (controller_localnode.go)
	StorageFull   string `json:"storage_full,omitempty"` // "" = remove old models at the limit, "refuse" = refuse the copy
	// TaskModels lets a task load its best-fit model here before work starts (tasks_models.go).
	// nil = on (taskModelsOn); an explicit false is kept.
	TaskModels *bool `json:"task_models,omitempty"`
	// ChatSwitch lets chat load, download and (when space is short) remove models here for its Auto choice (chat_switch.go).
	// nil = on (chatSwitchOn); an explicit false is kept.
	ChatSwitch *bool `json:"chat_switch,omitempty"`
}

// A node setting that was never saved (nil) is on: new nodes get these three
// by default, and so do nodes saved before the default changed. Only a value
// the owner set explicitly (true or false) is kept as is.
func boolOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func (n *NodeRec) chatSwitchOn() bool { return boolOr(n.ChatSwitch, true) }
func (n *NodeRec) taskModelsOn() bool { return boolOr(n.TaskModels, true) }
func (n *NodeRec) yieldOn() bool      { return boolOr(n.YieldGPU, true) }

type nodeConn struct {
	conn  *websocket.Conn
	link  *movingConn // the network connection below conn; nil when it is not watched
	mu    sync.Mutex
	addr  string
	since time.Time // when this connection said hello
	// behind: the node has not sent everything yet that waited for this connection (c.mu; "node.mail_sent" ends it).
	behind bool
	drop   *nodeDrop // why the controller gave it up, once it has (c.mu; node_why.go)
}

func (nc *nodeConn) send(typ string, body any) error {
	if nc.conn == nil {
		return errors.New("node connection is not open: it may be restarting, so try again in a minute")
	}
	b, err := newEnvelope(typ, body)
	if err != nil {
		return err
	}
	nc.mu.Lock()
	defer nc.mu.Unlock()
	if err := nc.writeHeld(b); err != nil {
		// A node that is just leaving (a restart, a cut link) still has its connection on record for a moment. The
		// bare reason ("failed to write msg: use of closed network connection") told a person nothing to do.
		return &sendLost{err}
	}
	return nil
}

// sendLost is a message that could not be written to a node. Its words are for people; the cause is kept for
// errors.Is and As, and left out of the words so that nothing built on them repeats or cuts it.
type sendLost struct{ cause error }

func (e *sendLost) Error() string {
	return "the node's connection was lost as this was sent: wait until it is connected again, then try again"
}
func (e *sendLost) Unwrap() error { return e.cause }

// writeHeld writes one message. The caller holds nc.mu.
func (nc *nodeConn) writeHeld(b []byte) error {
	return writeMoving(nc.conn, nc.link, b)
}

type outChunk struct {
	Seq    int    `json:"seq"`
	Stream string `json:"stream"`
	Data   string `json:"data"`
}

type JobRec struct {
	ID         string           `json:"id"`
	NodeID     string           `json:"node_id"`
	NodeName   string           `json:"node_name"`
	Kind       string           `json:"kind"`
	Command    string           `json:"command"`
	Status     string           `json:"status"` // dispatched | running | succeeded | failed | cancelled | timed_out | lost
	Created    time.Time        `json:"created"`
	Ended      *time.Time       `json:"ended,omitempty"`
	Chunks     []outChunk       `json:"chunks,omitempty"`
	OutBytes   int              `json:"-"`
	Truncated  bool             `json:"truncated"`
	Result     *JobResult       `json:"result,omitempty"`
	ExecOutput *ExecOutput      `json:"exec_output,omitempty"`
	Inference  *InferenceOutput `json:"inference,omitempty"`
	Cleaned    *WSClosed        `json:"cleaned,omitempty"`
	Files      string           `json:"files_state,omitempty"` // where the files over 1 MB of a Run command are: jobFilesComing | jobFilesHere | jobFilesGone (job_files.go)
	FilesNote  string           `json:"files_note,omitempty"`  // why they are gone
	bring      bool             // Run command: its files over 1 MB are kept here for the owner to download
	filesBytes int64            // what they take on this disk, from when the copy starts
	filesUntil int64            // monoNow when they are deleted
	workspace  string
	due        int64  // monoNow after which the controller stops waiting for the node's report (jobDueAfter); c.mu
	item       string // the chat, task, picture or 3D model the job worked for (forget.go)
	dropped    bool   // that item was deleted while the job ran: the record goes when the job ends
	stop       bool   // somebody stopped it; its node may not have heard that (handleNodeWS)
	// What only a job that has not ended has (finishJobLocked clears both):
	wait chan *JobResult   // whoever dispatched it waits here for its result; nil when nobody does
	srcs map[string]string // input path -> file on the controller, for its node to download
}

type Controller struct {
	picFail        map[string]map[string]bool // model and llama.cpp build -> nodes where its pictures did not load (model_needs.go); guarded by mu
	pauseMu        sync.Mutex                 // pausing and resuming a project, and holding its tasks (project_pause.go); taken before mu
	stoppedAtStart []*Task                    // waiting for Resume since this start; written by loadTasks, told by noticeAtStart
	holds          capHolds                   // what paid calls under way may still cost (cap_hold.go)
	began          time.Time                  // when this run of the controller started (nodesBackWait); set once, before anything reads it
	vllmUp         vllmUpdates                // newest vLLM version known (controller_vllm.go)
	nodeGone       [2]time.Duration           // tests only: grace and check interval for watchNodeGone (zero: the defaults)
	conn           connStore                  // outside MCP servers for chat (connectors.go)
	mcp            ctlMCP                     // connectors that are a program on a node (controller_mcp.go)
	sshs           sshStore                   // saved SSH servers (ssh_servers.go)
	apis           apiStore                   // saved web APIs for chat (http_apis.go)
	v1State        v1StateStore               // stateful /v1/chat/completions (openai_state.go)
	mu             sync.Mutex
	opWake         wakeup                                                                                           // fired when a node reports an operation's state (waitNodeOpState)
	line           fairLine                                                                                         // everything that waits for a model slot, in turn (fairline.go)
	embedTurns     turnLock                                                                                         // one batch of texts at a time on each node (embed.go)
	loanKick       wakeup                                                                                           // fired when a task ended or was deleted: its nodes may get their models back (task_loans.go)
	askKick        wakeup                                                                                           // fired when a plan was approved, stopped or deleted: tasks may wait for it (project_open_ask_look.go)
	loanStart      time.Time                                                                                        // when this run of the controller first looked at the loans; zero in most tests
	nodeWake       wakeup                                                                                           // fired when a node may have become free or ready: a heartbeat or a released slot (acquireNodeWhere, which also looks again by itself every half second)
	modelShares    shareState                                                                                       // network model folders (model_share.go); its own lock, taken after c.mu
	inferStub      func(ctx context.Context, nodeID string, spec InferenceSpec) (*InferenceOutput, error)           // tests: stands in for node inference
	pipelineStub   func(ctx context.Context, id string, ml ModelLoad) error                                         // tests: stands in for loadPipeline in loadWithPrefs
	loadStub       func(ctx context.Context, plan *chatLoadPlan) error                                              // tests: stands in for loading a model on a node (runChatLoad)
	execStub       func(ctx context.Context, nodeID string, argv []string, inputs []FileEntry) (*ExecOutput, error) // tests: stands in for commands on a node
	dataDir        string
	spend          *spendLedger // cloud spending ledger (spend.go); use spendLedger()
	spendOnce      sync.Once
	cmp            *compareStore // side-by-side comparisons (compare.go); use compares()
	tryOnce        sync.Once
	tryo           *tryoutStore
	cmpOnce        sync.Once
	local          *localUsage // local model usage per day (localusage.go); use localUsage()
	localOnce      sync.Once
	catShapesKick  chan struct{}          // tells catalogShapeLoop that the catalog changed
	catShapes      map[string]*ModelShape // GGUF headers of catalog models, read from Hugging Face in the background
	advertise      string
	advertiseAuto  bool          // no --advertise was given: the address is this machine's first one (controller_move.go)
	listen         string        // address the controller listens on (the built-in node connects to it)
	localNode      *localNodeMgr // built-in node on this machine (controller_localnode.go)
	fingerprint    string
	cert           tls.Certificate
	caRenewTried   time.Time // the last try to renew a certificate issued by the controller's own authority (controller_ca.go)
	repinAcks      map[string]string
	admin          adminRecord
	users          []*User        // users.json (users.go)
	auditMu        sync.Mutex     // audit.log
	auditHeld      []byte         // audit entries the disk did not take yet (users.go)
	auditDropped   int            // how many more there were than fit in auditHeld
	setupAllow     []netip.Prefix // nil = private/LAN addresses only
	setupMu        sync.Mutex     // makes "no password yet" + "set it" one step

	nodes           map[string]*NodeRec
	lives           map[string]*nodeLive     // per node: what is known about it while the controller runs (nodelive.go)
	energy          *energyLedger            // see energy.go (guarded by mu)
	captures        captureStore             // call captures (callcapture.go): memory only, admins only, off unless turned on
	joinCodes       map[string]joinCode      // by their secret (joincodes.go)
	sessions        map[sessKey]savedSession // by the hash of the cookie token (sessions.go)
	apiTokens       []apiToken
	shareMu         sync.Mutex   // shares (taskshare.go); never held while taking c.mu or a task lock
	shares          []*TaskShare // task_shares.json
	sharesViewSaved time.Time    // when views were last saved (shareMu)
	sharesUnsaved   bool         // views counted since then (shareMu)
	loginFails      map[string][]time.Time
	loginBusy       map[string]int // sign-ins whose password is being checked, by the same keys (loginTurn)
	loginWake       wakeup
	jobs            map[string]*JobRec   // with jobOrder changed only by addJobLocked and dropJobLocked
	jobOrder        []string             // their ids, oldest first
	forgotten       map[string]time.Time // ids of deleted items, for jobs that start after the delete (forget.go)
	releases        map[string]*Release
	ghState         ghUpdateState
	ghRuns          int           // counts the update checks (ghUpdateState.run)
	ghRunning       bool          // the update loop was started (a real controller, not a unit test): only then may Add node trigger a check
	ghAllQueued     bool          // an Add node check is already waiting for a running check: more clicks do not queue another
	ghWantAll       bool          // set once Add node is used: the update check then keeps every platform's binary, not only the ones in use
	ownBuildC       ownBuildCache // the running program, served by Add node (controller_addnode.go)

	settings      Settings
	sentOnce      onceStore                                // messages the web UI may send twice (once.go)
	textMu        sync.Mutex                               // one change of a project's settings at a time (handleUpdateProject)
	settingsTurn  sync.Mutex                               // one saveSettings at a time; taken before mu
	settingsRev   int                                      // counts changes of settings, for saveSettings
	settingsSaved []byte                                   // the settings as they were last saved
	admitHook     func(http.ResponseWriter, *http.Request) // nil outside the access table test: see admitted
	nt            notifier
	msgr          messenger    // messaging.go
	sealed        []*sealedApp // Hermes and OpenClaw (sealed.go); made once by loadSealed
	models        map[string]*ModelRec
	runtimes      map[string]*RuntimeRec
	rtCache       *runtimeCache
	cad           *cadStore            // 3D models (cad.go)
	gens          *genStore            // image generation: queue, stored results, settings (controller_images.go)
	links         linkBook             // measured speed and delay between nodes (controller_links.go), in memory only
	poolTry       poolTry              // the pool that tries a llama.cpp build no pool has passed on yet (pool_newbuild.go)
	pipelines     map[string]*pipeline // model setups in progress; cancel stops one
	tasks         map[string]*Task
	move          moveState            // notices about a moved controller and the line of its starts (controller_move.go)
	recovered     recoveredNotes       // damaged state files found at start-up (recovered.go)
	lost          lostChats            // chats with only their second copy (lost_chats.go)
	asks          askWaiters           // node.ask requests waiting for their answer (node_ask.go)
	check         clusterCheck         // the last Check cluster run (clustercheck.go)
	lastBackup    *backupCheck         // the newest scheduled backup, read back after writing
	storage       storageState         // disk use and clean-up (storage.go)
	stash         stashStore           // the Stash: resources chats and tasks can search (stash.go)
	holdNo        int                  // counts the versions left by a node (unholdRollback)
	rollout       *rolloutState        // the last one-node-first update (rollout.go)
	everything    *everythingState     // the last Update everything run (update_everything.go)
	restartHook   func(*Release) error // tests: replaces the controller install and restart
	restartHold   *restartHold         // an update restart waiting for transfers to finish (restart_hold.go)
	serving       atomic.Int64         // files being streamed to nodes right now (restart_hold.go)
	modelServes   map[string]int       // model name -> files of it being streamed to nodes right now (c.mu; model_release_guard.go)
	releasing     map[string]string    // model name -> node it is being released to (c.mu; model_release_guard.go)
	relUploads    atomic.Int64         // release uploads being received right now
	clk           clockWatch           // is this machine's clock to be trusted (clockwatch.go)
	projects      map[string]*Project  // see projects.go
	chats         map[string]*Chat     // chat.go, guarded by chatMu
	chatSw        chatSwitchState      // model switching for chat (chat_switch.go)
	place         placementState       // model placement log (placement.go)
	apiLoads      map[string]*apiLoad  // loads API requests started, by model (api_models.go)
	apiFails      map[string]apiFail   // models whose load just failed for an API request
	copies        copyState            // second copies of busy models (api_copies.go)
	chatMu        sync.Mutex
	filesMu       sync.Mutex        // which task has which files (projects_samefiles.go); taken before mu and a task's lock
	recallIx      recallIndex       // chat vectors for meaning search (recall_index.go)
	memRide       memRide           // models whose memory question cannot follow a chat prompt with tools (memory.go)
	kvMu          sync.Mutex        // guards kvRecs and kvStale (controller_kvcache.go)
	kvRecs        map[string]*kvRec // chat id -> its cache id and key; nil until first use
	kvStale       bool              // the keys file was unreadable: tell the nodes to delete their caches
	mcpMuxOnce    sync.Once         // in-process mux for MCP tools (mcp_server.go)
	mcpMuxV       *http.ServeMux
	groups        []Group // sidebar groups (groups.go), guarded by groupMu
	groupMu       sync.Mutex
	// resumeWake wakes autoResumeInterrupted on node heartbeats (nudgeResume).
	resumeWake chan struct{}
	templates  []*Template // saved tasks and schedules (templates.go), guarded by mu
	trig       triggerHub  // event triggers for saved tasks (triggers.go), its own lock
	health     *healthLog  // node health score (node_health.go)
	healthOnce sync.Once
	nodeEv     *nodeEvents // node history timeline (node_events.go)
	eventsOnce sync.Once
	card       *scoreCard // per-model results (scorecard.go)
	cardOnce   sync.Once
	stateHub   stateHub       // pushed /api/state (state_stream.go)
	files      asyncFiles     // state files written outside c.mu (asyncwrite.go)
	nodesDue   bool           // a node list save is booked (saveNodesSoonLocked)
	hb         heartbeatState // the outgoing heartbeat (heartbeat.go)
	safeMode   bool           // crash-loop start: auto-resume and schedules off (safemode.go)

	// When each model was last loaded (model_use.go); use c.useStore().
	modelUse     *modelUseStore
	modelUseOnce sync.Once

	// The last background read of the Claude model list (claude_settings.go).
	claudeModelsTry time.Time
}

func runController(args []string) error {
	fsf := flag.NewFlagSet("controller", flag.ExitOnError)
	listen := fsf.String("listen", ":8443", "address to listen on")
	data := fsf.String("data", defaultDataDir("controller"), "data directory")
	advertise := fsf.String("advertise", "", "URL nodes use to reach this controller (default: https://<first LAN IP><listen port>)")
	resetPw := fsf.Bool("reset-password", false, "remove the admin password; the next visitor to the web UI chooses a new one")
	setupFrom := fsf.String("setup-allow-from", "", "who may choose the first admin password: comma-separated CIDRs, or \"any\" (default: private/LAN addresses only)")
	_ = fsf.Parse(args)
	if err := needAdvertise(*advertise); err != nil { // container.go
		return err
	}

	if err := os.MkdirAll(*data, 0o700); err != nil {
		return err
	}
	log.SetOutput(io.MultiWriter(log.Writer(), ctlLog)) // keep the log's end for Download diagnostics
	// One controller per data folder, before anything in it is read, written or removed (controller_lock.go).
	lock := &controllerLock{dir: *data}
	if err := lock.take(false); err != nil {
		return err
	}
	defer lock.release()
	keyNotes := healKeyFiles(*data) // key_copies.go
	cert, fp, err := loadOrCreateCert(*data)
	if err != nil {
		return fmt.Errorf("tls: %w", err)
	}
	if err := checkSecretKey(*data); err != nil {
		return err
	}
	if err := checkDataFolders(*data); err != nil {
		return err
	}
	c := &Controller{
		dataDir: *data, fingerprint: fp, cert: cert,
		nodes:     map[string]*NodeRec{},
		joinCodes: map[string]joinCode{}, sessions: map[sessKey]savedSession{}, loginFails: map[string][]time.Time{},
		catShapesKick: make(chan struct{}, 1),
		jobs:          map[string]*JobRec{},
		pipelines:     map[string]*pipeline{},
		resumeWake:    make(chan struct{}, 1),
	}
	for _, n := range keyNotes {
		c.noteRecovered(n)
	}
	c.mcpTestBuild()
	if !inContainer() { // there the image decides the version (container.go)
		checkTrial(c.agentDir(), os.Args[1:]) // roll back if a fresh update keeps crashing (update_trial.go)
		go trialHealthy(c.agentDir())
		launchNewest(c.agentDir(), os.Args[1:]) // switch to an installed update, if newer
	}
	if err := checkStateSchema(c.dataDir, c.agentDir()); err != nil { // newer data than this version reads (state_schema.go)
		// Exit with the "quit" code: the service unit does not restart on it (RestartPreventExitStatus), so the
		// message is read once instead of scrolling past every 3 seconds.
		fmt.Fprintln(os.Stderr, "outpost: "+err.Error())
		log.Printf("refusing to start: %v", explainErr(err))
		// Under the Windows launcher 75 would mean "start the newest copy again" (a tight loop), so use its quit code.
		os.Exit(quitCode())
	}
	if err := lock.take(true); err != nil { // a Windows start that turned out not to be the launcher
		return err
	}
	startCrashReports(c.dataDir, time.Now(), supervised()) // crash.go: whatever ends this run from here on leaves a report
	limitControllerMemory()
	c.noteNewImage() // container.go
	writeStateMark(c.dataDir)
	c.clk.start(c.dataDir, time.Now()) // before anything is dropped for its age
	migrateControllerUnit(c.dataDir)   // an install from before the confined unit gets it now (install_migrate.go)
	c.loadReleases()
	c.loadSessions()
	c.loadAPITokens()
	c.loadTaskShares()
	c.loadSettings()
	c.loadModels()
	c.migrateModelCopies()
	c.loadRuntimes()
	c.loadGens()
	c.loadCad()
	c.loadProjects()
	c.loadChats()
	c.migrateProjectChats()
	c.loadGroups()
	c.loadTemplates()
	c.loadSavedCatalog()
	c.loadLazyLists()
	c.checkSafeMode()
	c.loadTasks()
	c.spendLedger() // load spend.json, or start it from the tasks on disk
	go c.autoResumeInterrupted(autoResumeWait, time.Second)
	c.resumeCIWatches()
	c.advertise = *advertise
	c.listen = *listen
	if c.advertise == "" {
		c.advertiseAuto = true
		_, port, _ := net.SplitHostPort(*listen)
		host := "127.0.0.1"
		if ips := localIPs(); len(ips) > 0 {
			host = ips[0].String()
		}
		c.advertise = "https://" + net.JoinHostPort(host, port)
	}
	if err := c.loadNodes(); err != nil {
		return err
	}
	c.noteMoves() // controller_move.go
	c.migratePooling()
	c.loadHist()
	c.loadEnergy()
	allow, err := parseSetupAllow(*setupFrom)
	if err != nil {
		return err
	}
	c.setupAllow = allow
	if err := c.loadAdmin(*resetPw); err != nil {
		return err
	}
	c.decideSetupWizard()
	c.loadMessaging()
	c.loadSealed()

	mux := c.controllerRoutes()
	gated := c.scopeGate(mux)
	c.msgr.mux = gated
	srv := &http.Server{
		Addr:              *listen,
		Handler:           dropStuckReaders(c.crashGuard(logRequests(secureHeaders(gated)))), // crash.go: a request that panics ends the program with a report
		TLSConfig:         &tls.Config{GetCertificate: c.getCertificate, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute, // idle keep-alive connections close; no write timeout, it would cut streams and downloads
		ConnContext:       withMoving,
	}
	limitStuckWrites(srv)
	go c.freezeWatchdog(os.Exit) // restart with a report if a lock is never given back (watchdog.go)
	go c.noteFreezeReports()
	go c.noteCrashReports()
	go c.offlineSweeper()
	go c.clockLoop()
	go c.caRenewLoop()
	go c.poolKeeper()
	go c.loanLoop()
	go c.askLoop()
	go c.treeLoop()
	go c.backupLoop()
	go c.heartbeatLoop()
	go c.netRetryLoop()
	c.startMessaging()
	for _, h := range c.sealed {
		go h.loop()
	}
	go c.storageLoop()
	go c.unsavedLoop()
	// The address first: a second controller started by mistake must end before it takes the first one's files for leftovers.
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	c.dropOldPacks()                                // before a node can connect and get a new one
	go sweepTemps(c.dataDir, "local-node", "agent") // the built-in node sweeps its own folder
	c.sweepGitKeys()
	go c.modelUseLoop()
	go c.kvLoop()
	go c.recallIndexLoop()
	go c.digestLoop()
	go c.weeklyLoop()
	c.mu.Lock()
	c.began = time.Now()
	c.mu.Unlock()
	go c.noticeAtStart()   // here: what it delivers waits for the nodes, which takes c.began
	c.lostLoads()          // before a node can connect (load_due.go)
	c.holdOwnTrialFailed() // before anything can install that version again
	c.mu.Lock()
	c.ghRunning = true
	c.mu.Unlock()
	go c.ghLoop()
	go c.benchLoop()
	go c.placementLoop(context.Background())
	go c.catalogShapeLoop()
	go c.hoursLoop()
	go c.genLoop(nil)
	go c.cadLoop()
	go c.templateLoop()
	go c.modelVerifyLoop()
	go c.shareScanLoop()
	go c.stallLoop()
	go c.histSaveLoop()
	go c.captureLoop()
	if c.localNodeOn() {
		c.startLocalNode()
	}

	log.Printf("outpost controller %s listening on %s", Version, *listen)
	log.Printf("web UI:           %s", c.advertise)
	log.Printf("cert fingerprint: %s", fp)
	log.Printf("data dir:         %s", *data)
	if c.needsSetup() {
		log.Printf("no admin password yet: open the web UI to choose one (first-run setup allowed from: %s)", describeSetupAllow(c.setupAllow))
	}
	done := make(chan struct{})
	go c.handleSignals(srv, done)
	err = srv.ServeTLS(movingListener{ln}, "", "")
	if errors.Is(err, http.ErrServerClosed) {
		<-done
		return nil
	}
	return err
}

// controllerRoutes is the controller's whole HTTP route table (the web UI, /api, /v1, the install scripts).
func (c *Controller) controllerRoutes() *http.ServeMux {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", staticHandler(static)) // static.go: ETag and gzip
	mux.HandleFunc("GET /licenses", handleLicenses)
	previewRoutes(mux) // preview.go: the sandboxed live-preview frame
	mux.HandleFunc("GET /healthz", c.handleHealth)
	mux.HandleFunc("GET /metrics", c.authAdminToken(c.handleMetrics)) // metrics.go
	mux.HandleFunc("POST /api/login", c.handleLogin)
	mux.HandleFunc("GET /api/setup", c.handleSetupStatus)
	mux.HandleFunc("POST /api/setup", c.handleSetup)
	mux.HandleFunc("POST /api/logout", c.handleLogout)
	mux.HandleFunc("GET /api/sessions", c.authSession(c.handleListSessions))
	mux.HandleFunc("DELETE /api/sessions/{id}", c.authSession(c.handleRevokeSession))
	mux.HandleFunc("POST /api/sessions/logout-all", c.authSession(c.handleLogoutAll))
	mux.HandleFunc("GET /api/tls", c.authSession(c.handleTLSInfo))
	mux.HandleFunc("POST /api/tls", c.authSession(c.handleSetTLS))
	mux.HandleFunc("POST /api/tls/authority", c.authSession(c.handleAuthority))
	mux.HandleFunc("GET /api/tls/authority.crt", c.authSession(c.handleAuthorityCert))
	mux.HandleFunc("POST /api/backup", c.authSession(c.handleBackup))
	mux.HandleFunc("GET /api/config/export", c.authSession(c.handleConfigExport))
	mux.HandleFunc("POST /api/config/import", c.authSession(c.handleConfigImport))
	mux.HandleFunc("POST /api/backup/schedule", c.authSession(c.handleBackupSchedule))
	mux.HandleFunc("GET /api/apitokens", c.authSession(c.handleListAPITokens))
	mux.HandleFunc("POST /api/apitokens", c.authSession(c.handleNewAPIToken))
	mux.HandleFunc("DELETE /api/apitokens/{id}", c.authSession(c.handleRevokeAPIToken))
	mux.HandleFunc("GET /api/state", c.auth(c.handleState))
	c.drillRoutes(mux) // test builds only (drill_e2e.go)
	mux.HandleFunc("GET /api/state/events", c.authSession(c.handleStateEvents))
	mux.HandleFunc("POST /api/recovered/dismiss", c.auth(c.handleDismissRecovered))
	mux.HandleFunc("POST /api/lost-chats", c.auth(c.handleLostChats))
	mux.HandleFunc("POST /api/diagnostics", c.authSession(c.handleDiagnostics))
	mux.HandleFunc("GET /api/scorecard", c.auth(c.handleScorecard))
	mux.HandleFunc("GET /api/storage", c.auth(c.handleStorage))
	mux.HandleFunc("POST /api/storage", c.authSession(c.handleStorageSettings))
	mux.HandleFunc("GET /api/storage/chats", c.auth(c.handleStorageChats))
	mux.HandleFunc("POST /api/storage/chats/clear-runs", c.authSession(c.handleStorageClearRuns))
	mux.HandleFunc("GET /api/nodes/{id}/logs", c.auth(c.handleNodeLogs))
	mux.HandleFunc("GET /api/node-history", c.auth(c.handleNodeHistory))
	mux.HandleFunc("GET /api/calls", c.authSession(c.handleCaptures)) // a signed-in admin in a browser; no API token reads other people's prompts
	mux.HandleFunc("GET /api/calls/{id}", c.authSession(c.handleCapture))
	mux.HandleFunc("GET /api/nodes/{id}/events", c.auth(c.handleNodeEvents)) // node_events.go
	mux.HandleFunc("POST /api/nodes/update", c.auth(c.handleUpdateSelected)) // controller_update.go
	mux.HandleFunc("GET /api/cluster/check", c.auth(c.handleGetClusterCheck))
	mux.HandleFunc("POST /api/cluster/check", c.auth(c.handleStartClusterCheck))
	mux.HandleFunc("POST /api/tokens", c.auth(c.handleNewToken))
	mux.HandleFunc("GET /api/tokens/{id}", c.auth(c.handleTokenStatus))
	mux.HandleFunc("POST /api/nodes/{id}/settings", c.auth(c.handleNodeSettings))
	mux.HandleFunc("POST /api/nodes/{id}/wake", c.auth(c.handleWakeNode))
	mux.HandleFunc("POST /api/nodes/{id}/package-store/clear", c.auth(c.handleClearPackageStore))
	mux.HandleFunc("DELETE /api/nodes/{id}", c.auth(c.handleNodeDelete))
	mux.HandleFunc("POST /api/nodes/{id}/jobs", c.auth(c.handleNewJob))
	mux.HandleFunc("GET /api/jobs/{id}", c.auth(c.handleGetJob))
	mux.HandleFunc("GET /api/jobs/{id}/file", c.auth(c.handleJobFile))
	mux.HandleFunc("POST /api/jobs/{id}/cancel", c.auth(c.handleCancelJob))
	mux.HandleFunc("POST /api/releases", c.auth(c.counting(&c.relUploads, c.handleUploadRelease)))
	mux.HandleFunc("DELETE /api/releases/{platform}", c.auth(c.handleDeleteRelease))
	mux.HandleFunc("POST /api/nodes/{id}/update", c.auth(c.handleUpdateNode))
	mux.HandleFunc("POST /api/update-everything", c.auth(c.handleUpdateEverything))
	mux.HandleFunc("POST /api/controller/update", c.auth(c.handleUpdateController))
	mux.HandleFunc("POST /api/controller/restart-hold", c.auth(c.handleRestartHold))
	mux.HandleFunc("POST /api/github-updates/check", c.auth(c.handleCheckGitHub))
	mux.HandleFunc("POST /api/github-updates/test", c.auth(c.handleTestGitHub))
	mux.HandleFunc("GET /api/github-updates/branches", c.auth(c.handleGitHubBranches))
	mux.HandleFunc("POST /api/github-updates/channel", c.auth(c.handleGitHubChannel))
	mux.HandleFunc("POST /api/github-updates/hold", c.auth(c.handleGitHubHold))
	mux.HandleFunc("POST /api/controller/rollback", c.auth(c.handleRollbackController))
	mux.HandleFunc("POST /api/nodes/{id}/rollback", c.auth(c.handleRollbackNode))
	mux.HandleFunc("POST /api/nodes/{id}/restart", c.auth(c.handleRestartNode))
	mux.HandleFunc("POST /api/nodes/{id}/pause", c.auth(c.handlePauseNode))
	mux.HandleFunc("GET /v1/releases/{platform}", c.counting(&c.serving, c.handleServeRelease))
	mux.HandleFunc("GET /v1/runtime/{variant}", c.counting(&c.serving, c.handleServeRuntime))
	c.installRoutes(mux)
	c.toolchainRoutes(mux)
	mux.HandleFunc("GET /v1/models/{name}/files/{index}", c.counting(&c.serving, c.handleServeModelFile))
	mux.HandleFunc("GET /v1/jobs/{id}/inputs", c.counting(&c.serving, c.handleServeJobInput))
	mux.HandleFunc("GET /api/settings", c.auth(c.handleGetSettings))
	mux.HandleFunc("POST /api/settings", c.auth(c.handleSaveSettings))
	c.messagingRoutes(mux)
	c.sealedRoutes(mux)
	mux.HandleFunc("GET /api/notifications", c.auth(c.handleNotifications))
	mux.HandleFunc("POST /api/notifications/test", c.auth(c.handleNotifyTest))
	mux.HandleFunc("POST /api/claude/test", c.auth(c.handleTestClaude))
	mux.HandleFunc("GET /api/openrouter/models", c.auth(c.handleOpenRouterModels))
	mux.HandleFunc("POST /api/password", c.auth(c.handleChangePassword))
	mux.HandleFunc("GET /api/me", c.auth(c.handleMe))
	mux.HandleFunc("POST /api/me/prefs", c.auth(c.handlePrefs))
	mux.HandleFunc("GET /api/users", c.authAdmin(c.handleListUsers))
	mux.HandleFunc("POST /api/users", c.authAdmin(c.handleCreateUser))
	mux.HandleFunc("POST /api/users/{id}", c.authAdmin(c.handleUpdateUser))
	mux.HandleFunc("POST /api/users/{id}/invite", c.authAdmin(c.handleUserInvite))
	mux.HandleFunc("GET /api/users/{id}/data", c.authAdmin(c.handleUserData))
	mux.HandleFunc("DELETE /api/users/{id}", c.authAdmin(c.handleDeleteUser))
	mux.HandleFunc("GET /api/audit", c.authAdmin(c.handleAudit))
	mux.HandleFunc("GET /api/invite/{token}", c.handleInviteInfo)
	mux.HandleFunc("POST /api/invite/{token}", c.handleInviteAccept)
	mux.HandleFunc("GET /api/openapi.json", c.auth(c.handleOpenAPI))
	mux.HandleFunc("GET /api/models", c.auth(c.handleListModels))
	mux.HandleFunc("POST /api/models", c.auth(c.handleAddModel))
	mux.HandleFunc("POST /api/models/url-check", c.auth(c.handleURLCheck))
	mux.HandleFunc("POST /api/models/adopt", c.auth(c.handleAdoptModel))
	mux.HandleFunc("GET /api/model-shares", c.auth(c.handleShares))
	mux.HandleFunc("POST /api/model-shares", c.auth(c.handleShares))
	mux.HandleFunc("DELETE /api/model-shares", c.auth(c.handleShares))
	mux.HandleFunc("POST /api/model-shares/rescan", c.auth(c.handleSharesRescan))
	mux.HandleFunc("POST /api/model-shares/{id}", c.auth(c.handleShareUpdate))
	mux.HandleFunc("POST /api/model-shares/{id}/test", c.auth(c.handleShareTest))
	mux.HandleFunc("POST /api/models/{name}/pin", c.auth(c.handlePinModel))
	mux.HandleFunc("POST /api/models/upload", c.auth(c.handleUploadStart))
	mux.HandleFunc("PUT /api/models/{name}/upload/{index}", c.auth(c.handleUploadChunk))
	mux.HandleFunc("DELETE /api/models/{name}", c.auth(c.handleDeleteModel))
	mux.HandleFunc("POST /api/models/{name}/retry", c.auth(c.handleRetryModel))
	mux.HandleFunc("POST /api/models/{name}/pause", c.auth(c.handlePauseModel))
	mux.HandleFunc("POST /api/models/{name}/resume", c.auth(c.handleResumeModel))
	mux.HandleFunc("POST /api/models/{name}/store", c.auth(c.handleStoreModel))
	mux.HandleFunc("POST /api/models/{name}/tier", c.auth(c.handleSetModelTier))
	mux.HandleFunc("POST /api/models/{name}/try", c.auth(c.handleTryModel))
	mux.HandleFunc("POST /api/models/{name}/kind", c.auth(c.handleSetModelKind))
	mux.HandleFunc("POST /api/models/{name}/sampling", c.auth(c.handleSetModelSampling))
	mux.HandleFunc("POST /api/models/{name}/unstore", c.auth(c.handleUnstoreModel))
	mux.HandleFunc("GET /api/model-cleanup", c.auth(c.handleModelCleanupPreview))
	mux.HandleFunc("POST /api/model-cleanup", c.auth(c.handleModelCleanupRun))
	mux.HandleFunc("POST /api/models/{name}/release", c.auth(c.handleReleaseModel))
	mux.HandleFunc("GET /api/hf/files", c.auth(c.handleHFFiles))
	mux.HandleFunc("POST /api/runtime/check", c.auth(c.handleCheckRuntime))
	mux.HandleFunc("GET /api/nodes/{id}/load-options", c.auth(c.handleLoadOptions))
	mux.HandleFunc("POST /api/nodes/{id}/load", c.auth(c.handleLoadModel))
	mux.HandleFunc("POST /api/nodes/{id}/benchmark", c.auth(c.handleBenchmarkNode))
	mux.HandleFunc("POST /api/nodes/{id}/gpu-recheck", c.auth(c.handleGPURecheck))
	mux.HandleFunc("POST /api/links/test", c.auth(c.handleLinkTest))
	mux.HandleFunc("GET /api/links", c.auth(c.handleGetLinks))
	mux.HandleFunc("POST /api/nodes/{id}/tune", c.auth(c.handleStartTune))
	mux.HandleFunc("GET /api/nodes/{id}/tune", c.auth(c.handleGetTune))
	mux.HandleFunc("POST /api/nodes/{id}/tune/cancel", c.auth(c.handleCancelTune))
	mux.HandleFunc("POST /api/nodes/{id}/health/reset", c.auth(c.handleResetHealth))
	mux.HandleFunc("POST /api/nodes/{id}/profiles", c.auth(c.handleSaveLoadProfile))
	mux.HandleFunc("DELETE /api/nodes/{id}/profiles/{name}", c.auth(c.handleDeleteLoadProfile))
	mux.HandleFunc("POST /api/nodes/{id}/unload", c.auth(c.handleUnloadModel))
	mux.HandleFunc("POST /api/nodes/{id}/pause-download", c.auth(c.handlePauseNodeDownload))
	mux.HandleFunc("DELETE /api/nodes/{id}/models/{name}", c.auth(c.handleRemoveNodeModel))
	mux.HandleFunc("POST /api/nodes/{id}/models/cleanup", c.auth(c.handleCleanupNodeModels))
	c.projectRoutes(mux)
	c.shareRoutes(mux)
	c.projectArtifactRoutes(mux, c.auth) // project_artifacts.go: uploads, viewing and deleting artifacts
	c.projectChatRoutes(mux)
	c.chatRoutes(mux)
	c.placementRoutes(mux)
	c.stashRoutes(mux)
	c.compareRoutes(mux)
	c.tryoutRoutes(mux)
	c.groupRoutes(mux)
	c.templateRoutes(mux)
	c.openAIRoutes(mux)
	c.mcpRoutes(mux)
	c.memoryRoutes(mux) // memory.go
	c.skillRoutes(mux)  // skills_http.go
	c.bgRoutes(mux)     // skills_background.go
	c.imageRoutes(mux)
	c.cadRoutes(mux)
	mux.HandleFunc("GET /api/tasks", c.auth(c.handleListTasks))
	mux.HandleFunc("GET /api/search", c.auth(c.handleSearch))
	mux.HandleFunc("POST /api/tasks", c.auth(c.once(c.handleCreateTask)))
	mux.HandleFunc("GET /api/tasks/{id}", c.auth(c.handleGetTask))
	mux.HandleFunc("DELETE /api/tasks/{id}", c.auth(c.handleDeleteTask))
	mux.HandleFunc("GET /api/spending", c.auth(c.handleSpending))
	mux.HandleFunc("POST /api/spending/cap", c.authSession(c.handleSpendingCap))
	mux.HandleFunc("POST /api/spending/power-price", c.authSession(c.handlePowerPrice))
	mux.HandleFunc("POST /api/tasks/{id}/meta", c.auth(c.handleTaskMeta))
	mux.HandleFunc("POST /api/tasks/{id}/approve", c.auth(c.taskAct(c.handleApproveTask)))
	mux.HandleFunc("GET /api/tasks/{id}/model-plan", c.auth(c.handleTaskModelPlan))
	mux.HandleFunc("POST /api/tasks/{id}/difficulty", c.auth(c.taskAct(c.handleSetDifficulty)))
	mux.HandleFunc("POST /api/tasks/{id}/replan", c.auth(c.taskAct(c.handleReplanTask)))
	mux.HandleFunc("POST /api/tasks/{id}/messages", c.auth(c.once(c.taskAct(c.handleTaskMessage))))
	mux.HandleFunc("POST /api/tasks/{id}/messages/{msg}/edit", c.auth(c.taskAct(c.handleEditMessage)))
	mux.HandleFunc("POST /api/tasks/{id}/send-now", c.auth(c.taskAct(c.handleSendNow)))
	mux.HandleFunc("DELETE /api/tasks/{id}/queued/{note}", c.auth(c.handleRemoveQueued))
	mux.HandleFunc("POST /api/tasks/{id}/answers", c.auth(c.taskAct(c.handleTaskAnswers)))
	mux.HandleFunc("POST /api/tasks/{id}/agent-answer", c.auth(c.handleAgentAnswer))
	mux.HandleFunc("POST /api/tasks/{id}/finish", c.auth(c.taskAct(c.handleTaskFinish)))
	mux.HandleFunc("POST /api/tasks/{id}/push", c.auth(c.taskAct(c.handleTaskPush)))
	mux.HandleFunc("POST /api/tasks/{id}/ci-more", c.auth(c.taskAct(c.handleCIMore)))
	mux.HandleFunc("POST /api/tasks/{id}/cancel", c.auth(c.taskAct(c.handleCancelTask)))
	mux.HandleFunc("POST /api/tasks/{id}/start-now", c.auth(c.taskAct(c.handleStartNow)))
	mux.HandleFunc("POST /api/tasks/{id}/resume", c.auth(c.taskAct(c.handleResumeTask)))
	mux.HandleFunc("POST /api/tasks/{id}/cap", c.auth(c.taskAct(c.handleTaskCap)))
	mux.HandleFunc("POST /api/tasks/{id}/rerun", c.auth(c.taskAct(c.handleRerunPlan)))
	mux.HandleFunc("POST /api/tasks/{id}/subtasks/{sid}/redo", c.auth(c.taskAct(c.handleRedoSubtask)))
	mux.HandleFunc("GET /api/tasks/{id}/subtasks/{sid}/bestof", c.auth(c.withTree(c.handleBestOfView)))
	mux.HandleFunc("POST /api/tasks/{id}/subtasks/{sid}/bestof", c.auth(c.taskAct(c.handleBestOfPick)))
	mux.HandleFunc("POST /api/tasks/{id}/plan/edit", c.auth(c.taskAct(c.handleEditPlan)))
	mux.HandleFunc("GET /api/tasks/{id}/events", c.auth(c.handleTaskEvents))
	mux.HandleFunc("GET /api/tasks/{id}/file", c.auth(c.withTree(c.handleTaskFile)))
	mux.HandleFunc("POST /api/tasks/{id}/file", c.authSession(c.taskAct(c.handleSaveTaskFile)))
	mux.HandleFunc("GET /api/tasks/{id}/patch", c.auth(c.withTree(c.handleTaskPatch)))
	mux.HandleFunc("GET /api/tasks/{id}/handoff", c.auth(c.withTree(c.handleTaskHandoff)))
	mux.HandleFunc("GET /api/tasks/{id}/artifact", c.auth(c.handleTaskArtifact))
	mux.HandleFunc("GET /api/tasks/{id}/artifacts.zip", c.auth(c.handleTaskArtifactsZip))
	mux.HandleFunc("POST /api/tasks/{id}/publish", c.auth(c.handlePublishArtifacts))
	mux.HandleFunc("POST /api/tasks/{id}/zip", c.auth(c.withTree(c.handleTaskZip)))
	mux.HandleFunc("GET /api/tasks/{id}/rounds", c.auth(c.withTree(c.handleTaskRounds)))
	mux.HandleFunc("GET /api/tasks/{id}/changes", c.auth(c.withTree(c.handleTaskChanges)))
	mux.HandleFunc("POST /api/tasks/{id}/commit", c.auth(c.taskAct(c.handleCommitHeld)))
	mux.HandleFunc("POST /api/tasks/{id}/undo", c.auth(c.taskAct(c.handleUndoRound)))
	mux.HandleFunc("POST /api/tasks/{id}/rewind", c.auth(c.taskAct(c.handleRewind)))
	mux.HandleFunc("GET /api/tasks/{id}/image", c.auth(c.handleTaskImage))
	mux.HandleFunc("GET /api/tasks/{id}/comments", c.auth(c.handleTaskComments))
	mux.HandleFunc("POST /api/tasks/{id}/comments/fix", c.authSession(c.taskAct(c.handleFixComments)))
	mux.HandleFunc("GET /api/tasks/{id}/shot", c.auth(c.handleTaskShot))
	mux.HandleFunc("POST /api/tasks/{id}/pick", c.auth(c.taskAct(c.handlePickVariant)))
	mux.HandleFunc("GET /api/tasks/{id}/download", c.auth(c.withTree(c.handleDownloadTask)))
	c.taskShareRoutes(mux) // taskshare.go: manage links (owner) and the public read-only pages
	mux.HandleFunc("POST /v1/node/join", c.handleJoin)
	mux.HandleFunc("GET /v1/node/ws", c.handleNodeWS)

	return mux
}
