package main

// Node side of MCP servers that run as a program: installing one, starting it in a sealed space
// (internal/sandbox) with its way out through the network gate (internal/gate), and passing calls on
// (internal/mcprun). Installed programs stay on the node, as models do. Everything a run handles is in
// memory and gone when it ends.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"outpost/internal/gate"
	"outpost/internal/mcppkg"
	"outpost/internal/mcprun"
	"outpost/internal/netguard"
	"outpost/internal/sandbox"
)

const (
	mcpMaxRuns     = 4
	mcpIdle        = 10 * time.Minute
	mcpCallTime    = 60 * time.Second
	mcpSilence     = 45 * time.Second // the controller speaks every 15 s while a program runs
	mcpInstallTime = 10 * time.Minute
	mcpInstallMax  = 500 << 20
	mcpInstallFile = 256 << 20
	mcpKeepEnded   = 256
)

var mcpRunLimits = sandbox.SealedLimits{Memory: 512 << 20, Processes: 256}
var mcpInstallLimits = sandbox.SealedLimits{Memory: 1 << 30, Processes: 256}

var mcpIDRE = regexp.MustCompile(`^[a-z0-9]{8,64}$`)

// nodeMCP is the node's set of programs. A run is in runs from the moment it is asked for until it has ended.
type nodeMCP struct {
	mu     sync.Mutex
	on     bool          // the cluster's switch
	off    chan struct{} // closed when the switch goes off; one for each time it was turned on
	state  string        // "ok", or why this node cannot; "" = not tried yet
	groups *sandbox.SealedGroups
	runs   map[string]*nodeRun
	ended  []string // ids that must not be started again
	heard  time.Time
	watch  bool

	tryMu     sync.Mutex // one try of a sealed space at a time; taken before mu
	installMu sync.Mutex // one install at a time
	fetching  func()     // ends the install step that runs now

	// tests only
	waits   []time.Duration // instead of mcpTryWaits
	send    func(typ string, body any)
	gateOpt func(*gate.Options)
	extra   []string // more environment for an install
	start   func(*sandbox.SealedSpec) (*sandbox.SealedProc, error)
	fetch   func(q MCPInstall, out string) error // instead of npm and uv
}

type nodeRun struct {
	stopped bool // told to stop, perhaps before it had started
	run     *mcprun.Run
	calls   map[string]context.CancelFunc
}

func (n *Node) mcpDir() string { return filepath.Join(n.dataDir, "mcp") }

// mcpInstalled is what the node keeps about an installed program, beside its folder.
type mcpInstalled struct {
	Registry string `json:"registry"`
	Runtime  string `json:"runtime"`
	Start    string `json:"start"` // below the folder
	Bytes    int64  `json:"bytes"`
}

// mcpTryWaits are the waits after a try that failed; the last one repeats. A node that was busy when it started
// can seal off a program a minute later, and one that never can pays for one short process an hour.
var mcpTryWaits = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// errMCPNever is a reason that stays for as long as this program runs.
type errMCPNever struct{ error }

// mcpSettings takes over the cluster's switch. Turned on, the node tries a sealed space until one works.
func (n *Node) mcpSettings(on bool) {
	m := &n.mcp
	m.mu.Lock()
	was := m.on
	m.on = on
	if on && !was {
		m.off, m.state = make(chan struct{}), ""
		go n.mcpTryUntil(m.off)
	}
	if was && !on && m.off != nil {
		close(m.off)
		m.off = nil
	}
	m.mu.Unlock()
	if was && !on {
		go n.mcpStopAll("programs as connectors were switched off")
	}
}

// mcpTryUntil tries a sealed space until one works or off is closed, and tells the controller what it found
// whenever that changes. No program starts before a try has worked (mcpStart).
func (n *Node) mcpTryUntil(off chan struct{}) {
	m := &n.mcp
	waits := m.waits
	if waits == nil {
		waits = mcpTryWaits
	}
	for i := 0; ; i++ {
		err, current := n.mcpTryOnce(off)
		if !current || err == nil || errors.As(err, new(errMCPNever)) {
			return
		}
		select {
		case <-off:
			return
		case <-time.After(waits[min(i, len(waits)-1)]):
		}
	}
}

// mcpTryOnce is one try; current is false when the switch was turned off meanwhile, and its result is dropped then.
func (n *Node) mcpTryOnce(off chan struct{}) (err error, current bool) {
	m := &n.mcp
	m.tryMu.Lock() // a try clears away the groups of an earlier one, which must not be running
	defer m.tryMu.Unlock()
	m.mu.Lock()
	current = m.off == off
	m.mu.Unlock()
	if !current {
		return nil, false
	}
	if e := n.leavingErr(); e != nil {
		return e, true // the groups belong to the next program soon; try again if this one stays
	}
	err = n.mcpTry()
	state := "ok"
	if err != nil {
		state = err.Error()
	}
	m.mu.Lock()
	current = m.off == off
	was := m.state
	if current {
		m.state = state
	}
	m.mu.Unlock()
	if !current {
		return nil, false
	}
	if state == was {
		return err, true // told already
	}
	if err != nil {
		log.Printf("this node cannot run programs as connectors for now: %v", err)
	} else if was != "" {
		log.Print("this node can run programs as connectors now")
	}
	n.resendHello()
	return err, true
}

