package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// runFakeLlamaServer is the test binary run under the name llama-server: it answers /health
// on --port and writes its pid into $OUTPOST_FAKE_PIDS/<pid>.
func runFakeLlamaServer(args []string) {
	if slices.Contains(args, "--help") || slices.Contains(args, "--version") {
		return // asked what it can do, not to serve: a server that never answers costs the asker its whole time limit
	}
	port := "0"
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--port" {
			port = args[i+1]
		}
	}
	// $OUTPOST_FAKE_BROKEN: "mmproj" ends as llama-server does when it cannot read the projector it is given, "model" as
	// with a model it does not know (model_needs_test.go).
	switch broken := os.Getenv("OUTPOST_FAKE_BROKEN"); {
	case broken == "mmproj" && slices.Contains(args, "--mmproj"):
		fmt.Fprintln(os.Stderr, "E mtmd_init_from_file: error: unknown projector type: muse-glimmer-1.5")
		fmt.Fprintln(os.Stderr, "E srv load_model: failed to load multimodal model, 'mmproj-a.gguf'")
		os.Exit(1)
	case broken == "model":
		fmt.Fprintln(os.Stderr, "E llama_model_load: error loading model: unknown model architecture")
		os.Exit(1)
	}
	if i := slices.Index(args, "--rpc"); i >= 0 && i+1 < len(args) { // as llama.cpp: it asks each helper, and goes on without one that does not answer
		for _, addr := range strings.Split(args[i+1], ",") {
			if c, err := net.Dial("tcp", addr); err == nil {
				_, _ = c.Write(make([]byte, 4*rpcGreeting))
				_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
				_, err = io.ReadFull(c, make([]byte, 4*rpcGreeting))
				c.Close()
				if err != nil && os.Getenv("OUTPOST_FAKE_NEEDS_HELPERS") != "" { // the model does not fit without it
					fmt.Fprintln(os.Stderr, "failed to allocate buffer")
					os.Exit(1)
				}
			}
		}
	}
	if dir := os.Getenv("OUTPOST_FAKE_PIDS"); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, strconv.Itoa(os.Getpid())), nil, 0o644)
	}
	if os.Getenv("OUTPOST_FAKE_BUSY") != "" { // computes all the time, as a server that reads a big model
		go func() {
			for x := uint(0); ; x++ {
				runtime.KeepAlive(x)
			}
		}()
	}
	if f := os.Getenv("OUTPOST_FAKE_POOL"); f != "" {
		if b, _ := os.ReadFile(f); strings.HasPrefix(string(b), "lost") { // a new server has its wits back
			_ = os.WriteFile(f, nil, 0o644)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		// $OUTPOST_FAKE_SICK names a file: while it is there the server runs but never becomes ready.
		if f := os.Getenv("OUTPOST_FAKE_SICK"); f != "" {
			if _, err := os.Stat(f); err == nil {
				w.WriteHeader(503)
				return
			}
		}
		w.WriteHeader(200)
	})
	// $OUTPOST_FAKE_ASKED names a folder: the first small server that is asked something is in trouble (node_engines_second_read_test.go).
	// $OUTPOST_FAKE_TROUBLE says how: "" gives that request no answer, "card" fails it and all that follow, as with a lost
	// graphics card, "stop" answers it as llama-server does when it is asked to end.
	var trouble atomic.Bool
	small := func(w http.ResponseWriter, r *http.Request, answer string) {
		_, _ = io.Copy(io.Discard, r.Body)
		if dir := os.Getenv("OUTPOST_FAKE_ASKED"); dir != "" && os.Mkdir(filepath.Join(dir, "asked"), 0o755) == nil {
			trouble.Store(true)
		}
		if !trouble.Load() {
			io.WriteString(w, answer)
			return
		}
		switch os.Getenv("OUTPOST_FAKE_TROUBLE") {
		case "card":
			w.WriteHeader(500)
			io.WriteString(w, `{"error":{"code":500,"message":"Compute error.","type":"server_error"}}`)
		case "stop":
			w.WriteHeader(503)
			io.WriteString(w, `{"error":{"code":503,"message":"server is shutting down","type":"unavailable_error"}}`)
		default:
			<-r.Context().Done()
		}
	}
	for path, answer := range map[string]string{
		"/v1/embeddings": `{"data":[{"index":0,"embedding":[1,0]}],"usage":{"prompt_tokens":3}}`,
		"/v1/rerank":     `{"results":[{"index":0,"relevance_score":0.5}]}`,
		"/v1/systemone":  `{"answers":{"q":{"choice":"yes","confidence":0.9,"probabilities":{"yes":0.9,"no":0.1}}}}`,
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { small(w, r, answer) })
	}
	mux.HandleFunc("/props", func(w http.ResponseWriter, r *http.Request) { // as a real one started with a key: not without it
		// $OUTPOST_FAKE_NOKEY: a build that does not ask for the key here.
		if key := os.Getenv("LLAMA_API_KEY"); key != "" && os.Getenv("OUTPOST_FAKE_NOKEY") == "" && r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(401)
		}
	})
	var cardLost atomic.Bool
	var broken atomic.Pointer[string]                                                     // what every question is answered with from now on
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) { // one short answer (node_timing_test.go)
		if os.Getenv("OUTPOST_FAKE_CARD") != "" { // node_lostcard_test.go: as llama.cpp, whose card stays lost for as long as the program runs
			body, _ := io.ReadAll(r.Body)
			once := strings.Contains(string(body), "too much once")
			if strings.Contains(string(body), "lose the card") {
				cardLost.Store(true)
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"half an\"}}]}\n\ndata: {\"error\":{\"code\":500,\"message\":\"Compute error.\",\"type\":\"server_error\"}}\n\n")
				return
			}
			if _, after, ok := strings.Cut(string(body), "break with "); ok { // "break with WORDS.": every question from now on
				said, _, _ := strings.Cut(after, ".")
				broken.Store(&said)
			}
			said := broken.Load()
			if _, after, ok := strings.Cut(string(body), "refuse with "); ok && said == nil { // this question alone
				one, _, _ := strings.Cut(after, ".")
				said = &one
			}
			if said != nil {
				w.WriteHeader(500)
				fmt.Fprintf(w, `{"error":{"code":500,"message":%q,"type":"server_error"}}`, *said)
				return
			}
			if once || cardLost.Load() {
				w.WriteHeader(500)
				fmt.Fprint(w, `{"error":{"code":500,"message":"Compute error.","type":"server_error"}}`)
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if slices.Contains(args, "--mmproj") && slices.Contains(args, "--no-mmproj-offload") { // the speech server
			small(w, r, `{"choices":[{"message":{"content":"hello"}}]}`)
			return
		}
		// $OUTPOST_FAKE_POOL names a file that says what goes wrong (node_poolcheck_test.go); each question goes on record beside it.
		if f := os.Getenv("OUTPOST_FAKE_POOL"); f != "" {
			body, _ := io.ReadAll(r.Body)
			if rec, err := os.OpenFile(f+".asked", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
				fmt.Fprintln(rec, len(body))
				rec.Close()
			}
			mode, _ := os.ReadFile(f)
			long := len(body) > 5000
			progress := func(n int) {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{}}],\"prompt_progress\":{\"total\":4000,\"cache\":0,\"processed\":%d,\"time_ms\":1}}\n\n", n)
				w.(http.Flusher).Flush()
			}
			own := strings.Contains(string(body), poolShortAsk)
			switch {
			case string(mode) == "lost" || string(mode) == "always" || string(mode) == "loops" && !own && !long || string(mode) == "lost long" && !own: // node_poolcollapse_test.go
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", "Well, "+strings.Repeat("@ ", 1500))
				return
			case strings.HasPrefix(string(mode), "say "): // "say short|long": that piece 24 times
				a, b, _ := strings.Cut(string(mode)[4:], "|")
				if long {
					a = b
				}
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", strings.Repeat(a, 24))
				return
			case string(mode) == "fail" && long: // the first batch is read, and the second cannot be computed
				progress(2048)
				fmt.Fprint(w, "data: {\"error\":{\"code\":500,\"message\":\"Compute error.\",\"type\":\"server_error\"}}\n\n")
				return
			case string(mode) == "latehang" && long:
				time.Sleep(300 * time.Millisecond)
				progress(2048)
				<-r.Context().Done()
				return
			case string(mode) == "hang" && long: // reads one batch, and then two helpers wait for each other
				progress(2048)
				<-r.Context().Done()
				return
			case string(mode) == "slow" && long:
				for n := 1; r.Context().Err() == nil; n++ {
					progress(n)
					time.Sleep(50 * time.Millisecond)
				}
				return
			case string(mode) == "die" && long:
				os.Exit(1)
			case string(mode) == "refuse":
				w.WriteHeader(400)
				return
			}
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	})
	os.Exit(func() int {
		if err := http.ListenAndServe("127.0.0.1:"+port, mux); err != nil {
			fmt.Fprintf(os.Stderr, "couldn't bind HTTP server socket, hostname: 127.0.0.1, port: %s\nexiting due to HTTP server error\n", port) // llama-server's words
			return 1
		}
		return 0
	}())
}

