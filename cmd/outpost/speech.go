package main

// Speech to text for the chat box: the microphone button (dictation) and audio files attached as documents.
// The browser records or reads the audio, turns it into 16 kHz mono WAV pieces of up to 30 seconds and posts
// them one at a time to POST /api/speech/transcribe. Each piece runs as a job of kind "transcribe" on a node
// that has a speech model (node_speech.go). Audio is held in memory for the request only: nothing is written
// to the controller's or the node's disk.

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	speechRate       = 16000
	speechMaxSeconds = 35 // the browser cuts at 30; a little slack for the cut
	speechMinSeconds = 0.2
	speechBodyMax    = 3 << 20 // 35 s of 16 kHz 16-bit mono is about 1.1 MB; base64 adds a third
	speechJobTimeout = 4 * time.Minute
)

// parseWAV checks that raw is a 16 kHz mono 16-bit PCM WAV and returns its length in seconds. It reads the
// chunk list with bounds checks and trusts nothing in the header.
func parseWAV(raw []byte) (float64, error) {
	if len(raw) < 44 || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		return 0, errors.New("the audio is not a WAV clip")
	}
	var fmtOK bool
	pos := 12
	for pos+8 <= len(raw) {
		id := string(raw[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
		body := pos + 8
		if size < 0 || body+size > len(raw) {
			if id == "data" && body <= len(raw) {
				return 0, errors.New("the WAV clip is cut short")
			}
			return 0, errors.New("the WAV clip is damaged")
		}
		switch id {
		case "fmt ":
			if size < 16 {
				return 0, errors.New("the WAV clip is damaged")
			}
			format := binary.LittleEndian.Uint16(raw[body:])
			ch := binary.LittleEndian.Uint16(raw[body+2:])
			rate := binary.LittleEndian.Uint32(raw[body+4:])
			bits := binary.LittleEndian.Uint16(raw[body+14:])
			if format != 1 || ch != 1 || rate != speechRate || bits != 16 {
				return 0, errors.New("the audio must be 16 kHz mono 16-bit WAV")
			}
			fmtOK = true
		case "data":
			if !fmtOK {
				return 0, errors.New("the WAV clip has no format chunk")
			}
			secs := float64(size/2) / speechRate
			if secs > speechMaxSeconds {
				return 0, fmt.Errorf("the clip is %.0f seconds; at most %d per piece", secs, speechMaxSeconds)
			}
			return secs, nil
		}
		pos = body + size + size%2
	}
	return 0, errors.New("the WAV clip has no audio")
}

// speechModelLocked finds the library speech model to use: the first ready catalog one, then any ready one.
// c.mu must be held.
func (c *Controller) speechModelLocked() *ModelRec {
	for _, e := range catalogNow() {
		if m := c.models[e.ID]; e.Speech && m != nil && m.Status == "ready" {
			return m
		}
	}
	var names []string
	for _, m := range c.models {
		if m.Status == "ready" && m.kind() == kindSpeech {
			names = append(names, m.Name)
		}
	}
	if len(names) > 0 {
		sort.Strings(names)
		return c.models[names[0]]
	}
	return nil
}

// speechReadyLocked says whether the microphone button should show: a ready speech model and an online node
// that can run it. c.mu must be held.
func (c *Controller) speechReadyLocked() bool {
	if c.speechModelLocked() == nil {
		return false
	}
	for id, lv := range c.lives {
		if lv.conn == nil {
			continue
		}
		if n := c.nodes[id]; n != nil && n.Hello != nil && n.Hello.Runtime != nil && hasFeature(n.Hello.Features, "job.transcribe") {
			return true
		}
	}
	return false
}

// speechNodeLocks makes one clip run on a node at a time.
var speechNodeLocks sync.Map // node id -> *sync.Mutex

// Transcribe turns one WAV clip into text on a node with a speech model.
func (c *Controller) Transcribe(ctx context.Context, wav []byte) (text, model string, err error) {
	c.mu.Lock()
	m := c.speechModelLocked()
	c.mu.Unlock()
	if m == nil {
		return "", "", errNoSpeech
	}
	id, err := c.auxNode(m, "job.transcribe")
	if err != nil {
		return "", "", err
	}
	c.mu.Lock()
	nc := c.peekLiveLocked(id).conn
	c.mu.Unlock()
	if nc == nil {
		return "", "", errNodeAway
	}
	lk, _ := speechNodeLocks.LoadOrStore(id, &sync.Mutex{})
	mu := lk.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	if err := c.ensureModelOnNode(ctx, id, m); err != nil {
		return "", "", err
	}
	spec, _ := json.Marshal(TranscribeSpec{Model: m.Name, Audio: base64.StdEncoding.EncodeToString(wav)})
	job := &JobDispatch{Kind: "transcribe", TimeoutS: int(speechJobTimeout.Seconds()), Spec: spec}
	ch, err := c.dispatchJob(id, job, "transcribe "+m.Name)
	if err != nil {
		return "", "", err
	}
	select {
	case res := <-ch:
		if res.Status != "succeeded" {
			if res.Error != nil {
				return "", "", res.Error
			}
			return "", "", errors.New("transcribing " + res.Status)
		}
		var out TranscribeOutput
		if err := json.Unmarshal(res.Output, &out); err != nil {
			return "", "", err
		}
		c.useStore().note(id, m.Name, time.Now())
		return out.Text, m.Name, nil
	case <-ctx.Done():
		c.cancelJob(job.JobID)
		return "", "", ctx.Err()
	}
}

var errNoSpeech = errors.New("no speech model in the library: add Qwen3-ASR on the Models page first")

// handleSpeechTranscribe: POST /api/speech/transcribe {"audio": base64 or data URL of a 16 kHz mono WAV}
// answers {"text", "model"}. A clip of silence or under a fifth of a second answers empty text without a job.
func (c *Controller) handleSpeechTranscribe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Audio string `json:"audio"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, speechBodyMax)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "the audio could not be read (it may be too large): record a shorter piece"})
		return
	}
	data := req.Audio
	if strings.HasPrefix(data, "data:") {
		if i := strings.Index(data, ","); i >= 0 {
			data = data[i+1:]
		}
	}
	wav, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(wav) == 0 {
		writeJSON(w, 400, map[string]string{"error": "the audio could not be read: record it again"})
		return
	}
	secs, err := parseWAV(wav)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if secs < speechMinSeconds {
		writeJSON(w, 200, map[string]string{"text": ""})
		return
	}
	text, model, err := c.Transcribe(r.Context(), wav)
	if err != nil {
		code := 502
		var ei *ErrInfo
		switch {
		case errors.Is(err, errNoSpeech) || errors.Is(err, errAllNodesAway) || retryIn(err) > 0 || strings.Contains(err.Error(), "no online node"):
			code = 503
		case errors.Is(err, context.Canceled):
			return // the browser went away
		case errors.As(err, &ei) && !ei.Retryable:
			code = 400
		}
		msg := err.Error()
		if ei != nil {
			msg = ei.Message
		}
		writeJSON(w, code, map[string]string{"error": msg})
		return
	}
	writeJSON(w, 200, map[string]string{"text": text, "model": model})
}
