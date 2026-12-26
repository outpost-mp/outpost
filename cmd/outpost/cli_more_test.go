package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// moreStub is a controller stub for the nodes, models, saved and ask commands. Tokens: "tok" is full access,
// "run" may only start saved tasks and read their status, as authRun allows.
type moreStub struct {
	*httptest.Server
	mu        sync.Mutex
	posts     map[string]string // path -> body of the last POST
	loaded    atomic.Bool       // after a load, the next state shows the model ready
	statusGet atomic.Int32
}

func newMoreStub(t *testing.T) *moreStub {
	t.Helper()
	s := &moreStub{posts: map[string]string{}}
	mux := http.NewServeMux()
	full := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok" {
				writeJSON(w, 401, map[string]string{"error": "login required"})
				return
			}
			h(w, r)
		}
	}
	run := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if a := r.Header.Get("Authorization"); a != "Bearer tok" && a != "Bearer run" {
				writeJSON(w, 401, map[string]string{"error": "login required"})
				return
			}
			h(w, r)
		}
	}
	record := func(reply any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var b strings.Builder
			buf := make([]byte, 4096)
			n, _ := r.Body.Read(buf)
			b.Write(buf[:n])
			s.mu.Lock()
			s.posts[r.URL.Path] = b.String()
			s.mu.Unlock()
			if strings.HasSuffix(r.URL.Path, "/load") {
				s.loaded.Store(true)
			}
			writeJSON(w, 200, reply)
		}
	}
	mux.HandleFunc("GET /api/state", full(func(w http.ResponseWriter, r *http.Request) {
		hb := map[string]any{"loaded_model": "old.gguf", "inference_ready": true}
		if s.loaded.Load() {
			hb = map[string]any{"loaded_model": "qwen3-coder-30b.gguf", "inference_ready": true}
		}
		writeJSON(w, 200, map[string]any{"version": "1.2.3", "nodes": []map[string]any{
			{"id": "node_aaa", "name": "gpu-box", "online": true, "heartbeat": hb,
				"hello": map[string]any{"agent_version": "1.2.3", "os": "linux", "arch": "amd64", "ram_bytes": 64 << 30,
					"gpus": []map[string]any{{"name": "RTX 4090", "vram_bytes": 24 << 30}, {"name": "iGPU", "integrated": true}}},
				"load_prefs": map[string]any{"name": "other.gguf", "ctx": 4096, "gpu_layers": "10"}},
			{"id": "node_bbb", "name": "cpu-server", "online": true, "heartbeat": map[string]any{"paused": true}},
			{"id": "node_ccc", "name": "gpu-laptop", "online": false},
		}})
	}))
	mux.HandleFunc("GET /api/nodes/node_aaa/logs", full(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, LogTail{Source: r.URL.Query().Get("source"), Text: "line " + r.URL.Query().Get("lines")})
	}))
	mux.HandleFunc("POST /api/nodes/{id}/pause", full(record(map[string]bool{"ok": true})))
	mux.HandleFunc("POST /api/nodes/{id}/restart", full(record(map[string]bool{"ok": true})))
	mux.HandleFunc("POST /api/nodes/{id}/unload", full(record(map[string]bool{"ok": true})))
	mux.HandleFunc("POST /api/nodes/{id}/load", full(record(map[string]bool{"ok": true})))
	mux.HandleFunc("GET /api/nodes/node_aaa/load-options", full(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"options": []LoadOption{{Name: "qwen3-coder-30b.gguf", Ctx: 32768, SpeedNote: "Expect ~40 tok/s"}}})
	}))
	mux.HandleFunc("GET /api/models", full(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"models": []map[string]any{
			{"name": "qwen3-coder-30b.gguf", "status": "ready", "bytes_total": 18 << 30},
			{"name": "qwen3-coder-30b-instruct-long-name.gguf", "status": "ready", "bytes_total": 18 << 30},
			{"name": "big.gguf", "status": "downloading", "bytes_done": 1 << 30, "bytes_total": 4 << 30},
			{"name": "old.gguf", "status": "ready", "bytes_total": 2 << 30, "vision": true},
		}})
	}))
	mux.HandleFunc("GET /api/templates", full(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, []map[string]any{{"id": "tpl_1", "name": "Nightly lint", "headless": true}, {"id": "tpl_2", "name": "Weekly report"}})
	}))
	mux.HandleFunc("POST /api/templates/tpl_1/run", run(record(map[string]string{"id": "task_9"})))
	mux.HandleFunc("GET /api/templates/tpl_1/status", run(func(w http.ResponseWriter, r *http.Request) {
		st := "running"
		if s.statusGet.Add(1) > 1 {
			st = "done"
		}
		writeJSON(w, 200, map[string]any{"task": "task_9", "status": st, "test_status": "passing"})
	}))
	mux.HandleFunc("GET /api/tasks/{id}", full(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"id": r.PathValue("id"), "status": "done", "events": []TaskEvent{
			{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Level: "info", Text: "planned"},
			{Time: time.Date(2026, 1, 2, 3, 4, 6, 0, time.UTC), Level: "error", Text: "test failed"}}})
	}))
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "Bearer tok" && a != "Bearer chat" {
			writeJSON(w, 401, map[string]any{"error": map[string]any{"message": "missing or unknown API token", "type": "invalid_request_error"}})
			return
		}
		var req struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct{ Role, Content string }
		}
		json.NewDecoder(r.Body).Decode(&req)
		got := req.Messages[len(req.Messages)-1].Content
		w.Header().Set("Content-Type", "text/event-stream")
		chunk := func(delta map[string]any, finish any) {
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		chunk(map[string]any{"reasoning_content": "hmm"}, nil)
		chunk(map[string]any{"content": "echo: "}, nil)
		chunk(map[string]any{"content": got + " [" + req.Model + "]"}, nil)
		chunk(map[string]any{}, "stop")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	s.Server = httptest.NewTLSServer(mux)
	return s
}

