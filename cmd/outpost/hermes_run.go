package main

// Running one account's Hermes, sealed off (hermes.go says why). The controller asks systemd for a unit of its own per
// account (outpost-hermes-N), because the controller itself may not become another account or mount anything
// (controllerHardening). In the unit:
//
//   - the root folder is the unpacked image, read-only; of this machine's files it sees its own home folder, a folder
//     with the controller's sockets, and the Outpost program;
//   - it runs as an account number of its own that no other program on the machine has, with no rights and no way to get some;
//   - it has no network, only its own loopback. Everything goes through the sockets below, which belong to one account:
//     so what comes in over one is that account's, and Hermes holds no key of Outpost's that could leak.
//
// Hermes runs commands that a model thought up after reading web pages. All of it counts as untrusted.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"outpost/internal/gate"
	"outpost/internal/netguard"
)

const (
	hermesUIDBase   = 1_900_000_000 // above the ranges that systemd, containers and people's accounts use
	hermesMemory    = "3G"
	hermesTasks     = 1024
	hermesStartWait = 5 * time.Minute                   // from the unit's start until the web page answers
	hermesAPIConns  = 24                                // connections to the models and MCP at once, per account
	hermesAPIBody   = 8 << 20                           // the largest request there
	hermesMaxHome   = 20 << 30                          // an account's Hermes that keeps more is stopped
	hermesNetConns  = 256                               // connections to the internet at once, per account
	hermesLowDisk   = 2 << 30                           // with less free than this every Hermes is stopped: the controller needs the rest
	hermesPublicURL = "https://hermes.outpost.internal" // what every Hermes takes for its address, whatever name the person used

	// hermesBoxFormat goes up when a box that an older Outpost started must be started again: other sockets, other rules
	// for the unit, other settings. Without a change a box runs on through an update of Outpost.
	hermesBoxFormat = "1"
)

func hermesVersions(dir string) string      { return filepath.Join(dir, "versions") }
func hermesHome(dir string, n int) string   { return filepath.Join(dir, "home", strconv.Itoa(n)) }
func hermesBoxDir(dir string, n int) string { return filepath.Join(dir, "box", strconv.Itoa(n)) }
func hermesUnit(n int) string               { return "outpost-hermes-" + strconv.Itoa(n) + ".service" }

// hermesHost is what this machine does for hermes_run.go.
type hermesHost interface {
	missing() string // why Hermes cannot run here, "" when it can
	start(unit string, props []string, program ...string) error
	stop(unit string) error
	active(unit string) (bool, error)
	lastWords(unit string) string // the end of its log
	own(path string, uid int) error
	ownIn(r *os.Root, name string, uid int) error // the same for something in a folder that the box can write to
}

type systemdHost struct{}

func (systemdHost) missing() string {
	switch {
	case runtime.GOOS != "linux":
		return "Hermes needs a controller that runs on Linux."
	case runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64":
		return "There is no Hermes for this controller's processor."
	case inContainer():
		return "Hermes needs a controller that is installed on the machine itself. This one runs in a container."
	case os.Getuid() != 0 || !runsAsControllerService():
		return "Hermes needs a controller that was installed as a service (sudo outpost install controller)."
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return "Hermes needs the program systemd-run on the controller, which was not found."
	}
	return ""
}

func (systemdHost) run(wait time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = childWaitDelay
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		return text, fmt.Errorf("%s: %v: %s", name, err, shortText(text, 300))
	}
	return text, nil
}

func (s systemdHost) start(unit string, props []string, program ...string) error {
	args := []string{"--quiet", "--collect", "--unit=" + unit, "--description=Hermes for one Outpost account"}
	for _, p := range props {
		args = append(args, "--property="+p)
	}
	_, err := s.run(30*time.Second, "systemd-run", append(append(args, "--"), program...)...)
	return err
}

func (s systemdHost) stop(unit string) error {
	if on, err := s.active(unit); err == nil && !on {
		return nil
	}
	_, err := s.run(90*time.Second, "systemctl", "stop", unit)
	return err
}

func (s systemdHost) active(unit string) (bool, error) {
	out, err := s.run(15*time.Second, "systemctl", "show", "--property=ActiveState", "--value", unit)
	return out == "active" || out == "activating" || out == "deactivating" || out == "reloading", err
}

