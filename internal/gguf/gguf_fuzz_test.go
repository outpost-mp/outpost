package gguf

import (
	"bytes"
	"encoding/json"
	"runtime"
	"testing"
	"time"
)

// FuzzReadShape gives the header reader broken model files. A model file comes from a download or an
// upload, so its header is untrusted: the reader may refuse it, but it must not crash, hang or allocate far
// more than the file's size explains, and a shape it does return must hold numbers the memory planner
// can use (nothing negative, nothing that cannot be saved as JSON).
func FuzzReadShape(f *testing.F) {
	g := &ggufBuilder{}
	g.str("general.architecture", "qwen2")
	g.vocab("tokenizer.ggml.tokens", []string{"a", "b", "hello"})
	g.u32("qwen2.block_count", 28)
	g.u32("qwen2.context_length", 32768)
	g.u32("qwen2.embedding_length", 3584)
	g.u32("qwen2.attention.head_count", 28)
	g.u32("qwen2.attention.head_count_kv", 4)
	g.f32("general.sampling.temp", 0.7)
	f.Add(g.bytes())

	g = &ggufBuilder{}
	g.str("general.architecture", "moe")
	g.u32("moe.block_count", 4)
	g.u32("moe.embedding_length", 512)
	g.arrU32("moe.attention.head_count", []uint32{8, 8, 0, 8})
	g.arrBool("moe.attention.sliding_window_pattern", []bool{true, false, true, false})
	g.u32("moe.attention.sliding_window", 1024)
	g.u32("moe.full_attention_interval", 2)
	g.u32("moe.expert_count", 8)
	g.u32("moe.expert_used_count", 2)
	g.tensor("token_embd.weight", 0, 1000)
	g.tensor("output.weight", 1, 1000)
	g.tensor("blk.0.ffn_gate_exps.weight", 12, 4096)
	g.tensor("blk.3.ffn_up_exps.weight", 30, 4096)
	f.Add(g.bytes())

	b, _ := checkFile("{% for m in messages %}{{ m.content }}{% endfor %} https://example.local/x __globals__")
	f.Add(b)
	f.Add([]byte("GGUF"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		start := time.Now()
		s, err := ReadShape(bytes.NewReader(data))
		warnings := Check(bytes.NewReader(data), int64(len(data)))
		took := time.Since(start)
		runtime.ReadMemStats(&m1)
		if took > 5*time.Second {
			t.Fatalf("%d bytes took %s to read", len(data), took)
		}
		if alloc := m1.TotalAlloc - m0.TotalAlloc; alloc > 64<<20+64*uint64(len(data)) {
			t.Fatalf("%d bytes allocated %d MB", len(data), alloc>>20)
		}
		for _, w := range warnings {
			if len(w) > 4096 {
				t.Fatalf("a warning of %d bytes", len(w))
			}
		}
		if err != nil {
			if s != nil {
				t.Fatal("a shape came back with an error")
			}
			return
		}
		if s.Layers <= 0 || s.Layers > maxLayers {
			t.Fatalf("layers %d", s.Layers)
		}
		if s.FullBytesPerToken < 0 || s.SWABytesPerToken < 0 || s.FullBytesPerToken+s.SWABytesPerToken <= 0 {
			t.Fatalf("bytes per token %d + %d", s.FullBytesPerToken, s.SWABytesPerToken)
		}
		if s.TrainCtx < 0 || s.SWAWindow < 0 || s.NextN < 0 {
			t.Fatalf("negative count in %+v", s)
		}
		if s.ActiveFrac < 0 || s.ActiveFrac > 1 || s.ActiveFrac != s.ActiveFrac {
			t.Fatalf("active share %v", s.ActiveFrac)
		}
		if s.ExpertBytes < 0 {
			t.Fatalf("expert bytes %d", s.ExpertBytes)
		}
		for i, b := range s.ExpertLayerBytes {
			if b < 0 {
				t.Fatalf("expert bytes of block %d: %d", i, b)
			}
		}
		if s.KVBytes(1<<20) < 0 {
			t.Fatalf("KV cache size overflows for a 1M context: %+v", s)
		}
		if _, err := json.Marshal(s); err != nil {
			t.Fatalf("shape cannot be saved: %v", err)
		}
	})
}