func (s *moreStub) run(t *testing.T, token string, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("OUTPOST_TOKEN", token)
	return runWith(t, append(args, "--controller", s.URL, "--fingerprint", fpOf(s.Server))...)
}

func (s *moreStub) posted(path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.posts[path]
}

func TestParseArgsMixesFlagsAndPositionals(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	n := fs.Int("lines", 0, "")
	b := fs.Bool("f", false, "")
	pos, err := parseArgs(fs, []string{"a", "--lines", "5", "b", "-f", "--", "-c", "d"})
	if err != nil || *n != 5 || !*b || !reflect.DeepEqual(pos, []string{"a", "b", "-c", "d"}) {
		t.Fatalf("pos %q lines %d f %v err %v", pos, *n, *b, err)
	}
}

func TestFindNode(t *testing.T) {
	nodes := []cliNode{{ID: "node_aaa", Name: "gpu-box"}, {ID: "node_bbb", Name: "gpu-laptop"}, {ID: "node_ccc", Name: "cpu"}}
	for want, id := range map[string]string{"node_bbb": "node_bbb", "GPU-BOX": "node_aaa", "gpu-l": "node_bbb", "cp": "node_ccc", "node_c": "node_ccc"} {
		if n, err := findNode(nodes, want); err != nil || n.ID != id {
			t.Errorf("%s: got %v %v", want, n, err)
		}
	}
	if _, err := findNode(nodes, "gpu"); err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Errorf("ambiguous: %v", err)
	}
	if _, err := findNode(nodes, "mac"); err == nil || !strings.Contains(err.Error(), "cpu, gpu-box, gpu-laptop") {
		t.Errorf("missing: %v", err)
	}
}

