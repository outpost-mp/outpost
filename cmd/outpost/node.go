package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"outpost/internal/netguard"
	"outpost/internal/sandbox"

	"github.com/coder/websocket"
)

const (
	inlineMax       = 1 << 20                // files above this move as blobs (see node_artifacts.go)
	maxNodeMessage  = 32 << 20               // the controller closes the connection on a larger message (its SetReadLimit)
	collectCap      = 22 << 20               // inline-collected bytes per job: as base64 they must fit maxNodeMessage
	collectInline   = collectEntries - 3<<19 // small files are sent along up to here; the names of more than 5000 that are fetched fit after them
	collectEntries  = 31 << 20               // the whole list of collected files as it is sent; the rest of maxNodeMessage is for the command's output
	tailMax         = 64 << 10
	workspaceTTL    = 30 * time.Minute
	disconnectGrace = 60 * time.Second
	fastReconnect   = 60 * time.Second // retry every second for this long after losing the controller
	stopGrace       = 3 * time.Second  // how long what a stopped command started may take to end by itself (as watchGrace in the sandbox)
)

type NodeConfig struct {
	Controller  string `json:"controller"`
	Fingerprint string `json:"fingerprint"`
	NodeID      string `json:"node_id"`
	NodeKey     string `json:"node_key"`
	JoinCode    string `json:"join_code,omitempty"` // a hash of the join code this config came from (joinedWith)
}

type Node struct {
	toolUse       sync.RWMutex               // held (read) by each command that runs: a tool is replaced only when none does
	toolMu        sync.Mutex                 // one toolchain or tool install at a time: they share folders and temporary names
	tune          tuneState                  // a running "Tune this model" (node_tune.go)
	specMu        sync.Mutex                 // guards speccheck.json and specHelp (node_speccheck.go)
	specHelp      map[string]map[string]bool // llama-server path -> speculative types its --help lists
	moeMu         sync.Mutex                 // guards moecheck.json and moeHelp (node_moecheck.go)
	moeHelp       map[string]bool            // llama-server path + flag -> its --help lists the flag
	trialNote     string                     // why a fresh update was rolled back, for the next Hello (update_trial.go)
	trialNoteRead bool
	local         bool // built-in node run by the controller (controller_localnode.go)
	dataDir       string
	workRoot      string
	cfg           NodeConfig
	fpMu          sync.RWMutex // guards cfg.Fingerprint (changes on a certificate swap)

	mu          sync.Mutex
	execEnabled bool
	sandbox     string // mode from the controller: off | basic | strict
	hbSeconds   int
	jobs        map[string]context.CancelFunc
	wsLastUsed  map[string]time.Time
	wsInUse     map[string]int           // workspaces a running command is in: the janitor leaves these alone
	wsClosing   map[string]chan struct{} // workspaces the janitor is deleting; closed when it is done (holdWorkspace waits)
	wsMeasured  func(id string)          // tests only: called once the janitor has measured a workspace, before it claims it
	conn        *websocket.Conn
	connMu      sync.Mutex
	helloMu     sync.Mutex     // held while a hello is built and sent: one that was begun earlier must not arrive last
	beatNo      atomic.Int64   // counts the heartbeats begun
	beatMu      sync.Mutex     // held while one is sent
	beatSent    int64          // the number of the newest one sent (beatMu)
	link        *movingConn    // the network connection below conn (connMu)
	mail        nodeMail       // reports the controller has not confirmed (link.go)
	opsNow      map[string]int // operations under way (mu; opBegin)
	copies      copyTurns      // what is being copied to this node (oneCopy)
	stats       *statSampler
	updating    bool
	restarting  bool        // updating was set for a plain restart, not an update (only changes what jobs are told)
	leaving     atomic.Bool // this process is about to be replaced or to end: no server program is started any more (stopServers)
	endMu       sync.Mutex  // held for good by whoever ends this process, and while it is replaced by another program (node_end.go)
	sigs        stopSignals // the watch for signals that ask the node to stop (node_end.go)
	kids        childSet    // the server programs that run (node_end.go)
	args        []string
	llama       *llamaMgr
	bench       gpuBench   // the program that times the graphics card (node_gpucheck.go)
	sd          *sdMgr     // stable-diffusion.cpp server for image generation (node_sd.go)
	embed       *embedMgr  // embedding server, on demand (node_embed.go)
	speech      *embedMgr  // speech-to-text server, on demand (node_speech.go)
	ext         *extEngine // a model server the machine's owner attached (node_engine.go); nil in bare test nodes
	vllm        *vllmMgr   // optional vLLM engine (node_vllm.go)
	rerank      *embedMgr  // reranking server, on demand (node_rerank.go)
	decide      *embedMgr  // decision server, on demand (node_decide.go)
	rpc         *rpcMgr
	pickPort    func() (int, error) // nil outside tests, which hand out a port that is taken (newPort)
	sleep       nodeSleep           // sleep when idle (node_sleep.go); its own lock
	pause       pauseState          // no new work (node_control.go)
	pauseMu     sync.Mutex          // held while the pause changes, here and in <data>/paused; taken before mu
	rest        restState           // a laptop on battery or very hot takes no new work (node_rest.go); its own lock
	games       gameWatch           // the game that runs here (node_games.go); its own lock
	online      bool                // connected and welcomed by the controller
	tools       toolCache
	mcp         nodeMCP     // MCP servers that run as a program (node_mcp.go); its own lock
	pyLibs      pyLibsState // the Excel and Word packages for Run code (node_pylibs.go)
	peer        peerState
	artifacts   map[string]string              // "<job>/<path>" -> file on disk, served to the controller
	disk        nodeDisk                       // what Outpost's folders take, and the storage limit (node_storage.go)
	down        linkDown                       // why there is no connection to the controller, or was none (node_uptime.go)
	busyModels  map[string]int                 // models being written right now; cleanup skips them
	fetchMu     sync.Mutex                     // guards fetchStops
	fetchStops  map[string]map[*fetchStop]bool // model downloads asked for, by model name, so Pause can stop them
	verifyMu    sync.Mutex                     // serialises model re-checks (node_verify.go)
	otherCfg    *NodeConfig                    // the other copy of node.json when the two are not the same (otherNodeConfig); under fpMu
	scopes      map[string]*cacheScope         // task build caches in use (node_pkgcache.go)
	kvMu        sync.Mutex                     // one chat cache file operation at a time (node_kvcache.go)
	kvOnce      sync.Once
	kvDropMu    sync.Mutex      // guards kvGone and kvGoneAll
	kvGone      map[string]bool // chat caches the controller dropped
	kvGoneAll   time.Time       // when it last dropped every one
	storeMu     sync.Mutex      // guards the package store
	storeBytes  int64
	crashes     int           // model servers that died on their own (node_uptime.go)
	lastCrash   string        // the last of them
	storageKick chan struct{} // asks storageLoop to measure again
	metalFailed string        // the Metal build kept failing to start on this Mac (until restart)
	keepVRAM    atomic.Int64  // GPU memory the owner keeps free for other programs, bytes (keepfree.go)
	keepRAM     atomic.Int64  // RAM likewise
	netLock     atomic.Bool   // model programs start behind the network lock (node_quiet.go)
	relocking   atomic.Bool   // a relockLoaded is waiting for a quiet moment
	roomMu      sync.Mutex    // one room check (and its cleanup) at a time (reserveRoom)

	gpus    gpuMemory                 // the graphics cards it had last, and the look for them while there are none (node_gpulook.go)
	gpuStop atomic.Pointer[time.Time] // when a model server last ended (node_freevram.go)
}

func (n *Node) agentDir() string { return filepath.Join(n.dataDir, "agent") }

func writeNodeConfig(path string, cfg NodeConfig) error {
	_ = os.Remove(path + ".removed") // joined again
	b, _ := json.MarshalIndent(cfg, "", "  ")
	return writeFileAtomicTwice(path, b, 0o600)
}

// readNodeConfig reads node.json, or its second copy when it is damaged or missing.
func readNodeConfig(path string) (cfg NodeConfig, usedBak bool, err error) {
	usedBak, err = readWithBackup(path, func(b []byte) error { return parseNodeConfig(b, &cfg) })
	return cfg, usedBak, err
}

func parseNodeConfig(b []byte, cfg *NodeConfig) error {
	*cfg = NodeConfig{}
	if err := json.Unmarshal(b, cfg); err != nil {
		return err
	}
	if cfg.Controller == "" || cfg.NodeID == "" || cfg.NodeKey == "" {
		return errors.New("the controller's address, the node's id or its key is missing")
	}
	return nil
}

// otherNodeConfig returns the second copy when it reads well and one value in it is not that of cfg. Both copies are written
// with the same contents, so one of them was damaged in a way that still reads well (one letter of the key, say), and
// only the controller can tell which. A copy that differs in more is of an earlier join, and not to be tried. Nor is one with
// another fingerprint: older versions kept the previous config as .bak, and after a certificate was replaced that is
// the pin of a certificate that must not be trusted any more.
func otherNodeConfig(path string, cfg NodeConfig) *NodeConfig {
	b, err := os.ReadFile(path + ".bak")
	var o NodeConfig
	if err != nil || parseNodeConfig(b, &o) != nil || o.Fingerprint != cfg.Fingerprint {
		return nil
	}
	differs := 0
	for _, same := range []bool{o.Controller == cfg.Controller, o.NodeID == cfg.NodeID, o.NodeKey == cfg.NodeKey} {
		if !same {
			differs++
		}
	}
	if differs != 1 {
		return nil
	}
	return &o
}

// config is who this node is and which controller it belongs to. It can change between two tries to connect (tryOtherConfig).
func (n *Node) config() NodeConfig {
	n.fpMu.Lock()
	defer n.fpMu.Unlock()
	return n.cfg
}

