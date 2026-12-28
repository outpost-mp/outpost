package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"outpost/internal/netguard"
)

// stubSealed stands in for systemd: a "unit" is a web server behind the box's web.sock, as hermes_box.go keeps one.
type stubSealed struct {
	mu     sync.Mutex
	units  map[string]context.CancelFunc
	starts []string
	broken func(props []string) bool // this start does not get ready: the unit ends
	page   http.Handler
}

func (s *stubSealed) missing(string) string { return "" }
func (s *stubSealed) start(unit, _ string, props []string, program ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.units[unit] != nil {
		return errors.New("the unit exists")
	}
	s.starts = append(s.starts, unit)
	if s.broken != nil && s.broken(props) {
		return nil
	}
	box := ""
	for _, p := range props {
		if v, ok := strings.CutPrefix(p, "BindReadOnlyPaths="); ok {
			box, _, _ = strings.Cut(v, ":")
		}
	}
	web := httptest.NewServer(s.page)
	ctx, cancel := context.WithCancel(context.Background())
	s.units[unit] = cancel
	go func() { <-ctx.Done(); web.CloseClientConnections(); web.Close() }()
	for range 3 {
		go func() {
			for ctx.Err() == nil {
				up, err := net.Dial("unix", filepath.Join(box, "web.sock"))
				if err != nil {
					time.Sleep(5 * time.Millisecond)
					continue
				}
				first := make([]byte, 4096)
				n, err := up.Read(first)
				if err != nil {
					up.Close()
					time.Sleep(5 * time.Millisecond)
					continue
				}
				go func() {
					to, err := net.Dial("tcp", web.Listener.Addr().String())
					if err != nil {
						up.Close()
						return
					}
					_, _ = to.Write(first[:n])
					joinConns(up, to)
				}()
			}
		}()
	}
	return nil
}
func (s *stubSealed) stop(unit string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.units[unit]; f != nil {
		f()
		delete(s.units, unit)
	}
	return nil
}
func (s *stubSealed) active(unit string) (bool, error) { return s.runs(unit), nil }
func (s *stubSealed) runs(unit string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.units[unit] != nil
}
func (s *stubSealed) lastWords(string) string           { return "it said so" }
func (s *stubSealed) own(string, int) error             { return nil }
func (s *stubSealed) ownIn(*os.Root, string, int) error { return nil }

// sealedFixture is a controller with an installed Hermes, an admin, sam and the switched-off kim.
func sealedFixture(t *testing.T, kinds ...*sealedKind) (*sealedApp, *stubSealed) {
	t.Helper()
	c, _, _, _ := compatMux(t)
	dir, err := os.MkdirTemp("", "hz") // a socket's path has room for about 100 characters
	if err != nil {
		t.Fatal(err)
	}
	c.dataDir = dir
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "u1", Name: "sam", Role: roleUser}, {ID: "u2", Name: "kim", Role: roleUser, Disabled: true}}
	host := &stubSealed{units: map[string]context.CancelFunc{}, page: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "outpost_session=x")
		w.Header().Set("Clear-Site-Data", `"*"`)
		if r.URL.Path == "/go" {
			w.Header().Set("Location", "https://"+r.Host+"/there?a=1")
			w.WriteHeader(302)
			return
		}
		fmt.Fprintf(w, "auth=%s host=%s origin=%s cookie=%s fwd=%s", r.Header.Get("Authorization"), r.Host, r.Header.Get("Origin"), r.Header.Get("Cookie"), r.Header.Get("X-Forwarded-For"))
	})}
	kind := hermesKind
	if len(kinds) > 0 {
		kind = kinds[0]
	}
	c.loadSealed()
	h := c.sealedApp(kind.ID)
	h.host = host
	h.st.On, h.st.Version = true, &sealedVersion{ID: "v1", Name: "1.0", Env: []string{"PATH=/bin", "HERMES_DASHBOARD_X=1"}}
	t.Cleanup(func() {
		for id := range h.st.Accounts {
			_ = h.stop(id)
		}
		os.RemoveAll(dir)
	})
	return h, host
}

// sealedRuns skips a test that needs one of these programs to get ready where they never do: they need a controller on
// Linux (missing in sealed_run.go), and each such test would wait five minutes.
func sealedRuns(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("these programs only run on a Linux controller")
	}
}

