package gguf

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Shape is what the KV cache size depends on, read from a GGUF file's
// header. KV cache bytes for n tokens (f16 cache, llama.cpp's default) are
// about FullBytesPerToken*n + SWABytesPerToken*min(n, SWAWindow).
type Shape struct {
	Arch              string `json:"arch"`
	Layers            int    `json:"layers"`
	TrainCtx          int    `json:"train_ctx,omitempty"`  // context length the model was trained for
	FullBytesPerToken int64  `json:"full_bytes_per_token"` // layers that cache every token
	SWABytesPerToken  int64  `json:"swa_bytes_per_token"`  // sliding-window layers
	SWAWindow         int    `json:"swa_window,omitempty"` // tokens a sliding-window layer keeps
	// ActiveFrac is the share of the weights one generated token reads: below 1
	// for mixture-of-experts models, which only use some experts per token.
	// 0 means unknown (treated as 1).
	ActiveFrac float64 `json:"active_frac,omitempty"`
	// ExpertBytes is the size of the expert tensors (ffn_*_exps), which llama.cpp
	// can keep in system RAM (--cpu-moe, --n-cpu-moe) while the rest stays on the
	// GPU. 0 for dense models and when unknown.
	ExpertBytes int64 `json:"expert_bytes,omitempty"`
	// NextN is the number of multi-token-prediction layers stored in the file
	// (<arch>.nextn_predict_layers): above 0 means llama.cpp can draft with the model
	// itself (--spec-type draft-mtp). 0 when absent.
	NextN int `json:"nextn,omitempty"`
	// ExpertLayerBytes is the expert tensor size of each block (index = block number), so the
	// first N blocks' experts can be counted exactly when a model's blocks differ (dense first
	// layers, a different last layer). nil when unknown; not sent over the wire.
	ExpertLayerBytes []int64 `json:"-"`
	// Sampler is what the file's maker stored as the model's sampler settings
	// (general.sampling.temp, .top_p, .top_k); nil when the file carries none.
	Sampler *Sampling `json:"sampler,omitempty"`
	// SamplerRead is true once the header was read by code that knows the sampler keys.
	SamplerRead bool `json:"sampler_read,omitempty"`
	// WeightBytes is the size of the model's own tensors over all its files. A model's file sizes can
	// include a vision projector, which no token of an answer reads. 0 when unknown.
	WeightBytes int64 `json:"weight_bytes,omitempty"`
	// LookupBytes is the per-layer embedding table (per_layer_token_embd): a token reads a few rows of
	// it, and llama.cpp never puts it on a GPU.
	LookupBytes int64 `json:"lookup_bytes,omitempty"`
	// EmbedBytes is the token embedding when the model has an output layer of its own. llama.cpp keeps
	// that in system RAM too. 0 when the two are one tensor, which then goes to the GPU.
	EmbedBytes int64 `json:"embed_bytes,omitempty"`
	// Rules is the ShapeRules the header was read with, so a shape saved by older code is read again.
	Rules int `json:"rules,omitempty"`
}

// ShapeRules is bumped whenever a header is read differently, so that saved shapes are read again once.
const ShapeRules = 1

// lazyLookupMin is the size above which llama.cpp reads a lookup table from disk as it is needed, instead
// of keeping it in memory (its --lazy-mode auto).
const lazyLookupMin = 4 << 30

// OnDiskBytes is the part of the weights that takes no memory: a lookup table big enough to be read from
// disk row by row, of a kind of model that llama.cpp does this for.
func (s *Shape) OnDiskBytes() int64 {
	if s == nil || s.LookupBytes <= lazyLookupMin {
		return 0
	}
	switch s.Arch {
	case "gemma4", "qwen4exp", "deepseek41":
		return s.LookupBytes
	}
	return 0
}

// RAMOnlyBytes is the part of the weights that needs memory but stays in system RAM on a GPU node.
func (s *Shape) RAMOnlyBytes() int64 {
	if s == nil {
		return 0
	}
	return s.EmbedBytes + s.LookupBytes - s.OnDiskBytes()
}

// Sampling is the sampler settings stored in a GGUF file's metadata. A nil field is not stored.
type Sampling struct {
	Temp *float64 `json:"temp,omitempty"`
	TopP *float64 `json:"top_p,omitempty"`
	TopK *int     `json:"top_k,omitempty"`
}