// tryOtherConfig switches to the other copy of node.json for the next try, after one that failed.
func (n *Node) tryOtherConfig() {
	n.fpMu.Lock()
	defer n.fpMu.Unlock()
	if n.otherCfg != nil {
		was := n.cfg
		n.cfg, n.otherCfg = *n.otherCfg, &was
	}
}

// settleConfig keeps the copy the controller accepted.
func (n *Node) settleConfig() {
	n.fpMu.Lock()
	defer n.fpMu.Unlock()
	if n.otherCfg == nil {
		return
	}
	n.otherCfg = nil
	log.Printf("the two copies of node.json were not the same, so one was damaged; the one that the controller accepts is kept")
	if err := writeNodeConfig(filepath.Join(n.dataDir, "node.json"), n.cfg); err != nil {
		log.Printf("node.json could not be written: %v", explainErr(err))
	}
}

// removeNodeConfig deletes a removed node's config together with the copy kept beside it
// (writeNodeConfig writes it twice, the second as .bak). Left behind, the next start would take the
// copy for a damaged config and come back with the removed key, or the one of an earlier controller.
func removeNodeConfig(cfgPath string) {
	_ = os.Remove(cfgPath + ".bak") // first, or a power cut in between would bring the node back
	_ = os.Remove(cfgPath + ".prev")
	_ = os.Remove(cfgPath)
}

// markNodeRemoved deletes a removed node's config and leaves a note that it was removed. Without the note a missing
// config can also be a data disk that is not mounted yet, where trying again is right.
func markNodeRemoved(cfgPath string) {
	removeNodeConfig(cfgPath)
	_ = os.WriteFile(cfgPath+".removed", []byte("This node was removed in the controller's web UI.\n"), 0o600)
}

func nodeWasRemoved(cfgPath string) bool {
	_, err := os.Stat(cfgPath + ".removed")
	return err == nil
}

// nodeConfigMissing reports whether there is neither a config nor a kept copy to start from.
func nodeConfigMissing(cfgPath string) bool {
	if _, err := os.Stat(cfgPath); err == nil {
		return false
	}
	_, berr := os.Stat(cfgPath + ".bak")
	return berr != nil
}

// absDataDir makes a data folder given as a relative path absolute. The sandbox builds its folder rules
// from it, and a sandboxed command starts inside its workspace: relative folders would be looked up from
// there, so the real workspace, cache and toolchains would get no rule and every command would fail.
func absDataDir(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

func runNode(args []string) error {
	fsf := flag.NewFlagSet("node", flag.ExitOnError)
	join := fsf.String("join", "", "join token from the controller UI (first run only)")
	data := fsf.String("data", defaultDataDir("node"), "data directory (config, models, work)")
	name := fsf.String("name", "", "display name to register with (default: hostname)")
	local := fsf.Bool("local", false, "built-in node run by the controller (internal)")
	_ = fsf.Parse(args)
	*data = absDataDir(*data)

	n := &Node{dataDir: *data, workRoot: filepath.Join(*data, "work"), hbSeconds: heartbeatSeconds,
		jobs: map[string]context.CancelFunc{}, wsLastUsed: map[string]time.Time{}, stats: newStatSampler(),
		args: stripJoin(os.Args[1:]), local: *local}
	n.mcpTestBuild()
	n.powerTestBuild()
	n.llama = newLlamaMgr(n)
	n.loadNetLockState() // before any model starts
	n.loadKeepFree()     // likewise
	n.sd = newSDMgr(n)
	n.ext = newExtEngine(n)
	n.vllm = newVLLMMgr(n)
	n.embed = newEmbedMgr(n)
	n.speech = newSpeechMgr(n)
	n.rerank = newRerankMgr(n)
	n.decide = newDecideMgr(n)
	n.rpc = newRPCMgr(n)
	for _, d := range []string{*data, n.workRoot, filepath.Join(*data, "models"), n.agentDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	cfgPath := filepath.Join(*data, "node.json")

	if *join != "" && joinedWith(joinedBeforeIn(*data), *join) {
		log.Printf("this node joined with this code before; keeping its config") // a container is started with the same command each time
	} else if *join != "" {
		cfg, err := doJoin(*join, *name, joinedBeforeIn(*data))
		if err != nil {
			if !n.local && nodeWasRemoved(cfgPath) {
				return fmt.Errorf("this node was removed in the controller UI; to use it again, make a new code with Add node in the web UI (%w)", err)
			}
			return err
		}
		if err := writeNodeConfig(cfgPath, cfg); err != nil {
			return err
		}
		log.Printf("joined controller %s as %s; config saved to %s", cfg.Controller, cfg.NodeID, cfgPath)
	}
	if !n.local && !inContainer() { // the built-in node runs the controller's binary and is updated with it; in a container the image decides
		checkTrial(n.agentDir(), n.args)   // roll back if a fresh update keeps crashing (update_trial.go)
		go n.trialWatch()                  // or if it runs but cannot reach the controller
		launchNewest(n.agentDir(), n.args) // switch to an installed update, if newer
	}
	// One node per data folder. During an update or restart the old process
	// may take a moment to exit, so wait for it rather than run alongside it.
	log.SetOutput(io.MultiWriter(log.Writer(), nodeLog)) // keep the log's end for the web UI (node_ask.go)
	unlock, err := acquireNodeLock(*data, 30*time.Second)
	if err != nil {
		return err
	}
	defer unlock()
	if nodeConfigMissing(cfgPath) {
		if !n.local && nodeWasRemoved(cfgPath) { // the machine was restarted since
			log.Printf("this node was removed in the controller UI, so there is nothing to connect to. To use it again, run the command from Add node; to clean up: sudo outpost uninstall node")
			stopForGood()
		}
		return fmt.Errorf("no node config at %s: run once with --join TOKEN (get one from Add node in the web UI)", cfgPath)
	}
	cfg, usedBak, err := readNodeConfig(cfgPath)
	if err != nil {
		return fmt.Errorf("%s is damaged (%v), and so is its second copy or there is none: join this node again with a new code from Add node in the web UI; its models stay", cfgPath, err)
	}
	n.cfg = cfg
	if usedBak {
		log.Printf("%s was damaged or missing; using its second copy (%s.bak)", cfgPath, cfgPath)
	}
	if n.otherCfg = otherNodeConfig(cfgPath, cfg); n.otherCfg == nil {
		_ = writeNodeConfig(cfgPath, cfg) // a config from an older version has no second copy yet, or an outdated one
	}

	n.watchStopSignals() // before anything is started that would have to be stopped
	n.kids.notes = serverNotesDir(*data)
	endLeftServers(n.kids.notes) // the lock is ours: whoever started them is gone
	sweepSDKeys(*data)
	n.leaveOldCluster()
	n.loadPaused()
	n.loadRest()
	n.startControl()
	freed := n.sweepWorkRoot()
	log.Printf("outpost node %s starting; node id %s; work root %s (startup sweep freed %d bytes)", Version, n.config().NodeID, n.workRoot, freed)
	go n.workspaceJanitor()
	go n.sweepCaches()
	go n.storageLoop()
	go n.unsavedLoop() // unsaved.go
	go sweepTemps(*data, "work", "agent", "mcp", "engines")
	go n.pauseTimer()
	n.gpus.start(n)
	go n.autoload()
	go n.verifyModelsBackground()
	go n.llama.idleLoop(context.Background())
	go n.sd.idleLoop(context.Background())
	go n.ext.loop(context.Background())
	go n.vllm.idleLoop(context.Background())
	go n.vllm.clearUnfinished()
	n.rpc.ops.add(n.autostartRPC)
	go n.pruneOldBuildsAtStart()
	go keepAwake()
	if n.local {
		go n.localNodeWatchStdin()
	} else {
		go migratePeerFirewallRule()
	}
	n.startPeerServer()

	backoff := time.Second
	lostSince := time.Now()
	swept := false
	for {
		n.sleepWait() // the machine is suspending or asleep (node_sleep.go): connect again after it wakes
		welcomed, err := n.session()
		if errors.Is(err, errRemoved) {
			log.Printf("this node was removed in the controller UI; wiping work root and config")
			n.cancelAll()
			n.stopServers(true)
			n.waitJobsEnd()
			n.sweepWorkRoot()
			n.wipeCaches()
			markNodeRemoved(cfgPath)
			_ = os.Remove(controlPath(n.dataDir)) // the tray must not look for this process
			if n.local {
				return nil
			}
			stopForGood() // a plain exit would have the service start again every few seconds, with no controller to go to
		}
		if welcomed {
			lostSince, swept, backoff = time.Now(), false, time.Second
			n.clearProblem()
		} else {
			n.noteConnectError(err)
			n.tryOtherConfig()
		}
		n.noteLink(welcomed, err)
		// For the first minute after losing the controller, retry every
		// second: a controller update restarts it in a few seconds, and
		// interrupted tasks resume as soon as this node is back.
		wait := backoff
		fast := time.Since(lostSince) < fastReconnect
		if fast {
			wait = time.Second
		}
		log.Printf("not connected: %v; retrying in %s", explainErr(err), wait)
		time.Sleep(wait)
		if !swept && time.Since(lostSince) > disconnectGrace {
			if n.runningCount() > 0 || n.workspaceCount() > 0 {
				log.Printf("offline for %s; cancelling jobs and closing all workspaces", disconnectGrace)
				n.cancelAll()
				n.waitJobsEnd()
				n.sweepWorkRoot()
			}
			n.dropJobMail("") // the controller has given these jobs up too
			swept = true
		}
		if !fast && backoff < 15*time.Second {
			backoff *= 2
		}
	}
}

func (n *Node) workspaceCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.wsLastUsed)
}