func sealedReady(t *testing.T, h *sealedApp, uid string) *sealedBox {
	t.Helper()
	sealedRuns(t)
	b, err := h.start(uid, true)
	if err == nil {
		err = b.untilReady()
	}
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func signedIn(c *Controller, uid string) string {
	k := newID("s")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessions == nil {
		c.sessions = map[sessKey]savedSession{}
	}
	c.sessions[sessionKey(k)] = savedSession{Expires: time.Now().Add(time.Hour), sessionMeta: sessionMeta{User: uid}}
	return "outpost_session=" + k
}

func TestSealedOpensEachPersonTheirOwn(t *testing.T) {
	h, host := sealedFixture(t)
	visit := func(path, cookie string, heads map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "https://ctl.example.local:8446"+path, nil)
		r.Header.Set("Accept", "text/html")
		if cookie != "" {
			r.Header.Set("Cookie", cookie)
		}
		for k, v := range heads {
			if v == "" {
				r.Header.Del(k)
			} else {
				r.Header.Set(k, v)
			}
		}
		w := httptest.NewRecorder()
		h.serveWeb(w, r)
		return w
	}
	if w := visit("/", "", nil); w.Code != 401 || len(host.starts) != 0 {
		t.Fatalf("not signed in: %d, started %v", w.Code, host.starts)
	}
	if w := visit("/", signedIn(h.c, "u2"), nil); w.Code != 401 || len(host.starts) != 0 {
		t.Fatalf("a switched-off account: %d", w.Code)
	}
	h.c.apiTokens = []apiToken{{ID: "a", Hash: hashAPIToken("full")}}
	if w := visit("/", "", map[string]string{"Authorization": "Bearer full"}); w.Code != 401 {
		t.Fatalf("an API token opened Hermes: %d", w.Code)
	}
	sam, admin := signedIn(h.c, "u1"), signedIn(h.c, adminID)
	if w := visit("/", sam, nil); w.Code != 503 || !strings.Contains(w.Body.String(), "Starting your Hermes") || w.Header().Get("Refresh") == "" {
		t.Fatalf("the first visit: %d %s", w.Code, w.Body)
	}
	sealedReady(t, h, "u1")
	sealedReady(t, h, adminID)
	a, b := h.st.Accounts["u1"], h.st.Accounts[adminID]
	if a.Token == b.Token || a.N == b.N || len(a.Token) < 32 {
		t.Fatalf("two accounts share something: %+v %+v", a, b)
	}
	w := visit("/x", sam, map[string]string{"X-Forwarded-For": "1.2.3.4", "Authorization": "Bearer mine", "Origin": "https://ctl.example.local:8446"})
	if want := "auth=Bearer " + a.Token + " host=hermes.outpost.internal origin=https://hermes.outpost.internal cookie= fwd="; w.Code != 200 || w.Body.String() != want {
		t.Fatalf("sam's: %d %q, want %q", w.Code, w.Body, want)
	}
	set := w.Header().Values("Set-Cookie")
	if len(set) != 1 || !strings.HasPrefix(set[0], "__Host-outpost_hermes=") || w.Header().Get("Clear-Site-Data") != `"cache", "storage"` {
		t.Fatalf("the first visit of a sign-in: %v", w.Header())
	}
	mark := "; " + strings.Split(set[0], ";")[0]
	if w := visit("/x", sam+mark, nil); w.Code != 200 || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Clear-Site-Data") != "" {
		t.Errorf("the next one: %d %v", w.Code, w.Header())
	}
	if w := visit("/x", admin+mark, nil); w.Header().Get("Clear-Site-Data") == "" {
		t.Error("the admin gets what sam's page kept in the browser")
	}
	// Sam's page is still open in a tab when the admin signs in: it must not reach the admin's copy, nor start it.
	starts := len(host.starts)
	for _, x := range []map[string]string{
		{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty"},
		{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty", "Accept": "*/*"},
		{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"},
		{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"},
		{"Upgrade": "websocket", "Origin": "https://ctl.example.local:8446", "Accept": ""},
	} {
		if w := visit("/x", admin+mark, x); w.Code != 401 || w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), b.Token) || len(host.starts) != starts {
			t.Errorf("sam's open page, %v: %d %v %s", x, w.Code, w.Header(), w.Body)
		}
	}
	if w := visit("/x", admin, nil); !strings.Contains(w.Body.String(), b.Token) {
		t.Fatalf("the admin got %q", w.Body)
	}
	if w := visit("/go", sam, nil); w.Header().Get("Location") != "/there?a=1" {
		t.Errorf("a redirect leads to %q", w.Header().Get("Location"))
	}
	// Other pages, Outpost's own port included, may open it and nothing else.
	for _, x := range []struct {
		h  map[string]string
		in bool
	}{
		{map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, true},
		{map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"}, false},
		{map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "no-cors"}, false},
		{map[string]string{"Sec-Fetch-Site": "cross-site", "Accept": "*/*"}, false},
		{map[string]string{"Origin": "https://ctl.example.local:8443"}, false},
		{map[string]string{"Origin": "null"}, false},
		{map[string]string{"Upgrade": "websocket"}, false},
		{map[string]string{"Service-Worker": "script", "Sec-Fetch-Site": "same-origin"}, false},
		{map[string]string{"Upgrade": "websocket", "Origin": "https://ctl.example.local:8443"}, false},
		{map[string]string{"Sec-Fetch-Site": "same-origin", "Accept": "*/*"}, true},
	} {
		if w := visit("/x", sam+mark, x.h); (w.Code == 200) != x.in {
			t.Errorf("%v: %d", x.h, w.Code)
		}
	}
}

func TestSealedKeepsTheRightOnesRunning(t *testing.T) {
	h, host := sealedFixture(t)
	for _, id := range []string{adminID, "u1", "u2"} {
		if _, err := h.accountLocked(id); err != nil {
			t.Fatal(err)
		}
		h.st.Accounts[id].Opened = time.Now()
	}
	unit := func(id string) string { return h.kind.unit(h.st.Accounts[id].N) }
	h.keep()
	if !host.runs(unit(adminID)) || !host.runs(unit("u1")) || host.runs(unit("u2")) {
		t.Fatal("not exactly the active accounts' run")
	}
	sealedReady(t, h, "u1")

	// A controller that starts again takes over what runs, without starting it anew.
	n := len(host.starts)
	for _, b := range h.boxes {
		b.close()
	}
	h.load()
	h.keep()
	sealedReady(t, h, "u1")
	sealedReady(t, h, adminID)
	if len(host.starts) != n {
		t.Fatalf("started again: %v", host.starts[n:])
	}

	h.c.users[1].Disabled = true
	h.keep()
	if host.runs(unit("u1")) || !host.runs(unit(adminID)) {
		t.Fatal("a switched-off account's Hermes runs on")
	}
	home := sealedHome(h.dir, h.st.Accounts["u1"].N)
	last := h.st.LastN
	if err := h.c.deleteUserData("u1", h.c.ownedBy("u1")); err != nil {
		t.Fatal(err)
	}
	if fileExists(home) || h.st.Accounts["u1"] != nil {
		t.Fatal("deleting the account left its Hermes")
	}
	if a, _ := h.accountLocked("new"); a.N != last+1 {
		t.Fatalf("number %d is given out again", a.N)
	}
	h.st.On = false
	h.keep()
	if host.runs(unit(adminID)) {
		t.Fatal("it runs although Hermes is off")
	}
	if _, err := h.start(adminID, true); err == nil {
		t.Fatal("it starts although Hermes is off")
	}
}

func TestSealedThatFailsWaitsBeforeTheNextTry(t *testing.T) {
	h, host := sealedFixture(t)
	host.broken = func([]string) bool { return true }
	b, err := h.start("u1", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.untilReady(); err == nil || !strings.Contains(err.Error(), "it said so") {
		t.Fatalf("a unit that ended: %v", err)
	}
	if again, _ := h.start("u1", false); again != b || len(host.starts) != 1 {
		t.Fatal("tried again at once")
	}
	host.broken = nil
	sealedReady(t, h, "u1") // somebody opens it: that does not wait
}

// What comes in over a box's socket is its account's, whatever the request says.
func TestSealedActsAsItsAccount(t *testing.T) {
	h, _ := sealedFixture(t)
	h.c.tasks = map[string]*Task{
		"mine":   {ID: "mine", Title: "Sams task", Owner: "u1", Status: "done", Created: time.Now()},
		"theirs": {ID: "theirs", Title: "Admins task", Owner: adminID, Status: "done", Created: time.Now()},
	}
	h.c.apiTokens = []apiToken{{ID: "a", Hash: hashAPIToken("full")}}
	b := newSealedBox(h.kind, "u1", 1, "tok")
	api := h.api(b, h.st.Version)
	ask := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://outpost"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer full")
		r.Header.Set("Cookie", signedIn(h.c, adminID))
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		return w
	}
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`
	if w := ask("POST", "/mcp", list); !strings.Contains(w.Body.String(), "Sams task") || strings.Contains(w.Body.String(), "Admins task") {
		t.Fatalf("sam's Hermes sees: %s", w.Body)
	}
	if w := ask("GET", "/v1/models", ""); w.Code != 200 {
		t.Fatalf("models: %d %s", w.Code, w.Body)
	}
	for _, p := range []string{"/api/state", "/api/users", "/api/apps/hermes", "/v1/node/ws", "/v1/releases/linux-amd64", "/", "/healthz"} {
		if w := ask("GET", p, ""); w.Code != 404 {
			t.Errorf("a box reaches %s: %d", p, w.Code)
		}
	}
	var l sealedLaunch
	if err := json.Unmarshal(ask("GET", "/start", "").Body.Bytes(), &l); err != nil || len(l.Args) == 0 {
		t.Fatal(err)
	}
	env := strings.Join(l.Env, "\n")
	if !strings.Contains(env, "HERMES_DASHBOARD_SESSION_TOKEN=tok") || strings.Contains(env, "HERMES_DASHBOARD_X") || !strings.Contains(env, "PATH=/bin") {
		t.Errorf("environment: %s", env)
	}
	h.c.users[1].Disabled = true
	if w := ask("POST", "/mcp", list); w.Code == 200 {
		t.Errorf("a switched-off account's Hermes still works: %s", w.Body)
	}
	if w := ask("GET", "/v1/models", ""); w.Code == 200 {
		t.Error("and still reaches the models")
	}
	// The trial of a new version belongs to nobody.
	api = h.api(newSealedBox(h.kind, "", 0, "x"), h.st.Version)
	if w := ask("GET", "/v1/models", ""); w.Code != 401 {
		t.Errorf("the trial reaches the models: %d", w.Code)
	}
}

func TestSealedNeedsRoom(t *testing.T) {
	h, _ := sealedFixture(t)
	h.c.nodes = map[string]*NodeRec{}
	ctx := context.WithValue(t.Context(), minCtxKey{}, minCtx{hermesMinCtx, "Hermes"})
	addReady := func(id string, size int) {
		h.c.nodes[id] = &NodeRec{ID: id, Name: id, LoadPrefs: &ModelLoad{Name: "m-" + id, Ctx: size}}
		h.c.liveLocked(id).hb = &Heartbeat{LoadedModel: "m-" + id, InferenceRdy: true}
		h.c.liveLocked(id).conn = &nodeConn{}
	}
	addReady("small", 32768)
	if _, err := h.c.acquireAPINode(ctx, ""); err == nil || !strings.Contains(err.Error(), "64000") {
		t.Fatalf("a small model took it: %v", err)
	}
	addReady("big", 65536)
	if id, err := h.c.acquireAPINode(ctx, ""); err != nil || id != "big" {
		t.Fatalf("%q %v", id, err)
	}
}

func TestSealedProxyReachesThePublicInternetOnly(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "10.1.2.3", "192.168.1.1", "172.16.0.9", "169.254.169.254", "100.64.0.1", "0.0.0.0", "::1", "fd00::1", "fe80::1", "::ffff:10.0.0.1", "64:ff9b::a00:1", "2002:a00:1::", "224.0.0.1"} {
		if sealedMayReach(netip.AddrPortFrom(netip.MustParseAddr(a), 443)) == nil {
			t.Errorf("%s is let through", a)
		}
	}
	for _, a := range []string{"1.1.1.1", "2606:4700::1111"} {
		if err := sealedMayReach(netip.AddrPortFrom(netip.MustParseAddr(a), 443)); err != nil {
			t.Error(err)
		}
	}
	for _, p := range []string{"25", "22", "8006"} {
		if sealedMayReach(netip.MustParseAddrPort("1.1.1.1:"+p)) == nil {
			t.Errorf("port %s is let through", p)
		}
	}
	netguard.SetOn(true)
	if sealedMayReach(netip.MustParseAddrPort("1.1.1.1:443")) == nil {
		t.Error("local-only mode lets it out")
	}
	netguard.SetOn(false)

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s %d", r.Method, r.URL.Path, len(b))
	}))
	defer site.Close()
	dir, _ := os.MkdirTemp("", "hz")
	defer os.RemoveAll(dir)
	ln, err := net.Listen("unix", filepath.Join(dir, "n"))
	if err != nil {
		t.Fatal(err)
	}
	b := newSealedBox(hermesKind, "u1", 1, "")
	b.lns = append(b.lns, ln)
	go b.serveNet(ln)
	defer b.close()
	through := func(method, target string, body []byte) (int, string) {
		u, _ := url.Parse("http://proxy")
		tr := &http.Transport{Proxy: http.ProxyURL(u), DialContext: func(context.Context, string, string) (net.Conn, error) {
			return net.Dial("unix", filepath.Join(dir, "n"))
		}}
		defer tr.CloseIdleConnections()
		req, _ := http.NewRequest(method, target, bytes.NewReader(body))
		res, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(out)
	}
	connect := func(host string) (string, *bufio.Reader, net.Conn) {
		conn, err := net.Dial("unix", filepath.Join(dir, "n"))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\nGET /early HTTP/1.0\r\n\r\n", host, host)
		br := bufio.NewReader(conn)
		line, _ := br.ReadString('\n')
		return line, br, conn
	}
	host := strings.TrimPrefix(site.URL, "http://")
	if code, out := through("GET", site.URL+"/a", nil); code != 502 || !strings.Contains(out, "did not connect") {
		t.Errorf("this machine answered through the proxy: %d %q", code, out)
	}
	if line, _, conn := connect(host); !strings.Contains(line, "502") {
		t.Errorf("CONNECT to this machine: %q", line)
	} else {
		conn.Close()
	}
	sealedMayReach = func(netip.AddrPort) error { return nil }
	defer func() { sealedMayReach = gatePublic }()
	big := bytes.Repeat([]byte("x"), 300<<10) // more than the request's head may be
	if code, out := through("POST", site.URL+"/a", big); code != 200 || out != fmt.Sprintf("POST /a %d", len(big)) {
		t.Errorf("a plain request: %d %q", code, out)
	}
	line, br, conn := connect(host)
	defer conn.Close()
	rest, _ := io.ReadAll(br)
	if !strings.Contains(line, "200") || !strings.Contains(string(rest), "GET /early 0") {
		t.Errorf("CONNECT: %q %q", line, rest)
	}
}

var gatePublic = sealedMayReach

// sealedRegistry serves an image whose Hermes calls itself name.
func sealedRegistry(t *testing.T) (set func(name string)) {
	t.Helper()
	blobs, tag := map[string][]byte{}, []byte{}
	var mu sync.Mutex
	put := func(b []byte) (string, int) {
		s := sha256.Sum256(b)
		d := "sha256:" + hex.EncodeToString(s[:])
		blobs[d] = b
		return d, len(b)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		ref := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		b := blobs[ref]
		if ref == hermesKind.Tag {
			b = tag
		}
		if b == nil {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_HERMES_REGISTRY", srv.URL)
	return func(name string) {
		mu.Lock()
		defer mu.Unlock()
		var buf bytes.Buffer
		z := gzip.NewWriter(&buf)
		tw := tar.NewWriter(z)
		for p, body := range map[string]string{"opt/hermes/.venv/bin/hermes": "#!/bin/sh\n", "opt/hermes/install-stamp.json": `{"displayVersion":"` + name + `"}`} {
			_ = tw.WriteHeader(&tar.Header{Name: p, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body))})
			_, _ = io.WriteString(tw, body)
		}
		tw.Close()
		z.Close()
		ld, ln := put(buf.Bytes())
		cd, cn := put([]byte(`{"created":"2026-12-24T19:42:46Z","config":{"Env":["PATH=/bin"]}}`))
		tag = fmt.Appendf(nil, `{"config":{"digest":%q,"size":%d},"layers":[{"mediaType":"x.tar.gzip","digest":%q,"size":%d}]}`, cd, cn, ld, ln)
	}
}

func TestSealedInstallsUpdatesAndGoesBack(t *testing.T) {
	sealedRuns(t)
	h, host := sealedFixture(t)
	h.st.Version, h.st.On = nil, false
	set := sealedRegistry(t)
	set("1.0")
	install := func() error { return h.install(context.Background()) }
	if err := install(); err != nil {
		t.Fatal(err)
	}
	one := h.st.Version
	if one == nil || one.Name != "1.0" || !h.st.On || host.runs(h.kind.unit(0)) || fileExists(sealedHome(h.dir, 0)) {
		t.Fatalf("installed: %+v, on %v", one, h.st.On)
	}
	h.keep()
	if homes, _ := os.ReadDir(filepath.Join(h.dir, "home")); len(h.st.Accounts) != 0 || len(homes) != 0 {
		t.Fatalf("a copy was made before anybody opened it: %v, %v", h.st.Accounts, homes)
	}
	sealedReady(t, h, "u1")
	keep := filepath.Join(sealedHome(h.dir, h.st.Accounts["u1"].N), "memory")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	runs := func() string {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.boxes["u1"].version
	}
	if err := install(); err != nil || runs() != one.ID {
		t.Fatalf("nothing new: %v", err)
	}

	set("1.1")
	if err := install(); err != nil {
		t.Fatal(err)
	}
	two := h.st.Version
	if two.Name != "1.1" || h.st.Prev.ID != one.ID || runs() != two.ID || !fileExists(keep) {
		t.Fatalf("updated: %+v, runs %s", two, runs())
	}

	// A version that does not even start alone is thrown away, and not tried again at night.
	set("1.2")
	host.broken = func(p []string) bool { return true }
	n := len(host.starts)
	if err := install(); err == nil || !strings.Contains(err.Error(), "did not start") {
		t.Fatal(err)
	}
	if h.st.Version.ID != two.ID || runs() != two.ID || len(host.starts) != n+1 || h.st.Bad == "" {
		t.Fatalf("after a broken version: %+v, %d starts", h.st.Version, len(host.starts)-n)
	}
	night := time.Date(2026, 12, 27, 3, 0, 0, 0, time.Local)
	h.st.Checked = night.Add(-24 * time.Hour)
	h.nightly(night)
	if h.working || !h.st.Newer {
		t.Fatal("the broken version is tried again by itself")
	}

	// One that starts alone but not for sam goes back, and sam's Hermes with it.
	set("1.3")
	host.broken = func(p []string) bool {
		all := strings.Join(p, " ")
		return !strings.Contains(all, two.ID) && !strings.Contains(all, "/home/0:")
	}
	if err := install(); err == nil || !strings.Contains(err.Error(), "went back to 1.1") {
		t.Fatal(err)
	}
	if h.st.Version.ID != two.ID || runs() != two.ID || h.st.Prev.ID != one.ID {
		t.Fatalf("not back: %+v", h.st.Version)
	}
	if !h.st.Newer {
		t.Error("it says that it is up to date")
	}
	sealedReady(t, h, "u1")
	ents, _ := os.ReadDir(sealedVersions(h.dir))
	if len(ents) != 2 {
		t.Errorf("%d versions on the disk", len(ents))
	}

	// At night a good one is installed; the oldest goes.
	host.broken = nil
	set("1.4")
	h.st.Checked = night.Add(-24 * time.Hour)
	h.st.NoAuto = true
	h.nightly(night)
	if h.working {
		t.Fatal("updates although that is switched off")
	}
	h.st.NoAuto = false
	h.nightly(night)
	for i := 0; ; i++ {
		h.mu.Lock()
		done := !h.working && h.st.Version.Name == "1.4"
		h.mu.Unlock()
		if done {
			break
		}
		if i > 1000 {
			t.Fatal("not installed at night")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if fileExists(filepath.Join(sealedVersions(h.dir), one.ID)) {
		t.Error("the oldest version stays")
	}

	if err := h.remove(); err != nil {
		t.Fatal(err)
	}
	if fileExists(keep) || fileExists(sealedVersions(h.dir)) || h.st.Version != nil || len(host.units) != 0 {
		t.Error("something is left after removing it")
	}
}

// Every rule of a box's unit is there; a rule that is lost says nothing by itself, the Hermes runs on without it.
func TestSealedUnitIsSealed(t *testing.T) {
	props := sealedProps("/v/rootfs", "/h/3", "/b/3", "/usr/local/bin/outpost")
	for _, want := range strings.Fields(`PrivateNetwork=yes PrivateDevices=yes PrivateTmp=yes PrivateIPC=yes ProtectSystem=strict NoNewPrivileges=yes
		RestrictSUIDSGID=yes RestrictNamespaces=yes ProtectProc=invisible ProtectKernelTunables=yes ProtectKernelModules=yes ProtectKernelLogs=yes
		ProtectControlGroups=yes ProtectClock=yes ProtectHostname=yes LockPersonality=yes RestrictRealtime=yes KeyringMode=private DevicePolicy=closed
		SystemCallArchitectures=native SystemCallFilter=@system-service RootDirectory=/v/rootfs MountAPIVFS=yes AmbientCapabilities= UMask=0077
		TasksMax=1024 MemoryMax=3G LimitCORE=0 BindPaths=/h/3:/opt/data`) {
		if !slices.Contains(props, want) {
			t.Errorf("the unit lost %s", want)
		}
	}
	for _, p := range props {
		if !strings.Contains(p, "=") || strings.HasPrefix(p, "BindPaths=") && p != "BindPaths=/h/3:/opt/data" {
			t.Errorf("odd rule %q", p)
		}
	}
}

func TestSealedEndsWithoutAController(t *testing.T) {
	dir, _ := os.MkdirTemp("", "hz")
	defer os.RemoveAll(dir)
	ln, err := net.Listen("unix", filepath.Join(dir, "a"))
	if err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	go func() { sealedAlone(filepath.Join(dir, "a"), 200*time.Millisecond); close(gone) }()
	select {
	case <-gone:
		t.Fatal("ended although the controller is there")
	case <-time.After(600 * time.Millisecond):
	}
	ln.Close()
	select {
	case <-gone:
	case <-time.After(10 * time.Second):
		t.Fatal("runs on alone")
	}
}

// Cookies do not know ports, so a script on Hermes's page can set some that the browser sends to Outpost, first even.
func TestAnotherPortCannotReplaceTheSession(t *testing.T) {
	c, _, _, _ := compatMux(t)
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "u1", Name: "sam", Role: roleUser}}
	mine, theirs := strings.TrimPrefix(signedIn(c, "u1"), "outpost_session="), strings.TrimPrefix(signedIn(c, adminID), "outpost_session=")
	who := func(cookie string) string {
		r := httptest.NewRequest("GET", "/api/me", nil)
		r.Header.Set("Cookie", cookie)
		if u := c.identify(r); u != nil {
			return u.ID
		}
		return ""
	}
	for _, x := range []string{"outpost_session=" + theirs + "; " + sessionCookie + "=" + mine, "outpost_session=junk; " + sessionCookie + "=" + mine, "outpost_session=" + mine} {
		if got := who(x); got != "u1" {
			t.Errorf("%s: %q", x, got)
		}
	}
	// A browser with the old cookie gets the new one.
	r := httptest.NewRequest("GET", "/api/me", nil)
	r.Header.Set("Cookie", "outpost_session="+mine)
	w := httptest.NewRecorder()
	c.auth(c.handleMe)(w, r)
	got := map[string]*http.Cookie{}
	for _, ck := range w.Result().Cookies() {
		got[ck.Name] = ck
	}
	if n, o := got[sessionCookie], got[oldSessionCookie]; n == nil || n.Value != mine || !n.HttpOnly || !n.Secure || n.Path != "/" || n.Domain != "" || n.MaxAge < 60 || o == nil || o.MaxAge >= 0 {
		t.Errorf("cookies: %v", w.Header())
	}
}

// What is in one person's Hermes does not keep the others from an update.
func TestSealedUpdateIsNotStoppedByOne(t *testing.T) {
	sealedRuns(t)
	h, host := sealedFixture(t)
	h.st.Version = nil
	set := sealedRegistry(t)
	set("1.0")
	if err := h.install(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.c.users = append(h.c.users, &User{ID: "u3", Name: "lee", Role: roleUser})
	for _, id := range []string{adminID, "u1", "u3"} {
		sealedReady(t, h, id)
	}
	bad := fmt.Sprintf("/home/%d:", h.st.Accounts["u1"].N)
	one := h.st.Version.ID
	host.broken = func(p []string) bool {
		all := strings.Join(p, " ")
		return strings.Contains(all, bad) && !strings.Contains(all, one)
	}
	set("1.1")
	if err := h.install(context.Background()); err == nil || !strings.Contains(err.Error(), "did not start for 1 account:") {
		t.Fatal(err)
	}
	if h.st.Version.Name != "1.1" || h.st.Bad != "" {
		t.Fatalf("%+v", h.st)
	}
	sealedReady(t, h, adminID)
	sealedReady(t, h, "u3")
}

func TestSealedLimits(t *testing.T) {
	h, host := sealedFixture(t)
	sealedReady(t, h, "u1")
	a := h.st.Accounts["u1"]
	a.Opened = time.Now()
	// More files than it may have.
	big, err := os.Create(filepath.Join(sealedHome(h.dir, a.N), "big"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(big.Truncate(sealedMaxHome+1), big.Close()); err != nil {
		t.Skip("no sparse files here")
	}
	h.measure()
	h.keep()
	if host.runs(h.kind.unit(a.N)) {
		t.Error("it runs on")
	}
	if _, err := h.start("u1", true); err == nil || !strings.Contains(err.Error(), "20.0 GB") && !strings.Contains(err.Error(), "20 GB") {
		t.Errorf("starts again: %v", err)
	}
	// Nobody gets a folder that is somebody's, also when state.json was lost.
	if err := os.Remove(filepath.Join(h.dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(h.dir, "state.json.bak"))
	h.load()
	if b, err := h.accountLocked(adminID); err != nil || b.N <= a.N {
		t.Errorf("%+v %v", b, err)
	}
	// A deleted or switched-off account does not start one.
	h.st.On, h.st.Version = true, &sealedVersion{ID: "v1"}
	for _, id := range []string{"u2", "nobody"} {
		if _, err := h.start(id, true); err == nil || h.st.Accounts[id] != nil {
			t.Errorf("%s: started", id)
		}
	}
	// Large requests.
	api := h.api(newSealedBox(h.kind, adminID, 9, "x"), h.st.Version)
	w := httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", io.LimitReader(zeros{}, sealedAPIBody+1)))
	if w.Code != 413 {
		t.Errorf("a large request: %d", w.Code)
	}
}

// A person who restarts, deletes or switches something off while everyone is moved to a new version says nothing about the version.
func TestSealedUpdateIsNotJudgedByAPerson(t *testing.T) {
	sealedRuns(t)
	press := map[string]func(*sealedApp) error{
		"restart": func(h *sealedApp) error { return h.stop("u1") },
		"delete":  func(h *sealedApp) error { return h.forget("u1") },
	}
	for name, press := range press {
		t.Run(name, func(t *testing.T) {
			h, host := sealedFixture(t)
			h.st.Version = nil
			set := sealedRegistry(t)
			set("1.0")
			if err := h.install(t.Context()); err != nil {
				t.Fatal(err)
			}
			sealedReady(t, h, "u1")
			one := h.st.Version.ID
			var hold atomic.Bool // sam's page does not get ready until the press
			token, page := h.st.Accounts["u1"].Token, host.page
			host.page = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hold.Load() && strings.Contains(r.Header.Get("Authorization"), token) {
					w.WriteHeader(503)
					return
				}
				page.ServeHTTP(w, r)
			})
			hold.Store(true)
			set("1.1")
			done := make(chan error, 1)
			go func() { done <- h.install(t.Context()) }()
			waitUntil(t, "the copy to start on the new version", func() bool {
				h.mu.Lock()
				defer h.mu.Unlock()
				b := h.boxes["u1"]
				return b != nil && b.version != one
			})
			if err := press(h); err != nil {
				t.Fatal(err)
			}
			hold.Store(false)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.st.Version.Name != "1.1" || h.st.Bad != "" {
				t.Errorf("now %s, bad %q", h.st.Version.Name, h.st.Bad)
			}
			if a := h.st.Accounts["u1"]; (a == nil) != (name == "delete") {
				t.Errorf("the account's record: %+v", a)
			}
		})
	}
}

// Check now in the evening does not cost that night's update; one look a night is enough.
func TestSealedLooksEveryNight(t *testing.T) {
	h, _ := sealedFixture(t)
	t.Setenv("OUTPOST_HERMES_REGISTRY", "http://127.0.0.1:1") // a look fails at once, and is noted
	night := time.Date(2031, 3, 5, 3, 0, 0, 0, time.Local)
	for _, x := range []struct {
		name    string
		checked time.Time
		now     time.Time
		look    bool
	}{
		{"the evening before", night.Add(-4 * time.Hour), night, true},
		{"just before the window", night.Add(-time.Hour - time.Minute), night, true},
		{"already this night", night.Add(-time.Minute), night, false},
		{"by day", night.Add(-24 * time.Hour), night.Add(9 * time.Hour), false},
		{"noted while the clock was ahead", night.Add(1000 * time.Hour), night, true},
	} {
		h.st.Checked, h.st.CheckErr = x.checked, ""
		h.c.restartHold = &restartHold{State: "waiting"}
		if h.nightly(x.now); h.st.CheckErr != "" {
			t.Errorf("%s: looked although the controller is about to restart", x.name)
		}
		h.c.restartHold = nil
		h.nightly(x.now)
		if (h.st.CheckErr != "") != x.look {
			t.Errorf("%s: looked %v", x.name, !x.look)
		}
	}
}

func TestSealedIsNotSwitchedOnWhileItIsRemoved(t *testing.T) {
	h, _ := sealedFixture(t)
	h.st.On = false
	set := func(body string) int {
		w := httptest.NewRecorder()
		h.handleSettings(w, httptest.NewRequest("POST", "/api/apps/hermes/settings", strings.NewReader(body)))
		return w.Code
	}
	h.begin("Removing Hermes")
	if code := set(`{"on":true}`); code != 409 || h.st.On {
		t.Errorf("during a removal: %d, on %v", code, h.st.On)
	}
	if code := set(`{"on":false}`); code != 200 {
		t.Errorf("switching it off: %d", code)
	}
	h.end(nil)
	if code := set(`{"on":true}`); code != 200 || !h.st.On {
		t.Errorf("after it: %d, on %v", code, h.st.On)
	}
}

// A restart of the controller would cut off the download, or leave an update half done.
func TestSealedInstallHoldsTheRestart(t *testing.T) {
	h, _ := sealedFixture(t)
	if got := h.c.transfers(); len(got) != 0 {
		t.Fatalf("nothing runs: %v", got)
	}
	h.begin("Looking for the newest version")
	h.step("Downloading", 43, 100)
	if got := h.c.transfers(); !slices.Equal(got, []string{"Hermes: Downloading (43%)"}) {
		t.Errorf("a download: %v", got)
	}
	h.end(errors.New("it broke"))
	if got := h.c.transfers(); len(got) != 0 {
		t.Errorf("after it: %v", got)
	}
}

// The app's own prompts need a long context. A short question that it hands on does not.
func TestSealedHandsAShortQuestionToAnyModel(t *testing.T) {
	h, _ := sealedFixture(t)
	api := h.api(newSealedBox(h.kind, "u1", 1, "tok"), h.st.Version)
	ask := func(path, body string) string {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest("POST", "http://outpost"+path, strings.NewReader(body)))
		return w.Body.String()
	}
	if got := ask("/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ask_local_model","arguments":{"prompt":"hi there"}}}`); !strings.Contains(got, "echo: hi there") {
		t.Errorf("a question over MCP: %s", got)
	}
	if got := ask("/v1/chat/completions", `{"model":"auto","messages":[{"role":"user","content":"hi there"}]}`); !strings.Contains(got, "64000") {
		t.Errorf("its own prompt went to a small model: %s", got)
	}
}