// samplingFromMeta reads general.sampling.{temp,top_p,top_k}. A value outside what llama-server
// accepts (temperature 0 to 2, top-p 0 to 1, top-k 0 to 500, or not a number) is ignored.
func samplingFromMeta(meta map[string]ggufValue) *Sampling {
	flt := func(key string, lo, hi float64) *float64 {
		v, ok := meta[key]
		if !ok || !v.isF || math.IsNaN(v.f) || v.f < lo || v.f > hi {
			return nil
		}
		x := v.f
		return &x
	}
	out := &Sampling{Temp: flt("general.sampling.temp", 0, 2), TopP: flt("general.sampling.top_p", 0, 1)}
	if v, ok := meta["general.sampling.top_k"]; ok && v.isN && !v.isF && v.num >= 0 && v.num <= 500 {
		k := int(v.num)
		out.TopK = &k
	}
	if out.Temp == nil && out.TopP == nil && out.TopK == nil {
		return nil
	}
	return out
}

// ExpertBytesFirst is the expert bytes of the first n blocks, from the per-block sizes when
// they are known and from an even split otherwise.
func (s *Shape) ExpertBytesFirst(n int) int64 {
	if s == nil || s.ExpertBytes <= 0 || n <= 0 {
		return 0
	}
	if len(s.ExpertLayerBytes) > 0 {
		var t int64
		for i := 0; i < n && i < len(s.ExpertLayerBytes); i++ {
			t += s.ExpertLayerBytes[i]
		}
		return t
	}
	if s.Layers <= 0 || n >= s.Layers {
		return s.ExpertBytes
	}
	return s.ExpertBytes * int64(n) / int64(s.Layers)
}

// ExpertBytesOf is how much of a model file llama.cpp moves to system RAM when
// experts are offloaded: all of them ("all") or those of the first n layers.
// layers is the model's block count; mode is "all" or a layer count.
func (s *Shape) ExpertBytesOf(mode string) int64 {
	if s == nil || s.ExpertBytes <= 0 || mode == "" {
		return 0
	}
	if mode == "all" || s.Layers <= 0 {
		return s.ExpertBytes
	}
	n, err := strconv.Atoi(mode)
	if err != nil || n <= 0 {
		return 0
	}
	if n >= s.Layers {
		return s.ExpertBytes
	}
	return s.ExpertBytes * int64(n) / int64(s.Layers)
}

// NeedsHeaderRefresh is true when a saved shape predates the fields added since
// (active share, expert size), so the header should be read again.
func (s *Shape) NeedsHeaderRefresh() bool {
	// SamplerRead came last, so a shape with it has them all. The values themselves cannot tell: a dense model with
	// its own output layer has an active share just under 1 and no experts.
	return s == nil || !s.SamplerRead || s.Rules < ShapeRules
}

// expertLayerBytes sums the expert tensors of each block ("blk.N.ffn_*_exps.weight").
func expertLayerBytes(tensors []ggufTensor, layers int) []int64 {
	if layers <= 0 || layers > maxLayers {
		return nil
	}
	out := make([]int64, layers)
	var any bool
	for _, t := range tensors {
		if !strings.HasPrefix(t.name, "blk.") || !strings.Contains(t.name, "_exps.") {
			continue
		}
		rest := t.name[4:]
		dot := strings.IndexByte(rest, '.')
		if dot <= 0 {
			continue
		}
		i, err := strconv.Atoi(rest[:dot])
		if err != nil || i < 0 || i >= layers {
			continue
		}
		out[i] += t.bytes
		any = true
	}
	if !any {
		return nil
	}
	return out
}

// expertBytesFromTensors adds up the expert tensors.
func expertBytesFromTensors(tensors []ggufTensor) int64 {
	var n int64
	for _, t := range tensors {
		if strings.Contains(t.name, "_exps.") {
			n += t.bytes
		}
	}
	return n
}

// ActiveBytes is how many bytes of a model of the given size one token reads. The model's own weights
// are used in place of fileBytes when the header gave them.
func (s *Shape) ActiveBytes(fileBytes int64) int64 {
	if s != nil && s.WeightBytes > 0 && s.WeightBytes < fileBytes {
		fileBytes = s.WeightBytes
	}
	if s == nil || s.ActiveFrac <= 0 || s.ActiveFrac >= 1 {
		return fileBytes
	}
	return int64(float64(fileBytes) * s.ActiveFrac)
}