// trialWatch rolls a fresh update back when it runs but cannot complete a
// connection to a controller that is there (update_trial.go). On Windows only
// the child process watches, as in checkTrial.
func (n *Node) trialWatch() {
	if runtime.GOOS == "windows" && os.Getenv("OUTPOST_CHILD") != "1" {
		return
	}
	go trialStayedUp(n.agentDir())
	var since time.Time // start of the current unbroken stretch of "controller answers"
	for {
		time.Sleep(trialConnectCheck)
		if t, ok := readTrial(n.agentDir()); !ok || t.To != Version { // none, or of a version that is not running
			return
		}
		if !n.controllerReachable() {
			since = time.Time{}
			continue
		}
		if since.IsZero() {
			since = time.Now()
		}
		target, ok := trialWatchStep(n.agentDir(), time.Since(since))
		if !ok {
			continue
		}
		n.stopServers(false)
		n.replaceProcess(func() { restartInto(target.path, n.args) })
		log.Printf("update trial: restart into %s did not happen; exiting so the service manager starts the older version", target.version)
		os.Exit(1)
	}
}

// controllerReachable reports whether the controller answers a TLS handshake
// with the pinned certificate. It sends no key and asks for nothing.
func (n *Node) controllerReachable() bool {
	u, err := url.Parse(n.config().Controller)
	if err != nil || u.Host == "" {
		return false
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "443")
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", host, pinnedTLS(n.pin()))
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// trialFailedNote is the "went back to the older version" line, reported to
// the controller in every Hello of this run (the file is read once).
func (n *Node) trialFailedNote() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.trialNoteRead {
		n.trialNoteRead = true
		n.trialNote = takeTrialFailed(n.agentDir())
	}
	return n.trialNote
}

var errRemoved = errors.New("node removed")

// joinPause is the wait after a join that did not reach the controller, longer after each try.
var joinPause = 2 * time.Second

// doJoin joins with a code. was is the config this node has from an earlier join, or nil: at the same controller the
// node then stays the node it was (rejoinProof in controller_move.go).
func doJoin(token, name string, was *NodeConfig) (NodeConfig, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil {
		return NodeConfig{}, fmt.Errorf("the join code is incomplete or damaged (%w): copy the whole code again from Add node in the web UI", err)
	}
	var jt JoinToken
	if err := json.Unmarshal(raw, &jt); err != nil || jt.URL == "" || jt.Fingerprint == "" {
		return NodeConfig{}, errors.New("the join code is incomplete or damaged: copy the whole code again from Add node in the web UI")
	}
	if name == "" {
		name, _ = os.Hostname()
	}
	client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: pinnedTLS(jt.Fingerprint)}}
	jreq := JoinRequest{Secret: jt.Secret, Hostname: name}
	if was != nil {
		jreq.NodeID, jreq.Proof = was.NodeID, rejoinProof(was.NodeKey, jt.Secret, was.NodeID, jt.Fingerprint)
	}
	body, _ := json.Marshal(jreq)
	var resp *http.Response
	cut := false // a try ended after the request went out, so the controller may have used the code already
	for try := 1; ; try++ {
		resp, err = client.Post(strings.TrimRight(jt.URL, "/")+"/v1/node/join", "application/json", bytes.NewReader(body))
		if err == nil || try == 4 || strings.Contains(err.Error(), "fingerprint mismatch") {
			break
		}
		cut = cut || !netguard.NeverSent(err)
		log.Printf("cannot reach the controller at %s, trying again: %v", jt.URL, explainErr(err))
		time.Sleep(time.Duration(try) * joinPause)
	}
	if err != nil {
		return NodeConfig{}, fmt.Errorf("cannot reach the controller at %s: %w", jt.URL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		var e ErrInfo
		_ = json.NewDecoder(resp.Body).Decode(&e)
		if cut {
			return NodeConfig{}, fmt.Errorf("the connection was cut while joining, and the join code may be used up by that: make a new one with Add node in the web UI (%s)", e.Message)
		}
		return NodeConfig{}, fmt.Errorf("join refused (%d): %s", resp.StatusCode, e.Message)
	}
	var jr JoinResponse
	if err := json.NewDecoder(resp.Body).Decode(&jr); err != nil {
		return NodeConfig{}, err
	}
	if jr.Kept {
		// Only the controller this node belongs to can make that proof. Any other that says "you are the node you
		// were" is after the node's key, which the node would bring along.
		if was == nil || jr.NodeID != was.NodeID || !hmac.Equal([]byte(strings.ToLower(jr.Proof)), []byte(keptProof(was.NodeKey, jt.Secret, was.NodeID, jt.Fingerprint))) {
			return NodeConfig{}, errors.New("the controller says this node is already its own but cannot prove it, so nothing was changed. The join code is not from the controller this node belongs to, and whatever answered must not be trusted")
		}
		jr.NodeKey = was.NodeKey
		log.Printf("this node is already known to the controller: it keeps its name, settings and pools")
	}
	return NodeConfig{Controller: jt.URL, Fingerprint: jt.Fingerprint, NodeID: jr.NodeID, NodeKey: jr.NodeKey, JoinCode: joinCodeHash(token)}, nil
}

// pin is the controller certificate fingerprint to trust. It is re-read from
// node.json each time, so `outpost repin` takes effect without a restart.
func (n *Node) pin() string {
	n.fpMu.Lock()
	defer n.fpMu.Unlock()
	if b, err := os.ReadFile(filepath.Join(n.dataDir, "node.json")); err == nil {
		var c NodeConfig
		if json.Unmarshal(b, &c) == nil && c.Fingerprint != "" {
			n.cfg.Fingerprint = c.Fingerprint
		}
	}
	return n.cfg.Fingerprint
}

func (n *Node) setPin(fp string) error {
	n.fpMu.Lock()
	defer n.fpMu.Unlock()
	n.cfg.Fingerprint = fp
	save := n.cfg
	// An address that `outpost repin --controller` wrote a moment ago is not this run's yet: it stays in the file.
	if disk, _, err := readNodeConfig(filepath.Join(n.dataDir, "node.json")); err == nil && disk.NodeID == save.NodeID && disk.NodeKey == save.NodeKey {
		save.Controller = disk.Controller
	}
	return writeNodeConfig(filepath.Join(n.dataDir, "node.json"), save)
}

func (n *Node) send(typ string, body any) error {
	job, mail := isMail(typ, body)
	env, err := makeEnvelope(typ, body)
	if err != nil {
		return err
	}
	n.connMu.Lock()
	defer n.connMu.Unlock()
	if mail = mail && n.mail.keeps(); mail {
		n.mail.seq++
		env.Seq = n.mail.seq
	}
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	if len(b) > maxNodeMessage {
		log.Printf("a %s message of %d bytes is larger than the controller takes; sending it without its content", typ, len(b))
		less, ok := withoutContent(body)
		if !ok {
			return errors.New("the message is larger than the controller takes")
		}
		if env.Body, err = json.Marshal(less); err != nil {
			return err
		}
		if b, err = json.Marshal(env); err != nil {
			return err
		}
	}
	if mail {
		// Kept until the controller confirms it (link.go): when it cannot be sent now, or is lost on
		// the way, it goes out after the next welcome. Until that welcome nothing may overtake what waits.
		n.mail.add(mailItem{seq: env.Seq, typ: typ, job: job, b: b})
		if n.conn != nil && n.mail.open {
			_ = writeMoving(n.conn, n.link, b)
		}
		return nil
	}
	if n.conn == nil {
		return errors.New("not connected")
	}
	return writeMoving(n.conn, n.link, b)
}

// sendHelloFirst writes the hello on a fresh connection and only then lets other senders use it.
// The list of running jobs is taken at the last moment, under the send lock: a job that ends
// from here on sends its result after the hello.
func (n *Node) sendHelloFirst(conn *websocket.Conn, link *movingConn, h Hello) error {
	n.connMu.Lock()
	defer n.connMu.Unlock()
	h.Ops = n.opsUnderWay()
	h.RunningJobs = append(n.runningIDs(), n.mail.finishedJobs()...) // one whose result still waits here is not lost
	b, err := newEnvelope("node.hello", h)
	if err != nil {
		return err
	}
	if err := writeMoving(conn, link, b); err != nil {
		return err
	}
	n.stats.follow(h.gpuDirs)
	n.conn, n.link = conn, link
	n.tools.told(h.Tools)
	return nil
}

func (n *Node) session() (bool, error) {
	welcomed := false
	err := n.sessionInner(&welcomed)
	return welcomed, err
}

// linkSilence is how long the connection to the controller may leave something sent unanswered. Heartbeats go out
// all the time, so a controller that vanished without a word (power cut, cable, a firewall that forgot the
// connection) is noticed after this long; Linux would keep trying for about 15 minutes, with the node offline. The
// controller drops a node that is silent for 30 seconds, so a connection this old is of no use to it either.
const linkSilence = 45 * time.Second

func linkTransport(pin string) *http.Transport {
	d := &net.Dialer{Timeout: 10 * time.Second, Control: setLinkTimeout}
	return &http.Transport{TLSClientConfig: pinnedTLS(pin), DialContext: d.DialContext}
}

