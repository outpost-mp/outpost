package gguf

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// The memory a chat takes per token, for headers that say it in unusual ways. One layer here takes 2 heads x (64+64) x 2 = 512 bytes.
func TestCacheRulesAtTheirEdges(t *testing.T) {
	num := func(n int64) ggufValue { return ggufValue{num: n, isN: true} }
	for _, c := range []struct {
		name, arch string
		set        map[string]ggufValue
		full, swa  int64
		window     int
	}{
		{"nothing said", "llama", nil, 2048, 0, 0},
		{"a window and no word on which layers slide", "llama", map[string]ggufValue{"attention.sliding_window": num(512)}, 2048, 0, 0},
		{"a pattern shorter than the model", "llama", map[string]ggufValue{"attention.sliding_window": num(512), "attention.sliding_window_pattern": {nums: []int64{1, 0}}}, 1536, 512, 1024},
		{"a pattern without a window", "llama", map[string]ggufValue{"attention.sliding_window_pattern": {nums: []int64{1, 1, 1, 1}}}, 2048, 0, 0},
		{"gpt-oss with a pattern of its own", "gpt-oss", map[string]ggufValue{"attention.sliding_window": num(256), "attention.sliding_window_pattern": {nums: []int64{0, 0, 0, 1}}}, 1536, 512, 768},
		{"a window that rounds up", "gpt-oss", map[string]ggufValue{"attention.sliding_window": num(1)}, 1024, 1024, 768},
		{"only a key length for sliding layers", "gpt-oss", map[string]ggufValue{"attention.sliding_window": num(256), "attention.key_length_swa": num(8)}, 1024, 1024, 768},
		{"only a value length for sliding layers", "gpt-oss", map[string]ggufValue{"attention.sliding_window": num(256), "attention.value_length_swa": num(8)}, 1024, 1024, 768},
		{"both", "gpt-oss", map[string]ggufValue{"attention.sliding_window": num(256), "attention.key_length_swa": num(8), "attention.value_length_swa": num(24)}, 1024, 256, 768},
		{"lengths for sliding layers in a model without them", "llama", map[string]ggufValue{"attention.key_length_swa": num(8), "attention.value_length_swa": num(8)}, 2048, 0, 0},
		{"a loop over the first two layers", "x", map[string]ggufValue{"loop.count": num(2), "loop.start": num(0), "loop.end": num(2)}, 3072, 0, 0},
		{"a loop that runs once", "x", map[string]ggufValue{"loop.count": num(1), "loop.start": num(0), "loop.end": num(4)}, 2048, 0, 0},
		{"every second layer attends", "x", map[string]ggufValue{"full_attention_interval": num(2)}, 1024, 0, 0},
		{"the biggest index key", "x", map[string]ggufValue{"attention.indexer.key_length": num(maxModelDim)}, 4 * 2 * (128 + maxModelDim) * 2, 0, 0},
		{"an index key beyond belief", "x", map[string]ggufValue{"attention.indexer.key_length": num(maxModelDim + 1)}, 2048, 0, 0},
		{"a negative index key", "x", map[string]ggufValue{"attention.indexer.key_length": num(-1)}, 2048, 0, 0},
		{"a layer without heads", "x", map[string]ggufValue{"attention.head_count_kv": {nums: []int64{2, 0, 2, 2}}}, 1536, 0, 0},
	} {
		meta := map[string]ggufValue{"general.architecture": {str: c.arch}}
		for k, v := range map[string]ggufValue{"block_count": num(4), "embedding_length": num(256), "attention.head_count": num(4), "attention.head_count_kv": num(2)} {
			meta[c.arch+"."+k] = v
		}
		for k, v := range c.set {
			meta[c.arch+"."+k] = v
		}
		s, err := shapeFromMeta(meta)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
		} else if s.FullBytesPerToken != c.full || s.SWABytesPerToken != c.swa || s.SWAWindow != c.window {
			t.Errorf("%s: %d, %d sliding in a window of %d; want %d, %d, %d", c.name, s.FullBytesPerToken, s.SWABytesPerToken, s.SWAWindow, c.full, c.swa, c.window)
		}
	}
	for _, key := range []string{"attention.key_length_swa", "attention.value_length_swa", "attention.key_length", "attention.value_length"} {
		meta := map[string]ggufValue{"general.architecture": {str: "x"}, "x.block_count": num(1), "x.embedding_length": num(256), "x.attention.head_count": num(4)}
		meta["x."+key] = num(maxModelDim)
		if _, err := shapeFromMeta(meta); err != nil {
			t.Errorf("%s at the limit: %v", key, err)
		}
		meta["x."+key] = num(maxModelDim + 1)
		if _, err := shapeFromMeta(meta); err == nil {
			t.Errorf("%s beyond the limit was believed", key)
		}
	}
}