// A copy runs on its person's time zone, or else on the controller's, never on one that its files do not know.
func TestSealedTimeZone(t *testing.T) {
	t.Setenv("TZ", "Europe/Paris")
	h, host := sealedFixture(t)
	zones := filepath.Join(sealedVersions(h.dir), "v1", "rootfs", "usr/share/zoneinfo")
	for _, z := range []string{"Europe/Paris", "America/Indiana/Indianapolis", "Asia/Tokyo"} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(zones, z)), 0o755), os.WriteFile(filepath.Join(zones, z), nil, 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	visit := func(zone string) string {
		t.Helper()
		r := httptest.NewRequest("GET", "https://ctl.example.local:8446/", nil)
		r.AddCookie(&http.Cookie{Name: zoneCookie, Value: zone})
		h.noteZone("u1", r)
		b := sealedReady(t, h, "u1")
		h.mu.Lock()
		defer h.mu.Unlock()
		return b.zone
	}
	starts := func() int { host.mu.Lock(); defer host.mu.Unlock(); return len(host.starts) }
	for _, x := range []struct {
		browser, runs string
		starts        int
	}{
		{"../../etc/passwd", "Europe/Paris", 1},
		{"UTC", "Europe/Paris", 1},
		{"America/Indianapolis", "America/Indiana/Indianapolis", 2}, // the zone was not known: once more, with it
		{"Asia/Tokyo", "America/Indiana/Indianapolis", 2},           // on a journey: from the next start
	} {
		if got := visit(x.browser); got != x.runs || starts() != x.starts {
			t.Errorf("%s: runs on %q after %d starts, want %q after %d", x.browser, got, starts(), x.runs, x.starts)
		}
	}
	if err := h.stop("u1"); err != nil {
		t.Fatal(err)
	}
	if got := visit("Asia/Tokyo"); got != "Asia/Tokyo" {
		t.Errorf("after a restart: %q", got)
	}
	h.st.Accounts["u1"].Zone = ""
	_ = h.stop("u1")
	sealedReady(t, h, "u1")
	if n, got := starts(), visit("Mars/Olympus"); got != "Europe/Paris" || starts() != n {
		t.Errorf("a zone the app does not know: %q, %d starts more", got, starts()-n)
	}
}

func TestControllerZone(t *testing.T) {
	t.Setenv("TZ", "")
	etc := t.TempDir()
	if z := controllerZone(etc); z != "" {
		t.Error(z)
	}
	if err := os.WriteFile(filepath.Join(etc, "timezone"), []byte("Asia/Tokyo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if z := controllerZone(etc); z != "Asia/Tokyo" {
		t.Error(z)
	}
	if err := os.Symlink("../usr/share/zoneinfo/America/New_York", filepath.Join(etc, "localtime")); err != nil {
		t.Skip(err)
	}
	if z := controllerZone(etc); z != "America/New_York" {
		t.Error(z)
	}
}