func (n *Node) sessionInner(welcomed *bool) error {
	n.followAddress() // node_move.go
	wsURL := strings.Replace(strings.TrimRight(n.config().Controller, "/"), "https://", "wss://", 1) + "/v1/node/ws"
	var link *movingConn
	tr := linkTransport(n.pin())
	dial := tr.DialContext
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		link = newMovingConn(c)
		return link, nil
	}
	hc := &http.Client{Transport: tr}
	dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Second)
	conn, resp, err := websocket.Dial(dctx, wsURL, &websocket.DialOptions{
		HTTPClient: hc,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + n.config().NodeKey}},
	})
	dcancel()
	if err != nil {
		if resp != nil && resp.StatusCode == 401 {
			return fmt.Errorf("the controller does not accept this node's key (%w): it was probably removed in the web UI, so join it again with a new code from Add node", err)
		}
		return err
	}
	conn.SetReadLimit(256 << 20)
	defer func() {
		n.connMu.Lock()
		n.conn, n.link, n.mail.open = nil, nil, false
		n.connMu.Unlock()
		conn.CloseNow()
	}()

	// The hello must be the first message on a new connection: the controller closes one that
	// starts with anything else. Jobs outlive a lost connection and keep sending (output, results,
	// heartbeats), and the hello takes a while to build, so it is built before anything else can
	// see the connection and written under the send lock, which is released with the connection
	// in place.
	n.helloMu.Lock() // what changes while it is built is told right after it (resendHello), not to no connection
	first := n.hello()
	if err = n.sendHelloFirst(conn, link, first); err == nil {
		n.gpus.sent(first)
	}
	n.helloMu.Unlock()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	noWelcome := time.AfterFunc(time.Minute, func() { conn.CloseNow() }) // the link died right after the hello
	_, msg, err := conn.Read(ctx)
	noWelcome.Stop()
	if err != nil {
		return err
	}
	var env Envelope
	var wel Welcome
	if json.Unmarshal(msg, &env) == nil && env.Type == "node.remove" {
		return errRemoved // removed in the web UI just as this connection was made: the same as the message later on
	}
	if json.Unmarshal(msg, &env) != nil || env.Type != "node.welcome" || json.Unmarshal(env.Body, &wel) != nil {
		return errors.New("the controller's first answer was not the expected one: update the controller and this node to the same version")
	}
	if !wel.Accepted {
		return fmt.Errorf("the controller refused this node: %v", wel.Error)
	}
	*welcomed = true
	n.settleConfig()
	n.keepLine(wel.Line) // node_move.go
	if !n.local {
		trialConnected(n.agentDir()) // a fresh update has proved it can reach the controller
		go refreshLauncher(n.dataDir)
	}
	n.setOnline(true)
	defer n.setOnline(false)
	defer n.mcpStopAll("the connection to the controller was lost")
	n.applySettings(wel.Settings)
	if wel.Mail {
		go watchLink(ctx, link, &n.connMu, linkDead, func() {
			log.Printf("nothing arrived from the controller for %s; connecting again", linkDead)
			conn.CloseNow()
		})
	}
	n.mail.welcomed(wel.Mail) // here, not in openMail: a job dispatched right after the welcome may end before that runs
	go n.openMail(conn, wel.Mail, wel.Got)
	log.Printf("connected to %s (exec %s)", n.config().Controller, onOff(wel.Settings.ExecEnabled))

	go n.heartbeatLoop(ctx)
	go n.toolsLoop(ctx)
	go n.watchAddress(ctx.Done(), func() { conn.CloseNow() }) // node_move.go

	for {
		link.reading()
		_, msg, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		// Until the next Read nothing is seen to arrive, however long a message takes here (a lock that is held, a
		// slow disk): watchLink must not take that for a silent link (link.go).
		link.handling()
		var env Envelope // a fresh one each time: a message without a body must not inherit the last one's
		if json.Unmarshal(msg, &env) != nil {
			continue
		}
		if env.Type == "node.alive" { // not a use of this node
			var a NodeAlive
			if json.Unmarshal(env.Body, &a) == nil {
				n.mailConfirmed(a.Got)
			}
			continue
		}
		n.sleepTouch(env.Type) // anything the controller asks for counts as use (node_sleep.go)
		switch env.Type {
		case "node.sleep_ok":
			go n.goToSleep()
		case "node.sleep_no":
			var a SleepAnswer
			if json.Unmarshal(env.Body, &a) == nil {
				n.sleepRefused(a.Reason)
			}
		case "job.dispatch":
			var jd JobDispatch
			if err := json.Unmarshal(env.Body, &jd); err != nil {
				continue
			}
			// Made known here, in the order the messages arrive, and only run beside the reader: a cancel that comes
			// right behind the job must find it (acceptJob).
			go n.acceptJob(jd)()
		case "job.cancel":
			var jc JobCancel
			if json.Unmarshal(env.Body, &jc) == nil {
				n.cancelJob(jc.JobID)
			}
		case "node.settings":
			var s NodeSettings
			if json.Unmarshal(env.Body, &s) == nil {
				n.applySettings(s)
				log.Printf("settings updated: exec %s", onOff(s.ExecEnabled))
			}
		case "cache.close":
			var cc CacheClose
			if json.Unmarshal(env.Body, &cc) == nil {
				n.closeCacheScope(cc.Scope)
			}
		case "kv.drop":
			var d KVDrop
			if json.Unmarshal(env.Body, &d) == nil {
				n.kvDrop(d)
			}
		case "cache.clear":
			go n.clearPackageStore()
		case "tune.cancel":
			n.cancelTune()
		case "gpu.recheck":
			n.clearGPUCheck()
		case "ws.close":
			var wc WSClose
			if json.Unmarshal(env.Body, &wc) == nil {
				// Beside the reader: counting and deleting a big folder on a slow disk takes longer than the link may be
				// silent. Nothing that follows waits for it: the controller closes a job's own workspace after the
				// job's result, and no later message names that workspace.
				go n.closeWorkspace(wc.WorkspaceID, "closed")
			}
		case "runtime.install":
			var ri RuntimeInstall
			if json.Unmarshal(env.Body, &ri) == nil {
				op, install := "runtime", n.installRuntime
				if ri.Runtime == "sd" {
					op, install = "runtime.sd", n.installSDRuntime
				}
				end := n.opBegin(op, ri.Variant)
				go func() { defer end(); defer n.oneCopy(op)(); install(ri) }()
			}
		case "toolchain.install":
			var ti ToolInstall
			if json.Unmarshal(env.Body, &ti) == nil {
				go n.installToolchain(ti)
			}
		case "engine.attach":
			var ea EngineAttach
			if json.Unmarshal(env.Body, &ea) == nil {
				go n.attachFromController(ea)
			}
		case "engine.detach":
			go n.attachFromController(EngineAttach{})
		case "engine.install":
			var ei EngineInstall
			if json.Unmarshal(env.Body, &ei) == nil {
				go n.vllm.install(ei)
			}
		case "engine.remove":
			var er EngineRemove
			if json.Unmarshal(env.Body, &er) == nil && er.Engine == engineVLLM {
				go n.vllm.remove()
			}
		case "toolchain.remove":
			var ti ToolInstall
			if json.Unmarshal(env.Body, &ti) == nil {
				go n.removeTool(ti.Tool)
			}
		case "model.push":
			var mp ModelPush
			if json.Unmarshal(env.Body, &mp) == nil {
				end := n.opBegin("model.push", mp.Name)
				go func() { defer end(); defer n.oneCopy("model " + mp.Name)(); n.pushModel(mp) }()
			}
		case "peer.grant":
			var pg PeerGrant
			if json.Unmarshal(env.Body, &pg) == nil {
				n.peerGrant(pg)
			}
		case "model.adopt":
			var ma ModelAdopt
			if json.Unmarshal(env.Body, &ma) == nil {
				end := n.opBegin("model.adopt", ma.Name) // it reads the whole file, which can outlast the connection
				go func() { defer end(); n.adoptModel(ma.Name) }()
			}
		case "model.fetch.stop":
			var fs ModelFetchStop
			if json.Unmarshal(env.Body, &fs) == nil {
				n.stopFetch(fs.Name)
			}
		case "model.fetch":
			var mf ModelFetch
			if json.Unmarshal(env.Body, &mf) == nil {
				n.fetchAsked(mf)
			}
		case "model.load":
			var ml ModelLoad
			if json.Unmarshal(env.Body, &ml) == nil {
				if n.ext.attached() { // the owner's server holds the GPU (node_engine.go)
					n.opStatus("model.load", ml.Name, "failed", 0, 0, engineAttachedMsg)
					break
				}
				n.vllm.forget() // an explicit load replaces an idle-unloaded vLLM model at once, before any wake
				if ml.Engine == engineVLLM {
					ticket := n.beginBoth() // in arrival order, here
					end := n.opBegin("model.load", ml.Name)
					go func() { defer end(); n.vllm.load(ml, ticket) }()
					break
				}
				if ml.Engine != "" {
					n.opStatus("model.load", ml.Name, "failed", 0, 0, "this node does not know the engine "+ml.Engine)
					break
				}
				want := n.llama.beginLoad(ml.Name) // the ticket is taken in arrival order, here, not in the goroutine
				end := n.opBegin("model.load", ml.Name)
				go func() { defer end(); n.loadAsked(ml, want) }()
			}
		case "rpc.start":
			var rs RPCStart
			if json.Unmarshal(env.Body, &rs) != nil {
				break
			}
			if n.ext.attached() || n.vllm.active() { // an attached server's memory is not Outpost's to lend; vLLM has taken the whole card
				n.opStatus("rpc", "serve", "failed", 0, 0, "another model server uses this node's memory, so it cannot lend it: pick another helper, or stop that server first")
			} else {
				end := n.opBegin("rpc", "serve")
				n.rpc.ops.add(func() { defer end(); n.rpc.start(rs) }) // in arrival order: a stop sent before a start must not run after it
			}
		case "rpc.stop":
			n.rpc.ops.add(func() {
				n.rpc.stop(true)
				n.pushHeartbeat()
				n.opStatus("rpc", "serve", "done", 0, 0, "")
			})
		case "model.wake":
			go func() { // the controller saw the user start typing: load an idle-unloaded model back now
				n.llama.wake("")
				n.vllm.wake("")
				n.pushHeartbeat()
			}()
		case "model.back":
			ticket := nextTicket() // in arrival order, here
			go n.loadBack(ticket)
		case "model.unload":
			n.vllm.forget()
			ticket := n.beginBoth()
			go n.unloadAsked(ticket)
		case "model.remove":
			var mr ModelRemove
			if json.Unmarshal(env.Body, &mr) == nil {
				go n.removeModel(mr.Name)
			}
		case "model.cleanup":
			var mc ModelCleanup
			if json.Unmarshal(env.Body, &mc) == nil {
				go n.cleanupModels(mc)
			}
		case "node.pause":
			var pr NodePause
			if json.Unmarshal(env.Body, &pr) == nil {
				go n.applyPause(pr)
			}
		case "node.restart":
			go n.restartSelf()
		case "node.rollback":
			var rb NodeRollback
			if json.Unmarshal(env.Body, &rb) == nil {
				go n.applyRollback(rb.Version)
			}
		case "node.update":
			var u NodeUpdate
			if json.Unmarshal(env.Body, &u) == nil {
				go n.applyUpdate(u)
			}
		case "node.repin":
			var rp struct {
				Fingerprint string `json:"fingerprint"`
			}
			if json.Unmarshal(env.Body, &rp) == nil && len(rp.Fingerprint) == 64 {
				if err := n.setPin(strings.ToLower(rp.Fingerprint)); err != nil {
					log.Printf("could not save the controller's new fingerprint; after a restart run outpost repin: %v", explainErr(err))
				} else {
					log.Printf("controller certificate changed; now pinning %s", rp.Fingerprint)
					_ = n.send("node.repin_ack", rp)
				}
			}
		case "node.ask":
			var ar AskRequest
			if json.Unmarshal(env.Body, &ar) == nil {
				go n.answerAsk(ar)
			}
		case "node.remove":
			return errRemoved
		default:
			n.mcpMessage(env)
		}
	}
}