func (s systemdHost) lastWords(unit string) string {
	out, err := s.run(15*time.Second, "journalctl", "--unit="+unit, "--lines=6", "--output=cat", "--no-pager")
	if err != nil {
		return ""
	}
	return shortText(out, 600)
}

func (systemdHost) own(path string, uid int) error { return os.Chown(path, uid, uid) }

func (systemdHost) ownIn(r *os.Root, name string, uid int) error { return r.Lchown(name, uid, uid) }

// hermesProps are the rules of a box's unit.
//
// It is not tied to the controller's service: a restart of that, as for every update of Outpost, would end what Hermes is
// doing. When the controller stays away the box ends itself (hermesAlone).
func hermesProps(rootfs, home, box, self string) []string {
	return []string{
		"Type=exec", "UMask=0077",
		"RootDirectory=" + rootfs, "MountAPIVFS=yes",
		"BindPaths=" + home + ":/opt/data",
		"BindReadOnlyPaths=" + box + ":" + hermesSockets + " " + self + ":/outpost " + filepath.Join(box, "passwd") + ":/etc/passwd " + filepath.Join(box, "group") + ":/etc/group",
		"ProtectSystem=strict", "ReadWritePaths=/opt/data", "PrivateTmp=yes", "PrivateDevices=yes", "TemporaryFileSystem=/dev/shm:size=512M,mode=1777,nosuid,nodev /dev/hugepages:ro", // systemd shares the machine's own
		"DevicePolicy=closed", "PrivateNetwork=yes", "PrivateIPC=yes",
		"CapabilityBoundingSet=CAP_SETUID CAP_SETGID", "AmbientCapabilities=", // for hermesBecome, which gives both up
		"NoNewPrivileges=yes", "RestrictSUIDSGID=yes", "RestrictNamespaces=yes",
		"ProtectProc=invisible", "ProtectKernelTunables=yes", "ProtectKernelModules=yes", "ProtectKernelLogs=yes",
		"ProtectControlGroups=yes", "ProtectClock=yes", "ProtectHostname=yes", "LockPersonality=yes", "RestrictRealtime=yes",
		"RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK", "KeyringMode=private", "RemoveIPC=yes",
		"SystemCallArchitectures=native", "SystemCallFilter=@system-service", "SystemCallFilter=~@privileged @resources @keyring io_uring_setup io_uring_enter io_uring_register userfaultfd", "SystemCallFilter=setuid setgid setgroups", "SystemCallErrorNumber=EPERM",
		"MemoryMax=" + hermesMemory, "TasksMax=" + strconv.Itoa(hermesTasks), "CPUWeight=30", "IOWeight=30", "LimitCORE=0", "LimitNOFILE=65536",
		"OOMPolicy=continue", "OOMScoreAdjust=500", "KillMode=control-group", "TimeoutStopSec=30",
	}
}

// hermesBox is one running Hermes, as the controller sees it.
type hermesBox struct {
	uid     string // the Outpost account; "" for the trial of a new version
	n       int
	version string
	token   string

	mu    sync.Mutex
	state string // starting, running, failed
	err   string
	again time.Time // failed: not started before this, unless somebody opens it
	fails int

	lns   []net.Listener
	conns chan net.Conn // connections of the box that wait for a request to its web page
	web   *http.Transport
	quit  chan struct{}
	once  sync.Once
}

func newHermesBox(uid string, n int, token string) *hermesBox {
	b := &hermesBox{uid: uid, n: n, token: token, state: "starting", quit: make(chan struct{}), conns: make(chan net.Conn)}
	b.web = &http.Transport{DialContext: b.dialWeb, ResponseHeaderTimeout: 10 * time.Minute, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second}
	return b
}

func (b *hermesBox) stateNow() (string, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state, b.err
}

func (b *hermesBox) set(state, err string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state, b.err = state, err
}

// close ends this side of the box. The unit is stopped by its caller.
func (b *hermesBox) close() {
	b.once.Do(func() {
		close(b.quit)
		for _, ln := range b.lns {
			ln.Close()
		}
		b.web.CloseIdleConnections()
	})
}

