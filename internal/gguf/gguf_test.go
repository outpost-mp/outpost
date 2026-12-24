package gguf

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ggufBuilder writes a minimal GGUF v3 header for tests.
type ggufBuilder struct {
	b  bytes.Buffer
	n  int
	kv bytes.Buffer
	tb bytes.Buffer // tensor table
	nt int
}

// tensor adds a tensor table entry of the given ggml type with elems elements.
func (g *ggufBuilder) tensor(name string, typ uint32, elems uint64) {
	binary.Write(&g.tb, binary.LittleEndian, uint64(len(name)))
	g.tb.WriteString(name)
	binary.Write(&g.tb, binary.LittleEndian, uint32(1))
	binary.Write(&g.tb, binary.LittleEndian, elems)
	binary.Write(&g.tb, binary.LittleEndian, typ)
	binary.Write(&g.tb, binary.LittleEndian, uint64(0))
	g.nt++
}

func (g *ggufBuilder) key(k string, t uint32) {
	binary.Write(&g.kv, binary.LittleEndian, uint64(len(k)))
	g.kv.WriteString(k)
	binary.Write(&g.kv, binary.LittleEndian, t)
	g.n++
}
func (g *ggufBuilder) u32(k string, v uint32) {
	g.key(k, ggufU32)
	binary.Write(&g.kv, binary.LittleEndian, v)
}
func (g *ggufBuilder) str(k, v string) {
	g.key(k, ggufString)
	binary.Write(&g.kv, binary.LittleEndian, uint64(len(v)))
	g.kv.WriteString(v)
}
func (g *ggufBuilder) arrU32(k string, v []uint32) {
	g.key(k, ggufArray)
	binary.Write(&g.kv, binary.LittleEndian, uint32(ggufU32))
	binary.Write(&g.kv, binary.LittleEndian, uint64(len(v)))
	for _, x := range v {
		binary.Write(&g.kv, binary.LittleEndian, x)
	}
}
func (g *ggufBuilder) arrBool(k string, v []bool) {
	g.key(k, ggufArray)
	binary.Write(&g.kv, binary.LittleEndian, uint32(ggufBool))
	binary.Write(&g.kv, binary.LittleEndian, uint64(len(v)))
	for _, x := range v {
		binary.Write(&g.kv, binary.LittleEndian, x)
	}
}
func (g *ggufBuilder) vocab(k string, words []string) {
	g.key(k, ggufArray)
	binary.Write(&g.kv, binary.LittleEndian, uint32(ggufString))
	binary.Write(&g.kv, binary.LittleEndian, uint64(len(words)))
	for _, w := range words {
		binary.Write(&g.kv, binary.LittleEndian, uint64(len(w)))
		g.kv.WriteString(w)
	}
}
func (g *ggufBuilder) bytes() []byte {
	g.b.WriteString("GGUF")
	binary.Write(&g.b, binary.LittleEndian, uint32(3))
	binary.Write(&g.b, binary.LittleEndian, uint64(g.nt))
	binary.Write(&g.b, binary.LittleEndian, uint64(g.n))
	g.b.Write(g.kv.Bytes())
	g.b.Write(g.tb.Bytes())
	g.b.WriteString("tensor data that must not be read")
	return g.b.Bytes()
}

func TestGGUFShapeDense(t *testing.T) {
	// Qwen2.5-Coder-7B-like: 28 layers, 28 heads, 4 KV heads, 3584 embedding (head dim 128).
	g := &ggufBuilder{}
	g.str("general.architecture", "qwen2")
	g.vocab("tokenizer.ggml.tokens", []string{"a", "b", "hello"})
	g.u32("qwen2.block_count", 28)
	g.u32("qwen2.context_length", 32768)
	g.u32("qwen2.embedding_length", 3584)
	g.u32("qwen2.attention.head_count", 28)
	g.u32("qwen2.attention.head_count_kv", 4)
	s, err := ReadShape(bytes.NewReader(g.bytes()))
	if err != nil {
		t.Fatal(err)
	}
	// 28 layers * 4 heads * (128+128) * 2 bytes = 57344 bytes per token
	if s.FullBytesPerToken != 57344 || s.TrainCtx != 32768 || s.Layers != 28 {
		t.Fatalf("%+v", s)
	}
	if got := s.KVBytes(32768); got != 57344*32768 {
		t.Fatalf("kv %d", got)
	}
}