func onOff(b bool) string {
	if b {
		return "enabled"
	}
	return "disabled"
}

func (n *Node) applySettings(s NodeSettings) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.execEnabled = s.ExecEnabled
	prev := n.sandbox
	n.sandbox = effectiveSandbox("", s.Sandbox)
	if prev != "" && prev != n.sandbox {
		go n.resendHello() // the controller shows the mode and what it enforces here
	}
	if s.HeartbeatS > 0 {
		n.hbSeconds = s.HeartbeatS
	}
	n.llama.setIdleAfter(time.Duration(s.IdleUnloadS) * time.Second)
	if s.EngineIdle {
		n.vllm.setIdle(time.Duration(s.IdleUnloadS) * time.Second)
	} else {
		n.vllm.setIdle(0)
	}
	n.llama.setYield(s.YieldGPU)
	n.setKeepFree(s.KeepFreeVRAM)
	n.keepRAM.Store(max(s.KeepFreeRAM, 0))
	n.disk.max, n.disk.full = s.StorageLimit, s.StorageFull
	n.sleepSet(time.Duration(s.SleepAfterS) * time.Second)
	n.restSet(s.WorkOnBattery)
	netguard.SetOn(s.LocalOnly)
	n.mcpSettings(s.MCPRun)
	if n.netLock.Swap(s.EngineNetLock) != s.EngineNetLock {
		n.saveNetLockState(s.EngineNetLock) // a restart starts the model this way, before settings arrive
		go n.relockLoaded()
	}
}

func (n *Node) runningIDs() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	ids := []string{}
	for id := range n.jobs {
		ids = append(ids, id)
	}
	return ids
}

// waitJobsEnd waits for jobs that were just cancelled, so that what their commands started has ended too: up to 5 s for the
// command itself (WaitDelay) and stopGrace for the rest.
func (n *Node) waitJobsEnd() {
	for end := time.Now().Add(6*time.Second + stopGrace); n.runningCount() > 0 && time.Now().Before(end); {
		time.Sleep(100 * time.Millisecond)
	}
}

func (n *Node) runningCount() int { return len(n.runningIDs()) }

// updatingErrLocked is what a job hears while the node installs an update or restarts.
func (n *Node) updatingErrLocked() *ErrInfo {
	if n.restarting {
		return errf("busy", true, "the node is restarting: try again in a minute")
	}
	return errf("busy", true, "the node is installing an update: try again in a few minutes")
}

func (n *Node) cancelAll() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, c := range n.jobs {
		c()
	}
}

func (n *Node) hello() Hello {
	host, _ := os.Hostname()
	hw := detectHardware()
	n.mu.Lock()
	execOn := n.execEnabled
	freedNote, freedAt := n.disk.freed, n.disk.freedAt
	limitNote, limitAt := n.disk.refused, n.disk.refusedAt
	n.mu.Unlock()
	h := Hello{
		AgentVersion: Version, Protocol: supportedProtocols(), NodeID: n.config().NodeID, SawLine: n.sawLine(),
		Hostname: host, OS: runtime.GOOS, Arch: runtime.GOARCH,
		CPU: hw.CPU, RAMBytes: n.advertisedRAM(hw.RAMBytes), GPUs: hw.GPUs, Backends: hw.Backends,
		Models: n.listModels(), StrayModels: n.listStrays(), FreedNote: freedNote, FreedAt: freedAt, LimitNote: limitNote, LimitAt: limitAt, WorkFreeBytes: diskFree(n.workRoot), ModelsFreeBytes: diskLeft(filepath.Join(n.dataDir, "models")),
		MaxConcurrentJobs: autoMaxJobs(hw), ExecEnabled: execOn, RunningJobs: n.runningIDs(), Ops: n.opsUnderWay(),
		IntegratedGPUs: hw.Integrated, MissingDrivers: detectMissingDrivers(hw), VulkanAvailable: vulkanAvailable(), NvidiaDriver: nvidiaDriverVersion(), Glibc: localGlibc(), NoAVX2: cpuLacksAVX2(),
		RollbackTo: previousVersion(n.agentDir()), Container: inContainer(),
		TrialFailed: n.trialFailedNote(),
		Paused:      n.isPaused(),
		Features:    nodeFeatures,
		Tools:       n.toolInventory(false), Shell: nodeShell(),
		Sandbox: n.sandboxMode(), SandboxLayers: sandboxLayers(n.sandboxMode()),
		NetLock: netLockState(), MCPRun: n.mcpState(),
		gpuDirs: hw.gpuDirs, MissingGPUs: n.gpus.said(n, hw.GPUs, hw.GPUTrouble), GPUTrouble: hw.GPUTrouble,
		smiSaid: smiSays(),
	}
	if len(h.GPUs) == 0 && len(h.MissingGPUs) == 0 {
		h.MissingGPUs = hw.Unusable // a node that never saw the card work still says which one it is
	}
	if runtime.GOOS == "darwin" && runtime.GOARCH == "amd64" {
		n.mu.Lock()
		h.MetalFailed = n.metalFailed
		n.mu.Unlock()
	}
	if rt := n.currentRuntime(); rt != nil {
		h.Runtime = &rt.RuntimeInfo
		if rt.Variant == "macos-x64-compat-metal" || rt.Variant == "macos-x64" { // Intel Mac builds with Metal
			for i := range h.GPUs {
				if h.GPUs[i].Vendor != "apple" {
					h.GPUs[i].Backend = "metal"
				}
			}
		}
		h.GPUCheck = n.currentGPUCheck(hw.checkGPUs())
		h.GPUTrials = n.gpuTrials(hw.checkGPUs())
		h.SpecChecks = n.specChecks()
		h.MoEChecks = n.moeChecks()
	}
	if rt := n.currentSD(); rt != nil {
		h.SDRuntime = &rt.RuntimeInfo
	}
	h.MemBWGBs = memBandwidthGBs()
	startMemBandwidth(hw.RAMBytes, n.resendHello)
	h.LoadedModel, _, _, _ = n.llama.status()
	if m := n.vllm.modelName(); m != "" {
		h.LoadedModel = m
	}
	h.Attach = n.ext.info()
	if ei := n.vllm.info(&h); ei != nil {
		h.Engines = []EngineInfo{*ei}
	}
	h.Peer = n.peerInfo()
	h.MACs = wakeMACs()
	h.CanSleep, h.SleepNote = n.sleepHello()
	h.LinkStory = n.linkStory()
	h.RunID = procRunID
	h.UptimeS, h.MachineUptimeS = uptimes() // last: the hardware checks above can take seconds
	return h
}

func autoMaxJobs(hw Hardware) int {
	switch {
	case len(hw.GPUs) > 0:
		return 2
	case hw.CPU.Threads >= 32 && hw.RAMBytes >= 64<<30:
		return 4
	case hw.CPU.Threads >= 16:
		return 2
	default:
		return 1
	}
}

// pushHeartbeat sends a heartbeat now, so the controller sees model state
// changes (loading, ready, stopped) without waiting for the next interval.
func (n *Node) pushHeartbeat() { _ = n.sendHeartbeat() }

func (n *Node) sendHeartbeat() error {
	no := n.beatNo.Add(1)
	hb := n.buildHeartbeat()
	if n.sleepObserve(&hb, time.Now()) { // idle long enough to sleep (node_sleep.go)
		go n.sleepAsk()
	}
	// Not one lock over both steps, as for the hello: building one can unload the model (yieldObserve), which sends its own.
	n.beatMu.Lock()
	defer n.beatMu.Unlock()
	if no < n.beatSent {
		return nil // one that was begun later has gone out: it knows better
	}
	n.beatSent = no
	return n.send("node.heartbeat", hb)
}