// mcpState is what the node says about itself in its hello.
func (n *Node) mcpState() string {
	n.mcp.mu.Lock()
	state, on := n.mcp.state, n.mcp.on
	n.mcp.mu.Unlock()
	if !on {
		return ""
	}
	if err := n.mcpAllowed(); err != nil {
		return err.Error()
	}
	return state
}

// mcpAllowed checks the settings that can change while the node runs.
func (n *Node) mcpAllowed() error {
	n.mu.Lock()
	exec, mode, paused, leaving := n.execEnabled, n.sandbox, n.pause.on, n.updating || n.leaving.Load()
	n.mu.Unlock()
	switch {
	case !n.mcp.isOn():
		return errors.New("programs as connectors are switched off")
	case n.local:
		return errors.New("this is the controller's own machine, which holds every secret")
	case !exec:
		return errors.New("this node may not run commands (Allow commands is off)")
	case mode == sandbox.Off:
		return errors.New("the command sandbox is off on this node")
	case paused || n.restWhy() != "":
		return errors.New("the node is paused")
	case leaving:
		return errors.New("the node is about to restart")
	}
	return nil
}

func (m *nodeMCP) isOn() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.on
}

func (n *Node) mcpTry() error {
	if runtime.GOOS != "linux" {
		return errMCPNever{errors.New("only a Linux node can seal off a program")}
	}
	m := &n.mcp
	if m.start != nil { // a test build
		p, err := m.start(&sandbox.SealedSpec{App: n.workRoot, Scratch: 1 << 20, Files: 1 << 20, Dir: "/tmp", Argv: []string{"/bin/true"}})
		if err == nil {
			p.Wait()
		}
		return err
	}
	const here = "this is the controller's own machine, which holds every secret"
	if n.local {
		return errMCPNever{errors.New(here)}
	}
	if n.controllerIsHere() { // also when its name cannot be looked up right now
		return errors.New(here)
	}
	m.mu.Lock()
	g := m.groups
	m.mu.Unlock()
	if g == nil {
		var err error
		if g, err = sandbox.OpenSealedGroups(); err != nil {
			return err
		}
	}
	if err := sandbox.TrySealed(g); err != nil {
		return err
	}
	m.mu.Lock()
	m.groups = g
	m.mu.Unlock()
	return nil
}

// controllerIsHere reports whether the controller answers on one of this machine's own addresses.
func (n *Node) controllerIsHere() bool {
	u, err := url.Parse(n.config().Controller)
	if err != nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	as, err := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
	if err != nil {
		return true // cannot tell
	}
	own := ownAddrs()
	return slices.ContainsFunc(as, func(a netip.Addr) bool { return a.IsLoopback() || slices.Contains(own, a.Unmap().WithZone("")) })
}

func ownAddrs() (out []netip.Addr) {
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if ipn, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipn.IP); ok {
				out = append(out, ip.Unmap())
			}
		}
	}
	return out
}

func (n *Node) mcpSend(typ string, body any) error {
	if n.mcp.send != nil {
		n.mcp.send(typ, body)
		return nil
	}
	return n.send(typ, body)
}

// mcpMessage handles one message of the controller; false when it is about something else.
func (n *Node) mcpMessage(env Envelope) bool {
	m := &n.mcp
	m.mu.Lock()
	m.heard = time.Now()
	m.mu.Unlock()
	switch env.Type {
	case "mcp.alive":
	case "mcp.install":
		var q MCPInstall
		if json.Unmarshal(env.Body, &q) == nil {
			go func() {
				st := n.mcpInstall(q)
				st.ID = q.ID
				_ = n.mcpSend("mcp.install_status", st)
			}()
		}
	case "mcp.keep":
		var q MCPKeep
		if json.Unmarshal(env.Body, &q) == nil {
			go n.mcpKeep(q.Locks)
		}
	case "mcp.start":
		var q MCPStart
		if json.Unmarshal(env.Body, &q) == nil {
			n.mcpStart(q)
		}
	case "mcp.call":
		var q MCPCall
		if json.Unmarshal(env.Body, &q) == nil {
			n.mcpCall(q)
		}
	case "mcp.stop":
		var q MCPStop
		if json.Unmarshal(env.Body, &q) == nil {
			if q.RunID == "" {
				n.mcpStopAll("")
			} else {
				n.mcpStop(q.RunID)
			}
		}
	default:
		return false
	}
	return true
}

// ---- runs ----

// errMCPNotNow is why this node starts no program now. It says nothing about the program that was to start.
type errMCPNotNow struct{ error }