func TestCLINodesListLogsAndActions(t *testing.T) {
	s := newMoreStub(t)
	defer s.Close()
	code, out, e := s.run(t, "tok", "nodes")
	if code != 0 || !strings.Contains(out, "gpu-box") || !strings.Contains(out, "RTX 4090 24.0 GB") || strings.Contains(out, "+1") ||
		!strings.Contains(out, "paused") || !strings.Contains(out, "offline") || !strings.Contains(out, "64.0 GB") {
		t.Fatalf("nodes: %d %q %q", code, out, e)
	}
	if strings.Index(out, "cpu-server") > strings.Index(out, "gpu-box") {
		t.Errorf("not sorted by name:\n%s", out)
	}
	if code, out, e := s.run(t, "tok", "nodes", "logs", "gpu-b", "--source", "llama", "--lines", "7"); code != 0 || out != "line 7\n" {
		t.Fatalf("logs: %d %q %q", code, out, e)
	}
	if code, _, e := s.run(t, "tok", "nodes", "logs", "gpu-laptop"); code != cliFailed || !strings.Contains(e, "offline") {
		t.Fatalf("offline logs: %d %q", code, e)
	}
	if code, _, e := s.run(t, "tok", "nodes", "logs", "gpu-box", "--source", "x"); code != 2 {
		t.Fatalf("bad source: %d %q", code, e)
	}
	if code, out, _ := s.run(t, "tok", "nodes", "pause", "gpu-box", "--now", "--for", "90m"); code != 0 || !strings.Contains(out, "paused for 1h30m") {
		t.Fatalf("pause: %d %q", code, out)
	}
	var p NodePause
	json.Unmarshal([]byte(s.posted("/api/nodes/node_aaa/pause")), &p)
	if p.Mode != "now" || p.Minutes != 90 {
		t.Fatalf("pause body %+v", p)
	}
	if code, _, _ := s.run(t, "tok", "nodes", "resume", "cpu-server"); code != 0 || !strings.Contains(s.posted("/api/nodes/node_bbb/pause"), "resume") {
		t.Fatalf("resume: %d %q", code, s.posted("/api/nodes/node_bbb/pause"))
	}
	if code, _, e := s.run(t, "tok", "nodes", "restart", "gpu"); code != cliFailed || !strings.Contains(e, "more than one") {
		t.Fatalf("ambiguous restart: %d %q", code, e)
	}
	if code, _, e := s.run(t, "bad", "nodes"); code != cliConnError || !strings.Contains(e, "refused the token (401)") {
		t.Fatalf("bad token: %d %q", code, e)
	}
}

func TestCLIModelsListLoadUnload(t *testing.T) {
	s := newMoreStub(t)
	defer s.Close()
	code, out, _ := s.run(t, "tok", "models")
	if code != 0 || !strings.Contains(out, "25%") || !strings.Contains(out, "vision") || !strings.Contains(out, "gpu-box") {
		t.Fatalf("models: %d %q", code, out)
	}
	// Two nodes online: the node must be named.
	if code, _, e := s.run(t, "tok", "models", "load", "coder"); code != 2 || !strings.Contains(e, "--node") {
		t.Fatalf("no node: %d %q", code, e)
	}
	if code, _, e := s.run(t, "tok", "models", "load", "big", "--node", "gpu-box"); code != cliFailed || !strings.Contains(e, "not ready") {
		t.Fatalf("not ready: %d %q", code, e)
	}
	code, out, e := s.run(t, "tok", "models", "load", "coder", "--node", "gpu-box", "--wait", "--timeout", "30s")
	if code != 0 || !strings.Contains(out, "qwen3-coder-30b.gguf is ready on gpu-box") || !strings.Contains(e, "Expect ~40 tok/s") {
		t.Fatalf("load: %d %q %q", code, out, e)
	}
	var req map[string]any
	json.Unmarshal([]byte(s.posted("/api/nodes/node_aaa/load")), &req)
	// The shortest name containing "coder" wins; the saved settings were for another model, so the suggested ctx is used
	// and the old GPU layers are not.
	if req["name"] != "qwen3-coder-30b.gguf" || req["ctx"] != float64(32768) || req["gpu_layers"] != "" {
		t.Fatalf("load body %v", req)
	}
	if code, out, _ := s.run(t, "tok", "models", "unload", "gpu-box"); code != 0 || !strings.Contains(out, "unloading") || s.posted("/api/nodes/node_aaa/unload") == "" {
		t.Fatalf("unload: %d %q", code, out)
	}
}

func TestCLISavedRun(t *testing.T) {
	s := newMoreStub(t)
	defer s.Close()
	if code, out, _ := s.run(t, "tok", "saved", "list"); code != 0 || !strings.Contains(out, "Nightly lint") || !strings.Contains(out, "tpl_2") {
		t.Fatalf("list: %d %q", code, out)
	}
	if code, out, _ := s.run(t, "tok", "saved", "run", "nightly"); code != 0 || out != "task_9\n" {
		t.Fatalf("run by name: %d %q", code, out)
	}
	if code, _, e := s.run(t, "tok", "saved", "run", "ly"); code != cliFailed || !strings.Contains(e, "more than one") {
		t.Fatalf("ambiguous: %d %q", code, e)
	}
	// A run-only token cannot list, so a name is refused and an ID works; --wait polls the status route.
	if code, _, e := s.run(t, "run", "saved", "run", "nightly"); code != cliConnError || !strings.Contains(e, "pass the saved task's ID") {
		t.Fatalf("run token by name: %d %q", code, e)
	}
	code, out, e := s.run(t, "run", "saved", "run", "tpl_1", "--wait", "--poll", "10ms")
	if code != 0 || !strings.Contains(out, "task_9 done, tests: passing") || s.statusGet.Load() < 2 {
		t.Fatalf("run token wait: %d %q %q", code, out, e)
	}
}