// KVBytes estimates the KV cache for ctx tokens.
func (s *Shape) KVBytes(ctx int) int64 {
	swa := ctx
	if s.SWAWindow > 0 && swa > s.SWAWindow {
		swa = s.SWAWindow
	}
	return s.FullBytesPerToken*int64(ctx) + s.SWABytesPerToken*int64(swa)
}

const (
	ggufU8 = iota
	ggufI8
	ggufU16
	ggufI16
	ggufU32
	ggufI32
	ggufF32
	ggufBool
	ggufString
	ggufArray
	ggufU64
	ggufI64
	ggufF64
)

// ggufValue is a parsed metadata value: a number, a string, or a slice of
// numbers (string arrays such as the tokenizer vocabulary are skipped).
type ggufValue struct {
	num  int64
	nums []int64
	str  string
	isN  bool
	f    float64 // the value of a float key, which num holds only truncated
	isF  bool
}

type ggufReader struct {
	r     *bufio.Reader
	err   error
	lastF float64 // the float scalar read last (F32 and F64), unrounded
	pos   int64   // bytes consumed so far, for finding where the tensor data starts
}

func (g *ggufReader) u32() uint32 {
	var b [4]byte
	if g.err == nil {
		_, g.err = io.ReadFull(g.r, b[:])
		g.pos += 4
	}
	return binary.LittleEndian.Uint32(b[:])
}

func (g *ggufReader) u64() uint64 {
	var b [8]byte
	if g.err == nil {
		_, g.err = io.ReadFull(g.r, b[:])
		g.pos += 8
	}
	return binary.LittleEndian.Uint64(b[:])
}

func (g *ggufReader) skip(n uint64) {
	if g.err != nil {
		return
	}
	if n > maxHeaderBytes {
		g.err = io.ErrUnexpectedEOF // more than a header may hold: the file is cut short or lying
		return
	}
	_, g.err = g.r.Discard(int(n))
	g.pos += int64(n)
}

func (g *ggufReader) str(keep bool) string {
	n := g.u64()
	if g.err != nil {
		return ""
	}
	if n > 1<<20 {
		g.err = fmt.Errorf("gguf: string of %d bytes", n)
		return ""
	}
	if !keep {
		g.skip(n)
		return ""
	}
	b := make([]byte, n)
	if g.err == nil {
		_, g.err = io.ReadFull(g.r, b)
		g.pos += int64(n)
	}
	return string(b)
}

// scalarSize is the byte length of a fixed-size value type, or 0 for strings, arrays and unknown types.
func scalarSize(t uint32) int {
	switch t {
	case ggufU8, ggufI8, ggufBool:
		return 1
	case ggufU16, ggufI16:
		return 2
	case ggufU32, ggufI32, ggufF32:
		return 4
	case ggufU64, ggufI64, ggufF64:
		return 8
	}
	return 0
}

// scalar reads one value of type t; numbers come back as int64 (floats are
// truncated, which is fine for the keys used here).
func (g *ggufReader) scalar(t uint32, keepStr bool) (int64, string) {
	var b [8]byte
	if t == ggufString {
		return 0, g.str(keepStr)
	}
	size := scalarSize(t)
	if size == 0 {
		g.err = fmt.Errorf("gguf: unknown value type %d", t)
		return 0, ""
	}
	if g.err == nil {
		_, g.err = io.ReadFull(g.r, b[:size])
		g.pos += int64(size)
	}
	switch t {
	case ggufI8:
		return int64(int8(b[0])), ""
	case ggufI16:
		return int64(int16(binary.LittleEndian.Uint16(b[:]))), ""
	case ggufU16:
		return int64(binary.LittleEndian.Uint16(b[:])), ""
	case ggufI32:
		return int64(int32(binary.LittleEndian.Uint32(b[:]))), ""
	case ggufU32:
		return int64(binary.LittleEndian.Uint32(b[:])), ""
	case ggufF32:
		g.lastF = float64(math.Float32frombits(binary.LittleEndian.Uint32(b[:])))
		return int64(g.lastF), ""
	case ggufF64:
		g.lastF = math.Float64frombits(binary.LittleEndian.Uint64(b[:]))
		return int64(g.lastF), ""
	case ggufU64, ggufI64:
		return int64(binary.LittleEndian.Uint64(b[:])), ""
	}
	return int64(b[0]), ""
}

