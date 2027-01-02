package main

// Embeddings on a node: a second llama-server, started on demand with
// --embeddings for a small embedding model, kept for a few minutes and then
// stopped. It runs on the CPU so the chat model keeps the GPU memory. The
// controller sends jobs of kind "embed" (embed.go); nothing is kept on the node.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"outpost/internal/gguf"
)

const (
	embedIdle     = 5 * time.Minute  // stop the server after this long without a request
	embedStartMax = 3 * time.Minute  // loading a small model
	embedCtx      = 2048             // tokens per text; the controller keeps chunks well under this
	embedCallMax  = 10 * time.Minute // one batch
)

// EmbedSpec is the spec of a job with kind "embed".
type EmbedSpec struct {
	Model string   `json:"model"`
	Texts []string `json:"texts"`
}

// EmbedOutput is the result of an "embed" job.
type EmbedOutput struct {
	Model   string      `json:"model"`
	Dim     int         `json:"dim"`
	Vectors [][]float32 `json:"vectors"`
	Tokens  int         `json:"tokens"`
}

type embedMgr struct {
	n        *Node
	callMu   sync.Mutex // one batch at a time
	mu       sync.Mutex
	srv      *child // the running server; nil when there is none
	port     int
	model    string
	lastUsed time.Time
	watching bool
	loading  bool      // the running server has not answered yet
	started  time.Time // when it was started
	tail     *tailBuf  // what it printed
	key      string    // LLAMA_API_KEY of the running server (see llamaServerEnv)
	speech   bool      // a speech-to-text server (node_speech.go): started with the model's audio projector, not --embeddings
	rerank   bool      // a reranking server (node_rerank.go): started with --reranking, not --embeddings
	decide   bool      // a decision server (node_decide.go): answers /v1/systemone, not --embeddings
}

func newEmbedMgr(n *Node) *embedMgr { return &embedMgr{n: n} }

// embedArgs builds the llama-server arguments for a small model server. The pooling type comes from the GGUF file;
// when the file does not name one, Jina Code Embeddings and models of the same kind default to last, everything else
// to mean. Extra arguments from the caller can still override this with standard command-line last-wins behavior.
func embedArgs(path, model string, port int) []string {
	pooling := gguf.PoolingType(path)
	if pooling == "" {
		lower := strings.ToLower(model)
		if strings.Contains(lower, "jina") || strings.Contains(lower, "code") {
			pooling = "last"
		} else {
			pooling = "mean"
		}
	}
	return []string{"--model", path, "--host", "127.0.0.1", "--port", strconv.Itoa(port), "--no-webui", "--embeddings",
		"-c", strconv.Itoa(embedCtx), "-b", strconv.Itoa(embedCtx), "-ub", strconv.Itoa(embedCtx), "-np", "1", "-ngl", "0", "-a", model,
		"--pooling", pooling}
}

// what names the server in messages and logs.
func (e *embedMgr) what() string {
	switch {
	case e.speech:
		return "speech"
	case e.rerank:
		return "rerank"
	case e.decide:
		return "decision"
	}
	return "embedding"
}