func (n *Node) mcpStart(q MCPStart) {
	m := &n.mcp
	say := func(err error) {
		s := MCPStarted{RunID: q.RunID}
		if err != nil {
			s.Error, s.Busy = err.Error(), errors.As(err, new(errMCPNotNow))
		}
		_ = n.mcpSend("mcp.started", s)
	}
	if !mcpIDRE.MatchString(q.RunID) {
		return
	}
	if err := n.mcpAllowed(); err != nil {
		go say(errMCPNotNow{err})
		return
	}
	m.mu.Lock()
	var err error
	switch {
	case m.runs[q.RunID] != nil || slices.Contains(m.ended, q.RunID):
		m.mu.Unlock()
		return // asked twice
	case m.state != "ok" && m.state != "":
		err = errMCPNotNow{errors.New("this node cannot seal off a program for now: " + m.state)}
	case m.state == "" || m.groups == nil && m.start == nil:
		err = errMCPNotNow{errors.New("this node has not finished checking whether it can seal off a program")}
	case len(m.runs) >= mcpMaxRuns:
		err = errMCPNotNow{fmt.Errorf("%d programs already run on this node; try again when one has been idle for a while", mcpMaxRuns)}
	}
	if err != nil {
		m.mu.Unlock()
		go say(err)
		return
	}
	r := &nodeRun{calls: map[string]context.CancelFunc{}}
	if m.runs == nil {
		m.runs = map[string]*nodeRun{}
	}
	m.runs[q.RunID] = r
	watch := !m.watch
	m.watch = true
	m.mu.Unlock()
	if watch {
		go n.mcpWatch()
	}
	go n.mcpRun(q, r, say)
}

// mcpWatch ends every run when the controller has gone silent on a connection that still looks alive.
func (n *Node) mcpWatch() {
	m := &n.mcp
	for {
		time.Sleep(5 * time.Second)
		m.mu.Lock()
		if len(m.runs) == 0 {
			m.watch = false
			m.mu.Unlock()
			return
		}
		silent := time.Since(m.heard) > mcpSilence
		m.mu.Unlock()
		if silent {
			n.mcpStopAll("the controller could not be reached")
		} else if err := n.mcpAllowed(); err != nil {
			n.mcpStopAll(err.Error())
		}
	}
}

func (n *Node) mcpRun(q MCPStart, r *nodeRun, say func(error)) {
	m := &n.mcp
	forget := func() {
		m.mu.Lock()
		delete(m.runs, q.RunID)
		m.ended = append(m.ended, q.RunID)
		if len(m.ended) > mcpKeepEnded {
			m.ended = m.ended[1:]
		}
		m.mu.Unlock()
	}
	spec, exits, err := n.mcpSpec(q)
	if err != nil {
		forget()
		say(err)
		return
	}
	sp, err := n.mcpOpen(spec, q.RunID, mcpRunLimits, exits, q.Never)
	if err != nil {
		forget()
		say(err)
		return
	}
	stdin, _ := sp.p.Stdin.(*os.File)
	run := mcprun.Start(mcprun.Proc{Stdin: stdin, Stdout: sp.p.Stdout, Stderr: sp.p.Stderr, Kill: sp.p.Kill, Wait: sp.p.Wait}, mcpIdle, mcpCallTime)
	sp.over(run.Fail)
	m.mu.Lock()
	r.run = run
	stopped := r.stopped
	m.mu.Unlock()
	if stopped {
		run.Stop()
	}
	say(nil)
	end := run.End()
	oom := sp.group != nil && sp.group.OutOfMemory()
	blocked := sp.gate.Blocked()
	sp.close()
	m.mu.Lock()
	stopped = r.stopped
	m.mu.Unlock()
	forget()
	x := MCPExit{RunID: q.RunID, Reason: end.Reason, Blocked: blocked, Own: !stopped && end.Reason != ""}
	if oom {
		x.Reason = fmt.Sprintf("it used more than %d MB of memory", mcpRunLimits.Memory>>20)
	}
	if x.Reason != "" {
		x.Stderr = end.Stderr
	}
	x.Reason, x.Stderr = hideValues(x.Reason, q.Env), hideValues(x.Stderr, q.Env)
	_ = n.mcpSend("mcp.exit", x)
}

// hideValues takes the program's own settings out of what it printed: they are secrets, and an admin may read this.
func hideValues(s string, env map[string]string) string {
	vals := make([]string, 0, len(env))
	for _, v := range env {
		if len(v) >= 4 {
			vals = append(vals, v)
		}
	}
	slices.SortFunc(vals, func(a, b string) int { return len(b) - len(a) })
	for _, v := range vals {
		s = strings.ReplaceAll(s, v, "(hidden)")
	}
	return s
}

