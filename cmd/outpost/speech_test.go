package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// testWAV makes a WAV with the given format fields and secs seconds of silence.
func testWAV(format, ch uint16, rate uint32, bits uint16, secs float64) []byte {
	n := int(secs * float64(rate) * float64(ch) * float64(bits/8))
	b := make([]byte, 44+n)
	copy(b[0:], "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+n))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], format)
	binary.LittleEndian.PutUint16(b[22:], ch)
	binary.LittleEndian.PutUint32(b[24:], rate)
	binary.LittleEndian.PutUint32(b[28:], rate*uint32(ch)*uint32(bits/8))
	binary.LittleEndian.PutUint16(b[32:], ch*bits/8)
	binary.LittleEndian.PutUint16(b[34:], bits)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(n))
	return b
}

func TestParseWAV(t *testing.T) {
	good := testWAV(1, 1, 16000, 16, 1)
	if s, err := parseWAV(good); err != nil || s < 0.99 || s > 1.01 {
		t.Fatalf("good clip: %v %v", s, err)
	}
	cut := good[:len(good)-100]
	trunc := good[:30]
	bigChunk := append([]byte{}, good...)
	binary.LittleEndian.PutUint32(bigChunk[40:], 0xFFFFFFF0)
	noData := append([]byte{}, good[:36]...)
	for name, raw := range map[string][]byte{
		"stereo":   testWAV(1, 2, 16000, 16, 1),
		"44k":      testWAV(1, 1, 44100, 16, 1),
		"8bit":     testWAV(1, 1, 16000, 8, 1),
		"float":    testWAV(3, 1, 16000, 16, 1),
		"cut":      cut,
		"trunc":    trunc,
		"bigchunk": bigChunk,
		"nodata":   noData,
		"toolong":  testWAV(1, 1, 16000, 16, 36),
		"notwav":   []byte(strings.Repeat("x", 100)),
	} {
		if _, err := parseWAV(raw); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// a LIST chunk before the data chunk is skipped
	withList := append([]byte{}, good[:36]...)
	withList = append(withList, "LIST"...)
	withList = append(withList, 3, 0, 0, 0, 'a', 'b', 'c', 0)
	withList = append(withList, good[36:]...)
	if _, err := parseWAV(withList); err != nil {
		t.Errorf("LIST chunk: %v", err)
	}
}

func TestCleanASR(t *testing.T) {
	for in, want := range map[string]string{
		"language English<asr_text>hello there": "hello there",
		"language None<asr_text>":               "",
		"plain words ":                          "plain words",
		"<asr_text> a b</asr_text>":             "a b",
	} {
		if got := cleanASR(in); got != want {
			t.Errorf("cleanASR(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSpeechModelsAreNotChatModels(t *testing.T) {
	c := chatController(t)
	c.models["qwen3-asr-0.6b-q8"] = &ModelRec{Name: "qwen3-asr-0.6b-q8", Status: "ready", HFFiles: []string{"a.gguf", "mmproj-a.gguf"}}
	c.models["chatty"] = &ModelRec{Name: "chatty", Status: "ready"}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.models["qwen3-asr-0.6b-q8"].hasVision() {
		t.Error("a speech projector counts as vision")
	}
	for _, need := range []string{needGeneral, needCoding, needVision} {
		if c.modelSuitsLocked(need, "qwen3-asr-0.6b-q8") {
			t.Errorf("speech model suits %s", need)
		}
	}
	if c.modelKindLocked("qwen3-asr-0.6b-q8") != "" {
		t.Error("speech model has a kind")
	}
	if m := c.speechModelLocked(); m == nil || m.Name != "qwen3-asr-0.6b-q8" {
		t.Errorf("speech model %v", m)
	}
	if !isSpeechName("some-whisper-large") || isSpeechName("qwen3.5-9b") {
		t.Error("name check")
	}
}

// fakeTranscribeNode answers "transcribe" jobs on node id with "heard N bytes" and records the specs.
func fakeTranscribeNode(t *testing.T, c *Controller, id string, specs *[]TranscribeSpec, mu *sync.Mutex) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.mu.Lock()
		c.liveLocked(id).conn = &nodeConn{conn: conn}
		c.mu.Unlock()
		holdConn(conn)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(8 << 20) // a clip is more than the default 32 KB
	go func() {
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			json.Unmarshal(b, &env)
			if env.Type != "job.dispatch" {
				continue
			}
			var jd JobDispatch
			json.Unmarshal(env.Body, &jd)
			var spec TranscribeSpec
			json.Unmarshal(jd.Spec, &spec)
			mu.Lock()
			*specs = append(*specs, spec)
			mu.Unlock()
			ob, _ := json.Marshal(TranscribeOutput{Model: spec.Model, Text: "heard it"})
			res, _ := json.Marshal(JobResult{JobID: jd.JobID, Status: "succeeded", Output: ob})
			c.handleNodeMessage(id, &Envelope{Type: "job.result", Body: res})
		}
	}()
	for i := 0; i < 100; i++ {
		c.mu.Lock()
		ok := c.peekLiveLocked(id).conn != nil
		c.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("fake node did not connect")
}

func speechController(t *testing.T, features []string) (*Controller, *[]TranscribeSpec, *sync.Mutex) {
	c := chatController(t)
	c.nodes["n"].Hello = &Hello{Runtime: &RuntimeInfo{Build: "b1"}, Features: features, Models: []ModelInfo{{Name: "qwen3-asr-0.6b-q8", Bytes: 1}}, CPU: CPUInfo{Threads: 4}}
	c.models["qwen3-asr-0.6b-q8"] = &ModelRec{Name: "qwen3-asr-0.6b-q8", Status: "ready", Speech: true}
	var specs []TranscribeSpec
	var mu sync.Mutex
	fakeTranscribeNode(t, c, "n", &specs, &mu)
	return c, &specs, &mu
}

func TestSpeechEndpoint(t *testing.T) {
	c, specs, mu := speechController(t, []string{"job.transcribe"})
	c.mu.Lock()
	ready := c.speechReadyLocked()
	c.mu.Unlock()
	if !ready {
		t.Fatal("speech should be ready")
	}
	m := http.NewServeMux()
	m.HandleFunc("POST /api/speech/transcribe", c.handleSpeechTranscribe)
	do := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", "/api/speech/transcribe", strings.NewReader(body)))
		return rec
	}
	wav := testWAV(1, 1, 16000, 16, 2)
	rec := do(`{"audio":"data:audio/wav;base64,` + base64.StdEncoding.EncodeToString(wav) + `"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"heard it"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	mu.Lock()
	n := len(*specs)
	got := ""
	if n == 1 {
		got = (*specs)[0].Audio
	}
	mu.Unlock()
	if n != 1 || got != base64.StdEncoding.EncodeToString(wav) {
		t.Fatalf("node got %d specs", n)
	}
	// a blip shorter than a fifth of a second makes no job
	short := base64.StdEncoding.EncodeToString(testWAV(1, 1, 16000, 16, 0.1))
	if rec := do(`{"audio":"` + short + `"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"text":""`) {
		t.Fatalf("short clip: %d %s", rec.Code, rec.Body)
	}
	mu.Lock()
	n = len(*specs)
	mu.Unlock()
	if n != 1 {
		t.Fatalf("a job was made for a blip (%d)", n)
	}
	for _, body := range []string{`nope`, `{"audio":"!!!"}`, `{"audio":"` + base64.StdEncoding.EncodeToString(testWAV(1, 2, 16000, 16, 1)) + `"}`} {
		if rec := do(body); rec.Code != 400 {
			t.Errorf("%q: %d", body, rec.Code)
		}
	}
	big := `{"audio":"` + strings.Repeat("A", speechBodyMax+10) + `"}`
	if rec := do(big); rec.Code != 400 {
		t.Errorf("oversized body: %d", rec.Code)
	}
}

func TestSpeechNeedsFeatureAndModel(t *testing.T) {
	c, specs, mu := speechController(t, nil) // an older node: no job.transcribe
	c.mu.Lock()
	ready := c.speechReadyLocked()
	c.mu.Unlock()
	if ready {
		t.Error("an old node counts as speech-ready")
	}
	_, _, err := c.Transcribe(context.Background(), testWAV(1, 1, 16000, 16, 1))
	if err == nil || !strings.Contains(err.Error(), "no online node") {
		t.Fatalf("err %v", err)
	}
	mu.Lock()
	if len(*specs) != 0 {
		t.Error("a job reached an old node")
	}
	mu.Unlock()
	c.mu.Lock()
	delete(c.models, "qwen3-asr-0.6b-q8")
	c.mu.Unlock()
	if _, _, err := c.Transcribe(context.Background(), testWAV(1, 1, 16000, 16, 1)); err != errNoSpeech {
		t.Fatalf("err %v", err)
	}
}

// The node posts the clip as an input_audio part and reads the text from the first choice.
func TestSpeechRequestShape(t *testing.T) {
	var seen map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer k1" {
			http.Error(w, "bad", 400)
			return
		}
		json.NewDecoder(r.Body).Decode(&seen)
		w.Write([]byte(`{"choices":[{"message":{"content":"language English<asr_text>hello world"}}]}`))
	}))
	defer srv.Close()
	port := 0
	if i := strings.LastIndex(srv.URL, ":"); i >= 0 {
		for _, ch := range srv.URL[i+1:] {
			port = port*10 + int(ch-'0')
		}
	}
	text, ei := speechRequest(context.Background(), port, "k1", "m", "QUJD")
	if ei != nil || text != "hello world" {
		t.Fatalf("%q %v", text, ei)
	}
	msgs := seen["messages"].([]any)
	part := msgs[0].(map[string]any)["content"].([]any)[0].(map[string]any)
	ia := part["input_audio"].(map[string]any)
	if part["type"] != "input_audio" || ia["data"] != "QUJD" || ia["format"] != "wav" {
		t.Fatalf("request %v", seen)
	}
	args := strings.Join(speechServerArgs("/m.gguf", "/mm.gguf", 1234, "m"), " ")
	if !strings.Contains(args, "--mmproj /mm.gguf") || !strings.Contains(args, "-ngl 0") || strings.Contains(args, "--embeddings") {
		t.Fatalf("args %s", args)
	}
}