// modelName is the model the server is running with ("" when it is stopped): its files are open, so a
// clean-up must keep them (protectedModels).
func (e *embedMgr) modelName() string {
	if e == nil {
		return ""
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.srv == nil {
		return ""
	}
	return e.model
}

func (e *embedMgr) stop() {
	e.mu.Lock()
	srv := e.srv
	e.srv, e.model = nil, ""
	e.mu.Unlock()
	srv.stop()
}

// smallStop is how a small model server is stopped.
var smallStop = childStop{ask: 5 * time.Second}

// embedHealthClient asks a small model server on this machine whether it is up: one answer, soon, or none.
var embedHealthClient = &http.Client{Timeout: 5 * time.Second}

// ensure starts (or reuses) the server for model and returns its port.
func (e *embedMgr) ensure(ctx context.Context, model string) (int, *ErrInfo) {
	for try := 1; ; try++ {
		port, ei, taken := e.ensureOnce(ctx, model)
		if !taken || try == maxPorts || ctx.Err() != nil {
			return port, ei
		}
		log.Printf("another program took the port chosen for the %s server; trying another one", e.what())
	}
}

// ensureOnce is one try of ensure. taken: the server ended because another program has its port.
func (e *embedMgr) ensureOnce(ctx context.Context, model string) (port int, ei *ErrInfo, taken bool) {
	e.mu.Lock()
	if e.srv != nil && e.model == model && !e.srv.ended() && (!e.loading || time.Since(e.started) < embedStartMax) { // ended: it died since the last call
		e.lastUsed = time.Now()
		p, loading := e.port, e.loading
		e.mu.Unlock()
		if loading { // the request that started it was stopped before it was ready
			return e.waitUp(ctx)
		}
		return p, nil, false
	}
	e.mu.Unlock()
	if ctx.Err() != nil { // stopped while it waited for its turn
		return 0, errf("cancelled", true, "cancelled"), false
	}
	e.stop()
	if err := e.n.leavingErr(); err != nil {
		return 0, errf("busy", true, "%v", err), false
	}
	defer e.n.markModelBusy(model)() // not deleted between finding its file and the server opening it
	rt := e.n.currentRuntime()
	if rt == nil {
		return 0, errf("no_runtime", false, "llama.cpp is not installed on this node yet: loading a model from the Models page installs it"), false
	}
	path, err := e.n.mainModelPath(model)
	if err != nil {
		return 0, errf("no_model", false, "%s model %s is not on this node yet: try again in a few minutes", e.what(), model), false
	}
	port, err = e.n.newPort()
	if err != nil {
		return 0, errf("internal", true, "%v", err), false
	}
	args := embedArgs(path, model, port)
	if e.speech {
		mm := e.n.mmprojPath(model)
		if mm == "" {
			return 0, errf("no_model", false, "speech model %s has no audio projector on this node", model), false
		}
		args = speechServerArgs(path, mm, port, model)
	}
	if e.rerank {
		args = rerankServerArgs(path, port, model)
	}
	if e.decide {
		args = decideServerArgs(path, port, model)
	}
	cmd := exec.Command(rt.ServerPath, args...)
	cmd.Dir = filepath.Dir(rt.ServerPath)
	key := randHex(16)
	cmd.Env = llamaServerEnv(filepath.Dir(rt.ServerPath), key)
	tail := &tailBuf{}
	cmd.Stdout, cmd.Stderr = tail, tail
	e.n.lockEngineNet(cmd)
	srv, err := e.n.startChild(cmd, smallStop)
	switch {
	case errors.Is(err, errLeaving):
		return 0, errf("busy", true, "%v", err), false
	case err != nil:
		return 0, errf("internal", true, "could not start llama-server: %v", err), false
	}
	log.Printf("%s server started (pid %d, port %d): %s", e.what(), cmd.Process.Pid, port, strings.Join(args, " "))
	e.mu.Lock()
	if err := srv.keep(); err != nil {
		e.mu.Unlock()
		srv.kill()
		return 0, errf("busy", true, "%v", err), false
	}
	e.srv, e.port, e.model, e.lastUsed, e.key = srv, port, model, time.Now(), key
	e.loading, e.started, e.tail = true, time.Now(), tail
	startWatch := !e.watching
	e.watching = true
	e.mu.Unlock()
	if startWatch {
		go e.idleLoop()
	}
	return e.waitUp(ctx)
}

// waitUp waits until the server that was started answers. A request that is stopped meanwhile leaves it loading for the
// next one: a search gives up after half a minute, and a server that needs longer would never be ready.
func (e *embedMgr) waitUp(ctx context.Context) (port int, ei *ErrInfo, taken bool) {
	e.mu.Lock()
	srv, port, tail, deadline := e.srv, e.port, e.tail, e.started.Add(embedStartMax)
	e.mu.Unlock()
	if srv == nil { // stopped on purpose just now
		return 0, errf("internal", true, "the %s server stopped while starting", e.what()), false
	}
	var own ownCheck
	for time.Now().Before(deadline) {
		select {
		case <-srv.exited:
			e.mu.Lock()
			mine := e.srv == srv // else it was stopped on purpose: not started again
			if mine {
				e.srv, e.model = nil, ""
			}
			e.mu.Unlock()
			return 0, errf("internal", true, "the %s server stopped while starting%s", e.what(), exitText(srv.err, tail.String(), 3)), mine && strings.Contains(tail.String(), portTaken)
		case <-ctx.Done():
			go e.forgetWhenEnded(srv)
			return 0, errf("cancelled", true, "cancelled"), false
		case <-time.After(300 * time.Millisecond):
		}
		// With a time limit of its own: a server that takes the connection and then says nothing (out of memory while
		// it reads the model) held this loop past embedStartMax, and with it every later request for embeddings.
		resp, err := embedHealthClient.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/health")
		if err == nil {
			ok := resp.StatusCode == 200
			resp.Body.Close()
			if ok && own.ours(embedHealthClient, "http://127.0.0.1:"+strconv.Itoa(port), "the "+e.what()+" server", strings.Contains(tail.String(), portTaken)) {
				if srv.ended() { // while it was asked: the next round reports that
					continue
				}
				e.mu.Lock()
				if e.srv == srv {
					e.loading = false
				}
				e.mu.Unlock()
				go e.forgetWhenEnded(srv)
				return port, nil, false
			}
		}
	}
	e.stop()
	return 0, errf("timeout", true, "the %s server did not become ready in time: the node may be short of memory or busy, so unload another model and try again", e.what()), false
}

// forgetWhenEnded waits for a server that was ready to end. One that ended by itself is not running any more: until the
// next request it still counted as such, and its model as in use. While a server starts, ensureOnce looks itself.
func (e *embedMgr) forgetWhenEnded(srv *child) {
	<-srv.exited
	e.mu.Lock()
	mine := e.srv == srv // else it was stopped on purpose, or found dead by a request
	if mine {
		e.srv, e.model = nil, ""
	}
	e.mu.Unlock()
	if mine {
		log.Printf("%s server ended by itself; it starts again on the next request", e.what())
	}
}

// idleLoop stops the server after embedIdle without a request.
func (e *embedMgr) idleLoop() {
	for {
		time.Sleep(30 * time.Second)
		e.mu.Lock()
		idle := e.srv != nil && time.Since(e.lastUsed) > embedIdle
		gone := e.srv == nil
		if gone {
			e.watching = false
		}
		e.mu.Unlock()
		if gone {
			return
		}
		if idle {
			e.callMu.Lock() // not in the middle of a batch
			e.mu.Lock()
			still := e.srv != nil && time.Since(e.lastUsed) > embedIdle
			e.mu.Unlock()
			if still {
				log.Printf("%s server idle; stopping it", e.what())
				e.stop()
			}
			e.callMu.Unlock()
		}
	}
}

// askTwice asks a small server again when it went away without an answer or is of no use any more (smallRefusal): a new
// llama.cpp build or a vLLM load stops these servers whatever they do, and one can crash or lose its graphics card.
// Once more only: a request can be what it crashes on.
func askTwice[T any](ctx context.Context, what string, ask func() (out T, ei *ErrInfo, lost bool)) (T, *ErrInfo) {
	out, ei, lost := ask()
	if lost && ctx.Err() == nil {
		log.Printf("the %s server was lost during a request; asking a new one", what)
		out, ei, _ = ask()
	}
	return out, ei
}

// smallRefusal reads an answer other than 200 of a small server. Two of them are about the server and not about what it was
// asked, and get the code "internal": "Compute error.", which one that lost its graphics card gives to every request from
// then on (a card is used for some of the work also with -ngl 0), and 503, which one gives that was asked to end.
func smallRefusal(who, what string, status int, raw []byte) *ErrInfo {
	var er struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &er)
	msg := firstNonEmpty(er.Error.Message, strings.TrimSpace(string(raw)))
	if status == http.StatusServiceUnavailable || cardFailed(msg) {
		return errf("internal", true, "the %s server failed: %s", who, clip(msg, 300))
	}
	return errf("bad_request", false, "the %s model refused the %s: %s", who, what, clip(msg, 300))
}

