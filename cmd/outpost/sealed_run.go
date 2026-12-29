package main

// Running one account's copy of an app, sealed off (sealed.go says why). The controller asks systemd for a unit of its own per
// account (outpost-hermes-N, outpost-openclaw-N), because the controller itself may not become another account or mount anything
// (controllerHardening). In the unit:
//
//   - the root folder is the unpacked image, read-only; of this machine's files it sees its own home folder, a folder
//     with the controller's sockets, and the Outpost program;
//   - it runs as an account number of its own that no other program on the machine has, with no rights and no way to get some;
//   - it has no network, only its own loopback. Everything goes through the sockets below, which belong to one account:
//     so what comes in over one is that account's, and the app holds no key of Outpost's that could leak.
//
// Such an app runs commands that a model thought up after reading web pages. All of it counts as untrusted.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path"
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
	sealedMemory    = "3G"
	sealedTasks     = 1024
	sealedStartWait = 5 * time.Minute // from the unit's start until the web page answers
	sealedAPIConns  = 24              // connections to the models and MCP at once, per account
	sealedAPIBody   = 8 << 20         // the largest request there
	sealedMaxHome   = 20 << 30        // an account's copy that keeps more is stopped
	sealedNetConns  = 256             // connections to the internet at once, per account
	sealedLowDisk   = 2 << 30         // with less free than this every one is stopped: the controller needs the rest
)

func sealedVersions(dir string) string      { return filepath.Join(dir, "versions") }
func sealedHome(dir string, n int) string   { return filepath.Join(dir, "home", strconv.Itoa(n)) }
func sealedBoxDir(dir string, n int) string { return filepath.Join(dir, "box", strconv.Itoa(n)) }
func (k *sealedKind) unit(n int) string {
	return "outpost-" + k.ID + "-" + strconv.Itoa(n) + ".service"
}

// sealedHost is what this machine does for sealed_run.go.
type sealedHost interface {
	missing(app string) string // why the app of this name cannot run here, "" when it can
	start(unit, about string, props []string, program ...string) error
	stop(unit string) error
	active(unit string) (bool, error)
	lastWords(unit string) string // the end of its log
	own(path string, uid int) error
	ownIn(r *os.Root, name string, uid int) error // the same for something in a folder that the box can write to
}

type systemdHost struct{}