func TestCLITaskLogsAndWait(t *testing.T) {
	s := newMoreStub(t)
	defer s.Close()
	code, out, _ := s.run(t, "tok", "task", "logs", "task_9")
	if code != 0 || !strings.Contains(out, "planned") || !strings.Contains(out, "ERROR test failed") {
		t.Fatalf("logs: %d %q", code, out)
	}
	if code, _, e := s.run(t, "tok", "task", "logs", "task_9", "-f"); code != 0 || !strings.Contains(e, "task is done") {
		t.Fatalf("follow: %d %q", code, e)
	}
	if code, out, _ := s.run(t, "tok", "task", "wait", "task_9"); code != 0 || !strings.Contains(out, "task_9 done") {
		t.Fatalf("wait: %d %q", code, out)
	}
}

func TestCLIAskStreamsAndReadsStdin(t *testing.T) {
	s := newMoreStub(t)
	defer s.Close()
	oldIn, oldPiped := cliStdin, cliStdinPiped
	defer func() { cliStdin, cliStdinPiped = oldIn, oldPiped }()
	cliStdinPiped = func() bool { return false }
	code, out, e := s.run(t, "chat", "ask", "hello", "there", "--think")
	if code != 0 || out != "echo: hello there [auto]\n" || !strings.Contains(e, "hmm") {
		t.Fatalf("ask: %d %q %q", code, out, e)
	}
	cliStdinPiped = func() bool { return true }
	cliStdin = strings.NewReader("diff --git a b\n")
	code, out, e = s.run(t, "tok", "ask", "review this", "--model", "m1")
	if code != 0 || out != "echo: review this\n\ndiff --git a b [m1]\n" || strings.Contains(e, "hmm") {
		t.Fatalf("ask stdin: %d %q %q", code, out, e)
	}
	cliStdin = strings.NewReader("")
	if code, _, _ := s.run(t, "tok", "ask"); code != 2 {
		t.Fatalf("empty prompt: %d", code)
	}
	cliStdinPiped = func() bool { return false }
	if code, _, e := s.run(t, "bad", "ask", "hi"); code != cliConnError || !strings.Contains(e, "refused the token (401)") {
		t.Fatalf("bad token: %d %q", code, e)
	}
}

func TestReadAskStreamErrors(t *testing.T) {
	var out, errOut strings.Builder
	err := readAskStream(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"part\"}}]}\n\n"), &out, &errOut, false)
	if err == nil || !strings.Contains(err.Error(), "stopped before") || out.String() != "part\n" {
		t.Fatalf("cut stream: %v %q", err, out.String())
	}
	err = readAskStream(strings.NewReader("data: {\"error\":{\"message\":\"node went away\"}}\n\ndata: [DONE]\n\n"), &out, &errOut, false)
	if err == nil || err.Error() != "node went away" {
		t.Fatalf("error event: %v", err)
	}
	for _, x := range []struct{ stream, out, err string }{
		{`{"delta":{},"finish_reason":"stop"}`, "", "sent an empty answer"},
		{`{"delta":{"content":" \n"},"finish_reason":"stop"}`, " \n", "sent an empty answer"},
		{`{"delta":{"reasoning_content":"hm"},"finish_reason":"stop"}`, "", "never wrote an answer"},
		{`{"delta":{"content":"a\u001b[2Jb"},"finish_reason":"stop"}`, "ab\n", ""},
	} {
		out.Reset()
		err := readAskStream(strings.NewReader("data: {\"choices\":["+x.stream+"]}\n\ndata: [DONE]\n\n"), &out, &errOut, false)
		if out.String() != x.out || (err == nil) != (x.err == "") || err != nil && !strings.Contains(err.Error(), x.err) {
			t.Errorf("%s: %q, %v", x.stream, out.String(), err)
		}
	}
}