// mcpSpec says how to start an installed program.
func (n *Node) mcpSpec(q MCPStart) (*sandbox.SealedSpec, []gate.Exit, error) {
	if !mcpIDRE.MatchString(q.Lock) {
		return nil, nil, errors.New("unknown program")
	}
	dir := filepath.Join(n.mcpDir(), q.Lock)
	var in mcpInstalled
	b, err := os.ReadFile(dir + ".json")
	if err != nil || json.Unmarshal(b, &in) != nil || !filepath.IsLocal(in.Start) {
		return nil, nil, errors.New("the program is not installed on this node")
	}
	rt, err := n.mcpRuntime(in.Registry)
	if err != nil {
		return nil, nil, err
	}
	if rt.name != in.Runtime {
		return nil, nil, fmt.Errorf("the program was installed for %s and this node now has %s: install it again", in.Runtime, rt.name)
	}
	env := []string{"HOME=" + sandbox.SealedScratch, "TMPDIR=" + sandbox.SealedScratch, "LANG=C.UTF-8", "PATH=" + rt.path}
	start := sandbox.SealedApp + "/" + filepath.ToSlash(in.Start)
	argv := []string{rt.program, start}
	if in.Registry == mcppkg.PyPI {
		env = append(env, "PYTHONPATH="+sandbox.SealedApp+"/site", "PYTHONDONTWRITEBYTECODE=1", "PYTHONUNBUFFERED=1", "PYTHONNOUSERSITE=1")
		if !isScript(filepath.Join(dir, in.Start)) {
			argv = []string{start} // a compiled program in a wheel
		}
	} else {
		env = append(env, "NODE_ENV=production", "NODE_OPTIONS=--max-old-space-size=384")
	}
	for k, v := range q.Env {
		env = append(env, k+"="+v)
	}
	exits, err := mcpExits(q.Sites)
	if err != nil {
		return nil, nil, err
	}
	return &sandbox.SealedSpec{App: dir, Runtime: rt.mount, Scratch: 64 << 20, Files: 64 << 20, Dir: sandbox.SealedScratch,
		Argv: append(argv, q.Args...), Env: env}, exits, nil
}

func isScript(file string) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, 2)
	_, _ = f.Read(b)
	return string(b) == "#!"
}

func mcpExits(sites []MCPSite) ([]gate.Exit, error) {
	var out []gate.Exit
	for _, s := range sites {
		e := gate.Exit{Port: s.Port, Inside: s.Inside}
		if a, err := netip.ParseAddr(s.Host); err == nil {
			e.Addr = a
		} else {
			e.Name = strings.ToLower(s.Host)
		}
		out = append(out, e)
	}
	return out, nil
}

// sealedRunning is a program with its gate and its control group.
type sealedRunning struct {
	p     *sandbox.SealedProc
	gate  *gate.Gate
	group *sandbox.SealedGroup

	mu     sync.Mutex
	onOver func(string)
	early  string
}

// over says what to do when the program goes over a limit of the gate.
func (s *sealedRunning) over(f func(string)) {
	s.mu.Lock()
	s.onOver = f
	early := s.early
	s.mu.Unlock()
	if early != "" {
		f(early)
	}
}

func (s *sealedRunning) close() {
	s.gate.Close()
	if s.group != nil {
		if err := s.group.Remove(); err != nil {
			log.Printf("the control group of an ended program could not be removed: %v", err)
		}
	}
}

// mcpOpen starts spec in a sealed space, with its exits open.
func (n *Node) mcpOpen(spec *sandbox.SealedSpec, id string, lim sandbox.SealedLimits, exits []gate.Exit, never []netip.Addr) (*sealedRunning, error) {
	m := &n.mcp
	m.mu.Lock()
	groups, start, tweak := m.groups, m.start, m.gateOpt
	m.mu.Unlock()
	s := &sealedRunning{}
	for _, e := range exits {
		spec.Exits = append(spec.Exits, sandbox.SealedExit{Name: e.Name, Addr: e.Addr, Port: e.Port})
	}
	if start == nil {
		start = sandbox.StartSealed
		if groups == nil {
			return nil, errors.New("this node cannot seal off a program")
		}
		var err error
		if s.group, err = groups.New(id, lim); err != nil {
			return nil, fmt.Errorf("limit a program: %w", err)
		}
		spec.Group = s.group.Dir
	}
	opt := gate.Options{Never: append(ownAddrs(), never...), Over: func(why string) {
		s.mu.Lock()
		f := s.onOver
		s.early = why
		s.mu.Unlock()
		if f != nil {
			f(why)
		}
	}}
	if tweak != nil {
		tweak(&opt)
	}
	s.gate = gate.New(exits, opt)
	p, err := start(spec)
	if err != nil {
		s.close()
		return nil, err
	}
	s.p = p
	for i, l := range p.Listeners {
		s.gate.Serve(i, l)
	}
	if p.Names != nil {
		s.gate.ServeNames(p.Names, p.Addrs)
	}
	return s, nil
}