func TestGGUFShapeHybridAndSWA(t *testing.T) {
	// hybrid: only every 4th layer has attention
	g := &ggufBuilder{}
	g.str("general.architecture", "qwen3next")
	g.u32("qwen3next.block_count", 8)
	g.u32("qwen3next.embedding_length", 2048)
	g.u32("qwen3next.attention.head_count", 16)
	g.u32("qwen3next.attention.head_count_kv", 2)
	g.u32("qwen3next.attention.key_length", 256)
	g.u32("qwen3next.attention.value_length", 256)
	g.u32("qwen3next.full_attention_interval", 4)
	s, err := ReadShape(bytes.NewReader(g.bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if s.FullBytesPerToken != 2*2*512*2 { // 2 attention layers * 2 heads * 512 * 2 bytes
		t.Fatalf("hybrid %+v", s)
	}

	// per-layer KV head counts with zeros for recurrent layers
	g = &ggufBuilder{}
	g.str("general.architecture", "lfm2")
	g.u32("lfm2.block_count", 4)
	g.u32("lfm2.embedding_length", 1024)
	g.u32("lfm2.attention.head_count", 16)
	g.arrU32("lfm2.attention.head_count_kv", []uint32{0, 8, 0, 8})
	s, err = ReadShape(bytes.NewReader(g.bytes()))
	if err != nil || s.FullBytesPerToken != 2*8*128*2 {
		t.Fatalf("per-layer %+v %v", s, err)
	}

	// sliding window: 3 of 4 layers keep only 1024 tokens and one prompt batch
	g = &ggufBuilder{}
	g.str("general.architecture", "gemma3")
	g.u32("gemma3.block_count", 4)
	g.u32("gemma3.embedding_length", 1024)
	g.u32("gemma3.attention.head_count", 8)
	g.u32("gemma3.attention.head_count_kv", 4)
	g.u32("gemma3.attention.key_length", 128)
	g.u32("gemma3.attention.sliding_window", 1024)
	g.arrBool("gemma3.attention.sliding_window_pattern", []bool{true, true, true, false})
	s, err = ReadShape(bytes.NewReader(g.bytes()))
	if err != nil {
		t.Fatal(err)
	}
	per := int64(4 * 256 * 2)
	if s.FullBytesPerToken != per || s.SWABytesPerToken != 3*per || s.KVBytes(8192) != per*8192+3*per*1536 {
		t.Fatalf("swa %+v", s)
	}
}

func TestGGUFRejectsOtherFiles(t *testing.T) {
	if _, err := ReadShape(bytes.NewReader([]byte("PK\x03\x04 not a model"))); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := ReadShape(bytes.NewReader([]byte("GGUF\x03\x00"))); err == nil {
		t.Fatal("expected an error for a truncated header")
	}
}

func TestGGUFActiveFraction(t *testing.T) {
	g := &ggufBuilder{}
	g.str("general.architecture", "qwen3moe")
	g.u32("qwen3moe.block_count", 2)
	g.u32("qwen3moe.embedding_length", 256)
	g.u32("qwen3moe.attention.head_count", 4)
	g.u32("qwen3moe.attention.head_count_kv", 2)
	g.u32("qwen3moe.expert_count", 128)
	g.u32("qwen3moe.expert_used_count", 8)
	// 256-element Q4_K blocks are 144 bytes: 256*1000 elements = 144000 bytes.
	g.tensor("token_embd.weight", 12, 256*1000) // lookup only: not counted (output.weight exists)
	g.tensor("output.weight", 12, 256*1000)     // 144000 read
	g.tensor("blk.0.attn_q.weight", 12, 256*1000)
	g.tensor("blk.0.ffn_down_exps.weight", 12, 256*16000) // 2304000 bytes, 8/128 read = 144000
	s, err := ReadShape(bytes.NewReader(g.bytes()))
	if err != nil {
		t.Fatal(err)
	}
	// total = 4*144000 + 2304000-144000... compute: tensors 144000*3 + 2304000 = 2736000; active = 144000*2 + 144000 = 432000
	want := 432000.0 / 2736000.0
	if s.ActiveFrac < want-1e-9 || s.ActiveFrac > want+1e-9 {
		t.Errorf("ActiveFrac = %v, want %v", s.ActiveFrac, want)
	}
	if got := s.ActiveBytes(1000); got != 157 {
		t.Errorf("ActiveBytes(1000) = %d", got)
	}
	if s.ExpertBytes != 2304000 {
		t.Errorf("ExpertBytes = %d", s.ExpertBytes)
	}
	if (&Shape{ActiveFrac: 0.98, SamplerRead: true, Rules: ShapeRules}).NeedsHeaderRefresh() {
		t.Error("a dense model with its own output layer would be read again at every start")
	}
	if s.NeedsHeaderRefresh() || !(&Shape{ActiveFrac: 0.2}).NeedsHeaderRefresh() {
		t.Error("NeedsHeaderRefresh")
	}
	// A table with nothing but an unknown tensor type leaves the fraction unknown but keeps the KV shape.
	g2 := &ggufBuilder{}
	g2.str("general.architecture", "qwen3moe")
	g2.u32("qwen3moe.block_count", 2)
	g2.u32("qwen3moe.embedding_length", 256)
	g2.u32("qwen3moe.attention.head_count", 4)
	g2.tensor("blk.0.x.weight", 9999, 10)
	s2, err := ReadShape(bytes.NewReader(g2.bytes()))
	if err != nil || s2.ActiveFrac != 0 || s2.FullBytesPerToken == 0 {
		t.Errorf("unknown type: %+v %v", s2, err)
	}
}

func TestExpertBytesOf(t *testing.T) {
	s := &Shape{Layers: 40, ExpertBytes: 4000}
	for mode, want := range map[string]int64{"": 0, "all": 4000, "10": 1000, "40": 4000, "99": 4000, "0": 0, "x": 0} {
		if got := s.ExpertBytesOf(mode); got != want {
			t.Errorf("ExpertBytesOf(%q) = %d, want %d", mode, got, want)
		}
	}
	if (&Shape{Layers: 4}).ExpertBytesOf("all") != 0 || (*Shape)(nil).ExpertBytesOf("all") != 0 {
		t.Error("dense or unknown model moves nothing")
	}
}

// The layer count comes from the file and drives a loop, so an absurd one is refused.
func TestGGUFShapeRefusesAbsurdLayerCount(t *testing.T) {
	g := &ggufBuilder{}
	g.str("general.architecture", "qwen2")
	g.u32("qwen2.block_count", 4000000000)
	g.u32("qwen2.embedding_length", 3584)
	g.u32("qwen2.attention.head_count", 28)
	if _, err := ReadShape(bytes.NewReader(g.bytes())); err == nil {
		t.Fatal("a file claiming four billion layers was accepted")
	}
}

func TestGGUFShapeNextN(t *testing.T) {
	for _, tc := range []struct {
		set  bool
		want int
	}{{false, 0}, {true, 1}} {
		g := &ggufBuilder{}
		g.str("general.architecture", "qwen2")
		g.u32("qwen2.block_count", 4)
		g.u32("qwen2.embedding_length", 512)
		g.u32("qwen2.attention.head_count", 8)
		g.u32("qwen2.attention.head_count_kv", 2)
		if tc.set {
			g.u32("qwen2.nextn_predict_layers", 1)
		}
		s, err := ReadShape(bytes.NewReader(g.bytes()))
		if err != nil {
			t.Fatal(err)
		}
		if s.NextN != tc.want {
			t.Fatalf("set=%v: NextN %d, want %d", tc.set, s.NextN, tc.want)
		}
	}
}

func TestSamplingFromMeta(t *testing.T) {
	f := func(x float64) ggufValue { return ggufValue{num: int64(x), f: x, isF: true, isN: true} }
	got := samplingFromMeta(map[string]ggufValue{
		"general.sampling.temp": f(1.0), "general.sampling.top_p": f(0.95),
		"general.sampling.top_k": {num: 20, isN: true},
	})
	if got == nil || *got.Temp != 1.0 || *got.TopP != 0.95 || *got.TopK != 20 {
		t.Fatalf("got %+v", got)
	}
	// out of range, not a number, or absent: ignored
	bad := samplingFromMeta(map[string]ggufValue{"general.sampling.temp": f(9), "general.sampling.top_p": f(-1), "general.sampling.top_k": {num: 9999, isN: true}})
	if bad != nil || samplingFromMeta(map[string]ggufValue{}) != nil {
		t.Fatalf("want nil, got %+v", bad)
	}
}

func (g *ggufBuilder) f32(k string, v float32) {
	g.key(k, ggufF32)
	binary.Write(&g.kv, binary.LittleEndian, v)
}

// The keys and types are the ones found in real files (Unsloth's Qwen4-35B-A3B and Gemma 4 12B, 2026-12-21):
// general.sampling.top_k as a 32-bit integer, top_p and temp as 32-bit floats.
func TestGGUFSamplerFromHeader(t *testing.T) {
	g := &ggufBuilder{}
	g.str("general.architecture", "qwen2")
	g.f32("general.sampling.top_p", 0.95)
	g.f32("general.sampling.temp", 1.0)
	g.u32("general.sampling.top_k", 20)
	g.u32("qwen2.block_count", 4)
	g.u32("qwen2.embedding_length", 512)
	g.u32("qwen2.attention.head_count", 8)
	g.u32("qwen2.attention.head_count_kv", 2)
	g.tensor("output.weight", 12, 256*1000)
	g.tensor("blk.0.attn_q.weight", 12, 256*1000)
	s, err := ReadShape(bytes.NewReader(g.bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if !s.SamplerRead || s.Sampler == nil || *s.Sampler.Temp != 1.0 || *s.Sampler.TopK != 20 || *s.Sampler.TopP < 0.9499 || *s.Sampler.TopP > 0.9501 {
		t.Fatalf("%+v", s.Sampler)
	}
	if s.NeedsHeaderRefresh() {
		t.Fatal("a freshly read shape should not need a refresh")
	}
	old := &Shape{ActiveFrac: 1} // saved before the sampler was read
	if !old.NeedsHeaderRefresh() {
		t.Fatal("a shape saved before the sampler keys were read must be read again")
	}
}

// at gives the last tensor added its place in the file.
func (g *ggufBuilder) at(offset uint64) {
	b := g.tb.Bytes()
	binary.LittleEndian.PutUint64(b[len(b)-8:], offset)
}

func moeHeader(arch string, layers uint32) *ggufBuilder {
	g := &ggufBuilder{}
	g.str("general.architecture", arch)
	g.u32(arch+".block_count", layers)
	g.u32(arch+".embedding_length", 256)
	g.u32(arch+".attention.head_count", 4)
	g.u32(arch+".attention.head_count_kv", 2)
	g.u32(arch+".expert_count", 128)
	g.u32(arch+".expert_used_count", 8)
	return g
}

func mustShape(t *testing.T, g *ggufBuilder) *Shape {
	t.Helper()
	s, err := ReadShape(bytes.NewReader(g.bytes()))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The first file of a split model often lists no tensors at all, so every file is read.
func TestReadShapeFileReadsEveryPart(t *testing.T) {
	dir := t.TempDir()
	part := func(i int) string { return filepath.Join(dir, fmt.Sprintf("m-%05d-of-00003.gguf", i)) }
	first, second, third := moeHeader("qwen3moe", 2), &ggufBuilder{}, &ggufBuilder{}
	second.tensor("output.weight", 12, 256*1000)
	second.tensor("blk.0.ffn_down_exps.weight", 12, 256*16000)
	third.tensor("blk.1.ffn_down_exps.weight", 12, 256*16000)
	for i, g := range []*ggufBuilder{first, second, third} {
		if err := os.WriteFile(part(i+1), g.bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := ReadShapeFile(part(1))
	if err != nil {
		t.Fatal(err)
	}
	if s.ExpertBytes != 2*2304000 || s.WeightBytes != 2*2304000+144000 || s.ActiveFrac <= 0 || s.ActiveFrac > 0.1 || len(s.ExpertLayerBytes) != 2 {
		t.Errorf("%+v", s)
	}
	if err := os.Remove(part(2)); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadShapeFile(part(1)); err == nil {
		t.Error("a missing part was not noticed")
	}
}

func TestParts(t *testing.T) {
	if got := Parts("a/m-00001-of-00002.gguf"); len(got) != 2 || got[1] != "a/m-00002-of-00002.gguf" {
		t.Error(got)
	}
	for _, one := range []string{"m.gguf", "m-00002-of-00003.gguf", "m-00001-of-00001.gguf", "m-00001-of-99999.gguf"} {
		if got := Parts(one); len(got) != 1 || got[0] != one {
			t.Errorf("%s: %v", one, got)
		}
	}
}

// A tensor type this code does not know yet is sized from where the next tensor starts.
func TestUnknownTensorTypesAreSized(t *testing.T) {
	g := moeHeader("qwen3moe", 1)
	g.tensor("output.weight", 12, 256*1000)
	g.tensor("blk.0.ffn_down_exps.weight", 9999, 256*16000)
	g.at(144000)
	g.tensor("blk.0.attn_q.weight", 12, 256*1000)
	g.at(144000 + 2000000)
	if s := mustShape(t, g); s.ExpertBytes != 2000000 || s.WeightBytes != 2288000 {
		t.Errorf("in the middle: %+v", s)
	}
	g = moeHeader("qwen3moe", 1)
	g.tensor("output.weight", 12, 256*1000)
	g.tensor("blk.0.ffn_down_exps.weight", 9999, 256*2000)
	g.at(144000)
	if s := mustShape(t, g); s.ExpertBytes != 288000 { // the last one: as many bytes per element as the others
		t.Errorf("at the end: %+v", s)
	}
	g = moeHeader("gpt-oss", 1)
	g.tensor("blk.0.ffn_down_exps.weight", 39, 32*1000)
	if s := mustShape(t, g); s.ExpertBytes != 17000 {
		t.Errorf("MXFP4: %+v", s)
	}
}

// The per-layer lookup table and the token embedding take no GPU memory, and a token reads a few rows of them.
func TestLookupTables(t *testing.T) {
	g := moeHeader("gemma4", 1)
	g.tensor("per_layer_token_embd.weight", 12, 256*3000)
	g.tensor("token_embd.weight", 12, 256*1000)
	g.tensor("output.weight", 12, 256*1000)
	s := mustShape(t, g)
	if s.LookupBytes != 432000 || s.EmbedBytes != 144000 || s.RAMOnlyBytes() != 576000 || s.OnDiskBytes() != 0 || s.ActiveBytes(s.WeightBytes) != 144000 {
		t.Errorf("%+v", s)
	}
	big := &Shape{Arch: "qwen4exp", LookupBytes: 5 << 30, EmbedBytes: 1 << 20}
	if big.OnDiskBytes() != 5<<30 || big.RAMOnlyBytes() != 1<<20 {
		t.Error("a table over 4 GiB stays on the disk")
	}
	if big.Arch = "gemma3n"; big.OnDiskBytes() != 0 || big.RAMOnlyBytes() != 5<<30+1<<20 {
		t.Error("llama.cpp keeps the table of other models in memory")
	}
	if (*Shape)(nil).OnDiskBytes() != 0 || (*Shape)(nil).RAMOnlyBytes() != 0 {
		t.Error("nil shape")
	}
}

// Caches that are not simply "every layer, every token". One full layer here takes 2 heads x (64+64) x 2 = 512 bytes.
func TestCacheRules(t *testing.T) {
	for _, c := range []struct {
		name      string
		arch      string
		set       func(g *ggufBuilder)
		full, swa int64
	}{
		{"plain", "qwen3moe", func(*ggufBuilder) {}, 4 * 512, 0},
		{"gpt-oss slides every second layer", "gpt-oss", func(g *ggufBuilder) { g.u32("gpt-oss.attention.sliding_window", 128) }, 2 * 512, 2 * 512},
		{"Gemma 4: own sizes for sliding layers, last layer shares", "gemma4", func(g *ggufBuilder) {
			g.u32("gemma4.attention.sliding_window", 512)
			g.arrBool("gemma4.attention.sliding_window_pattern", []bool{true, true, false, true})
			g.u32("gemma4.attention.key_length_swa", 32)
			g.u32("gemma4.attention.value_length_swa", 32)
			g.u32("gemma4.attention.shared_kv_layers", 1)
		}, 512, 2 * 256},
		{"Inkling 2 runs layers 1 and 2 three times", "inkling2", func(g *ggufBuilder) {
			g.u32("inkling2.loop.count", 3)
			g.u32("inkling2.loop.start", 1)
			g.u32("inkling2.loop.end", 3)
		}, 8 * 512, 0},
		{"index keys", "qwen4exp", func(g *ggufBuilder) { g.u32("qwen4exp.attention.indexer.key_length", 32) }, 4 * 640, 0},
		{"index keys with latent attention", "glm-dsa", func(g *ggufBuilder) {
			g.u32("glm-dsa.attention.indexer.key_length", 32)
			g.u32("glm-dsa.attention.kv_lora_rank", 32)
		}, 4 * 512, 0},
		{"two layers hold the cache for all", "deepseek41", func(g *ggufBuilder) { g.arrU32("deepseek41.attention.kv_source_layers", []uint32{0, 2}) }, 2 * 512, 0},
	} {
		g := moeHeader(c.arch, 4)
		c.set(g)
		if s := mustShape(t, g); s.FullBytesPerToken != c.full || s.SWABytesPerToken != c.swa {
			t.Errorf("%s: %d and %d sliding, want %d and %d", c.name, s.FullBytesPerToken, s.SWABytesPerToken, c.full, c.swa)
		}
	}
}

// The parts of a split model share one limit on how much is read: a name may claim 500 of them.
func TestPartsShareTheHeaderLimit(t *testing.T) {
	g := moeHeader("qwen3moe", 1)
	head := g.bytes()
	read := 0
	_, err := ReadShapeParts(maxParts, func(i int) (io.ReadCloser, error) {
		if i == 0 {
			return io.NopCloser(bytes.NewReader(head)), nil
		}
		var h ggufBuilder // a key of the longest length allowed, over and over
		for j := 0; j < 64; j++ {
			h.str("k", strings.Repeat("x", 1<<20))
		}
		b := h.bytes()
		read += len(b)
		return io.NopCloser(bytes.NewReader(b)), nil
	})
	if err == nil || read > maxHeaderBytes+128<<20 {
		t.Errorf("read %d bytes, err %v", read, err)
	}
}
