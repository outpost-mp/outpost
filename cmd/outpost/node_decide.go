package main

// Decisions on a node: a fourth on-demand llama-server beside the embedding, speech and reranking ones
// (node_embed.go), for a decision model such as Nemotron 3.5 Decision. A decision model does not write
// text: llama-server's /v1/systemone gives it a state and a question with a short list of answers, and it
// returns a probability for each answer. The controller sends jobs of kind "decide" (decide.go); the
// server runs on the CPU, is kept a few minutes and stopped. Text stays in memory, nothing is written to
// disk.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// decideCtx is the prompt room. A decision model reads the whole prompt in one batch (bidirectional
	// attention), so the batch sizes must be as large as the prompt, or llama-server refuses it.
	decideCtx        = 4096
	decideCallMax    = 2 * time.Minute
	decideMaxReply   = 1 << 20
	decideMaxOptions = 32
	decideMaxChars   = 12000 // state plus question plus option descriptions, well under decideCtx tokens
)

// DecideSpec is the spec of a job with kind "decide": one multiple-choice question about State.
// Options are the answers in the order the model reads them (the order can change its probabilities).
type DecideSpec struct {
	Model        string         `json:"model"`
	State        string         `json:"state"`
	Instructions string         `json:"instructions"`
	Options      []DecideOption `json:"options"`
}

// DecideOption is one answer: its key and an optional description.
type DecideOption struct {
	Key  string `json:"key"`
	Text string `json:"text,omitempty"`
}

// keys is the set of option keys.
func (s DecideSpec) keys() map[string]bool {
	k := make(map[string]bool, len(s.Options))
	for _, o := range s.Options {
		k[o.Key] = true
	}
	return k
}

// DecideOutput is the result of a "decide" job.
type DecideOutput struct {
	Model         string             `json:"model"`
	Choice        string             `json:"choice"`
	Confidence    float64            `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
}

func newDecideMgr(n *Node) *embedMgr { return &embedMgr{n: n, decide: true} }

// decideServerArgs is llama-server's command line for a decision model: CPU only, one slot, batches as big
// as the context.
func decideServerArgs(model string, port int, name string) []string {
	c := strconv.Itoa(decideCtx)
	return []string{"-m", model, "--host", "127.0.0.1", "--port", strconv.Itoa(port), "--no-webui",
		"-c", c, "-b", c, "-ub", c, "-np", "1", "-ngl", "0", "-a", name}
}

// checkDecideSpec says what is wrong with a spec, or "".
func checkDecideSpec(s DecideSpec) string {
	switch {
	case s.Model == "" || strings.TrimSpace(s.State) == "" || strings.TrimSpace(s.Instructions) == "":
		return "decide spec needs a model, a state and instructions"
	case len(s.Options) < 2 || len(s.Options) > decideMaxOptions:
		return "decide spec needs between 2 and 32 options"
	}
	n := len(s.State) + len(s.Instructions)
	seen := map[string]bool{}
	for _, o := range s.Options {
		if strings.TrimSpace(o.Key) == "" {
			return "decide spec has an empty option name"
		}
		if seen[o.Key] {
			return "decide spec names an option twice"
		}
		seen[o.Key] = true
		n += len(o.Key) + len(o.Text)
	}
	if n > decideMaxChars {
		return "decide spec is too long"
	}
	return ""
}

// parseDecide reads llama-server's /v1/systemone answer to the question "q". The choice must be one of the
// options and every probability must be for an option.
func parseDecide(raw []byte, options map[string]bool) (*DecideOutput, error) {
	var r struct {
		Answers map[string]struct {
			Choice        string             `json:"choice"`
			Confidence    *float64           `json:"confidence"`
			Probabilities map[string]float64 `json:"probabilities"`
		} `json:"answers"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, errors.New("unreadable decision answer")
	}
	a, ok := r.Answers["q"]
	if !ok {
		return nil, errors.New("the decision model gave no answer: try again, or load the model again")
	}
	if _, ok := options[a.Choice]; !ok {
		return nil, errors.New("the decision server chose an answer that was not offered")
	}
	for k, p := range a.Probabilities {
		if _, ok := options[k]; !ok || p < 0 || p > 1 {
			return nil, errors.New("the decision server returned a bad probability")
		}
	}
	out := &DecideOutput{Choice: a.Choice, Probabilities: a.Probabilities}
	if a.Confidence != nil {
		out.Confidence = *a.Confidence
	}
	if out.Confidence < 0 || out.Confidence > 1 {
		return nil, errors.New("the decision server returned a bad confidence")
	}
	return out, nil
}