func (n *Node) buildHeartbeat() Heartbeat {
	n.mu.Lock()
	wsCount := len(n.wsLastUsed)
	n.mu.Unlock()
	hb := n.stats.sample()
	hb.RunningJobs = n.runningIDs()
	hb.Workspaces = wsCount
	chat := n.llama.look()
	hb.LoadedModel, hb.InferenceBusy, hb.LlamaError = chat.model, chat.busy, chat.lastErr
	hb.LoadedPooled = chat.pooled
	hb.NoPictures = chat.noPics
	hb.LoadedWithoutGPU = chat.model != "" && chat.blind && n.gpus.have()
	hb.RunsWithoutGPU = chat.model != "" && chat.blind && !chat.pooled && n.gpus.lost()
	if n.gpus.troubleChanged() {
		go n.resendHello() // a driver that was updated or a card that stopped answering, noticed by the readings above
	}
	hb.IdleUnloaded = chat.state == llamaCold // still this node's model, available, but cold
	hb.InferenceRdy = chat.state == llamaReady || hb.IdleUnloaded
	// An attached server is the node's model when llama-server has none (node_engine.go). GPU yield
	// is llama-server's business: there, the owner's server is the program using the GPU.
	n.ext.observe(&hb)
	n.vllm.observe(&hb)
	if !n.ext.attached() && !n.vllm.active() {
		now := time.Now()
		n.llama.yieldObserve(n.gpuSeen(&hb, now), now)
		if yielding, game := n.llama.yieldState(); yielding {
			hb.InferenceRdy, hb.GPUYielding, hb.GPUGame = false, true, game
		}
	}
	hb.Agent = readProcStats()
	hb.RPCEndpoint = n.rpc.current()
	hb.ImageServer = n.sd != nil && n.sd.running()
	n.restObserve(time.Now())
	hb.Battery = n.restReport()
	hb.Paused, hb.PausedBy, hb.PausedUntil = n.pauseInfo()
	n.mu.Lock()
	hb.PackageStoreBytes = n.storeBytes
	hb.Storage = n.disk.use
	hb.ServerCrashes, hb.LastCrash = n.crashes, n.lastCrash
	n.mu.Unlock()
	hb.OOMKills = oomKills()
	if !n.local { // the controller looks for itself
		hb.OldProgram = oldTypedProgram()
	}
	return hb
}

func (n *Node) heartbeatLoop(ctx context.Context) {
	for {
		n.mu.Lock()
		every := time.Duration(n.hbSeconds) * time.Second
		n.mu.Unlock()
		if err := n.sendHeartbeat(); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// ---- workspaces and cleanup ----

func (n *Node) wsDir(id string) string { return filepath.Join(n.workRoot, id) }

func validWSID(id string) bool {
	if id == "" || len(id) > 80 {
		return false
	}
	for _, r := range id {
		if !(r == '_' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func dirSize(p string) int64 {
	var total int64
	_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, e := d.Info(); e == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// deleteWorkspace deletes a job's folder and the temporary folder of its commands beside it.
func deleteWorkspace(dir string) error {
	return errors.Join(deleteTree(dir), deleteTree(sandbox.TmpDir(dir)))
}

func (n *Node) closeWorkspace(id, reason string) {
	if !validWSID(id) {
		return
	}
	dir := n.wsDir(id)
	size := dirSize(dir) + dirSize(sandbox.TmpDir(dir))
	err := deleteWorkspace(dir)
	n.dropArtifacts(id)
	n.mu.Lock()
	if err == nil && n.wsInUse[id] == 0 {
		delete(n.wsLastUsed, id)
	} else { // something is left, or a command is still in it and may write more: the janitor comes back for it
		n.wsLastUsed[id] = time.Now()
	}
	n.mu.Unlock()
	if err != nil {
		log.Printf("cleanup of %s failed: %v", id, explainErr(err))
		return
	}
	_ = n.send("ws.closed", WSClosed{WorkspaceID: id, Reason: reason, BytesFreed: size})
}

// sweepWorkRoot deletes everything under the work root (startup, removal, long disconnect).
func (n *Node) sweepWorkRoot() int64 {
	var freed int64
	left := map[string]time.Time{} // could not be deleted now: the janitor tries them again
	entries, _ := os.ReadDir(n.workRoot)
	for _, e := range entries {
		p := filepath.Join(n.workRoot, e.Name())
		size := dirSize(p)
		if err := deleteTree(p); err != nil {
			log.Printf("cleanup of %s failed: %v", e.Name(), explainErr(err))
			if id := strings.TrimSuffix(e.Name(), sandbox.TmpSuffix); validWSID(id) {
				left[id] = time.Now()
			}
			continue
		}
		freed += size
	}
	n.mu.Lock()
	n.wsLastUsed = left
	served := slices.Collect(maps.Values(n.artifacts))
	n.artifacts = nil
	n.mu.Unlock()
	n.peerForget(served)
	return freed
}

func (n *Node) workspaceJanitor() {
	for range time.Tick(time.Minute) {
		for _, id := range n.idleWorkspaces(time.Now()) {
			n.closeIdleWorkspace(id, time.Now)
		}
		n.expireCacheScopes()
	}
}

// closeIdleWorkspace deletes a workspace that nobody used for workspaceTTL. Measuring a big one takes a while, so whether
// it is still idle is asked after that, in the same locked step that keeps commands out until it is gone.
func (n *Node) closeIdleWorkspace(id string, now func() time.Time) {
	if !validWSID(id) {
		return
	}
	dir := n.wsDir(id)
	size := dirSize(dir) + dirSize(sandbox.TmpDir(dir))
	if n.wsMeasured != nil {
		n.wsMeasured(id)
	}
	gone := make(chan struct{})
	n.mu.Lock()
	last, listed := n.wsLastUsed[id]
	if !listed || n.wsInUse[id] > 0 || n.wsClosing[id] != nil || now().Sub(last) <= workspaceTTL {
		n.mu.Unlock()
		return // used again, or closed by the controller meanwhile
	}
	if n.wsClosing == nil {
		n.wsClosing = map[string]chan struct{}{}
	}
	n.wsClosing[id] = gone
	delete(n.wsLastUsed, id)
	n.mu.Unlock()
	n.dropArtifacts(id) // first: a file that is going is not served any more
	err := deleteWorkspace(dir)
	n.mu.Lock()
	delete(n.wsClosing, id)
	if err != nil {
		n.wsLastUsed[id] = time.Now() // something is left: tried again later
	}
	n.mu.Unlock()
	close(gone)
	if err != nil {
		log.Printf("cleanup of %s failed: %v", id, explainErr(err))
		return
	}
	_ = n.send("ws.closed", WSClosed{WorkspaceID: id, Reason: "ttl", BytesFreed: size})
}

// idleWorkspaces lists the workspaces nobody used for workspaceTTL. One with a command still
// running in it is never idle, however long the command takes (limits go up to 24 hours).
func (n *Node) idleWorkspaces(now time.Time) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var idle []string
	for id, t := range n.wsLastUsed {
		if n.wsInUse[id] == 0 && now.Sub(t) > workspaceTTL {
			idle = append(idle, id)
		}
	}
	return idle
}

// holdWorkspace marks a workspace as in use by a running command; the returned function ends
// that and starts the idle time again, so files left for the controller to fetch get the full
// workspaceTTL from the end of the command. Hold a workspace before making its folder: one that the janitor is just
// deleting is waited for here, and then begins empty.
func (n *Node) holdWorkspace(id string) (release func()) {
	n.mu.Lock()
	for n.wsClosing[id] != nil {
		gone := n.wsClosing[id]
		n.mu.Unlock()
		<-gone
		n.mu.Lock()
	}
	if n.wsInUse == nil {
		n.wsInUse = map[string]int{}
	}
	n.wsInUse[id]++
	n.wsLastUsed[id] = time.Now()
	n.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			n.mu.Lock()
			if n.wsInUse[id]--; n.wsInUse[id] <= 0 {
				delete(n.wsInUse, id)
			}
			if _, ok := n.wsLastUsed[id]; ok { // not after a sweep of the work root took it off the list
				n.wsLastUsed[id] = time.Now()
			}
			n.mu.Unlock()
		})
	}
}

// safeJoin resolves rel inside root and refuses anything that escapes it.
func safeJoin(root, rel string) (string, error) {
	p, err := safeJoinLexical(root, rel)
	if err != nil {
		return "", err
	}
	if !withinRootResolved(root, p) {
		return "", errf("path_denied", false, "path %q leaves the workspace through a link", rel)
	}
	return p, nil
}

// safeJoinLexical is safeJoin without following links: it only looks at the text of rel. A path that
// starts with / or \ is refused on every platform (on Windows it is relative to the drive, not the
// workspace), and so is any ':' on Windows (a drive letter such as C:x, or an alternate data stream).
func safeJoinLexical(root, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) || strings.Contains(rel, "\x00") || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) ||
		(runtime.GOOS == "windows" && strings.Contains(rel, ":")) {
		return "", errf("path_denied", false, "bad path %q", rel)
	}
	p := filepath.Join(root, filepath.FromSlash(rel))
	r, err := filepath.Rel(root, p)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", errf("path_denied", false, "path %q leaves the workspace", rel)
	}
	return p, nil
}

// withinRootResolved reports whether p, with symbolic links resolved, is still inside root. The
// longest part of p that exists is resolved; a path that does not exist yet is judged by its
// existing parent (an unreadable part cannot be followed either). A repository cloned from a remote can contain links to files outside it.
func withinRootResolved(root, p string) bool {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return true // the workspace itself is not there yet; nothing to follow
	}
	cur := p
	for {
		real, err := filepath.EvalSymlinks(cur)
		if err == nil {
			r, err := filepath.Rel(realRoot, real)
			return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
		}
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission) {
			return false
		}
		if fi, err := os.Lstat(cur); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return false // a link to something that is not there (yet): writing through it would create that, wherever it is
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

// ---- jobs ----

// cancelJob stops a job the controller no longer wants.
func (n *Node) cancelJob(id string) {
	n.mu.Lock()
	if c := n.jobs[id]; c != nil {
		c()
	}
	n.mu.Unlock()
	// Nobody waits for its output. Its end is still told: the controller counts the job as running until it hears of it.
	n.mail.drop(func(it mailItem) bool { return it.job == id && it.typ == "job.output" })
}