// hermesManaged is Hermes's managed settings: they win over what is set inside it, so it always thinks with the models of
// this cluster and always has Outpost's tools. JSON is YAML too.
func hermesManaged() []byte {
	base := "http://127.0.0.1:" + strconv.Itoa(hermesAPIPort)
	b, _ := json.MarshalIndent(map[string]any{
		"model":       map[string]any{"provider": "custom:outpost", "default": "auto", "api_mode": "chat_completions", "context_length": hermesMinCtx},
		"providers":   map[string]any{"outpost": map[string]any{"name": "outpost", "api": base + "/v1", "key_env": "OUTPOST_KEY", "api_mode": "chat_completions", "default_model": "auto"}},
		"mcp_servers": map[string]any{"outpost": map[string]any{"url": base + "/mcp"}},
		"webapp":      map[string]any{"enabled": true, "host": "127.0.0.1", "port": hermesWebPort, "public_url": hermesPublicURL},
		"telemetry":   map[string]any{"shared_metrics": map[string]any{"enabled": false}},
	}, "", "  ")
	return b
}

// hermesSkill tells Hermes when to hand work on. It is written at every start, so a newer Outpost can improve it.
const hermesSkill = `---
name: outpost
description: Hand work to the Outpost cluster this Hermes belongs to - coding jobs, second opinions, bulk text work, several jobs at once
---
This Hermes runs inside Outpost, which has other machines with their own models. The tools of the MCP server "outpost" send work there; Outpost picks the machine.

- A coding job with more than one file, or anything that should be built and tested: start_task with the whole request, then task_status until it is done, answer_task when it asks something, get_files for the result. A plan may wait for the person's approval in Outpost: tell them, with the link the tool gives.
- Several independent pieces of work, a review or a second opinion: start_chat for each, so that they run side by side, then chat_reply for each answer.
- One short question: ask_local_model.
- list_models and cluster_status show what is loaded and what is busy.

Those machines cannot see your files: put everything they need into the request. Do small things yourself.
`

// hermesLaunchFor is what runs in the box and with which environment.
func hermesLaunchFor(v *hermesVersion, token string) hermesLaunch {
	env := slices.DeleteFunc(slices.Clone(v.Env), func(e string) bool { return strings.HasPrefix(e, "HERMES_DASHBOARD_") })
	proxy := "http://127.0.0.1:" + strconv.Itoa(hermesNetPort)
	const direct = "127.0.0.1,localhost,::1"
	env = append(env, "HOME=/opt/data", "HERMES_HOME=/opt/data", "HERMES_MANAGED_DIR="+hermesSockets+"/managed", "USER=hermes", "LOGNAME=hermes", "SHELL=/bin/bash",
		"HERMES_DASHBOARD_SESSION_TOKEN="+token, "OUTPOST_KEY=not-needed", "XDG_RUNTIME_DIR=/tmp/hermes-runtime", "TERM=xterm-256color", "LANG=C.UTF-8",
		"HTTP_PROXY="+proxy, "HTTPS_PROXY="+proxy, "http_proxy="+proxy, "https_proxy="+proxy, "NO_PROXY="+direct, "no_proxy="+direct, "NODE_USE_ENV_PROXY=1")
	return hermesLaunch{Args: []string{"/opt/hermes/.venv/bin/hermes", "gateway", "run"}, Env: env, Dir: "/opt/data"}
}

// prepareBox makes the box's folders. The home folder belongs to the box; everything else is only for it to read.
func (h *hermes) prepareBox(b *hermesBox) error {
	home, box, uid := hermesHome(h.dir, b.n), hermesBoxDir(h.dir, b.n), hermesUIDBase+b.n
	if err := errors.Join(os.MkdirAll(home, 0o700), os.MkdirAll(filepath.Join(box, "managed"), 0o755)); err != nil {
		return err
	}
	acct := fmt.Sprintf("root:x:0:0:root:/root:/bin/sh\nhermes:x:%d:%d:Hermes:/opt/data:/bin/bash\n", uid, uid)
	err := errors.Join(
		h.host.own(home, uid), os.Chmod(home, 0o700),
		os.WriteFile(filepath.Join(box, "passwd"), []byte(acct), 0o644),
		os.WriteFile(filepath.Join(box, "group"), fmt.Appendf(nil, "root:x:0:\nhermes:x:%d:\n", uid), 0o644),
		os.WriteFile(filepath.Join(box, "managed", "config.yaml"), hermesManaged(), 0o644),
	)
	if err != nil {
		return err
	}
	return h.writeSkill(home, uid)
}

