package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"outpost/internal/gguf"
)

// Faster replies by speculative decoding without a draft model. llama.cpp can draft with the
// model's own multi-token-prediction heads (--spec-type draft-mtp) or from the text so far
// (ngram-mod). Gains are large on some models and nothing, or a loss, on others (mixture of
// experts, Apple Silicon), so Outpost never turns it on blindly: the first time a model loads
// on a node, the node times a few answers with and without it and keeps it only where it is
// clearly faster. The verdict is kept per node, model and kind in speccheck.json (cleared by
// "Check the GPU again"), so the check runs once.

const (
	specTypeMTP   = "draft-mtp"
	specTypeNgram = "ngram-mod"

	specMinGain      = 1.10     // the mean speed-up needed to keep it
	specWorstAllowed = 0.95     // and neither test prompt may get slower than this
	specMaxWeights   = 24 << 30 // bigger models are not checked automatically: three loads would take too long
	specBenchTokens  = 128
	specBenchTimeout = 2 * time.Minute
)

// specPrompts are the two test questions: rewriting code (repeats text, where n-gram drafting
// shines) and free prose (where it does not).
var specPrompts = []string{
	"Rewrite this function so that it returns early on bad input, and show the whole function again:\n\nfunc parse(s string) (int, error) {\n\tvar n int\n\tif s != \"\" {\n\t\tfor _, c := range s {\n\t\t\tif c < '0' || c > '9' {\n\t\t\t\treturn 0, errors.New(\"not a number\")\n\t\t\t}\n\t\t\tn = n*10 + int(c-'0')\n\t\t}\n\t} else {\n\t\treturn 0, errors.New(\"empty\")\n\t}\n\treturn n, nil\n}",
	"Write a short story about a lighthouse keeper who finds a message in a bottle.",
}

var errSpecInconclusive = errors.New("a request came in during the speed check")

// specSupport reports which speculative types this llama-server build lists in its help.
func (n *Node) specSupport(serverPath string) map[string]bool {
	n.specMu.Lock()
	s, ok := n.specHelp[serverPath]
	n.specMu.Unlock()
	if ok {
		return s
	}
	// The program runs outside the lock, as in hasServerFlag: the Hello reads the verdicts under it (specChecks), and
	// so does the reader of the connection (gpu.recheck). Held here, a llama-server that is slow to print its help kept
	// both waiting for up to twelve seconds.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, serverPath, "--help")
	cmd.Dir = filepath.Dir(serverPath)
	cmd.Env = llamaEnv(cmd.Dir)
	cmd.WaitDelay = 2 * time.Second
	out, _ := cmd.CombinedOutput()
	s = parseSpecHelp(string(out))
	n.specMu.Lock()
	if n.specHelp == nil {
		n.specHelp = map[string]map[string]bool{}
	}
	n.specHelp[serverPath] = s
	n.specMu.Unlock()
	return s
}

// parseSpecHelp finds the speculative types a llama-server --help text lists.
func parseSpecHelp(help string) map[string]bool {
	s := map[string]bool{}
	for _, line := range strings.Split(help, "\n") {
		if !strings.Contains(line, "--spec-type") {
			continue
		}
		for _, t := range []string{specTypeMTP, specTypeNgram} {
			if strings.Contains(line, t) {
				s[t] = true
			}
		}
	}
	return s
}

// chooseSpecType picks the kind of drafting worth trying for a load, or "". It never overrides
// a choice the person made (a draft model, --spec-type in the extra arguments) and stays away
// from loads it cannot time fairly (pooled, vision, embedding models).
func chooseSpecType(ml ModelLoad, shape *gguf.Shape, supported map[string]bool, weights int64) string {
	if ml.Draft != "" || ml.DraftPath != "" || hasDraftArg(ml.ExtraArgs) || ml.pooled() || ml.SplitMode != "" || ml.MMProj != "" || weights > specMaxWeights {
		return ""
	}
	for _, a := range ml.ExtraArgs {
		if a == "--embedding" || a == "--embeddings" || a == "--reranking" || a == "--rerank" || a == "--pooling" {
			return ""
		}
	}
	if shape != nil && shape.NextN > 0 && supported[specTypeMTP] {
		return specTypeMTP
	}
	if supported[specTypeNgram] {
		return specTypeNgram
	}
	return ""
}

