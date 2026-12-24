//go:build perf

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// TestSimulatedCluster joins many simulated nodes to a controller that is already running, over its real TLS port and
// with real join codes, and keeps them connected at the real heartbeat rate, so the web UI, a rollout or a script can
// be tried against a big cluster. It does nothing unless OUTPOST_SIM_URL is set:
//
//	sh testing/e2e/run.sh up
//	OUTPOST_SIM_URL=https://127.0.0.1:18460 OUTPOST_SIM_PW="$(sh testing/e2e/run.sh pw)" OUTPOST_SIM_NODES=500 \
//	  go test -tags perf -run TestSimulatedCluster -v -timeout 0 ./cmd/outpost
//
// OUTPOST_SIM_MODELS is how many models each node holds (default 10), OUTPOST_SIM_SECONDS how long they stay (default
// until interrupted). SIGUSR1 cuts every connection at once and times how long they need to be back. A node told to
// update downloads the program, checks it, reports as a real node does and comes back on the new version. Nodes run no
// model and no command: they answer a model call or a command as if it worked.
func TestSimulatedCluster(t *testing.T) {
	base := os.Getenv("OUTPOST_SIM_URL")
	if base == "" {
		t.Skip("OUTPOST_SIM_URL is not set")
	}
	num := func(key string, def int) int {
		if v, err := strconv.Atoi(os.Getenv(key)); err == nil && v > 0 {
			return v
		}
		return def
	}
	s := &simCluster{t: t, base: base, models: num("OUTPOST_SIM_MODELS", 10)}
	n := num("OUTPOST_SIM_NODES", 100)
	jar, _ := cookiejar.New(nil)
	s.http = &http.Client{Jar: jar, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, MaxIdleConnsPerHost: 16}} // a rig's self-signed certificate
	s.post("/api/login", map[string]string{"password": os.Getenv("OUTPOST_SIM_PW")}, nil)

	t0 := time.Now()
	s.nodes = make([]*simNode, n)
	var wg sync.WaitGroup
	next := make(chan int)
	for w := 0; w < 8; w++ { // eight machines being added at a time
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				var tok struct{ Token string }
				s.post("/api/tokens", map[string]string{}, &tok)
				cfg, err := doJoin(tok.Token, fmt.Sprintf("sim%04d", i), nil)
				if err != nil {
					t.Error(err)
					continue
				}
				s.nodes[i] = &simNode{s: s, i: i, key: cfg.NodeKey, version: Version}
			}
		}()
	}
	for i := range s.nodes {
		next <- i
	}
	close(next)
	wg.Wait()
	if t.Failed() {
		return
	}
	t.Logf("sim: %d nodes joined in %v", n, time.Since(t0).Round(time.Millisecond))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t0 = time.Now()
	for _, nd := range s.nodes {
		wg.Add(1)
		go func() { defer wg.Done(); nd.run(ctx) }()
	}
	s.waitOnline(t0, "connected")

	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGUSR1, os.Interrupt, syscall.SIGTERM)
	var end <-chan time.Time
	if secs := num("OUTPOST_SIM_SECONDS", 0); secs > 0 {
		end = time.After(time.Duration(secs) * time.Second)
	}
	for stop := false; !stop; {
		select {
		case <-end:
			stop = true
		case g := <-sig:
			if g != syscall.SIGUSR1 {
				stop = true
				break
			}
			t0 := time.Now()
			for _, nd := range s.nodes {
				nd.drop()
			}
			s.waitOnline(t0, "back after a cut")
		}
	}
	cancel()
	wg.Wait()
	if d := s.updated.durations(); len(d) > 0 {
		t.Logf("sim: %d updates: half done within %v, the last after %v; %d failed", len(d), d[len(d)/2].Round(time.Millisecond), d[len(d)-1].Round(time.Millisecond), s.updFailed.Load())
	}
}

type simCluster struct {
	t         *testing.T
	base      string
	http      *http.Client
	models    int
	nodes     []*simNode
	online    atomic.Int64
	updated   latencies // how long each update took, from its message to the reconnect
	updFailed atomic.Int64
}