func (systemdHost) missing(app string) string {
	switch {
	case runtime.GOOS != "linux":
		return app + " needs a controller that runs on Linux."
	case runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64":
		return "There is no " + app + " for this controller's processor."
	case inContainer():
		return app + " needs a controller that is installed on the machine itself. This one runs in a container."
	case os.Getuid() != 0 || !runsAsControllerService():
		return app + " needs a controller that was installed as a service (sudo outpost install controller)."
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return app + " needs the program systemd-run on the controller, which was not found."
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

func (s systemdHost) start(unit, about string, props []string, program ...string) error {
	args := []string{"--quiet", "--collect", "--unit=" + unit, "--description=" + about}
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

// sealedProps are the rules of a box's unit.
//
// It is not tied to the controller's service: a restart of that, as for every update of Outpost, would end what the app is
// doing. When the controller stays away the box ends itself (sealedAlone).
func sealedProps(rootfs, home, box, self string) []string {
	return []string{
		"Type=exec", "UMask=0077",
		"RootDirectory=" + rootfs, "MountAPIVFS=yes",
		"BindPaths=" + home + ":/opt/data",
		"BindReadOnlyPaths=" + box + ":" + sealedSockets + " " + self + ":/outpost " + filepath.Join(box, "passwd") + ":/etc/passwd " + filepath.Join(box, "group") + ":/etc/group",
		"ProtectSystem=strict", "ReadWritePaths=/opt/data", "PrivateTmp=yes", "PrivateDevices=yes", "TemporaryFileSystem=/dev/shm:size=512M,mode=1777,nosuid,nodev /dev/hugepages:ro", // systemd shares the machine's own
		"DevicePolicy=closed", "PrivateNetwork=yes", "PrivateIPC=yes",
		"CapabilityBoundingSet=CAP_SETUID CAP_SETGID", "AmbientCapabilities=", // for sealedBecome, which gives both up
		"NoNewPrivileges=yes", "RestrictSUIDSGID=yes", "RestrictNamespaces=yes",
		"ProtectProc=invisible", "ProtectKernelTunables=yes", "ProtectKernelModules=yes", "ProtectKernelLogs=yes",
		"ProtectControlGroups=yes", "ProtectClock=yes", "ProtectHostname=yes", "LockPersonality=yes", "RestrictRealtime=yes",
		"RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK", "KeyringMode=private", "RemoveIPC=yes",
		"SystemCallArchitectures=native", "SystemCallFilter=@system-service", "SystemCallFilter=~@privileged @resources @keyring io_uring_setup io_uring_enter io_uring_register userfaultfd", "SystemCallFilter=setuid setgid setgroups", "SystemCallErrorNumber=EPERM",
		"MemoryMax=" + sealedMemory, "TasksMax=" + strconv.Itoa(sealedTasks), "CPUWeight=30", "IOWeight=30", "LimitCORE=0", "LimitNOFILE=65536",
		"OOMPolicy=continue", "OOMScoreAdjust=500", "KillMode=control-group", "TimeoutStopSec=30",
	}
}

// sealedBox is one running copy, as the controller sees it.
type sealedBox struct {
	kind    *sealedKind
	uid     string // the Outpost account; "" for the trial of a new version
	n       int
	version string
	token   string
	zone    string // the time zone it was started with, once zoned; h.mu
	zoned   bool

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

func newSealedBox(kind *sealedKind, uid string, n int, token string) *sealedBox {
	b := &sealedBox{kind: kind, uid: uid, n: n, token: token, state: "starting", quit: make(chan struct{}), conns: make(chan net.Conn)}
	b.web = &http.Transport{DialContext: b.dialWeb, ResponseHeaderTimeout: 10 * time.Minute, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second}
	return b
}

func (b *sealedBox) stateNow() (string, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state, b.err
}

func (b *sealedBox) set(state, err string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state, b.err = state, err
}

// close ends this side of the box. The unit is stopped by its caller.
func (b *sealedBox) close() {
	b.once.Do(func() {
		close(b.quit)
		for _, ln := range b.lns {
			ln.Close()
		}
		b.web.CloseIdleConnections()
	})
}

// sealedSkill tells an app when to hand work on. It is written at every start, so a newer Outpost can improve it.
const sealedSkill = `---
name: outpost
description: Hand work to the Outpost cluster this assistant belongs to - coding jobs, second opinions, bulk text work, several jobs at once
---
This assistant runs inside Outpost, which has other machines with their own models. The tools of the MCP server "outpost" send work there; Outpost picks the machine.

- A coding job with more than one file, or anything that should be built and tested: start_task with the whole request, then task_status until it is done, answer_task when it asks something, get_files for the result. A plan may wait for the person's approval in Outpost: tell them, with the link the tool gives.
- Several independent pieces of work, a review or a second opinion: start_chat for each, so that they run side by side, then chat_reply for each answer.
- One short question: ask_local_model.
- list_models and cluster_status show what is loaded and what is busy.

Those machines cannot see your files: put everything they need into the request. Do small things yourself.
`

// launchFor is what runs in the box and with which environment.
func (k *sealedKind) launchFor(v *sealedVersion, token, zone string) sealedLaunch {
	const direct = "127.0.0.1,localhost,::1"
	l := k.launch(v, token)
	l.Name = k.Name
	l.Env = append(l.Env, "HOME=/opt/data", "USER="+k.ID, "LOGNAME="+k.ID, "SHELL=/bin/bash", "OUTPOST_KEY=not-needed", "TERM=xterm-256color", "LANG=C.UTF-8",
		"HTTP_PROXY="+sealedProxy, "HTTPS_PROXY="+sealedProxy, "http_proxy="+sealedProxy, "https_proxy="+sealedProxy, "NO_PROXY="+direct, "no_proxy="+direct, "NODE_USE_ENV_PROXY=1")
	if zone != "" {
		l.Env = append(l.Env, "TZ="+zone)
	}
	return l
}

// prepareBox makes the box's folders. The home folder belongs to the box; everything else is only for it to read.
func (h *sealedApp) prepareBox(b *sealedBox) error {
	home, box, uid := sealedHome(h.dir, b.n), sealedBoxDir(h.dir, b.n), h.kind.UIDs+b.n
	if err := errors.Join(os.MkdirAll(home, 0o700), os.MkdirAll(filepath.Join(box, "managed"), 0o755)); err != nil {
		return err
	}
	acct := fmt.Sprintf("root:x:0:0:root:/root:/bin/sh\n%s:x:%d:%d:%s:/opt/data:/bin/bash\n", h.kind.ID, uid, uid, h.kind.Name)
	err := errors.Join(
		h.host.own(home, uid), os.Chmod(home, 0o700),
		os.WriteFile(filepath.Join(box, "passwd"), []byte(acct), 0o644),
		os.WriteFile(filepath.Join(box, "group"), fmt.Appendf(nil, "root:x:0:\n%s:x:%d:\n", h.kind.ID, uid), 0o644),
	)
	if h.kind.managed != nil {
		name, body := h.kind.managed()
		err = errors.Join(err, os.WriteFile(filepath.Join(box, "managed", name), body, 0o644))
	}
	if err != nil {
		return err
	}
	return h.writeSkill(home, uid)
}

// writeSkill puts the skill in the home folder, which belongs to the box: through os.Root, because a link in there may
// lead anywhere.
func (h *sealedApp) writeSkill(home string, uid int) error {
	r, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer r.Close()
	dir := ""
	for _, d := range strings.Split(h.kind.SkillDir+"/outpost", "/") {
		dir = path.Join(dir, d)
		if err := r.Mkdir(dir, 0o755); err == nil {
			_ = h.host.ownIn(r, dir, uid)
		}
	}
	name := dir + "/SKILL.md"
	_ = r.Remove(name)
	f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil { // the person made something else of it: their choice
		return nil
	}
	_, err = f.WriteString(sealedSkill)
	return errors.Join(err, f.Close(), h.host.ownIn(r, name, uid))
}

// openBox makes the controller's side of a box: the three sockets and who answers on them.
func (h *sealedApp) openBox(b *sealedBox, v *sealedVersion) error {
	box := sealedBoxDir(h.dir, b.n)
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
	srv := &http.Server{Handler: h.c.crashGuard(h.api(b, v)), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() { _ = srv.Serve(fewConns{api, make(chan struct{}, sealedAPIConns)}) }()
	go func() { <-b.quit; srv.Close() }()
	go b.serveNet(out)
	go b.takeWeb(web)
	return nil
}

// sealedAPI answers what a box asks of the controller: how to start, the models, and the MCP server. All of it as the
// box's account, which is looked up anew for each request; what a request says about itself is dropped.
func (h *sealedApp) api(b *sealedBox, v *sealedVersion) http.Handler {
	mux, zone := http.NewServeMux(), h.zoneFor(b, v)
	mux.HandleFunc("GET /start", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, b.kind.launchFor(v, b.token, zone))
	})
	mux.HandleFunc("GET /v1/models", h.c.authAPI(h.c.handleV1Models))
	mux.HandleFunc("GET /v1/models/{id...}", h.c.authAPI(h.c.handleV1Model))
	mux.HandleFunc("POST /v1/chat/completions", h.c.authAPI(h.c.handleV1Chat))
	mux.HandleFunc("POST /v1/embeddings", h.c.authAPI(h.c.handleV1Embeddings))
	h.c.mcpRoutes(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read whole and in time: a box could otherwise have the controller hold many large requests for good.
		ctl := http.NewResponseController(w)
		_ = ctl.SetReadDeadline(time.Now().Add(time.Minute))
		r.Body = http.MaxBytesReader(w, r.Body, sealedAPIBody)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "the request is larger than " + humanBytes(sealedAPIBody) + " or did not arrive in time"})
			return
		}
		_ = ctl.SetReadDeadline(time.Time{})
		r.Body = io.NopCloser(bytes.NewReader(body))
		for _, k := range []string{"Authorization", "X-Api-Key", "Cookie", "X-Forwarded-For", "X-Forwarded-Host"} {
			r.Header.Del(k)
		}
		r.RemoteAddr = "127.0.0.1:0" // a socket has none
		ctx := context.WithValue(r.Context(), sealedUserKey{}, b.uid)
		if strings.HasPrefix(r.URL.Path, "/v1/") { // the app's own prompts; what it hands on over MCP suits any model
			ctx = context.WithValue(ctx, minCtxKey{}, minCtx{h.kind.MinCtx, h.kind.Name})
		}
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

type (
	sealedUserKey struct{}
	minCtxKey     struct{}
	minCtx        struct { // only a model with this much context will do
		tokens int
		who    string
	}
)

// sealedUserLocked is the active account whose sealed app made this request, nil for every other request. Nothing that comes
// over the network can carry the key. c.mu must be held.
func (c *Controller) sealedUserLocked(r *http.Request) *User {
	if id, ok := r.Context().Value(sealedUserKey{}).(string); ok && id != "" {
		return c.activeUserLocked(id)
	}
	return nil
}

// takeWeb hands the connections that wait at web.sock to dialWeb.
func (b *sealedBox) takeWeb(ln net.Listener) {
	turns := make(chan struct{}, 4*sealedWebWaits) // a box that dials without end holds this many at most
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

func (b *sealedBox) dialWeb(ctx context.Context, _, _ string) (net.Conn, error) {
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
	return nil, errors.New(b.kind.Name + " does not answer")
}

// ---- the way to the internet ----

// serveNet is an HTTP proxy that connects to public addresses only: no address of this machine or its networks, whatever
// name led there, and nothing at all in local-only mode.
func (b *sealedBox) serveNet(ln net.Listener) {
	dial := (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		return sealedMayReach(ap)
	}}).DialContext
	turns := make(chan struct{}, sealedNetConns)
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
			proxyConn(conn, dial)
		}()
	}
}