// ggufTensor is one entry of the tensor table.
type ggufTensor struct {
	name   string
	bytes  int64
	offset int64 // from the start of the tensor data
	approx bool  // a type this code does not know: bytes is worked out from the offsets
}

// sizeUnknownTensors gives tensors of a type this code does not know (a newer llama.cpp adds one now and
// then) the space up to the next tensor. The last one in the file gets the average size of the others per
// element. elems is the element count of each tensor. ok is false when nothing in the table can be sized.
func sizeUnknownTensors(tensors []ggufTensor, elems []int64) bool {
	order := make([]int, len(tensors))
	unknown := 0
	for i := range order {
		order[i] = i
		if tensors[i].approx {
			unknown++
		}
	}
	if unknown == 0 {
		return true
	}
	sort.SliceStable(order, func(a, b int) bool { return tensors[order[a]].offset < tensors[order[b]].offset })
	var sized, count float64
	last := order[len(order)-1]
	for k, i := range order[:len(order)-1] {
		if t := &tensors[i]; t.approx {
			t.bytes = tensors[order[k+1]].offset - t.offset
		}
		sized, count = sized+float64(tensors[i].bytes), count+float64(elems[i])
	}
	if t := &tensors[last]; t.approx {
		if sized <= 0 || count <= 0 {
			return false
		}
		t.bytes = int64(min(sized/count, 8) * float64(elems[last]))
	}
	return true
}

// ggufBlock is (elements per block, bytes per block) for each ggml tensor type.
var ggufBlock = map[uint32][2]int64{
	0: {1, 4}, 1: {1, 2}, 2: {32, 18}, 3: {32, 20}, 6: {32, 22}, 7: {32, 24}, 8: {32, 34}, 9: {32, 36},
	10: {256, 84}, 11: {256, 110}, 12: {256, 144}, 13: {256, 176}, 14: {256, 210}, 15: {256, 292},
	16: {256, 66}, 17: {256, 74}, 18: {256, 98}, 19: {256, 50}, 20: {32, 18}, 21: {256, 110}, 22: {256, 82},
	23: {256, 136}, 24: {1, 1}, 25: {1, 2}, 26: {1, 4}, 27: {1, 8}, 28: {1, 8}, 29: {256, 56}, 30: {1, 2},
	34: {256, 54}, 35: {256, 66}, 39: {32, 17}, 40: {64, 36}, 41: {128, 18}, 42: {64, 18}, 43: {1, 1},
}

// header is everything readHeader learns. end is the byte just past the tensor table (0 when the table was
// not read to its end); the tensor data starts at end rounded up to the file's alignment.
type header struct {
	meta    map[string]ggufValue
	tensors []ggufTensor
	end     int64
}

func readHeader(r io.Reader, wantTensors bool) (*header, error) {
	g := &ggufReader{r: bufio.NewReaderSize(r, 1<<16)}
	if g.u32() != 0x46554747 { // "GGUF"
		if g.err != nil {
			return nil, g.err
		}
		return nil, errors.New("not a GGUF file: it may be damaged or another kind of model, so download it again or pick the .gguf file")
	}
	if v := g.u32(); v < 2 && g.err == nil {
		return nil, fmt.Errorf("GGUF version %d is not supported: download a newer conversion of the model", v)
	}
	ntensors := g.u64()
	n := g.u64()
	if n > 1<<16 {
		return nil, fmt.Errorf("gguf: %d metadata keys", n)
	}
	out := map[string]ggufValue{}
	var kept uint64 // array values kept so far
	for i := uint64(0); i < n && g.err == nil; i++ {
		key := g.str(true)
		t := g.u32()
		if t == ggufArray {
			et, cnt := g.u32(), g.u64()
			if size := scalarSize(et); size > 0 && (cnt > 4096 || kept+cnt > maxKeptNumbers) {
				// a long array of numbers nothing here reads: stepped over in one go
				if cnt > maxHeaderBytes {
					return nil, fmt.Errorf("gguf: array of %d values", cnt)
				}
				g.skip(cnt * uint64(size))
				continue
			}
			if et == ggufString || cnt > 4096 {
				for j := uint64(0); j < cnt && g.err == nil; j++ {
					g.scalar(et, false)
				}
				continue
			}
			kept += cnt
			v := ggufValue{nums: make([]int64, 0, cnt)}
			for j := uint64(0); j < cnt && g.err == nil; j++ {
				x, _ := g.scalar(et, false)
				v.nums = append(v.nums, x)
			}
			out[key] = v
			continue
		}
		x, s := g.scalar(t, true)
		v := ggufValue{num: x, str: s, isN: t != ggufString}
		if t == ggufF32 || t == ggufF64 {
			v.f, v.isF = g.lastF, true
		}
		out[key] = v
	}
	if g.err != nil {
		return nil, fmt.Errorf("gguf header: %w", g.err)
	}
	if !wantTensors || ntensors > 1<<20 {
		return &header{meta: out}, nil
	}
	var tensors []ggufTensor
	var counts []int64
	known := true
	for i := uint64(0); i < ntensors && g.err == nil; i++ {
		name := g.str(true)
		nd := g.u32()
		if nd > 8 {
			return &header{meta: out}, nil
		}
		elems := uint64(1)
		for d := uint32(0); d < nd; d++ {
			dim := g.u64()
			if dim != 0 && elems > maxTensorElems/dim { // checked by division: the product itself could wrap
				elems = maxTensorElems + 1
			} else {
				elems *= dim
			}
		}
		typ := g.u32()
		off := g.u64()
		blk, ok := ggufBlock[typ]
		if elems > maxTensorElems || off > maxTensorOffset {
			known = false // sizes no real file has: the table is not used
			continue
		}
		t := ggufTensor{name: name, offset: int64(off), approx: !ok}
		if ok {
			t.bytes = int64(elems) / blk[0] * blk[1]
		}
		tensors, counts = append(tensors, t), append(counts, int64(elems))
	}
	if g.err != nil || !known || !sizeUnknownTensors(tensors, counts) {
		return &header{meta: out}, nil // the metadata alone is still useful
	}
	return &header{meta: out, tensors: tensors, end: g.pos}, nil
}