func TestShapeAnswers(t *testing.T) {
	for _, c := range []struct {
		s    *Shape
		file int64
		want int64
	}{
		{nil, 100, 100},
		{&Shape{WeightBytes: 80, ActiveFrac: 0.5}, 100, 40},
		{&Shape{WeightBytes: 100, ActiveFrac: 0.5}, 100, 50},
		{&Shape{WeightBytes: 120, ActiveFrac: 0.5}, 100, 50}, // more weights than file: the header is wrong
		{&Shape{ActiveFrac: 0.5}, 100, 50},
		{&Shape{WeightBytes: 80, ActiveFrac: 1}, 100, 80},
		{&Shape{WeightBytes: 80}, 100, 80},
	} {
		if got := c.s.ActiveBytes(c.file); got != c.want {
			t.Errorf("%+v: %d, want %d", c.s, got, c.want)
		}
	}
	s := &Shape{Arch: "gemma4", LookupBytes: lazyLookupMin}
	if s.OnDiskBytes() != 0 {
		t.Error("a table of just 4 GiB is said to stay on disk")
	}
	if s.LookupBytes++; s.OnDiskBytes() != lazyLookupMin+1 {
		t.Error("a table of over 4 GiB is said to stay in memory")
	}
	for s, want := range map[*Shape]bool{nil: true, {}: true, {SamplerRead: true, Rules: ShapeRules - 1}: true, {Rules: ShapeRules}: true, {SamplerRead: true, Rules: ShapeRules}: false} {
		if s.NeedsHeaderRefresh() != want {
			t.Errorf("%+v: read again %v", s, !want)
		}
	}
	if n := len(Parts("m-00001-of-00500.gguf")); n != 500 {
		t.Errorf("500 parts: %d", n)
	}
	if n := len(Parts("m-00001-of-00501.gguf")); n != 1 {
		t.Errorf("501 parts: %d", n)
	}
}

// Tensors of a type that is not known are sized by their neighbours, in whatever order the table lists them.
func TestUnknownTensorsInAnyOrder(t *testing.T) {
	ts := []ggufTensor{{name: "c", offset: 300, bytes: 100}, {name: "a", offset: 0, approx: true, bytes: 7}, {name: "b", offset: 120, bytes: 180}}
	if !sizeUnknownTensors(ts, []int64{100, 10, 100}) || ts[1].bytes != 120 || ts[0].bytes != 100 || ts[2].bytes != 180 {
		t.Errorf("sized as %+v", ts)
	}
	known := []ggufTensor{{offset: 50, bytes: 5}, {offset: 0, bytes: 9}}
	if !sizeUnknownTensors(known, []int64{1, 1}) || known[0].bytes != 5 || known[1].bytes != 9 {
		t.Errorf("known sizes were changed: %+v", known)
	}
	if !sizeUnknownTensors(nil, nil) {
		t.Error("an empty table")
	}
	if one := []ggufTensor{{approx: true}}; sizeUnknownTensors(one, []int64{10}) {
		t.Errorf("the only tensor was sized from nothing: %+v", one)
	}
	if two := []ggufTensor{{bytes: 10}, {offset: 10, approx: true}}; sizeUnknownTensors(two, []int64{0, 10}) {
		t.Errorf("a size per element of no elements: %+v", two)
	}
	last := []ggufTensor{{bytes: 1000}, {offset: 1000, approx: true}}
	if !sizeUnknownTensors(last, []int64{10, 10}) || last[1].bytes != 80 { // no type takes more than 8 bytes an element
		t.Errorf("the last one: %+v", last)
	}
}

// The token embedding counts as RAM only when it is not the output layer as well.
func TestEmbeddingThatIsTheOutputLayer(t *testing.T) {
	g := moeHeader("llama", 1)
	g.tensor("token_embd.weight", 12, 256*1000)
	g.tensor("blk.0.attn_q.weight", 12, 256*1000)
	if s := mustShape(t, g); s.EmbedBytes != 0 || s.WeightBytes != 288000 {
		t.Errorf("%+v", s)
	}
}

// A model whose parts cannot all be read is an error, not a smaller model; one without a table of tensors has no weights.
func TestPartsThatCannotBeRead(t *testing.T) {
	first := moeHeader("llama", 1)
	first.tensor("output.weight", 12, 256*1000)
	gone := errors.New("gone")
	open := func(second []byte) func(i int) (io.ReadCloser, error) {
		return func(i int) (io.ReadCloser, error) {
			if i == 0 {
				return io.NopCloser(bytes.NewReader(bytes.Clone(firstBytes(first)))), nil
			}
			if second == nil {
				return nil, gone
			}
			return io.NopCloser(bytes.NewReader(second)), nil
		}
	}
	if _, err := ReadShapeParts(2, open(nil)); !errors.Is(err, gone) {
		t.Errorf("a part that is missing: %v", err)
	}
	if _, err := ReadShapeParts(2, open([]byte("GGUF"))); err == nil {
		t.Error("a part that is damaged was passed over")
	}
	s, err := ReadShapeParts(1, open(nil))
	if err != nil || s.WeightBytes != 144000 {
		t.Errorf("%+v, %v", s, err)
	}
	if s := mustShape(t, moeHeader("llama", 1)); s.WeightBytes != 0 || s.ActiveFrac != 0 {
		t.Errorf("no tensors: %+v", s)
	}
}

// firstBytes is the file of a builder, which writes it anew at each call.
func firstBytes(g *ggufBuilder) []byte {
	g.b.Reset()
	return g.bytes()
}

// The length check leaves out tensors whose size is only worked out, and tells a file that is one byte short.
func TestCutShortToTheByte(t *testing.T) {
	g := moeHeader("llama", 1)
	g.str("tokenizer.chat_template", "{{ messages }}")
	g.tensor("output.weight", 12, 256*1000)
	file := firstBytes(g)
	h, err := readHeader(bytes.NewReader(file), true)
	if err != nil {
		t.Fatal(err)
	}
	need := (h.end+31)/32*32 + 144000
	short := func(b []byte, size int64) bool {
		return strings.Contains(strings.Join(Check(bytes.NewReader(b), size), " "), "shorter than")
	}
	if short(file, need) || !short(file, need-1) || short(file, 0) {
		t.Errorf("whole %v, one byte short %v, of unknown length %v", short(file, need), short(file, need-1), short(file, 0))
	}
	g.tensor("blk.0.attn_q.weight", 9999, 256*1000)
	g.at(144000)
	if short(firstBytes(g), need+4096) {
		t.Error("a file was called short by a size that is a guess")
	}
}