// writeSkill puts the skill in the home folder, which belongs to the box: through os.Root, because a link in there may
// lead anywhere.
func (h *hermes) writeSkill(home string, uid int) error {
	r, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, d := range []string{"skills", "skills/outpost"} {
		if err := r.Mkdir(d, 0o755); err == nil {
			_ = h.host.ownIn(r, d, uid)
		}
	}
	const name = "skills/outpost/SKILL.md"
	_ = r.Remove(name)
	f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil { // the person made something else of it: their choice
		return nil
	}
	_, err = f.WriteString(hermesSkill)
	return errors.Join(err, f.Close(), h.host.ownIn(r, name, uid))
}

// openBox makes the controller's side of a box: the three sockets and who answers on them.
func (c *Controller) openBox(b *hermesBox, v *hermesVersion) error {
	h := &c.herm
	box := hermesBoxDir(h.dir, b.n)
	listen := func(name string) (net.Listener, error) {
		p := filepath.Join(box, name)
		_ = os.Remove(p)
		ln, err := net.Listen("unix", p)
		if err != nil {
			return nil, err
		}
		b.lns = append(b.lns, ln)
		return ln, os.Chmod(p, 0o666) // the folders above are root's alone; the box sees only this one
	}
	api, err1 := listen("api.sock")
	out, err2 := listen("net.sock")
	web, err3 := listen("web.sock")
	if err := errors.Join(err1, err2, err3); err != nil {
		b.close()
		return err
	}
	srv := &http.Server{Handler: c.crashGuard(c.hermesAPI(b, v)), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() { _ = srv.Serve(fewConns{api, make(chan struct{}, hermesAPIConns)}) }()
	go func() { <-b.quit; srv.Close() }()
	go b.serveNet(out)
	go b.takeWeb(web)
	return nil
}

// hermesAPI answers what a box asks of the controller: how to start, the models, and the MCP server. All of it as the
// box's account, which is looked up anew for each request; what a request says about itself is dropped.
func (c *Controller) hermesAPI(b *hermesBox, v *hermesVersion) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /start", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, hermesLaunchFor(v, b.token)) })
	mux.HandleFunc("GET /v1/models", c.authAPI(c.handleV1Models))
	mux.HandleFunc("GET /v1/models/{id...}", c.authAPI(c.handleV1Model))
	mux.HandleFunc("POST /v1/chat/completions", c.authAPI(c.handleV1Chat))
	mux.HandleFunc("POST /v1/embeddings", c.authAPI(c.handleV1Embeddings))
	c.mcpRoutes(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read whole and in time: a box could otherwise have the controller hold many large requests for good.
		ctl := http.NewResponseController(w)
		_ = ctl.SetReadDeadline(time.Now().Add(time.Minute))
		r.Body = http.MaxBytesReader(w, r.Body, hermesAPIBody)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "the request is larger than " + humanBytes(hermesAPIBody) + " or did not arrive in time"})
			return
		}
		_ = ctl.SetReadDeadline(time.Time{})
		r.Body = io.NopCloser(bytes.NewReader(body))
		for _, k := range []string{"Authorization", "X-Api-Key", "Cookie", "X-Forwarded-For", "X-Forwarded-Host"} {
			r.Header.Del(k)
		}
		r.RemoteAddr = "127.0.0.1:0" // a socket has none
		ctx := context.WithValue(r.Context(), hermesUserKey{}, b.uid)
		mux.ServeHTTP(w, r.WithContext(context.WithValue(ctx, minCtxKey{}, hermesMinCtx)))
	})
}

type (
	hermesUserKey struct{}
	minCtxKey     struct{}
)

// hermesUserLocked is the active account whose Hermes made this request, nil for every other request. Nothing that comes
// over the network can carry the key. c.mu must be held.
func (c *Controller) hermesUserLocked(r *http.Request) *User {
	if id, ok := r.Context().Value(hermesUserKey{}).(string); ok && id != "" {
		return c.activeUserLocked(id)
	}
	return nil
}

// takeWeb hands the connections that wait at web.sock to dialWeb.
func (b *hermesBox) takeWeb(ln net.Listener) {
	turns := make(chan struct{}, 4*hermesWebWaits) // a box that dials without end holds this many at most
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		select {
		case turns <- struct{}{}:
		default:
			conn.Close()
			continue
		}
		go func() {
			defer func() { <-turns }()
			select {
			case b.conns <- conn:
			case <-b.quit:
				conn.Close()
			}
		}()
	}
}