func fakeLlamaProc(t *testing.T) (*llamaMgr, *runtimeRecord, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a symlinked test binary as llama-server")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "llama-server")
	if err := os.Symlink(os.Args[0], bin); err != nil {
		t.Skip("cannot symlink the test binary:", err)
	}
	pids := filepath.Join(dir, "pids")
	t.Setenv("OUTPOST_FAKE_PIDS", pids)
	n := &Node{dataDir: dir, stats: newStatSampler()}
	n.rpc = newRPCMgr(n)
	l := newLlamaMgr(n)
	n.llama = l
	return l, &runtimeRecord{ServerPath: bin}, pids
}

func TestLlamaStartSupersededLeavesNoProcess(t *testing.T) {
	l, rt, pids := fakeLlamaProc(t)
	e, ok := l.stopIf(l.begin())
	if !ok {
		t.Fatal("first request must be allowed to stop")
	}
	l.stop() // something else (a switch to lending, an unload) stopped the node meanwhile
	err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, e)
	if !errors.Is(err, errSuperseded) {
		t.Fatalf("want errSuperseded, got %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if p := fakeAlive(t, pids); len(p) != 0 {
		t.Fatalf("stray llama-server: %v", p)
	}
	if m, _, _, _ := l.status(); m != "" {
		t.Fatalf("a superseded start must not register a model, status says %q", m)
	}
}