func TestCLIAnswerPlannerAndAgentQuestions(t *testing.T) {
	var mu sync.Mutex
	status, pending := "awaiting_answers", false
	posts := map[string]string{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/tasks/task_1", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		msgs := []map[string]any{{"id": "m1", "kind": "questions", "questions": []Question{{ID: "q1", Question: "Lang?"}, {ID: "q2", Question: "Tests?"}}}}
		if pending {
			msgs = append(msgs, map[string]any{"id": "m2", "kind": "agent_question", "pending": true, "text": "Split on tabs?",
				"questions": []Question{{ID: "aq", Question: "Split on tabs?", Options: []string{"Yes", "No"}}}})
		}
		writeJSON(w, 200, map[string]any{"id": "task_1", "status": status, "messages": msgs})
	})
	rec := func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		b.Write(buf[:n])
		mu.Lock()
		posts[r.URL.Path] = b.String()
		mu.Unlock()
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
	mux.HandleFunc("POST /api/tasks/task_1/answers", rec)
	mux.HandleFunc("POST /api/tasks/task_1/agent-answer", rec)
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	t.Setenv("OUTPOST_TOKEN", "tok")
	run := func(args ...string) (int, string, string) {
		return runWith(t, append(args, "--controller", srv.URL, "--fingerprint", fpOf(srv))...)
	}
	if code, _, e := run("task", "answer", "task_1", "a", "b", "c"); code != 2 || !strings.Contains(e, "3 answers for 2 questions") || !strings.Contains(e, "2. Tests?") {
		t.Fatalf("too many: %d %q", code, e)
	}
	if code, _, _ := run("task", "answer", "task_1", "-", "yes", "--note", "keep it short"); code != 0 {
		t.Fatalf("answers: %d", code)
	}
	var got struct {
		Answers map[string][]string
		Note    string
	}
	json.Unmarshal([]byte(posts["/api/tasks/task_1/answers"]), &got)
	if !reflect.DeepEqual(got.Answers, map[string][]string{"q2": {"yes"}}) || got.Note != "keep it short" {
		t.Fatalf("answers body %+v", got)
	}
	// A worker's question: --wait stops with exit 2 and shows it, and answer goes to that worker.
	mu.Lock()
	status, pending = "running", true
	mu.Unlock()
	if code, _, e := run("task", "wait", "task_1", "--poll", "10ms"); code != cliNeedsYou || !strings.Contains(e, "Split on tabs? Yes / No") {
		t.Fatalf("wait with a worker question: %d %q", code, e)
	}
	if code, _, _ := run("task", "answer", "task_1", "only", "spaces"); code != 0 || !strings.Contains(posts["/api/tasks/task_1/agent-answer"], `"answer":"only spaces"`) ||
		!strings.Contains(posts["/api/tasks/task_1/agent-answer"], `"id":"m2"`) {
		t.Fatalf("agent answer: %d %q", code, posts["/api/tasks/task_1/agent-answer"])
	}
	mu.Lock()
	status, pending = "running", false
	mu.Unlock()
	if code, _, e := run("task", "answer", "task_1", "x"); code != cliFailed || !strings.Contains(e, "not waiting") {
		t.Fatalf("nothing to answer: %d %q", code, e)
	}
}