func (b *hermesBox) dialWeb(ctx context.Context, _, _ string) (net.Conn, error) {
	wait := time.NewTimer(10 * time.Second)
	defer wait.Stop()
	select {
	case conn := <-b.conns:
		return conn, nil
	case <-b.quit:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-wait.C:
	}
	return nil, errors.New("Hermes does not answer")
}

// ---- the way to the internet ----

// serveNet is an HTTP proxy that connects to public addresses only: no address of this machine or its networks, whatever
// name led there, and nothing at all in local-only mode.
func (b *hermesBox) serveNet(ln net.Listener) {
	dial := (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		return hermesMayReach(ap)
	}}).DialContext
	turns := make(chan struct{}, hermesNetConns)
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		select {
		case turns <- struct{}{}:
		default:
			conn.Close()
			continue
		}
		go func() {
			defer func() { <-turns }()
			gone := make(chan struct{})
			defer close(gone)
			go func() { // everything ends with the box, and when local-only mode is switched on
				t := time.NewTicker(5 * time.Second)
				defer t.Stop()
				for !netguard.On() {
					select {
					case <-t.C:
						continue
					case <-b.quit:
					case <-gone:
						return
					}
					break
				}
				conn.Close()
			}()
			hermesProxy(conn, dial)
		}()
	}
}

// hermesMayReach is a variable for the tests, which have only this machine to connect to.
var hermesMayReach = func(to netip.AddrPort) error {
	if !slices.Contains([]uint16{80, 443, 8080, 8443}, to.Port()) {
		return fmt.Errorf("port %d is not for web pages", to.Port())
	}
	return gate.Public(to.Addr())
}

func hermesProxy(conn net.Conn, dial func(ctx context.Context, network, addr string) (net.Conn, error)) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	head := &io.LimitedReader{R: conn, N: 64 << 10} // the request's first lines; what follows has no limit
	br := bufio.NewReader(head)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	head.N = 1 << 62
	_ = conn.SetReadDeadline(time.Time{})
	refuse := func(code int, why string) {
		fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Type: text/plain\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", code, http.StatusText(code), len(why), why)
	}
	if req.Method != http.MethodConnect { // plain http: one request per connection
		if req.URL.Scheme != "http" || req.URL.Host == "" {
			refuse(400, "not a request for a proxy")
			return
		}
		for _, k := range []string{"Proxy-Connection", "Proxy-Authorization", "Connection", "Upgrade"} {
			req.Header.Del(k)
		}
		res, err := (&http.Transport{DialContext: dial, DisableKeepAlives: true, DisableCompression: true, ResponseHeaderTimeout: 2 * time.Minute}).RoundTrip(req)
		if err != nil {
			refuse(502, "Outpost did not connect: "+explainErr(err))
			return
		}
		defer res.Body.Close()
		res.Close = true
		_ = res.Write(conn)
		return
	}
	if _, _, err := net.SplitHostPort(req.Host); err != nil {
		refuse(400, "no port")
		return
	}
	out, err := dial(context.Background(), "tcp", req.Host)
	if err != nil {
		refuse(502, "Outpost did not connect: "+explainErr(err))
		return
	}
	if _, err := io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
		out.Close()
		return
	}
	if n := br.Buffered(); n > 0 { // sent without waiting for the answer
		early, _ := br.Peek(n)
		if _, err := out.Write(early); err != nil {
			out.Close()
			return
		}
	}
	joinConns(conn, out)
}

// fewConns is a listener that holds a limited number of connections open: a program in a box must not be able to use
// up the controller's.
type fewConns struct {
	net.Listener
	turns chan struct{}
}

type fewConn struct {
	net.Conn
	once sync.Once
	free func()
}

func (l fewConns) Accept() (net.Conn, error) {
	l.turns <- struct{}{}
	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.turns
		return nil, err
	}
	return &fewConn{Conn: conn, free: func() { <-l.turns }}, nil
}

func (c *fewConn) Close() error {
	c.once.Do(c.free)
	return c.Conn.Close()
}

// ---- starting and stopping ----