// specKeep applies the keep rule to the two prompts' speeds with and without drafting.
func specKeep(plain, spec []float64) bool {
	if len(plain) == 0 || len(plain) != len(spec) {
		return false
	}
	var sum float64
	for i := range plain {
		if plain[i] <= 0 || spec[i] <= 0 {
			return false
		}
		r := spec[i] / plain[i]
		if r < specWorstAllowed {
			return false
		}
		sum += r
	}
	return sum/float64(len(plain)) >= specMinGain
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	var s float64
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

type specVerdict struct {
	Model    string    `json:"model"`
	Type     string    `json:"type"`
	Keep     bool      `json:"keep"`
	SpecTPS  float64   `json:"spec_tps,omitempty"`
	PlainTPS float64   `json:"plain_tps,omitempty"`
	Build    string    `json:"build,omitempty"`
	Note     string    `json:"note,omitempty"`
	At       time.Time `json:"at"`
}

func (n *Node) specFile() string { return filepath.Join(n.llamaDir(), "speccheck.json") }

// specKey names what a verdict is valid for: the llama.cpp variant, the GPUs, whether the model
// runs on the GPU at all, the model and the kind of drafting.
func specKey(rt *runtimeRecord, gpus []GPUInfo, ml ModelLoad, typ string) string {
	parts := []string{rt.Variant}
	for _, g := range gpus {
		parts = append(parts, fmt.Sprintf("%s/%d", g.Name, g.VRAMBytes>>20))
	}
	cpu := ""
	if ml.GPULayers == "0" {
		cpu = "cpu"
	}
	return strings.Join(parts, "|") + "#" + cpu + "#" + ml.Name + "#" + typ
}

func (n *Node) loadSpecVerdicts() map[string]specVerdict {
	m := map[string]specVerdict{}
	if b, err := os.ReadFile(n.specFile()); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

// savedSpecVerdict returns the stored verdict for key, or nil when there is none or a failed
// try should be repeated on a newer llama.cpp build.
func (n *Node) savedSpecVerdict(key, build string) *specVerdict {
	n.specMu.Lock()
	defer n.specMu.Unlock()
	v, ok := n.loadSpecVerdicts()[key]
	if !ok {
		return nil
	}
	if !v.Keep && (v.Note == specNoStart || v.Note == specTooSlow) && v.Build != build {
		return nil
	}
	return &v
}

const (
	specNoStart = "did not start"
	specTooSlow = "too slow to check" // no answer within specBenchTimeout: without a verdict every load waited that long again
)

func (n *Node) saveSpecVerdict(key string, v specVerdict) {
	n.specMu.Lock()
	m := n.loadSpecVerdicts()
	m[key] = v
	b, err := json.Marshal(m)
	if err == nil {
		err = os.MkdirAll(n.llamaDir(), 0o755)
	}
	if err == nil {
		tmp := n.specFile() + ".tmp"
		if err = os.WriteFile(tmp, b, 0o644); err == nil {
			err = os.Rename(tmp, n.specFile())
		}
	}
	n.specMu.Unlock()
	if err != nil {
		log.Printf("speed check for faster replies: saving the result: %v", explainErr(err))
	}
	go n.resendHello()
}

// noteSpecTooSlow records a check that ended because an answer took longer than specBenchTimeout.
func (n *Node) noteSpecTooSlow(err error, key, model, typ, build string) {
	if os.IsTimeout(err) {
		n.saveSpecVerdict(key, specVerdict{Model: model, Type: typ, Note: specTooSlow, Build: build, At: time.Now()})
	}
}

// clearSpecVerdicts forgets every verdict, so the next loads check again.
func (n *Node) clearSpecVerdicts() {
	n.specMu.Lock()
	_ = os.Remove(n.specFile())
	n.specMu.Unlock()
}

// specChecks lists the verdicts for the node's Hello.
func (n *Node) specChecks() []SpecCheck {
	n.specMu.Lock()
	m := n.loadSpecVerdicts()
	n.specMu.Unlock()
	var out []SpecCheck
	for _, v := range m {
		out = append(out, SpecCheck{Model: v.Model, Type: v.Type, Keep: v.Keep, SpecTPS: v.SpecTPS, PlainTPS: v.PlainTPS, Note: v.Note})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		return out[i].Type < out[j].Type
	})
	return out
}

// specCandidate is the kind of drafting to try for this load ("" for none), with its verdict key.
func (n *Node) specCandidate(rt *runtimeRecord, ml ModelLoad, modelPath string, weights int64) (typ, key string) {
	if rt == nil || ml.Draft != "" || ml.DraftPath != "" || ml.pooled() {
		return "", ""
	}
	shape, _ := gguf.ReadShapeFile(modelPath)
	typ = chooseSpecType(ml, shape, n.specSupport(rt.ServerPath), weights)
	if typ == "" {
		return "", ""
	}
	return typ, specKey(rt, detectHardware().checkGPUs(), ml, typ)
}

// specBench times the two test questions on the running server and returns tokens per second
// for each. It fails with errSpecInconclusive when anything else used the server meanwhile,
// and with errSuperseded when the load was replaced.
func (l *llamaMgr) specBench(epoch int) ([]float64, error) {
	l.mu.Lock()
	if l.epoch != epoch {
		l.mu.Unlock()
		return nil, errSuperseded
	}
	if l.busy > 0 {
		l.mu.Unlock()
		return nil, errSpecInconclusive
	}
	// busy stays untouched: a load or an unload that arrives meanwhile must be able to replace this
	// server at once. Requests that use it are noticed through the served counter instead.
	served := l.served
	l.lastUsed = time.Now()
	l.mu.Unlock()
	client := &http.Client{Timeout: specBenchTimeout}
	var out []float64
	for _, prompt := range specPrompts {
		body, _ := json.Marshal(map[string]any{
			"messages":             []map[string]string{{"role": "user", "content": prompt}},
			"max_tokens":           specBenchTokens,
			"temperature":          0,
			"stream":               false,
			"cache_prompt":         false,
			"chat_template_kwargs": map[string]any{"enable_thinking": false},
		})
		req, err := http.NewRequest("POST", l.baseURL()+"/v1/chat/completions", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		l.authorize(req)
		resp, err := client.Do(req)
		if err != nil {
			l.mu.Lock()
			shared := l.busy > 0 || l.served != served
			l.mu.Unlock()
			if shared { // it may have waited behind a request: that says nothing about the node
				return nil, errSpecInconclusive
			}
			return nil, err
		}
		var r struct {
			Timings struct {
				PredictedN         int     `json:"predicted_n"`
				PredictedPerSecond float64 `json:"predicted_per_second"`
			} `json:"timings"`
		}
		err = json.NewDecoder(resp.Body).Decode(&r)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || r.Timings.PredictedPerSecond <= 0 || r.Timings.PredictedN < 16 {
			return nil, fmt.Errorf("the speed check got no timing (HTTP %d)", resp.StatusCode)
		}
		out = append(out, r.Timings.PredictedPerSecond)
	}
	l.mu.Lock()
	changed, interfered := l.epoch != epoch, l.busy > 0 || l.served != served
	l.lastUsed = time.Now()
	l.mu.Unlock()
	if changed {
		return nil, errSuperseded
	}
	if interfered {
		return nil, errSpecInconclusive
	}
	return out, nil
}

// specTrial runs after a plain load is ready and no verdict exists yet: it times the plain
// server, restarts with drafting, times that, keeps the faster one and records the verdict.
// It returns the load that is now running and its epoch. The error is errSuperseded when the
// load was replaced, or the failure of a restart. Anything unclear (a request arrived, a timing
// is missing) leaves the plain load running and records nothing, so the check is tried again; a node too slow to
// finish it in time is recorded.
func (l *llamaMgr) specTrial(rt *runtimeRecord, plain ModelLoad, modelPath, op string, epoch int, typ, key string) (ModelLoad, int, error) {
	n := l.n
	n.opStatus(op, plain.Name, "checking faster replies", 0, 0, "")
	plainTPS, err := l.specBench(epoch)
	if err != nil {
		if errors.Is(err, errSuperseded) {
			return plain, epoch, err
		}
		log.Printf("load %s: speed check for faster replies skipped: %v", plain.Name, explainErr(err))
		n.noteSpecTooSlow(err, key, plain.Name, typ, rt.Build)
		return plain, epoch, nil
	}
	// back to the plain load, whatever happened
	restorePlain := func(ep int) (ModelLoad, int, error) {
		ep, ok := l.stopOwn(ep)
		if !ok {
			return plain, ep, errSuperseded
		}
		return plain, ep, l.startAndWait(rt, plain, modelPath, op, ep)
	}
	epoch, ok := l.stopOwn(epoch)
	if !ok {
		return plain, epoch, errSuperseded
	}
	spec := plain
	spec.SpecType = typ
	if err := l.startAndWait(rt, spec, modelPath, op, epoch); err != nil {
		if errors.Is(err, errSuperseded) {
			return plain, epoch, err
		}
		log.Printf("load %s: %s did not start (%v); using the plain load", plain.Name, typ, explainErr(err))
		n.saveSpecVerdict(key, specVerdict{Model: plain.Name, Type: typ, Note: specNoStart, Build: rt.Build, At: time.Now()})
		return restorePlain(epoch)
	}
	specTPS, err := l.specBench(epoch)
	if err != nil {
		if errors.Is(err, errSuperseded) {
			return plain, epoch, err
		}
		log.Printf("load %s: speed check for faster replies stopped: %v", plain.Name, explainErr(err))
		n.noteSpecTooSlow(err, key, plain.Name, typ, rt.Build)
		return restorePlain(epoch)
	}
	v := specVerdict{Model: plain.Name, Type: typ, Keep: specKeep(plainTPS, specTPS), SpecTPS: mean(specTPS), PlainTPS: mean(plainTPS), Build: rt.Build, At: time.Now()}
	n.saveSpecVerdict(key, v)
	if v.Keep {
		log.Printf("load %s: %s makes replies faster here (%.1f against %.1f tok/s); keeping it", plain.Name, typ, v.SpecTPS, v.PlainTPS)
		return spec, epoch, nil
	}
	log.Printf("load %s: %s is not clearly faster here (%.1f against %.1f tok/s); not using it", plain.Name, typ, v.SpecTPS, v.PlainTPS)
	return restorePlain(epoch)
}