// refused is smallRefusal, and stops a server that is of no use any more. lost: another one may answer.
func (e *embedMgr) refused(what string, status int, raw []byte) (ei *ErrInfo, lost bool) {
	ei = smallRefusal(e.what(), what, status, raw)
	if lost = ei.Code == "internal"; lost {
		e.stop()
	}
	return ei, lost
}

// embed turns texts into vectors with the named model.
func (e *embedMgr) embed(ctx context.Context, model string, texts []string) (*EmbedOutput, *ErrInfo) {
	e.callMu.Lock()
	defer e.callMu.Unlock()
	return askTwice(ctx, e.what(), func() (*EmbedOutput, *ErrInfo, bool) { return e.embedOnce(ctx, model, texts) })
}

// embedOnce is one try of embed. lost: the server went away without an answer. callMu is held.
func (e *embedMgr) embedOnce(ctx context.Context, model string, texts []string) (out *EmbedOutput, ei *ErrInfo, lost bool) {
	port, ei := e.ensure(ctx, model)
	if ei != nil {
		return nil, ei, false
	}
	body, _ := json.Marshal(map[string]any{"input": texts, "model": model})
	cctx, cancel := context.WithTimeout(ctx, embedCallMax)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, "POST", "http://127.0.0.1:"+strconv.Itoa(port)+"/v1/embeddings", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	e.mu.Lock()
	if e.key != "" {
		req.Header.Set("Authorization", "Bearer "+e.key)
	}
	e.mu.Unlock()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errf("cancelled", true, "cancelled"), false
		}
		e.stop()                                                                                   // restart on the next try
		return nil, errf("internal", true, "embedding request failed: %v", err), cctx.Err() == nil // else it was too slow
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if resp.StatusCode != 200 {
		ei, lost = e.refused("text", resp.StatusCode, raw)
		return nil, ei, lost
	}
	vecs, tokens, err := parseEmbeddings(raw, len(texts))
	if err != nil {
		return nil, errf("internal", true, "%v", err), false
	}
	e.mu.Lock()
	e.lastUsed = time.Now()
	e.mu.Unlock()
	out = &EmbedOutput{Model: model, Vectors: vecs, Tokens: tokens}
	if len(vecs) > 0 {
		out.Dim = len(vecs[0])
	}
	return out, nil, false
}