func (l *latencies) durations() []time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := append([]time.Duration(nil), l.d...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (s *simCluster) post(path string, body, into any) {
	b, _ := json.Marshal(body)
	resp, err := s.http.Post(s.base+path, "application/json", bytes.NewReader(b))
	if err != nil {
		s.t.Errorf("%s: %v", path, err)
		return
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		s.t.Errorf("%s: %s %s", path, resp.Status, got)
		return
	}
	if into != nil {
		if err := json.Unmarshal(got, into); err != nil {
			s.t.Errorf("%s: %v", path, err)
		}
	}
}

func (s *simCluster) waitOnline(t0 time.Time, what string) {
	for time.Since(t0) < 2*time.Minute {
		if s.online.Load() == int64(len(s.nodes)) {
			s.t.Logf("sim: %d nodes %s in %v", len(s.nodes), what, time.Since(t0).Round(time.Millisecond))
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.t.Errorf("only %d of %d nodes %s within 2 minutes", s.online.Load(), len(s.nodes), what)
}

// simNode is one simulated node.
type simNode struct {
	s   *simCluster
	i   int
	key string

	mu       sync.Mutex
	version  string
	ws       *websocket.Conn
	updStart time.Time
}

// drop cuts the connection without a word, as a network failure does.
func (nd *simNode) drop() {
	nd.mu.Lock()
	defer nd.mu.Unlock()
	if nd.ws != nil {
		nd.ws.CloseNow()
		nd.ws = nil
		nd.s.online.Add(-1)
	}
}

func (nd *simNode) run(ctx context.Context) {
	for ctx.Err() == nil {
		if err := nd.session(ctx); err != nil && ctx.Err() == nil {
			nd.s.t.Logf("sim node %d: %v", nd.i, err)
			time.Sleep(time.Second)
		}
	}
}

func (nd *simNode) session(ctx context.Context) error {
	ws, _, err := websocket.Dial(ctx, "wss"+strings.TrimPrefix(nd.s.base, "https")+"/v1/node/ws", &websocket.DialOptions{HTTPClient: nd.s.http, HTTPHeader: http.Header{"Authorization": {"Bearer " + nd.key}}})
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(64 << 20)
	h := perfHello(nd.i)
	h.Hostname = fmt.Sprintf("sim%04d", nd.i)
	nd.mu.Lock()
	h.AgentVersion = nd.version
	nd.mu.Unlock()
	h.Models = nil
	for m := 0; m < nd.s.models; m++ {
		name := fmt.Sprintf("model-%d-q4_k_m", m)
		h.Models = append(h.Models, ModelInfo{Name: name, Bytes: int64(m%30+1) << 30, Files: []ModelFile{{Path: name + ".gguf", Bytes: int64(m%30+1) << 30, SHA256: strings.Repeat("0", 64)}}})
	}
	var wmu sync.Mutex
	send := func(kind string, body any) error {
		b, err := newEnvelope(kind, body)
		if err != nil {
			return err
		}
		wmu.Lock()
		defer wmu.Unlock()
		return ws.Write(ctx, websocket.MessageText, b)
	}
	if err := send("node.hello", h); err != nil {
		return err
	}
	_, msg, err := ws.Read(ctx)
	if err != nil {
		return err
	}
	var env Envelope
	if json.Unmarshal(msg, &env) != nil || env.Type != "node.welcome" {
		return fmt.Errorf("expected node.welcome, got %q", env.Type)
	}
	nd.mu.Lock()
	nd.ws = ws
	if !nd.updStart.IsZero() {
		nd.s.updated.add(time.Since(nd.updStart))
		nd.updStart = time.Time{}
	}
	nd.mu.Unlock()
	nd.s.online.Add(1)
	defer nd.drop()

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		wait := time.Duration(nd.i*7919%1000) * heartbeatSeconds * time.Millisecond // real nodes do not report all in the same moment
		for k := 0; ; k++ {
			if send("node.heartbeat", perfHeartbeat(nd.i, k)) != nil {
				return
			}
			select {
			case <-sctx.Done():
				return
			case <-time.After(wait):
			}
			wait = heartbeatSeconds * time.Second
		}
	}()
	for {
		_, msg, err := ws.Read(ctx)
		if err != nil {
			return nil
		}
		var env Envelope
		if json.Unmarshal(msg, &env) != nil {
			continue
		}
		switch env.Type {
		case "job.dispatch":
			var j JobDispatch
			_ = json.Unmarshal(env.Body, &j)
			out := json.RawMessage(`{"exit_code":0}`)
			if j.Kind == "inference" {
				out = json.RawMessage(`{"content":"OK","tokens_per_sec":20,"output_tokens":1}`)
			}
			_ = send("job.result", JobResult{JobID: j.JobID, Status: "succeeded", Output: out, EndedAt: time.Now()})
		case "node.update":
			var u NodeUpdate
			_ = json.Unmarshal(env.Body, &u)
			nd.mu.Lock()
			nd.updStart = time.Now()
			nd.mu.Unlock()
			go func() {
				if err := nd.update(ctx, u, send); err != nil {
					nd.s.updFailed.Add(1)
					_ = send("node.update_status", UpdateStatus{Version: u.Version, State: "failed", Error: err.Error()})
					return
				}
				nd.mu.Lock()
				nd.version = u.Version
				nd.mu.Unlock()
				nd.drop()
			}()
		}
	}
}

// update downloads the release as a node does and says where it is.
func (nd *simNode) update(ctx context.Context, u NodeUpdate, send func(string, any) error) error {
	_ = send("node.update_status", UpdateStatus{Version: u.Version, State: "downloading", BytesTotal: u.Bytes})
	req, _ := http.NewRequestWithContext(ctx, "GET", nd.s.base+"/v1/releases/"+u.Platform, nil)
	req.Header.Set("Authorization", "Bearer "+nd.key)
	resp, err := nd.s.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, resp.Body); err != nil {
		return err
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != u.SHA256 {
		return fmt.Errorf("the download has checksum %s, want %s (%s)", got, u.SHA256, resp.Status)
	}
	return send("node.update_status", UpdateStatus{Version: u.Version, State: "restarting"})
}