// activeFracFromTensors is the share of the weights that one token reads. Expert
// tensors (ffn_*_exps) count only for the experts used per token; the token
// embedding is a table lookup, so it only counts when it doubles as the output
// layer, and the per-layer embeddings never count. Returns 0 when it cannot be worked out.
func activeFracFromTensors(meta map[string]ggufValue, tensors []ggufTensor) float64 {
	arch := meta["general.architecture"].str
	nExp, nUsed := meta[arch+".expert_count"].num, meta[arch+".expert_used_count"].num
	var total, active float64
	hasOutput := false
	for _, t := range tensors {
		if t.name == "output.weight" {
			hasOutput = true
		}
	}
	for _, t := range tensors {
		b := float64(t.bytes)
		total += b
		switch {
		case strings.Contains(t.name, "_exps."):
			if nExp > 0 && nUsed > 0 && nUsed < nExp {
				active += b * float64(nUsed) / float64(nExp)
			} else {
				active += b
			}
		case t.name == "token_embd.weight" && hasOutput, t.name == lookupTensor:
		default:
			active += b
		}
	}
	if total <= 0 {
		return 0
	}
	return active / total
}

// lookupTensor is the per-layer embedding table of Gemma 4 E2B and E4B, Qwen4 and DeepSeek V4.1.
const lookupTensor = "per_layer_token_embd.weight"

// ramTensors is the size of the per-layer embedding table and of the token embedding (0 when it doubles
// as the output layer).
func ramTensors(tensors []ggufTensor) (lookup, embed int64) {
	hasOutput := false
	for _, t := range tensors {
		switch t.name {
		case lookupTensor:
			lookup += t.bytes
		case "token_embd.weight":
			embed += t.bytes
		case "output.weight":
			hasOutput = true
		}
	}
	if !hasOutput {
		embed = 0
	}
	return lookup, embed
}

// maxLayers bounds the layer count a model file may claim.
const maxLayers = 4096

// swaBatch is llama.cpp's default prompt batch (-ub), which a sliding-window cache holds on top of its window.
const swaBatch = 512

// Bounds on what a header may claim. The header comes from a downloaded or uploaded file, so every number
// in it is untrusted; these are far above any real model and low enough that the sums below cannot wrap.
const (
	maxHeaderBytes  = 256 << 20 // bytes of a file read as its header
	maxKeptNumbers  = 1 << 20   // array values kept from one header (per-layer head counts and the like)
	maxTensorElems  = 1 << 38   // elements of one tensor (the largest real ones have a few billion); 2^20 tensors of 8-byte elements still sum below 2^63
	maxTensorOffset = 1 << 50   // where a tensor starts in the file
	maxTokenBytes   = 1 << 32   // KV cache bytes per token over all layers (real models: about 1 MB)
	maxModelDim     = 1 << 20   // heads, key and value lengths, embedding length
	maxModelCtx     = 1 << 30   // trained context and sliding window, in tokens
)