func (n *Node) mcpCall(q MCPCall) {
	m := &n.mcp
	m.mu.Lock()
	r := m.runs[q.RunID]
	if q.Cancel {
		if r != nil && r.calls[q.CallID] != nil {
			r.calls[q.CallID]()
		}
		m.mu.Unlock()
		return
	}
	if r == nil || r.run == nil || r.stopped {
		m.mu.Unlock()
		go func() { _ = n.mcpSend("mcp.reply", MCPReply{RunID: q.RunID, CallID: q.CallID, Gone: true}) }()
		return
	}
	if len(r.calls) >= 32 || r.calls[q.CallID] != nil {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.calls[q.CallID] = cancel
	run := r.run
	m.mu.Unlock()
	go func() {
		defer cancel()
		b, err := run.Call(ctx, q.Msg)
		m.mu.Lock()
		delete(r.calls, q.CallID)
		m.mu.Unlock()
		if errors.Is(err, mcprun.ErrEnded) {
			return // mcp.exit says why, and ends every call
		}
		a := MCPReply{RunID: q.RunID, CallID: q.CallID, Msg: b}
		if err != nil {
			a.Error = err.Error()
		}
		_ = n.mcpSend("mcp.reply", a)
	}()
}

func (n *Node) mcpStop(id string) {
	m := &n.mcp
	m.mu.Lock()
	var run *mcprun.Run
	if r := m.runs[id]; r != nil {
		r.stopped = true
		run = r.run
	}
	m.mu.Unlock()
	if run != nil {
		run.Stop()
	}
}

// mcpStopAll ends every run: the link is gone, the node pauses or updates, or the feature was switched off.
func (n *Node) mcpStopAll(why string) {
	m := &n.mcp
	m.mu.Lock()
	var runs []*mcprun.Run
	for _, r := range m.runs {
		r.stopped = true
		if r.run != nil {
			runs = append(runs, r.run)
		}
	}
	fetching := m.fetching
	m.mu.Unlock()
	if fetching != nil {
		fetching()
	}
	for _, r := range runs {
		if why == "" {
			r.Stop()
		} else {
			r.Fail(why)
		}
	}
}

// mcpEnd stops every run and waits until they are gone, before this program is replaced.
func (n *Node) mcpEnd() {
	n.mcpStopAll("the node restarts")
	for range 50 {
		n.mcp.mu.Lock()
		left := len(n.mcp.runs)
		if n.mcp.fetching != nil {
			left++
		}
		n.mcp.mu.Unlock()
		if left == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// ---- install ----

// mcpRT is the language runtime of this node for one registry.
type mcpRT struct {
	name    string // for the list: "python 3.12 linux/amd64"
	mount   string // host folder shown at /runtime, "" when it is part of /usr
	program string // inside the space
	path    string // PATH inside
	tool    string // npm's script, or uv, inside the space of an install
	uv      string // uv on this machine, copied for an install: its folder may hold other things
}

// errNeedsTool is a missing program that Outpost can install.
type errNeedsTool struct{ tool, text string }

func (e *errNeedsTool) Error() string { return e.text }

// mcpRuntime finds Python or Node.js. Only places that hold nothing but programs are shown to a sealed space.
func (n *Node) mcpRuntime(registry string) (*mcpRT, error) {
	tools := n.toolInventory(false)
	find := func(name string) (string, string) {
		for _, t := range tools {
			if t.Name == name && t.Path != "" {
				if p, err := filepath.EvalSymlinks(t.Path); err == nil {
					return p, t.Version
				}
			}
		}
		return "", ""
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	if registry == mcppkg.PyPI {
		py, v := find("python")
		if !strings.HasPrefix(py, "/usr/") || strings.HasPrefix(py, "/usr/local/") { // another one comes first in PATH
			if p, err := filepath.EvalSymlinks("/usr/bin/python3"); err == nil {
				probe := exec.Command(p, "-I", "--version")
				probe.Env = envNoSecrets(os.Environ())
				if b, err := probe.Output(); err == nil {
					py, v = p, string(b)
				}
			}
		}
		if py == "" {
			return nil, errors.New("this node has no Python 3: install the system's python3 package")
		}
		rt := &mcpRT{name: "python " + pyMinor(v) + " " + platform, program: py, path: "/usr/bin:/bin"}
		if !strings.HasPrefix(py, "/usr/") {
			return nil, errors.New("this node's Python is not the system's own: install the system's python3 package")
		}
		if strings.HasPrefix(py, "/usr/local/") {
			return nil, errors.New("this node's Python is in /usr/local, which is not shown to such programs: install the system's python3 package")
		}
		if uv, _ := find("uv"); uv != "" {
			rt.uv, rt.tool = uv, sandbox.SealedRuntime+"/uv"
		}
		return rt, nil
	}
	node, v := find("node")
	if node == "" {
		return nil, &errNeedsTool{"node", "this node has no Node.js, which runs programs from npm"}
	}
	major, _, _ := strings.Cut(strings.TrimPrefix(v, "v"), ".")
	rt := &mcpRT{name: "node " + major + " " + platform, program: node, path: "/usr/bin:/bin"}
	bin := filepath.Dir(node)
	prefix := filepath.Dir(bin)
	inside := func(p string) string { return p }
	managed := n.toolchainDir()
	if real, err := filepath.EvalSymlinks(managed); err == nil {
		managed = real // node is a path without links, and the data folder may be reached through one
	}
	switch {
	case bin == "/usr/bin":
	case filepath.Base(bin) == "bin" && (prefix == "/usr/local" || strings.HasPrefix(prefix, "/opt/") || strings.HasPrefix(prefix, managed+"/")):
		rt.mount = prefix
		inside = func(p string) string { return sandbox.SealedRuntime + strings.TrimPrefix(p, prefix) }
		rt.program, rt.path = inside(node), sandbox.SealedRuntime+"/bin:/usr/bin:/bin"
	default:
		return nil, &errNeedsTool{"node", "this node's Node.js is in a folder that may hold other things, so it is not shown to such programs"}
	}
	if npm, err := filepath.EvalSymlinks(filepath.Join(bin, "npm")); err == nil && strings.HasPrefix(npm, prefix+"/") {
		rt.tool = inside(npm)
	}
	return rt, nil
}

func (n *Node) mcpInstall(q MCPInstall) MCPInstallStatus {
	fail := func(err error, detail string) MCPInstallStatus {
		st := MCPInstallStatus{Error: err.Error(), Detail: detail}
		if t := (*errNeedsTool)(nil); errors.As(err, &t) {
			st.Tool = t.tool
		}
		return st
	}
	if err := n.mcpAllowed(); err != nil {
		return fail(err, "")
	}
	if netguard.On() {
		return fail(errors.New("local-only mode is on, so nothing can be fetched"), "")
	}
	if q.Program == nil || len(q.Program.Env) > 0 {
		return fail(errors.New("unreadable request"), "")
	}
	if err := q.Program.Check(); err != nil {
		return fail(err, "")
	}
	m := &n.mcp
	m.installMu.Lock()
	defer m.installMu.Unlock()
	rt, err := n.mcpRuntime(q.Program.Registry)
	if err != nil {
		return fail(err, "")
	}
	if want := q.Program.Python; want != "" && !strings.HasPrefix(rt.name, "python "+want+" ") {
		return fail(fmt.Errorf("it asks for Python %s and this node has %s", want, rt.name), "")
	}
	if rt.tool == "" && m.fetch == nil {
		if q.Program.Registry == mcppkg.NPM {
			return fail(&errNeedsTool{"node", "this node has Node.js but no npm, which fetches the packages"}, "")
		}
		return fail(&errNeedsTool{"uv", "this node has no uv, which fetches packages from PyPI"}, "")
	}
	final := ""
	if q.Lock != nil {
		if q.Lock.Registry != q.Program.Registry || q.Lock.Runtime != rt.name {
			return fail(fmt.Errorf("the list was made for %s and this node has %s: look up the versions again", q.Lock.Runtime, rt.name), "")
		}
		final = filepath.Join(n.mcpDir(), q.Lock.ID())
		var in mcpInstalled
		if b, err := os.ReadFile(final + ".json"); err == nil && json.Unmarshal(b, &in) == nil {
			return MCPInstallStatus{Runtime: rt.name, Bytes: in.Bytes}
		}
	}
	if err := os.MkdirAll(n.mcpDir(), 0o700); err != nil {
		return fail(err, "")
	}
	if free := diskLeft(n.mcpDir()); free > 0 && free < 2*mcpInstallMax { // 0 is "not known", as everywhere else: not a reason to refuse
		return fail(errors.New("this node has less than 1 GB of free space"), "")
	}
	stage, err := os.MkdirTemp(n.mcpDir(), "new-")
	if err != nil {
		return fail(err, "")
	}
	defer os.RemoveAll(stage)
	out := filepath.Join(stage, "out")
	if err := os.Mkdir(out, 0o700); err != nil {
		return fail(err, "")
	}
	spec, result, err := mcpInstallSpec(rt, q, out)
	if err != nil {
		return fail(err, "")
	}
	spec.Env = append(spec.Env, m.extra...)
	if rt.uv != "" {
		spec.Runtime = filepath.Join(stage, "tool")
		if err := errors.Join(os.Mkdir(spec.Runtime, 0o700), copyFile(rt.uv, filepath.Join(spec.Runtime, "uv"), 0o700)); err != nil {
			return fail(err, "")
		}
	}
	exits := []gate.Exit{{Name: "registry.npmjs.org", Port: 443}}
	if q.Program.Registry == mcppkg.PyPI {
		exits = []gate.Exit{{Name: "pypi.org", Port: 443}, {Name: "files.pythonhosted.org", Port: 443}}
	}
	if m.fetch != nil {
		if err := m.fetch(q, out); err != nil {
			return fail(err, "")
		}
	} else if text, err := n.mcpFetch(spec, exits, out); err != nil {
		return fail(err, text)
	}
	if q.Lock == nil {
		b, err := readPlain(filepath.Join(out, result), 2<<20)
		if err != nil {
			return fail(errors.New("the packages it needs could not be worked out"), "")
		}
		return MCPInstallStatus{Runtime: rt.name, File: b}
	}
	for _, d := range []string{".cache", ".home"} {
		_ = os.RemoveAll(filepath.Join(out, d))
	}
	size, err := mcpTidy(out)
	if err != nil {
		return fail(err, "")
	}
	in := mcpInstalled{Registry: q.Lock.Registry, Runtime: rt.name, Start: q.Lock.Start, Bytes: size}
	if in.Registry == mcppkg.PyPI {
		if in.Start, err = pyStart(out, q.Program); err != nil {
			return fail(err, "")
		}
	}
	if st, err := os.Lstat(filepath.Join(out, in.Start)); err != nil || !st.Mode().IsRegular() || !filepath.IsLocal(in.Start) {
		return fail(errors.New("the package does not hold the program it names"), "")
	}
	_ = os.RemoveAll(final) // a folder without its .json is half a removal
	if err := os.Rename(out, final); err != nil {
		return fail(err, "")
	}
	b, _ := json.Marshal(in)
	if err := writeFileAtomic(final+".json", b, 0o600); err != nil {
		return fail(err, "")
	}
	return MCPInstallStatus{Runtime: rt.name, Bytes: size}
}

// readPlain reads a file that a hostile program may have written: no links, no pipes, no more than max.
func readPlain(file string, max int64) ([]byte, error) {
	st, err := os.Lstat(file)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > max {
		return nil, errors.New("not a plain file of a sensible size")
	}
	return os.ReadFile(file)
}

// mcpInstallSpec prepares out and says what to run; result is the file that then holds the list.
func mcpInstallSpec(rt *mcpRT, q MCPInstall, out string) (*sandbox.SealedSpec, string, error) {
	const o = sandbox.SealedOut
	write := func(name string, b []byte) error { return os.WriteFile(filepath.Join(out, name), b, 0o600) }
	s := &sandbox.SealedSpec{Out: out, Runtime: rt.mount, Scratch: 64 << 20, Files: mcpInstallFile, Dir: o,
		Env: []string{"HOME=" + o + "/.home", "TMPDIR=" + sandbox.SealedScratch, "LANG=C.UTF-8", "PATH=" + rt.path}}
	before := q.Before.UTC().Format(time.RFC3339)
	if q.Program.Registry == mcppkg.NPM {
		s.Env = append(s.Env, "NODE_OPTIONS=--max-old-space-size=640", "npm_config_update_notifier=false")
		s.Argv = []string{rt.program, rt.tool, "ci", "--omit=dev"}
		if q.Lock == nil {
			v := q.Program.Version
			if v == "" {
				v = "*"
			}
			b, _ := json.Marshal(map[string]any{"name": "sealed", "version": "1.0.0", "private": true, "dependencies": map[string]string{q.Program.Package: v}})
			if err := write("package.json", b); err != nil {
				return nil, "", err
			}
			s.Argv = []string{rt.program, rt.tool, "install", "--package-lock-only", "--before", before}
		} else if err := errors.Join(write("package.json", q.Lock.PackageJSON()), write("package-lock.json", q.Lock.Files)); err != nil {
			return nil, "", err
		}
		s.Argv = append(s.Argv, "--ignore-scripts", "--no-audit", "--no-fund", "--loglevel=error", "--registry=https://registry.npmjs.org/", "--cache="+o+"/.cache")
		return s, "package-lock.json", nil
	}
	s.Env = append(s.Env, "UV_CACHE_DIR="+o+"/.cache", "UV_LINK_MODE=copy", "UV_NO_CONFIG=1", "UV_PYTHON_DOWNLOADS=never", "UV_NO_PROGRESS=1", "UV_CONCURRENT_DOWNLOADS=8")
	common := []string{"--quiet", "--only-binary", ":all:", "--python", rt.program, "--default-index", "https://pypi.org/simple"}
	if q.Lock == nil {
		want := q.Program.Package
		if q.Program.Version != "" {
			want += "==" + q.Program.Version
		}
		s.Argv = append([]string{rt.tool, "pip", "compile", "in.txt", "-o", "list.txt", "--generate-hashes", "--no-header", "--no-annotate", "--exclude-newer", before}, common...)
		return s, "list.txt", write("in.txt", []byte(want+"\n"))
	}
	s.Argv = append([]string{rt.tool, "pip", "install", "--target", o + "/site", "--require-hashes", "--no-deps", "-r", "list.txt"}, common...)
	return s, "", write("list.txt", q.Lock.Files)
}

// mcpFetch runs an install step in a sealed space. The text is what it printed, for an error.
func (n *Node) mcpFetch(spec *sandbox.SealedSpec, exits []gate.Exit, out string) (string, error) {
	sp, err := n.mcpOpen(spec, "install"+randHex(8), mcpInstallLimits, exits, nil)
	if err != nil {
		return "", err
	}
	var mu sync.Mutex
	why := ""
	kill := func(reason string) {
		mu.Lock()
		if why == "" {
			why = reason
		}
		mu.Unlock()
		sp.p.Kill()
	}
	sp.over(kill)
	n.mcp.mu.Lock()
	n.mcp.fetching = func() { kill("it was stopped") }
	n.mcp.mu.Unlock()
	defer func() {
		n.mcp.mu.Lock()
		n.mcp.fetching = nil
		n.mcp.mu.Unlock()
	}()
	if err := n.mcpAllowed(); err != nil { // changed while it was being prepared
		kill(err.Error())
	}
	sp.p.Stdin.Close()
	text := make(chan string, 2)
	for _, r := range []interface{ Read([]byte) (int, error) }{sp.p.Stdout, sp.p.Stderr} {
		go func() {
			var t tailText
			buf := make([]byte, 8<<10)
			for {
				k, err := r.Read(buf)
				t.add(buf[:k])
				if err != nil {
					text <- t.String()
					return
				}
			}
		}()
	}
	done := make(chan struct{})
	go func() { // the size of each file is limited in the space, their sum only here
		t := time.NewTicker(time.Second)
		defer t.Stop()
		end := time.After(mcpInstallTime)
		for {
			select {
			case <-done:
				return
			case <-end:
				kill(fmt.Sprintf("it took longer than %d minutes", int(mcpInstallTime.Minutes())))
			case <-t.C:
				if treeSize(out) > mcpInstallMax {
					kill(fmt.Sprintf("it is larger than %d MB", mcpInstallMax>>20))
				}
			}
		}
	}()
	code := sp.p.Wait()
	close(done)
	said := strings.TrimSpace(<-text + "\n" + <-text)
	sp.p.Stdout.Close()
	sp.p.Stderr.Close()
	if sp.group != nil && sp.group.OutOfMemory() {
		kill("it needed too much memory")
	}
	sp.close()
	mu.Lock()
	defer mu.Unlock()
	if why != "" {
		return said, errors.New("the packages were not fetched: " + why)
	}
	if code != 0 {
		return said, errors.New("the packages could not be fetched")
	}
	return said, nil
}

// tailText keeps the last 4 KB of what a program printed, as plain text.
type tailText struct{ b []byte }

func (t *tailText) add(p []byte) {
	t.b = append(t.b, p...)
	if n := len(t.b) - 4<<10; n > 0 {
		t.b = append(t.b[:0], t.b[n:]...)
	}
}

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

func (t *tailText) String() string {
	return strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' || r == 0x7f {
			return -1
		}
		return r
	}, ansiRE.ReplaceAllString(string(t.b), ""))
}

func treeSize(dir string) (sum int64) {
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil {
			sum += 512 // a million empty files are not free
			if st, err := d.Info(); err == nil && st.Mode().IsRegular() {
				sum += st.Size()
			}
		}
		return nil
	})
	return sum
}