// hermesStart starts an account's Hermes unless it runs, and returns its box at once; it is ready when its state is
// "running". now: somebody waits for it, so an earlier failure does not hold it back.
func (c *Controller) hermesStart(uid string, now bool) (*hermesBox, error) {
	h := &c.herm
	h.turn.Lock()
	defer h.turn.Unlock()
	if c.currentUser(uid) == nil {
		return nil, errors.New("this account is switched off or gone")
	}
	h.mu.Lock()
	if b := h.boxes[uid]; b != nil {
		b.mu.Lock()
		keep := b.state != "failed" || !now && time.Now().Before(b.again)
		b.mu.Unlock()
		if keep {
			h.mu.Unlock()
			return b, nil
		}
	}
	old, v := h.boxes[uid], h.st.Version
	if !h.st.On || v == nil {
		h.mu.Unlock()
		return nil, errors.New("Hermes is off")
	}
	a, err := h.accountLocked(uid)
	size := h.sizes[uid]
	h.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if size > hermesMaxHome {
		return nil, fmt.Errorf("this Hermes keeps %s of files, more than the %s it may. An admin can delete its data under Settings → Integrations", humanBytes(size), humanBytes(hermesMaxHome))
	}
	if diskFree(h.dir) < hermesLowDisk {
		return nil, errors.New("the controller's disk is nearly full, so Hermes is not started")
	}
	b := newHermesBox(uid, a.N, a.Token)
	if old != nil {
		old.mu.Lock()
		b.fails = old.fails
		old.mu.Unlock()
		old.close()
	}
	h.mu.Lock()
	h.boxes[uid] = b
	h.mu.Unlock()
	if err := c.launchBox(b, v); err != nil {
		b.failed(err.Error())
		return b, nil
	}
	return b, nil
}

// launchBox brings a box up and has it watched until it is ready. A unit of the same version that already runs (the
// controller was updated or restarted) is taken over as it is.
func (c *Controller) launchBox(b *hermesBox, v *hermesVersion) error {
	h := &c.herm
	b.version = v.ID
	if err := h.prepareBox(b); err != nil {
		return err
	}
	unit, mark := hermesUnit(b.n), filepath.Join(hermesBoxDir(h.dir, b.n), "version")
	runs, err := h.host.active(unit)
	if err != nil {
		return err
	}
	if was, err := os.ReadFile(mark); runs && (err != nil || string(was) != v.ID+" "+hermesBoxFormat) {
		if err := h.host.stop(unit); err != nil {
			return err
		}
		runs = false
	}
	if err := c.openBox(b, v); err != nil {
		return err
	}
	if !runs {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		if err := os.WriteFile(mark, []byte(v.ID+" "+hermesBoxFormat), 0o644); err != nil {
			return err
		}
		rootfs := filepath.Join(hermesVersions(h.dir), v.ID, "rootfs")
		if err := h.host.start(unit, hermesProps(rootfs, hermesHome(h.dir, b.n), hermesBoxDir(h.dir, b.n), self), "/outpost", "hermes-box", strconv.Itoa(hermesUIDBase+b.n)); err != nil {
			b.close()
			return fmt.Errorf("systemd did not start it: %w. Its last lines: %s", err, h.host.lastWords(unit))
		}
	}
	go c.watchBox(b)
	return nil
}

func (b *hermesBox) failed(why string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fails++
	b.state, b.err = "failed", why
	b.again = time.Now().Add(min(30*time.Second<<min(b.fails-1, 6), 30*time.Minute))
}

// watchBox waits until the web page answers, then looks from time to time whether the unit still runs.
func (c *Controller) watchBox(b *hermesBox) {
	host, unit, start := c.herm.host, hermesUnit(b.n), time.Now()
	fail := func(why string) {
		c.herm.turn.Lock() // the unit may be a successor's by now, which closed this box
		defer c.herm.turn.Unlock()
		select {
		case <-b.quit:
			return
		default:
		}
		if words := host.lastWords(unit); words != "" {
			why += ". Its last lines: " + words
		}
		log.Printf("Hermes of account %q: %s", b.uid, why)
		_ = host.stop(unit)
		b.failed(why)
		b.close()
	}
	every := time.Second
	for {
		select {
		case <-b.quit:
			return
		case <-time.After(every):
		}
		if on, err := host.active(unit); err == nil && !on {
			fail("Hermes stopped by itself")
			return
		}
		if state, _ := b.stateNow(); state == "starting" {
			if b.answers() {
				b.set("running", "")
				every = 15 * time.Second
				continue
			}
			if time.Since(start) > hermesStartWait {
				fail("Hermes did not get ready within " + strconv.Itoa(int(hermesStartWait.Minutes())) + " minutes")
				return
			}
		} else if time.Since(start) > 10*time.Minute {
			b.mu.Lock()
			b.fails = 0
			b.mu.Unlock()
		}
	}
}