// countOf is a count the file gives, or 0 when it is negative or beyond limit.
func countOf(n, limit int64) int {
	if n < 0 || n > limit {
		return 0
	}
	return int(n)
}

// shapeFromMeta works out the per-token KV cache size. Per-layer head counts
// (arrays) are used when present; a layer with 0 KV heads has no cache
// (recurrent layers in hybrid models). Hybrid models that only give
// full_attention_interval cache every Nth layer. Sliding-window layers come
// from sliding_window_pattern when the file has it; otherwise every layer is
// counted as full attention, which over-estimates.
func shapeFromMeta(meta map[string]ggufValue) (*Shape, error) {
	arch := meta["general.architecture"].str
	if arch == "" {
		return nil, errors.New("gguf: no general.architecture")
	}
	k := func(s string) ggufValue { return meta[arch+"."+s] }
	layers := int(k("block_count").num)
	heads := k("attention.head_count")
	embd := k("embedding_length").num
	if layers <= 0 || embd <= 0 {
		return nil, fmt.Errorf("gguf: %s has no layer count or embedding length", arch)
	}
	if embd > maxModelDim {
		return nil, fmt.Errorf("gguf: %s claims an embedding length of %d", arch, embd)
	}
	if layers > maxLayers {
		return nil, fmt.Errorf("gguf: %s claims %d layers", arch, layers) // the count comes from the file and drives a loop
	}
	at := func(v ggufValue, i int, def int64) int64 {
		if len(v.nums) > i {
			return v.nums[i]
		}
		if v.isN {
			return v.num
		}
		return def
	}
	kvHeads := k("attention.head_count_kv")
	keyLen, valLen := k("attention.key_length").num, k("attention.value_length").num
	if keyLen > maxModelDim || valLen > maxModelDim {
		return nil, fmt.Errorf("gguf: %s claims a key or value length of %d", arch, max(keyLen, valLen))
	}
	interval := countOf(k("full_attention_interval").num, maxLayers)
	pattern := k("attention.sliding_window_pattern").nums
	// Sliding-window layers may have sizes of their own (Gemma 4), and the last layers may reuse the cache
	// of earlier ones (Gemma 4 E2B and E4B).
	keySWA, valSWA := k("attention.key_length_swa").num, k("attention.value_length_swa").num
	if keySWA > maxModelDim || valSWA > maxModelDim {
		return nil, fmt.Errorf("gguf: %s claims a key or value length of %d", arch, max(keySWA, valSWA))
	}
	ownKV := layers - countOf(k("attention.shared_kv_layers").num, int64(layers))
	s := &Shape{Arch: arch, Layers: layers, TrainCtx: countOf(k("context_length").num, maxModelCtx), SWAWindow: countOf(k("attention.sliding_window").num, maxModelCtx), NextN: countOf(k("nextn_predict_layers").num, maxLayers)}
	if s.SWAWindow > 0 {
		s.SWAWindow = (s.SWAWindow + swaBatch + 255) / 256 * 256 // what llama.cpp keeps: the window, one prompt batch, rounded up
	}
	// Inkling 2 runs a stretch of its layers several times, with a cache for each pass.
	loops, loopStart, loopEnd := countOf(k("loop.count").num, 64), k("loop.start").num, k("loop.end").num
	// Qwen4 and NemoChonk keep a second, smaller set of keys per layer to look up which tokens matter. DeepSeek V4.1
	// keeps a cache in a few layers only, which the others read.
	indexKey := k("attention.indexer.key_length").num
	if indexKey < 0 || indexKey > maxModelDim || k("attention.kv_lora_rank").num > 0 {
		indexKey = 0 // with latent attention (GLM 5.3) the sizes used here are already on the high side
	}
	sources := k("attention.kv_source_layers").nums
	for i := 0; i < ownKV; i++ {
		if len(sources) > 0 && !slices.Contains(sources, int64(i)) {
			continue
		}
		h := at(heads, i, 0)
		kv := at(kvHeads, i, h)
		if kv <= 0 || h <= 0 {
			continue
		}
		if kv > maxModelDim || h > maxModelDim {
			return nil, fmt.Errorf("gguf: %s claims %d attention heads in a layer", arch, max(kv, h))
		}
		if interval > 1 && (i+1)%interval != 0 {
			continue
		}
		// gpt-oss does not say which layers slide: every second one does.
		swa := s.SWAWindow > 0 && (i < len(pattern) && pattern[i] != 0 || len(pattern) == 0 && arch == "gpt-oss" && i%2 == 0)
		kl, vl := keyLen, valLen
		if swa && keySWA > 0 && valSWA > 0 {
			kl, vl = keySWA, valSWA
		}
		if kl <= 0 {
			kl = embd / h
		}
		if vl <= 0 {
			vl = kl
		}
		per := kv * (kl + vl + indexKey) * 2 // f16
		if loops > 1 && int64(i) >= loopStart && int64(i) < loopEnd {
			per *= int64(loops)
		}
		if swa {
			s.SWABytesPerToken += per
		} else {
			s.FullBytesPerToken += per
		}
	}
	if s.SWABytesPerToken == 0 {
		s.SWAWindow = 0
	}
	if s.FullBytesPerToken+s.SWABytesPerToken > maxTokenBytes {
		return nil, fmt.Errorf("gguf: %s claims %d bytes of cache per token", arch, s.FullBytesPerToken+s.SWABytesPerToken)
	}
	if s.FullBytesPerToken+s.SWABytesPerToken == 0 {
		return nil, fmt.Errorf("gguf: %s has no attention heads", arch)
	}
	return s, nil
}

