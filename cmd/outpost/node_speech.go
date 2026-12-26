package main

// Speech to text on a node: the embedding server's twin (node_embed.go). A second llama-server starts on demand
// with a speech model and its audio projector, on the CPU, is kept a few minutes and stops. The controller sends
// jobs of kind "transcribe" (speech.go) holding one short WAV clip; the audio stays in memory, nothing is
// written to the node's disk.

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
	speechCtx      = 4096
	speechCallMax  = 3 * time.Minute
	speechMaxReply = 1 << 20
)

// TranscribeSpec is the spec of a job with kind "transcribe".
type TranscribeSpec struct {
	Model string `json:"model"`
	Audio string `json:"audio"` // base64 of a 16 kHz mono 16-bit WAV
}

// TranscribeOutput is the result of a "transcribe" job.
type TranscribeOutput struct {
	Model string `json:"model"`
	Text  string `json:"text"`
}

func newSpeechMgr(n *Node) *embedMgr { return &embedMgr{n: n, speech: true} }

// speechServerArgs is llama-server's command line for a speech model: CPU only, one slot, the audio projector loaded.
func speechServerArgs(model, mmproj string, port int, name string) []string {
	return []string{"-m", model, "--mmproj", mmproj, "--no-mmproj-offload", "--host", "127.0.0.1", "--port", strconv.Itoa(port),
		"--no-webui", "-c", strconv.Itoa(speechCtx), "-np", "1", "-ngl", "0", "-a", name}
}

// cleanASR turns the model's answer into plain text. Qwen3-ASR answers "language English<asr_text>the words".
func cleanASR(s string) string {
	if i := strings.Index(s, "<asr_text>"); i >= 0 {
		s = s[i+len("<asr_text>"):]
	}
	s = strings.ReplaceAll(s, "</asr_text>", "")
	return strings.TrimSpace(s)
}

// transcribe turns one WAV clip (base64) into text with the named model.
func (e *embedMgr) transcribe(ctx context.Context, model, wavB64 string) (string, *ErrInfo) {
	e.callMu.Lock()
	defer e.callMu.Unlock()
	return askTwice(ctx, e.what(), func() (string, *ErrInfo, bool) { return e.transcribeOnce(ctx, model, wavB64) })
}

// transcribeOnce is one try of transcribe. lost: the server went away without an answer. callMu is held.
func (e *embedMgr) transcribeOnce(ctx context.Context, model, wavB64 string) (text string, ei *ErrInfo, lost bool) {
	port, ei := e.ensure(ctx, model)
	if ei != nil {
		return "", ei, false
	}
	e.mu.Lock()
	key := e.key
	e.mu.Unlock()
	began := time.Now()
	text, ei = speechRequest(ctx, port, key, model, wavB64)
	if ei != nil {
		if ei.Code == "internal" && ctx.Err() == nil {
			e.stop()                                 // restart on the next try
			lost = time.Since(began) < speechCallMax // else it was too slow
		}
		return "", ei, lost
	}
	e.mu.Lock()
	e.lastUsed = time.Now()
	e.mu.Unlock()
	return text, nil, false
}

// speechRequest posts one clip to a speech llama-server on port and returns the cleaned text.
func speechRequest(ctx context.Context, port int, key, model, wavB64 string) (string, *ErrInfo) {
	body, _ := json.Marshal(map[string]any{
		"model": model, "temperature": 0, "max_tokens": 1024,
		"messages": []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "input_audio", "input_audio": map[string]string{"data": wavB64, "format": "wav"}},
		}}},
	})
	cctx, cancel := context.WithTimeout(ctx, speechCallMax)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, "POST", "http://127.0.0.1:"+strconv.Itoa(port)+"/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", errf("cancelled", true, "cancelled")
		}
		return "", errf("internal", true, "speech request failed: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, speechMaxReply))
	if resp.StatusCode != 200 {
		var er struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &er)
		msg := firstNonEmpty(er.Error.Message, strings.TrimSpace(string(raw)))
		return "", errf("bad_request", false, "the speech model refused the audio: %s", clip(msg, 300))
	}
	var r struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || len(r.Choices) == 0 {
		return "", errf("internal", true, "the speech model gave an answer that cannot be read: try again")
	}
	return cleanASR(r.Choices[0].Message.Content), nil
}

// runTranscribe handles a job with kind "transcribe".
func (n *Node) runTranscribe(ctx context.Context, jd JobDispatch, res *JobResult) {
	var spec TranscribeSpec
	if err := json.Unmarshal(jd.Spec, &spec); err != nil || spec.Model == "" || spec.Audio == "" {
		res.Status, res.Error = "failed", errf("bad_request", false, "transcribe spec needs a model and audio")
		return
	}
	text, ei := n.speech.transcribe(ctx, spec.Model, spec.Audio)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.Status = "timed_out"
	case errors.Is(ctx.Err(), context.Canceled):
		res.Status = "cancelled"
	case ei != nil:
		res.Status, res.Error = "failed", ei
	default:
		res.Status = "succeeded"
		res.Output, _ = json.Marshal(TranscribeOutput{Model: spec.Model, Text: text})
	}
}