// parseEmbeddings reads llama-server's OpenAI-style /v1/embeddings answer.
func parseEmbeddings(raw []byte, want int) ([][]float32, int, error) {
	var r struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
		Usage struct {
			Prompt int `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, 0, fmt.Errorf("unreadable embedding answer: %v", err)
	}
	if len(r.Data) != want {
		return nil, 0, fmt.Errorf("the embedding server returned %d vectors for %d texts", len(r.Data), want)
	}
	vecs := make([][]float32, want)
	for _, d := range r.Data {
		if d.Index < 0 || d.Index >= want || len(d.Embedding) == 0 {
			return nil, 0, errors.New("the embedding model returned a bad vector: load it again, or pick another")
		}
		vecs[d.Index] = d.Embedding
	}
	dim := len(vecs[0])
	for _, v := range vecs {
		if len(v) != dim {
			return nil, 0, errors.New("the embedding server returned vectors of different sizes")
		}
	}
	return vecs, r.Usage.Prompt, nil
}

// runEmbed handles a job with kind "embed".
func (n *Node) runEmbed(ctx context.Context, jd JobDispatch, res *JobResult) {
	var spec EmbedSpec
	if err := json.Unmarshal(jd.Spec, &spec); err != nil || spec.Model == "" || len(spec.Texts) == 0 {
		res.Status, res.Error = "failed", errf("bad_request", false, "embed spec needs a model and texts")
		return
	}
	out, ei := n.embed.embed(ctx, spec.Model, spec.Texts)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.Status = "timed_out"
	case errors.Is(ctx.Err(), context.Canceled):
		res.Status = "cancelled"
	case ei != nil:
		res.Status, res.Error = "failed", ei
	default:
		res.Status = "succeeded"
		res.Output, _ = json.Marshal(out)
	}
}