// mcpTidy checks what an install left: plain files and folders stay, links go (npm makes some for commands,
// which are started by file here), anything else is refused. Nothing is running in the folder any more.
func mcpTidy(dir string) (int64, error) {
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case st.Mode()&fs.ModeSymlink != 0:
			return os.Remove(p)
		case st.IsDir():
			return os.Chmod(p, 0o700)
		case st.Mode().IsRegular():
			return os.Chmod(p, 0o600|st.Mode().Perm()&0o100)
		}
		return errors.New("the packages hold something that is neither a file nor a folder")
	})
	if err != nil {
		return 0, err
	}
	size := treeSize(dir)
	if size > mcpInstallMax {
		return 0, fmt.Errorf("it is larger than %d MB", mcpInstallMax>>20)
	}
	return size, nil
}

// pyStart finds the command of a Python package: the one asked for, the one named like it, or its only one.
func pyStart(out string, p *mcppkg.Program) (string, error) {
	infos, _ := filepath.Glob(filepath.Join(out, "site", "*.dist-info"))
	var cmds []string
	for _, d := range infos {
		name, _, _ := strings.Cut(filepath.Base(d), "-")
		if mcppkg.PyName(name) != mcppkg.PyName(p.Package) {
			continue
		}
		b, _ := readPlain(filepath.Join(d, "entry_points.txt"), 256<<10)
		in := false
		for l := range strings.Lines(string(b)) {
			l = strings.TrimSpace(l)
			if strings.HasPrefix(l, "[") {
				in = l == "[console_scripts]"
			} else if k, _, ok := strings.Cut(l, "="); ok && in {
				cmds = append(cmds, strings.TrimSpace(k))
			}
		}
	}
	want := p.Command
	if want == "" {
		want = p.Package
	}
	pick := ""
	for _, c := range cmds {
		if c == want || p.Command == "" && mcppkg.PyName(c) == mcppkg.PyName(want) {
			pick = c
		}
	}
	if pick == "" && p.Command == "" && len(cmds) == 1 {
		pick = cmds[0]
	}
	if pick == "" { // a compiled program has no entry point, only its file
		pick = want
	}
	if pick != filepath.Base(pick) || pick == "." || pick == ".." {
		return "", errors.New("the package has an odd name for its program")
	}
	rel := filepath.Join("site", "bin", pick)
	if st, err := os.Lstat(filepath.Join(out, rel)); err != nil || !st.Mode().IsRegular() {
		if len(cmds) > 0 {
			return "", fmt.Errorf("the package has no program named %s; it has: %s", want, strings.Join(cmds[:min(len(cmds), 10)], ", "))
		}
		return "", fmt.Errorf("the package has no program named %s", want)
	}
	return rel, nil
}

// mcpKeep deletes installed programs that no connector uses any more.
func (n *Node) mcpKeep(keep []string) {
	n.mcp.installMu.Lock()
	defer n.mcp.installMu.Unlock()
	all, _ := os.ReadDir(n.mcpDir())
	for _, e := range all {
		id := strings.TrimSuffix(e.Name(), ".json")
		if slices.Contains(keep, id) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(n.mcpDir(), e.Name()))
	}
}