func TestCLIExecSpendingUpdatesCompletion(t *testing.T) {
	var polls atomic.Int32
	var gotCmd string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"version": "1.2.0", "platform": "linux-amd64", "controller_update_to": "1.2.5",
			"releases":       []map[string]any{{"platform": "linux-amd64", "version": "1.2.5"}},
			"github_updates": map[string]any{"enabled": true, "latest": "1.2.5", "host": "GitHub"},
			"nodes": []map[string]any{{"id": "nd_1", "name": "box", "online": true, "update_to": "1.2.5", "heartbeat": map[string]any{},
				"hello": map[string]any{"agent_version": "1.2.0", "os": "linux", "arch": "amd64"}}}})
	})
	mux.HandleFunc("POST /api/nodes/nd_1/jobs", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Command string `json:"command"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		gotCmd = req.Command
		writeJSON(w, 200, map[string]string{"job_id": "job_1"})
	})
	mux.HandleFunc("GET /api/jobs/job_1", func(w http.ResponseWriter, r *http.Request) {
		// Output arrives over three polls, the last chunk again in the final reply: nothing may print twice.
		switch polls.Add(1) {
		case 1:
			writeJSON(w, 200, map[string]any{"status": "running", "chunks": []outChunk{{Seq: 0, Stream: "stdout", Data: "a\n"}}})
		case 2:
			writeJSON(w, 200, map[string]any{"status": "running", "chunks": []outChunk{{Seq: 0, Stream: "stdout", Data: "a\n"}, {Seq: 1, Stream: "stderr", Data: "warn\n"}}})
		default:
			writeJSON(w, 200, map[string]any{"status": "failed", "exec_output": map[string]any{"exit_code": 7},
				"chunks": []outChunk{{Seq: 0, Stream: "stdout", Data: "a\n"}, {Seq: 1, Stream: "stderr", Data: "warn\n"}, {Seq: 2, Stream: "stdout", Data: "b\n"}}})
		}
	})
	mux.HandleFunc("GET /api/spending", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"month": r.URL.Query().Get("month"), "total": 1.5, "claude": 1.5, "calls": 3, "tasks": 1, "cap_usd": 10,
			"top": []map[string]any{{"id": "task_1", "title": "Big job", "usd": 1.5}}, "local": map[string]any{"calls": 4, "out": 100, "avg_tps": 12.5}})
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	t.Setenv("OUTPOST_TOKEN", "tok")
	run := func(args ...string) (int, string, string) {
		return runWith(t, append([]string{args[0], "--controller", srv.URL, "--fingerprint", fpOf(srv)}, args[1:]...)...)
	}
	code, out, e := run("exec", "box", "--poll", "5ms", "--", "ls", "-la")
	if code != 7 || out != "a\nb\n" || e != "warn\n" || gotCmd != "ls -la" {
		t.Fatalf("exec: %d %q %q cmd %q", code, out, e, gotCmd)
	}
	if code, _, _ := run("exec", "box"); code != 2 {
		t.Fatalf("exec without a command: %d", code)
	}
	if code, out, _ := run("spending", "--month", "2026-11"); code != 0 || !strings.Contains(out, "2026-11: $1.50") || !strings.Contains(out, "15% used") ||
		!strings.Contains(out, "12.5 tok/s") || !strings.Contains(out, "Big job") {
		t.Fatalf("spending: %d %q", code, out)
	}
	if code, out, _ := run("updates"); code != 0 || !strings.Contains(out, "update to 1.2.5 ready") || !strings.Contains(out, "latest 1.2.5") ||
		!strings.Contains(out, "1 node(s) can be updated") {
		t.Fatalf("updates: %d %q", code, out)
	}
	for _, sh := range []string{"bash", "zsh", "powershell"} {
		if code, out, _ := runWith(t, "completion", sh); code != 0 || !strings.Contains(out, "outpost") || !strings.Contains(out, "unload") {
			t.Fatalf("completion %s: %d", sh, code)
		}
	}
	if code, _, _ := runWith(t, "completion", "fish"); code != 2 {
		t.Fatal("unknown shell")
	}
}

func TestShellJoinQuotesForEachShell(t *testing.T) {
	args := []string{"grep", "a b", "it's", "-n"}
	for shell, want := range map[string]string{
		shellSh:         `grep 'a b' 'it'\''s' -n`,
		shellPowerShell: `grep 'a b' 'it''s' -n`,
		shellCmd:        `grep "a b" "it's" -n`,
	} {
		if got := shellJoin(shell, args); got != want {
			t.Errorf("%s: %s, want %s", shell, got, want)
		}
	}
	if got := shellJoin(shellPowerShell, []string{`C:\Program Files\x.exe`, "-v"}); got != `& 'C:\Program Files\x.exe' -v` {
		t.Errorf("powershell call: %s", got)
	}
	// Words that PowerShell reads as something else are quoted for it, and only for it.
	args = []string{"go", "a,b", "@x", "-Dk.v=1", "-run:x", "--tags=e2e", "./...", "a.b"}
	if got := shellJoin(shellPowerShell, args); got != `go 'a,b' '@x' '-Dk.v=1' '-run:x' --tags=e2e ./... a.b` {
		t.Errorf("powershell words: %s", got)
	}
	if got := shellJoin(shellSh, args); got != strings.Join(args, " ") {
		t.Errorf("sh words: %s", got)
	}
}