func TestLlamaStopIfStaleKeepsNewerServer(t *testing.T) {
	l, rt, pids := fakeLlamaProc(t)
	t1 := l.begin()
	t2 := l.begin()
	e2, ok := l.stopIf(t2) // the newer request gets there first and starts its server
	if !ok {
		t.Fatal("newer request must stop")
	}
	if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, e2); err != nil {
		t.Fatal(err)
	}
	if err := l.waitReady(e2, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.stopIf(t1); ok { // the older request wakes up late: it must not touch the server
		t.Fatal("stopIf with an old ticket must do nothing")
	}
	if p := fakeAlive(t, pids); len(p) != 1 {
		t.Fatalf("server should still run: %v", p)
	}
	if _, ok := l.stopIf(l.begin()); !ok {
		t.Fatal("a newer ticket must stop")
	}
	time.Sleep(200 * time.Millisecond)
	if p := fakeAlive(t, pids); len(p) != 0 {
		t.Fatalf("server should be gone: %v", p)
	}
}

func TestLlamaWaitReadySuperseded(t *testing.T) {
	l, rt, _ := fakeLlamaProc(t)
	defer l.stop()
	e, _ := l.stopIf(l.begin())
	if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, e); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.stopIf(l.begin()); !ok { // replaced before the server answered
		t.Fatal("newer request must stop")
	}
	if err := l.waitReady(e, 10*time.Second); !errors.Is(err, errSuperseded) {
		t.Fatalf("want errSuperseded, got %v", err)
	}
	if _, ready, _, _ := l.status(); ready {
		t.Fatal("a replaced load must not mark another server ready")
	}
}

func TestLlamaUnloadAfterLoadWins(t *testing.T) {
	// Requests take tickets in arrival order: load, then unload. Whichever goroutine runs
	// first, the unload is the newest, so a load that wakes up late finds itself replaced.
	l, _, _ := fakeLlamaProc(t)
	loadTicket := l.begin()
	unloadTicket := l.begin()
	if _, ok := l.stopIf(unloadTicket); !ok {
		t.Fatal("the unload holds the newest ticket")
	}
	if _, ok := l.stopIf(loadTicket); ok {
		t.Fatal("the older load must be replaced by the later unload")
	}
}

// A newer request that fails early (it never stops the server) does not replace a load that
// is already running.
func TestLlamaRefusedRequestDoesNotDisturbRunningLoad(t *testing.T) {
	l, rt, _ := fakeLlamaProc(t)
	defer l.stop()
	e, ok := l.stopIf(l.begin())
	if !ok {
		t.Fatal("stop refused")
	}
	if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, e); err != nil {
		t.Fatal(err)
	}
	l.begin() // e.g. a load request that is refused ("inference is running", model missing)
	if err := l.waitReady(e, 10*time.Second); err != nil {
		t.Fatalf("the running load was disturbed: %v", err)
	}
}

// An unconditional stop (lending memory, an update) makes every earlier request stale.
func TestLlamaUnconditionalStopMakesEarlierRequestsStale(t *testing.T) {
	l, _, _ := fakeLlamaProc(t)
	ticket := l.begin()
	l.stop()
	if _, ok := l.stopIf(ticket); ok {
		t.Fatal("a request that began before an unconditional stop must not proceed")
	}
	if _, ok := l.stopIf(l.begin()); !ok {
		t.Fatal("a request that began after it may")
	}
}

// fakeAlive lists the fake servers (by the pid files they wrote) that are still running.
func fakeAlive(t *testing.T, dir string) []int {
	t.Helper()
	ents, _ := os.ReadDir(dir)
	var out []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || !testPidAlive(pid) {
			continue
		}
		if b, err := os.ReadFile("/proc/" + e.Name() + "/stat"); err == nil {
			// a killed child nobody has reaped yet is a zombie, not a stray server
			if i := bytes.LastIndexByte(b, ')'); i >= 0 && i+2 < len(b) && b[i+2] == 'Z' {
				continue
			}
		}
		out = append(out, pid)
	}
	return out
}

// A load that stops its own failed server must not make a newer request (that has begun and is
// still being checked) stale.
func TestLlamaOwnStopKeepsNewerTicketValid(t *testing.T) {
	l, _, _ := fakeLlamaProc(t)
	e, _ := l.stopIf(l.begin())
	newer := l.begin()
	if _, ok := l.stopOwn(e); !ok {
		t.Fatal("own stop refused")
	}
	if _, ok := l.stopIf(newer); !ok {
		t.Fatal("a newer request was made stale by another load's own stop")
	}
}