// ReadShape reads the shape of a model that is one file.
func ReadShape(r io.Reader) (*Shape, error) {
	return ReadShapeParts(1, func(int) (io.ReadCloser, error) { return io.NopCloser(r), nil })
}

var partName = regexp.MustCompile(`^(.*-)(\d{5})-of-(\d{5})(\.gguf)$`)

// maxParts bounds the number of files a split model may have.
const maxParts = 500

// Parts lists every file of a model from the name (or path) of its first one: itself, or all of
// "x-00001-of-00003.gguf" and the others for a split model.
func Parts(first string) []string {
	m := partName.FindStringSubmatch(first)
	if m == nil || m[2] != "00001" {
		return []string{first}
	}
	n, _ := strconv.Atoi(m[3])
	if n < 2 || n > maxParts {
		return []string{first}
	}
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s%05d-of-%s%s", m[1], i+1, m[3], m[4])
	}
	return out
}

// ReadShapeFile reads the shape of the model whose first file is at path.
func ReadShapeFile(path string) (*Shape, error) {
	parts := Parts(path)
	return ReadShapeParts(len(parts), func(i int) (io.ReadCloser, error) { return os.Open(parts[i]) })
}

// ReadShapeParts reads the shape of a model of n files. Each file of a split model lists only the tensors
// it holds, and the first one often holds none, so every header is read. The metadata is in the first.
func ReadShapeParts(n int, open func(i int) (io.ReadCloser, error)) (*Shape, error) {
	var meta map[string]ggufValue
	var tensors []ggufTensor
	complete := true
	left := int64(maxHeaderBytes) // for all headers together: a file name alone may claim hundreds of parts
	for i := 0; i < n; i++ {
		r, err := open(i)
		if err != nil {
			return nil, err
		}
		lr := &io.LimitedReader{R: r, N: left}
		h, err := readHeader(lr, true)
		r.Close()
		left = lr.N
		if err != nil {
			return nil, err
		}
		if i == 0 {
			meta = h.meta
		}
		complete = complete && h.end > 0
		if len(tensors)+len(h.tensors) > 1<<20 {
			complete = false // one file may list no more than this either
			continue
		}
		tensors = append(tensors, h.tensors...)
	}
	s, err := shapeFromMeta(meta)
	if err != nil {
		return nil, err
	}
	s.Sampler, s.SamplerRead = samplingFromMeta(meta), true
	s.Rules = ShapeRules
	if complete && len(tensors) > 0 {
		for _, t := range tensors {
			s.WeightBytes += t.bytes
		}
		s.LookupBytes, s.EmbedBytes = ramTensors(tensors)
		s.ActiveFrac = activeFracFromTensors(meta, tensors)
		s.ExpertBytes = expertBytesFromTensors(tensors)
		s.ExpertLayerBytes = expertLayerBytes(tensors, s.Layers)
	}
	return s, nil
}

// mainModelFile is the first file of a model that is not a vision projector