// loadAsked runs a load the controller asked for, with the ticket taken when the request arrived.
func (n *Node) loadAsked(ml ModelLoad, want int) {
	if !n.llama.loadAt(ml, want) {
		// Replaced by a newer request, which saves its own state. Tell the controller's waiter,
		// unless the newer request is a load of this same model: that one reports its own result.
		// A node that is leaving is no newer load either, though its stop may not have come by yet.
		if !n.llama.newestLoadIs(ml.Name) || n.leavingErr() != nil {
			n.opStatus("model.load", ml.Name, "failed", 0, 0, opReplaced)
		}
		return
	}
	if n.llama.tookEffect(ml.Name, want) { // not one that was refused: the settings that run stay the ones to load at the next start
		n.saveAutoload(&ml)
	}
}

// unloadAsked unloads the model for an unload that arrived with this ticket. A load that came in after it keeps its
// model, one that came before gives way.
func (n *Node) unloadAsked(ticket int) {
	had := n.vllm.stopIf(ticket)
	if _, ok := n.llama.stopIf(ticket); ok || had {
		n.saveAutoload(nil)
	}
	n.opStatus("model.unload", "", "done", 0, 0, "")
	n.resendHello()
}

func (n *Node) runJob(jd JobDispatch) { n.acceptJob(jd)() }

// acceptJob makes a job known to this node, so that it can be cancelled, and returns the function that runs it.
// The reader of the connection calls it before it reads the next message, and runs the job beside itself: when
// the job only became known once its own goroutine ran, a cancel that arrived right behind it found nothing to
// cancel and was lost, and the job ran to its end for nobody.
func (n *Node) acceptJob(jd JobDispatch) (run func()) {
	timeout := time.Duration(jd.TimeoutS) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	n.mu.Lock()
	n.jobs[jd.JobID] = cancel
	n.mu.Unlock()
	return func() { n.runAccepted(ctx, cancel, jd) }
}

// runAccepted runs a job that acceptJob made known.
func (n *Node) runAccepted(ctx context.Context, cancel context.CancelFunc, jd JobDispatch) {
	started := time.Now().UTC()
	res := JobResult{JobID: jd.JobID, StartedAt: started, Files: []FileEntry{}}
	private := jd.WorkspaceID == ""
	wsID := jd.WorkspaceID
	if private {
		wsID = "ws_" + jd.JobID
	}

	releaseWS := func() {} // set once a command's workspace is held (holdWorkspace)
	finish := func() {
		releaseWS()
		n.markStoppedByPause(&res)
		if res.Status == "cancelled" && n.restartingNow() { // by the node's own end, not by the person: another node can do it
			res.Status, res.Error = "failed", errf("lost", true, "the node restarted or was stopped in the middle of this job")
		}
		res.EndedAt = time.Now().UTC()
		if err := n.send("job.result", res); err != nil {
			log.Printf("job %s: could not send result: %v", jd.JobID, explainErr(err))
		}
		n.mu.Lock()
		delete(n.jobs, jd.JobID)
		n.mu.Unlock()
		cancel()
		if private {
			n.closeWorkspace(wsID, "job_ended")
		}
		log.Printf("job %s %s", jd.JobID, res.Status)
	}
	fail := func(e *ErrInfo) {
		res.Status, res.Error = "failed", e
		finish()
	}

	log.Printf("job %s (%s) received", jd.JobID, jd.Kind)
	if n.isPaused() {
		if n.restWhy() != "" {
			fail(errf("busy", true, "node is a laptop on battery or too hot: plug it in, or let it work with the button in its details on the Nodes page or with Accept new work in its tray icon"))
			return
		}
		fail(errf("busy", true, "node is paused: resume it in its details on the Nodes page, or with Accept new work in its tray icon"))
		return
	}
	if jd.Kind == "embed" {
		private = false // embedding uses no workspace
		n.runEmbed(ctx, jd, &res)
		finish()
		return
	}
	if jd.Kind == "rerank" {
		private = false // reranking uses no workspace
		n.runRerank(ctx, jd, &res)
		finish()
		return
	}
	if jd.Kind == "decide" {
		private = false // deciding uses no workspace
		n.runDecide(ctx, jd, &res)
		finish()
		return
	}
	if jd.Kind == "transcribe" {
		private = false // transcribing uses no workspace
		n.runTranscribe(ctx, jd, &res)
		finish()
		return
	}
	if jd.Kind == "inference" {
		private = false // inference uses no workspace
		n.mu.Lock()
		updating, busyErr := n.updating, n.updatingErrLocked()
		n.mu.Unlock()
		if updating {
			fail(busyErr)
			return
		}
		n.runInference(ctx, jd, &res)
		finish()
		return
	}
	if !validWSID(wsID) {
		fail(errf("bad_request", false, "invalid workspace id"))
		return
	}
	if jd.Kind == "generate" {
		n.mu.Lock()
		updating, busyErr := n.updating, n.updatingErrLocked()
		n.mu.Unlock()
		if updating {
			fail(busyErr)
			return
		}
		dir := n.wsDir(wsID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			fail(errf("disk_full", true, "%v", err))
			return
		}
		n.runGenerate(ctx, jd, &res, dir)
		if res.Status == "succeeded" {
			files, e := n.collectGenerated(dir, jd.JobID)
			res.Files = files
			for _, f := range files {
				if f.Blob && e == nil { // the controller fetches these, then closes the workspace
					private = false
				}
			}
			if !private { // if the controller never fetches, the janitor still deletes it
				n.mu.Lock()
				n.wsLastUsed[wsID] = time.Now()
				n.mu.Unlock()
			}
			if e != nil {
				res.Status, res.Error = "failed", e
			}
		}
		finish()
		return
	}
	if jd.Kind != "exec" {
		fail(errf("bad_request", false, "job kind %q is not supported by this agent version yet", jd.Kind))
		return
	}
	n.mu.Lock()
	execOn, updating, busyErr := n.execEnabled, n.updating, n.updatingErrLocked()
	n.mu.Unlock()
	if updating {
		fail(busyErr)
		return
	}
	if !execOn {
		fail(errf("exec_disabled", false, "this node does not allow commands: turn on Allow commands in its details on the Nodes page"))
		return
	}

	releaseWS = n.holdWorkspace(wsID)
	dir := n.wsDir(wsID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fail(errf("disk_full", true, "%v", err))
		return
	}

	if e := n.writeInputs(ctx, dir, jd.JobID, jd.Inputs); e != nil {
		if res.Status = stoppedStatus(ctx); res.Status != "" { // cancelled, or out of time: no fault of the files
			finish()
			return
		}
		fail(e)
		return
	}

	var spec ExecSpec
	if err := json.Unmarshal(jd.Spec, &spec); err != nil || len(spec.Argv) == 0 {
		fail(errf("bad_request", false, "exec spec needs argv"))
		return
	}
	if n.local && !n.filesConfined() {
		// The built-in node runs as the controller's own account, beside secret.key and every saved login. A command
		// that is not kept to its folder could read them all.
		fail(errf("bad_request", false, "the built-in node runs commands only when its sandbox keeps them out of the controller's files (Linux with Landlock, sandbox not off): run commands on another node"))
		return
	}
	var selfExe string
	if spec.Self != "" {
		if !execSelfAllowed[spec.Self] {
			fail(errf("bad_request", false, "this node does not know that helper program: update Outpost on it"))
			return
		}
		selfExe, _ = os.Executable()
		if selfExe == "" {
			fail(errf("exec_not_found", false, "this node cannot find its own program file: install Outpost on it again"))
			return
		}
		spec.Argv = append([]string{selfExe, spec.Self}, spec.Argv...)
	}
	if e := findCommand(dir, spec.Argv[0]); e != nil {
		fail(e)
		return
	}

	cacheDir, releaseCache := n.acquireCache(jd.CacheScope, jd.JobID)
	defer releaseCache() // after finish: the task's cache stays until the task ends
	n.toolUse.RLock()
	defer n.toolUse.RUnlock()
	mode := n.sandboxMode()

	if pp := n.pyLibsEnv(spec.Argv, spec.Env); pp != "" { // the Excel and Word packages, for a job that starts Python
		env := map[string]string{"PYTHONPATH": pp}
		for k, v := range spec.Env {
			if k != "PYTHONPATH" {
				env[k] = v
			}
		}
		spec.Env = env
	}
	spec.Env = n.withBrowserEnv(spec.Env)
	cmd := exec.CommandContext(ctx, spec.Argv[0], spec.Argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(n.execEnv(), n.cacheEnv(cacheDir, true)...)
	if mode == sandboxOff || runtime.GOOS == "windows" { // on Linux the sandbox sets it, also for the command's home
		env, unlink := jobTempEnv(dir)
		defer unlink()
		cmd.Env = append(cmd.Env, env...)
	}
	for k, v := range spec.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	setProcGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	netOn, filesConfined, noSockets := true, true, false
	cleanShared := func() {}
	if mode != sandboxOff {
		extraRO := filepath.SplitList(os.Getenv("OUTPOST_SANDBOX_EXTRA_RO"))
		if selfExe != "" {
			extraRO = append(extraRO, selfExe) // a helper must be able to run itself under Landlock
		}
		pol := buildSandboxPolicy(sandboxInput{Mode: mode, Dir: dir, ToolDir: n.toolchainDir(), CacheDir: cacheDir, StoreDir: n.pkgStoreDir(),
			GoBin: n.goBinDirIfAny(), ToolBins: n.installedToolBins(), HostBins: n.hostToolBins(), HostEnv: os.Environ(), ExtraRO: extraRO, ExtraRW: filepath.SplitList(os.Getenv("OUTPOST_SANDBOX_EXTRA_RW")), Argv: spec.Argv, Env: spec.Env, Network: localOnlyNet(spec.Network)})
		_ = os.MkdirAll(pol.Tmp, 0o700)
		if e := sandboxWrap(cmd, pol); e != nil {
			fail(e)
			return
		}
		netOn, filesConfined, noSockets = pol.Net && !pol.NetNS && !pol.LLNet, pol.Landlock || pol.Root, pol.NoSockets
		cleanShared = cleanSharedMemory(pol)
		cmd.WaitDelay = sandboxWatchLimit
	}

	sw := newStreamer(n, jd.JobID, spec.Stream)
	stdoutTail, stderrTail := &tailBuf{}, &tailBuf{}
	cmd.Stdout = io.MultiWriter(stdoutTail, sw.writer("stdout"))
	cmd.Stderr = io.MultiWriter(stderrTail, sw.writer("stderr"))

	// Out of time is a command that was still running at its limit. By the clock alone, one that ended in time counted as
	// such when its last output took long to send: that goes over the network, and Wait waits for it too.
	var cut atomic.Bool
	if end := cmd.Cancel; end != nil {
		cmd.Cancel = func() error { cut.Store(true); return end() }
	}
	stopped := func() bool { return cut.Load() || errors.Is(ctx.Err(), context.Canceled) }
	runErr := cmd.Start()
	if runErr == nil {
		release := sandboxAttach(cmd, mode)
		runErr = cmd.Wait()
		release(stopped())
		if errors.Is(runErr, exec.ErrWaitDelay) {
			log.Printf("job %s: the command did not end in time; a program it started may still run", jd.JobID)
		}
	}
	if mode != sandboxOff {
		killProcGroup(cmd) // nothing a sandboxed job started may outlive it
	} else if stopped() {
		endProcGroup(cmd, stopGrace) // a command that was stopped leaves nothing running either; one that ended by itself may
	}
	cleanShared()
	if mode == sandboxOff && !stopped() && cmd.ProcessState != nil { // in the sandbox its watcher says this
		if sig, ok := strings.CutPrefix(cmd.ProcessState.String(), "signal: "); ok {
			fmt.Fprintf(cmd.Stderr, "\noutpost: %s\n", sandbox.SignalText(sig))
		}
	}
	sw.close()

	out := ExecOutput{ExitCode: -1, StdoutTail: stdoutTail.String(), StderrTail: stderrTail.String()}
	if cmd.ProcessState != nil {
		out.ExitCode = cmd.ProcessState.ExitCode()
	}
	if mode != sandboxOff {
		out.Sandbox = mode
		out.SandboxNote = sandboxNote(mode, netOn, filesConfined, noSockets)
		out.SandboxDenied = looksSandboxDenied(out.ExitCode, out.StdoutTail, out.StderrTail)
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded) && (cut.Load() || cmd.ProcessState == nil):
		res.Status = "timed_out"
	case errors.Is(ctx.Err(), context.Canceled):
		res.Status = "cancelled"
	case runErr != nil && cmd.ProcessState == nil:
		res.Status, res.Error = "failed", errf("exec_failed", false, "%v", runErr)
	default:
		res.Status = "succeeded" // a non-zero exit code is still a successful job
	}
	res.Output, _ = json.Marshal(out)

	files, e := n.collectFiles(dir, jd.JobID, jd.Collect)
	res.Files = files
	if e != nil && res.Status == "succeeded" {
		res.Status, res.Error = "failed", e // before the next step: nobody fetches the files of a failed job
	}
	for _, f := range files {
		// Keep the workspace only while the controller fetches the big files
		// of a job that ran to the end; a cancelled or timed-out job's files
		// are never fetched, so they go with the workspace now.
		if f.Blob && res.Status == "succeeded" {
			private = false
			break
		}
	}
	finish()
}