func TestCLITaskLogsFollowsPastTheEventWindow(t *testing.T) {
	// The task keeps only its newest events: each poll the window slides by two, the length stays the same.
	var polls atomic.Int32
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/tasks/task_1", func(w http.ResponseWriter, r *http.Request) {
		p := int(polls.Add(1)) - 1
		var evs []TaskEvent
		for i := 2 * p; i < 2*p+5; i++ {
			evs = append(evs, TaskEvent{Time: base.Add(time.Duration(i) * time.Second), Text: fmt.Sprintf("ev%d", i)})
		}
		st := "running"
		if p == 3 {
			st = "done"
		}
		writeJSON(w, 200, map[string]any{"status": st, "events": evs})
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	t.Setenv("OUTPOST_TOKEN", "tok")
	code, out, _ := runWith(t, "task", "logs", "task_1", "-f", "--poll", "5ms", "--controller", srv.URL, "--fingerprint", fpOf(srv))
	var want []string
	for i := 0; i <= 10; i++ {
		want = append(want, fmt.Sprintf("ev%d", i))
	}
	var got []string
	for _, ln := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(ln)
		got = append(got, f[len(f)-1])
	}
	if code != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("follow: %d %v", code, got)
	}
}

func TestPendingAskOnlyWhileWorking(t *testing.T) {
	var v cliTaskView
	json.Unmarshal([]byte(`{"status":"cancelled","messages":[{"id":"m","kind":"agent_question","pending":true,"text":"q"}]}`), &v)
	if _, _, _, ok := v.pendingAsk(); ok {
		t.Fatal("a cancelled task has no open worker question")
	}
	v.Status = "running"
	if _, q, _, ok := v.pendingAsk(); !ok || q != "q" {
		t.Fatal("running task question not found")
	}
}

func TestWaitLoadedSeesFailedOpsAndReloads(t *testing.T) {
	var polls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		p := polls.Add(1)
		node := map[string]any{"id": "n1", "name": "n1", "online": true, "heartbeat": map[string]any{"loaded_model": "m", "inference_ready": true}}
		ops := map[string]any{}
		if r.URL.Query().Get("fail") == "" && p == 2 {
			node["heartbeat"] = map[string]any{"loaded_model": "m"} // the reload: not ready for a moment
		}
		if strings.Contains(r.Header.Get("X-Case"), "fail") {
			ops["n1"] = map[string]any{"op": "model.push", "target": "m", "state": "failed", "error": "disk full"}
		}
		writeJSON(w, 200, map[string]any{"nodes": []any{node}, "ops": ops})
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	c := &cliClient{base: srv.URL, token: "t", http: &http.Client{Transport: &http.Transport{TLSClientConfig: pinnedTLS(fpOf(srv))}}}
	var out, errOut strings.Builder
	if resp, err := c.http.Get(srv.URL + "/warm-up"); err == nil { // the TLS handshake must not eat into the grace below
		resp.Body.Close()
	}
	// Already ready before: the first poll alone does not count, the second shows the reload, the third is ready.
	// The grace before "already ready" counts is 10 polls of time, so the poll must outlast a TLS handshake under -race.
	if code := c.waitLoaded("n1", "m", "", true, time.Minute, 50*time.Millisecond, &out, &errOut); code != 0 || polls.Load() < 3 {
		t.Fatalf("reload: %d after %d polls", code, polls.Load())
	}
	// A failed copy shows up in the controller's ops, not in the node's heartbeat.
	c.http.Transport = &headerRT{base: c.http.Transport, k: "X-Case", v: "fail"}
	if code := c.waitLoaded("n1", "m", "", false, time.Minute, time.Millisecond, &out, &errOut); code != cliFailed || !strings.Contains(errOut.String(), "disk full") {
		t.Fatalf("failed op: %d %q", code, errOut.String())
	}
}

type headerRT struct {
	base http.RoundTripper
	k, v string
}

func (h *headerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r.Header.Set(h.k, h.v)
	return h.base.RoundTrip(r)
}