// decideOne asks the decision model one multiple-choice question.
func (e *embedMgr) decideOne(ctx context.Context, spec DecideSpec) (*DecideOutput, *ErrInfo) {
	e.callMu.Lock()
	defer e.callMu.Unlock()
	return askTwice(ctx, e.what(), func() (*DecideOutput, *ErrInfo, bool) { return e.decideTry(ctx, spec) })
}

// decideTry is one try of decideOne. lost: the server went away without an answer. callMu is held.
func (e *embedMgr) decideTry(ctx context.Context, spec DecideSpec) (out *DecideOutput, ei *ErrInfo, lost bool) {
	port, ei := e.ensure(ctx, spec.Model)
	if ei != nil {
		return nil, ei, false
	}
	// criteria is written by hand to keep the options in order (a Go map would be sorted by key).
	var crit bytes.Buffer
	crit.WriteByte('{')
	for i, o := range spec.Options {
		if i > 0 {
			crit.WriteByte(',')
		}
		k, _ := json.Marshal(o.Key)
		v := []byte("null")
		if o.Text != "" {
			v, _ = json.Marshal(o.Text)
		}
		crit.Write(k)
		crit.WriteByte(':')
		crit.Write(v)
	}
	crit.WriteByte('}')
	body, _ := json.Marshal(map[string]any{"model": spec.Model, "state": spec.State,
		"questions": map[string]any{"q": map[string]any{"type": "choice", "instructions": spec.Instructions, "criteria": json.RawMessage(crit.Bytes())}}})
	cctx, cancel := context.WithTimeout(ctx, decideCallMax)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, "POST", "http://127.0.0.1:"+strconv.Itoa(port)+"/v1/systemone", bytes.NewReader(body))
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
		e.stop()                                                                                  // restart on the next try
		return nil, errf("internal", true, "decision request failed: %v", err), cctx.Err() == nil // else it was too slow
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, decideMaxReply))
	if resp.StatusCode != 200 {
		ei, lost = e.refused("question", resp.StatusCode, raw)
		if resp.StatusCode == 501 || resp.StatusCode == 404 {
			_, msg, _ := strings.Cut(ei.Message, ": ")
			return nil, errf("bad_request", false, "%s is not a decision model for this llama.cpp build (it needs b13209 or newer): %s", spec.Model, clip(msg, 200)), false
		}
		return nil, ei, lost
	}
	out, perr := parseDecide(raw, spec.keys())
	if perr != nil {
		return nil, errf("internal", true, "%v", perr), false
	}
	out.Model = spec.Model
	e.mu.Lock()
	e.lastUsed = time.Now()
	e.mu.Unlock()
	return out, nil, false
}

// runDecide handles a job with kind "decide".
func (n *Node) runDecide(ctx context.Context, jd JobDispatch, res *JobResult) {
	var spec DecideSpec
	if err := json.Unmarshal(jd.Spec, &spec); err != nil {
		res.Status, res.Error = "failed", errf("bad_request", false, "unreadable decide spec")
		return
	}
	if bad := checkDecideSpec(spec); bad != "" {
		res.Status, res.Error = "failed", errf("bad_request", false, "%s", bad)
		return
	}
	out, ei := n.decide.decideOne(ctx, spec)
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