// findCommand says why a job's command cannot be run, or nil. A name with a folder in it, such as ./build.sh, is a file
// of the job, looked for where the command will run; a plain name is a program of this node.
func findCommand(dir, name string) *ErrInfo {
	if filepath.IsAbs(name) || filepath.Base(name) == name {
		if _, err := exec.LookPath(name); err != nil {
			return errf("exec_not_found", false, "%s is not installed on this node: install it there, or pick a node that has it", name)
		}
		return nil
	}
	p := filepath.Join(dir, name)
	_, err := exec.LookPath(p)
	if err == nil {
		return nil
	}
	if _, err := os.Stat(p); err == nil {
		return errf("exec_not_found", false, "%s is not marked as a program: make it executable, or start it with the program that reads it, such as sh %s", name, name)
	}
	return errf("exec_not_found", false, "%s is not in the job's folder", name)
}

// tailBuf keeps the last tailMax bytes written.
type tailBuf struct {
	mu    sync.Mutex
	buf   []byte
	wrote int64 // bytes in all, also those that are no longer in buf
}

// mark is a place in the output, for since.
func (t *tailBuf) mark() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.wrote
}

// since is the output after a mark, as far as it is kept.
func (t *tailBuf) since(mark int64) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf[max(0, int64(len(t.buf))-(t.wrote-mark)):])
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	t.wrote += int64(len(p))
	if len(t.buf) > tailMax {
		t.buf = clipEnd(t.buf, tailMax) // not from the middle of a character
	}
	return len(p), nil
}

func (t *tailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// streamer batches output into job.output messages every 100 ms or 16 KiB.
type streamer struct {
	n      *Node
	jobID  string
	on     bool
	mu     sync.Mutex
	seq    int
	cur    string
	buf    []byte
	half   map[string][]byte // stream -> the begun character it had written when another stream took over
	tok    int
	done   chan struct{}
	closed sync.Once
}

func newStreamer(n *Node, jobID string, on bool) *streamer {
	s := &streamer{n: n, jobID: jobID, on: on, done: make(chan struct{})}
	if on {
		go func() {
			t := time.NewTicker(100 * time.Millisecond)
			defer t.Stop()
			for {
				select {
				case <-t.C:
					s.flush()
				case <-s.done:
					return
				}
			}
		}()
	}
	return s
}

type streamWriter struct {
	s      *streamer
	stream string
}

func (s *streamer) writer(stream string) io.Writer { return streamWriter{s, stream} }

func (w streamWriter) Write(p []byte) (int, error) {
	s := w.s
	if !s.on {
		return len(p), nil
	}
	s.mu.Lock()
	if s.cur != w.stream {
		s.flushPartLocked()
		if len(s.buf) > 0 {
			if s.half == nil {
				s.half = map[string][]byte{}
			}
			s.half[s.cur] = slices.Clone(s.buf)
		}
		s.buf = append(s.buf[:0], s.half[w.stream]...)
		delete(s.half, w.stream)
		s.cur = w.stream
	}
	s.buf = append(s.buf, p...)
	if len(s.buf) >= 16<<10 {
		s.flushPartLocked()
	}
	s.mu.Unlock()
	return len(p), nil
}

// token counts one model token toward the next flush.
func (s *streamer) token() {
	s.mu.Lock()
	s.tok++
	s.mu.Unlock()
}

func (s *streamer) flush() {
	s.mu.Lock()
	s.flushPartLocked()
	s.mu.Unlock()
}

// flushPartLocked sends what has come, and keeps back a character that is only half there: a command's output arrives in
// pieces that end anywhere.
func (s *streamer) flushPartLocked() {
	half := halfRune(s.buf)
	rest := string(s.buf[len(s.buf)-half:])
	s.buf = s.buf[:len(s.buf)-half]
	s.flushLocked()
	s.buf = append(s.buf, rest...)
}

func (s *streamer) flushLocked() {
	if len(s.buf) == 0 {
		return
	}
	_ = s.n.send("job.output", JobOutput{JobID: s.jobID, Seq: s.seq, Stream: s.cur, Data: string(s.buf), Tokens: s.tok})
	s.seq++
	s.tok = 0
	s.buf = s.buf[:0]
}

func (s *streamer) close() {
	s.closed.Do(func() {
		close(s.done)
		s.mu.Lock()
		s.flushLocked()
		for _, stream := range slices.Sorted(maps.Keys(s.half)) { // never finished: shown as far as it came
			s.cur, s.buf = stream, s.half[stream]
			s.flushLocked()
		}
		s.mu.Unlock()
	})
}

// sandboxMode is the mode exec jobs run in. Only Linux has a sandbox so far.
func (n *Node) sandboxMode() string {
	n.mu.Lock()
	m := n.sandbox
	n.mu.Unlock()
	if m == "" {
		m = sandboxBasic
	}
	return sandboxPlatformMode(m)
}

func (n *Node) sandboxCacheDir() string { return filepath.Join(n.dataDir, "sandbox-cache") }

// goBinDirIfAny is the Outpost-installed Go's bin folder when it exists.
func (n *Node) goBinDirIfAny() string {
	if st, err := os.Stat(n.goBinDir()); err == nil && st.IsDir() {
		return n.goBinDir()
	}
	return ""
}

// advertisedRAM is the memory reported to the controller; the built-in node
// leaves some for the controller itself.
func (n *Node) advertisedRAM(total uint64) uint64 {
	if n.local {
		return localNodeRAM(total)
	}
	return total
}

// execSelfAllowed names the helpers a controller may ask a node to run from its own binary (ExecSpec.Self).
var execSelfAllowed = map[string]bool{"browse-driver": true}

// localOnlyNet is the network setting of a sandboxed command: in local-only mode a strict sandbox keeps the
// network off even for a command that asked for it (package installs, git, downloads).
func localOnlyNet(n string) string {
	if n == "deny" {
		return n // closing the network is never undone by a mode
	}
	if netguard.On() {
		return ""
	}
	return n
}