func TestCLIModelsAddCatalogBenchProjects(t *testing.T) {
	var mu sync.Mutex
	var added map[string]any
	var modelPolls, benchPolls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/models", func(w http.ResponseWriter, r *http.Request) {
		st := "downloading"
		if modelPolls.Add(1) > 2 {
			st = "ready"
		}
		writeJSON(w, 200, map[string]any{
			"models":       []map[string]any{{"name": "new-model", "status": st, "bytes_done": 1 << 30, "bytes_total": 2 << 30}},
			"catalog":      []CatalogEntry{{ID: "coder-7b", Bytes: 4 << 30, MinRAMGB: 8, Coding: true}, {ID: "chat-3b", Bytes: 2 << 30}},
			"catalog_fits": map[string][]NodeFit{"coder-7b": {{Name: "box", Fit: fitVRAM}, {Name: "tiny", Fit: fitNo}}},
		})
	})
	mux.HandleFunc("POST /api/models", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		added = map[string]any{}
		json.NewDecoder(r.Body).Decode(&added)
		mu.Unlock()
		writeJSON(w, 200, map[string]any{"name": "new-model", "status": "resolving"})
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		node := map[string]any{"id": "nd_1", "name": "box", "online": true, "bench": map[string]any{"model": "m", "gen_tps": 5, "at": "2026-01-01T00:00:00Z"}}
		if benchPolls.Load() > 0 {
			node["bench"] = map[string]any{"model": "m", "gen_tps": 42.5, "prompt_tps": 900, "at": "2026-01-02T00:00:00Z"}
		}
		writeJSON(w, 200, map[string]any{"nodes": []any{node}})
	})
	mux.HandleFunc("POST /api/nodes/nd_1/benchmark", func(w http.ResponseWriter, r *http.Request) {
		benchPolls.Add(1)
		writeJSON(w, 202, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /api/projects", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, []map[string]any{{"id": "inbox", "name": "Inbox"}, {"id": "prj_1", "name": "Site", "test_command": "npm test"}})
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	t.Setenv("OUTPOST_TOKEN", "tok")
	run := func(args ...string) (int, string, string) {
		return runWith(t, append(args, "--controller", srv.URL, "--fingerprint", fpOf(srv))...)
	}
	if code, out, _ := run("models", "catalog", "--coding"); code != 0 || !strings.Contains(out, "box (vram)") || strings.Contains(out, "tiny") || strings.Contains(out, "chat-3b") {
		t.Fatalf("catalog: %d %q", code, out)
	}
	for _, c := range []struct {
		args []string
		key  string
		want any
	}{
		{[]string{"coder-7b"}, "catalog_id", "coder-7b"},
		{[]string{"https://example.com/m.gguf", "--sha256", "ab"}, "url", "https://example.com/m.gguf"},
		{[]string{"owner/repo", "--file", "a.gguf", "--name", "mine"}, "repo", "owner/repo"},
		{[]string{"https://huggingface.co/owner/repo", "--vllm"}, "format", modelFormatHF},
	} {
		if code, out, e := run(append([]string{"models", "add"}, c.args...)...); code != 0 || out != "new-model\n" {
			t.Fatalf("add %v: %d %q %q", c.args, code, out, e)
		}
		mu.Lock()
		if added[c.key] != c.want {
			t.Errorf("add %v: %s = %v in %v", c.args, c.key, added[c.key], added)
		}
		mu.Unlock()
	}
	if code, out, e := run("models", "add", "coder-7b", "--wait"); code != 0 || !strings.Contains(out, "new-model is ready") || !strings.Contains(e, "50% of 2.0 GB") {
		t.Fatalf("add --wait: %d %q %q", code, out, e)
	}
	if code, out, e := run("nodes", "bench", "box", "--wait", "--timeout", "20s"); code != 0 || !strings.Contains(out, "42.5 tok/s") || !strings.Contains(out, "900 tok/s") {
		t.Fatalf("bench: %d %q %q", code, out, e)
	}
	if code, out, _ := run("projects"); code != 0 || !strings.Contains(out, "prj_1") || !strings.Contains(out, "npm test") {
		t.Fatalf("projects: %d %q", code, out)
	}
	if code, _, _ := run("projects", "get", "prj_1"); code != 2 {
		t.Fatal("projects get without --files")
	}
}

func TestNewEventsFollowsAWindow(t *testing.T) {
	at := func(i int) TaskEvent { return TaskEvent{Time: time.Unix(int64(i), 0), Text: fmt.Sprint(i)} }
	evs, last := newEvents([]TaskEvent{at(1), at(2)}, nil)
	if len(evs) != 2 {
		t.Fatal(evs)
	}
	if evs, _ = newEvents([]TaskEvent{at(1), at(2)}, last); len(evs) != 0 {
		t.Fatal("repeat", evs)
	}
	// Event 2 slid out of the window: 3 and 4 are new.
	if evs, _ = newEvents([]TaskEvent{at(3), at(4)}, last); len(evs) != 2 || evs[0].Text != "3" {
		t.Fatal("slid", evs)
	}
}