// answers asks the web page for its state.
func (b *hermesBox) answers() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	u, _ := url.Parse(hermesPublicURL)
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+u.Host+"/api/status", nil)
	req.Header.Set("Authorization", "Bearer "+b.token)
	req.Header.Set("X-Forwarded-Proto", "https")
	res, err := b.web.RoundTrip(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	return res.StatusCode == 200
}

// hermesStop stops an account's Hermes, also one left by an earlier run of the controller.
func (c *Controller) hermesStop(uid string) error {
	c.herm.turn.Lock()
	defer c.herm.turn.Unlock()
	return c.herm.stopInTurn(uid)
}

// stopInTurn is for a caller that holds h.turn.
func (h *hermes) stopInTurn(uid string) error {
	h.mu.Lock()
	b, a := h.boxes[uid], h.st.Accounts[uid]
	delete(h.boxes, uid)
	h.mu.Unlock()
	if b != nil {
		b.close()
	}
	if a == nil {
		return nil
	}
	return h.host.stop(hermesUnit(a.N))
}

// hermesLoop keeps the right ones running: with Hermes on, that of every active account that ever opened it, because
// Hermes also works on its own schedule. It does the same for the web page's port and the nightly update.
func (c *Controller) hermesLoop() {
	h := &c.herm
	if h.host.missing() != "" {
		return
	}
	if len(h.unused()) > 0 && h.begin("Tidying up") {
		go func() { h.end(c.hermesTidy()) }()
	}
	go func() { // a program in a box can fill the disk quickly
		for range time.Tick(3 * time.Second) {
			h.mu.Lock()
			some := len(h.boxes) > 0
			h.mu.Unlock()
			if some && diskFree(h.dir) < hermesLowDisk {
				h.wake.fire()
			}
		}
	}()
	go func() {
		for ; ; time.Sleep(5 * time.Minute) {
			h.measure()
		}
	}()
	for {
		woke := h.wake.wait()
		c.hermesKeep()
		c.hermesKeepWeb()
		c.hermesNightly(time.Now())
		select {
		case <-woke:
		case <-time.After(30 * time.Second):
		}
	}
}

// measure notes what each account's home holds: for the page, and for hermesMaxHome.
func (h *hermes) measure() {
	h.mu.Lock()
	homes := map[string]string{}
	for id, a := range h.st.Accounts {
		homes[id] = hermesHome(h.dir, a.N)
	}
	h.mu.Unlock()
	for id, home := range homes {
		n := hermesSize(home)
		h.mu.Lock()
		if h.st.Accounts[id] != nil {
			h.sizes[id] = n
		}
		h.mu.Unlock()
		if n > hermesMaxHome {
			h.wake.fire()
		}
	}
}

// hermesSize is how much a home holds. One with an absurd number of files counts as too large.
func hermesSize(home string) (total int64) {
	files := 0
	_ = filepath.WalkDir(home, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // gone meanwhile
		}
		if files++; files > 3_000_000 {
			total = hermesMaxHome + 1
			return fs.SkipAll
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func (c *Controller) hermesKeep() {
	h := &c.herm
	low := diskFree(h.dir) < hermesLowDisk
	h.mu.Lock()
	on := h.st.On && h.st.Version != nil && !low
	want := map[string]bool{}
	for id, a := range h.st.Accounts {
		want[id] = on && !a.Opened.IsZero() && h.sizes[id] <= hermesMaxHome
	}
	h.mu.Unlock()
	for id, run := range want {
		if run && c.currentUser(id) != nil {
			if _, err := c.hermesStart(id, false); err != nil {
				log.Printf("Hermes: %v", explainErr(err))
			}
		} else if err := c.hermesStop(id); err != nil {
			log.Printf("Hermes did not stop: %v", explainErr(err))
		}
	}
}