// sealedMayReach is a variable for the tests, which have only this machine to connect to.
var sealedMayReach = func(to netip.AddrPort) error {
	if !slices.Contains([]uint16{80, 443, 8080, 8443}, to.Port()) {
		return fmt.Errorf("port %d is not for web pages", to.Port())
	}
	return gate.Public(to.Addr())
}

func proxyConn(conn net.Conn, dial func(ctx context.Context, network, addr string) (net.Conn, error)) {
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

// start starts an account's copy unless it runs, and returns its box at once; it is ready when its state is
// "running". now: somebody waits for it, so an earlier failure does not hold it back.
func (h *sealedApp) start(uid string, now bool) (*sealedBox, error) {
	h.turn.Lock()
	defer h.turn.Unlock()
	return h.startInTurn(uid, now)
}

// open is start for a person who opens the page. In the same turn it notes that they did, so that keep does not take
// the copy that is starting for one nobody wants.
func (h *sealedApp) open(uid string, now bool) error {
	h.turn.Lock()
	defer h.turn.Unlock()
	if _, err := h.startInTurn(uid, now); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if a := h.st.Accounts[uid]; a != nil && time.Since(a.Opened) > time.Minute {
		a.Opened = time.Now()
		_ = h.saveLocked() // the next visit tries again
	}
	return nil
}

// startKnown is start for a copy that nobody asked for in this moment: when its data was deleted meanwhile it stays
// gone, and the box is nil.
func (h *sealedApp) startKnown(uid string, now bool) (*sealedBox, error) {
	h.turn.Lock() // deleting holds it from its first step to its last
	defer h.turn.Unlock()
	h.mu.Lock()
	known := h.st.Accounts[uid] != nil
	h.mu.Unlock()
	if !known {
		return nil, nil
	}
	return h.startInTurn(uid, now)
}

// startInTurn is for a caller that holds h.turn.
func (h *sealedApp) startInTurn(uid string, now bool) (*sealedBox, error) {
	if h.c.currentUser(uid) == nil {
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
		return nil, errors.New(h.kind.Name + " is off")
	}
	a, err := h.accountLocked(uid)
	size := h.sizes[uid]
	h.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if size > sealedMaxHome {
		return nil, fmt.Errorf("this "+h.kind.Name+" keeps %s of files, more than the %s it may. An admin can delete its data under Settings → Integrations", humanBytes(size), humanBytes(sealedMaxHome))
	}
	if diskFree(h.dir) < sealedLowDisk {
		return nil, errors.New("the controller's disk is nearly full, so " + h.kind.Name + " is not started")
	}
	b := newSealedBox(h.kind, uid, a.N, a.Token)
	b.version = v.ID
	if old != nil {
		old.mu.Lock()
		b.fails = old.fails
		old.mu.Unlock()
		old.close()
	}
	h.mu.Lock()
	h.boxes[uid] = b
	h.mu.Unlock()
	if err := h.launchBox(b, v); err != nil {
		b.failed(err.Error())
		return b, nil
	}
	return b, nil
}

// launchBox brings a box up and has it watched until it is ready. A unit of the same version that already runs (the
// controller was updated or restarted) is taken over as it is.
func (h *sealedApp) launchBox(b *sealedBox, v *sealedVersion) error {
	if err := h.prepareBox(b); err != nil {
		return err
	}
	unit, mark := h.kind.unit(b.n), filepath.Join(sealedBoxDir(h.dir, b.n), "version")
	runs, err := h.host.active(unit)
	if err != nil {
		return err
	}
	if was, err := os.ReadFile(mark); runs && (err != nil || string(was) != v.ID+" "+h.kind.Format) {
		if err := h.host.stop(unit); err != nil {
			return err
		}
		runs = false
	}
	if err := h.openBox(b, v); err != nil {
		return err
	}
	if !runs {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		if err := os.WriteFile(mark, []byte(v.ID+" "+h.kind.Format), 0o644); err != nil {
			return err
		}
		rootfs := filepath.Join(sealedVersions(h.dir), v.ID, "rootfs")
		if err := h.host.start(unit, h.kind.Name+" for one Outpost account", sealedProps(rootfs, sealedHome(h.dir, b.n), sealedBoxDir(h.dir, b.n), self), "/outpost", "sealed-box", strconv.Itoa(h.kind.UIDs+b.n)); err != nil {
			b.close()
			return fmt.Errorf("systemd did not start it: %w. Its last lines: %s", err, h.host.lastWords(unit))
		}
	}
	go h.watchBox(b)
	return nil
}

func (b *sealedBox) failed(why string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fails++
	b.state, b.err = "failed", why
	b.again = time.Now().Add(min(30*time.Second<<min(b.fails-1, 6), 30*time.Minute))
}

// watchBox waits until the web page answers, then looks from time to time whether the unit still runs.
func (h *sealedApp) watchBox(b *sealedBox) {
	host, unit, start := h.host, h.kind.unit(b.n), time.Now()
	fail := func(why string) {
		h.turn.Lock() // the unit may be a successor's by now, which closed this box
		defer h.turn.Unlock()
		select {
		case <-b.quit:
			return
		default:
		}
		if words := host.lastWords(unit); words != "" {
			why += ". Its last lines: " + words
		}
		log.Printf(b.kind.Name+" of account %q: %s", b.uid, why)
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
			fail(b.kind.Name + " stopped by itself")
			return
		}
		if state, _ := b.stateNow(); state == "starting" {
			if b.answers() {
				b.set("running", "")
				every = 15 * time.Second
				continue
			}
			if time.Since(start) > sealedStartWait {
				fail(b.kind.Name + " did not get ready within " + strconv.Itoa(int(sealedStartWait.Minutes())) + " minutes")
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
func (b *sealedBox) answers() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+b.kind.Host+b.kind.Ready, nil)
	b.kind.sign(req.Header, b.token)
	res, err := b.web.RoundTrip(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	return res.StatusCode == 200
}

// stop stops an account's copy, also one left by an earlier run of the controller.
func (h *sealedApp) stop(uid string) error {
	h.turn.Lock()
	defer h.turn.Unlock()
	return h.stopInTurn(uid)
}

// stopInTurn is for a caller that holds h.turn.
func (h *sealedApp) stopInTurn(uid string) error {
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
	return h.host.stop(h.kind.unit(a.N))
}

// loop keeps the right ones running: with the app on, that of every active account that ever opened it, because
// such an app also works on its own schedule. It does the same for the web page's port and the nightly update.
func (h *sealedApp) loop() {
	if h.host.missing(h.kind.Name) != "" {
		return
	}
	if len(h.unused()) > 0 && h.begin("Tidying up") {
		go func() { h.end(h.tidy()) }()
	}
	go func() { // a program in a box can fill the disk quickly
		for range time.Tick(3 * time.Second) {
			h.mu.Lock()
			some := len(h.boxes) > 0
			h.mu.Unlock()
			if some && diskFree(h.dir) < sealedLowDisk {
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
		h.keep()
		h.keepWeb()
		h.nightly(time.Now())
		select {
		case <-woke:
		case <-time.After(30 * time.Second):
		}
	}
}

// measure notes what each account's home holds: for the page, and for sealedMaxHome.
func (h *sealedApp) measure() {
	h.mu.Lock()
	homes := map[string]string{}
	for id, a := range h.st.Accounts {
		homes[id] = sealedHome(h.dir, a.N)
	}
	h.mu.Unlock()
	for id, home := range homes {
		n := sealedSize(home)
		h.mu.Lock()
		if h.st.Accounts[id] != nil {
			h.sizes[id] = n
		}
		h.mu.Unlock()
		if n > sealedMaxHome {
			h.wake.fire()
		}
	}
}

// sealedSize is how much a home holds. One with an absurd number of files counts as too large.
func sealedSize(home string) (total int64) {
	files := 0
	_ = filepath.WalkDir(home, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // gone meanwhile
		}
		if files++; files > 3_000_000 {
			total = sealedMaxHome + 1
			return fs.SkipAll
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// wantedLocked reports whether an account's copy should be running. h.mu must be held.
func (h *sealedApp) wantedLocked(uid string, low bool) bool {
	a := h.st.Accounts[uid]
	return a != nil && h.st.On && h.st.Version != nil && !low && !a.Opened.IsZero() && h.sizes[uid] <= sealedMaxHome
}

// stopUnwanted stops a copy that keep found nobody wants, unless somebody opened it since keep looked.
func (h *sealedApp) stopUnwanted(uid string, low bool) error {
	h.turn.Lock()
	defer h.turn.Unlock()
	h.mu.Lock()
	wanted := h.wantedLocked(uid, low)
	h.mu.Unlock()
	if wanted && h.c.currentUser(uid) != nil {
		return nil
	}
	return h.stopInTurn(uid)
}

func (h *sealedApp) keep() {
	low := diskFree(h.dir) < sealedLowDisk
	h.mu.Lock()
	want := map[string]bool{}
	for id := range h.st.Accounts {
		want[id] = h.wantedLocked(id, low)
	}
	h.mu.Unlock()
	for id, run := range want {
		if run && h.c.currentUser(id) != nil {
			if _, err := h.startKnown(id, false); err != nil {
				log.Printf(h.kind.Name+": %v", explainErr(err))
			}
		} else if err := h.stopUnwanted(id, low); err != nil {
			log.Printf(h.kind.Name+" did not stop: %v", explainErr(err))
		}
	}
}
