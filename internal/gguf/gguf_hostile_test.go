package gguf

import (
	"bytes"
	"encoding/binary"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Headers that claim absurd numbers. Each of these was accepted before 2026-12-22 and gave the memory
// planner negative sizes, or cost the controller seconds of CPU and gigabytes of memory.

func TestHostileHeaderNumbersAreRefused(t *testing.T) {
	base := func(set func(g *ggufBuilder)) error {
		g := &ggufBuilder{}
		g.str("general.architecture", "x")
		g.u32("x.block_count", 4000)
		g.u32("x.embedding_length", 4096)
		g.u32("x.attention.head_count", 32)
		set(g)
		s, err := ReadShape(bytes.NewReader(g.bytes()))
		if err == nil && (s.FullBytesPerToken <= 0 || s.KVBytes(1<<20) <= 0) {
			t.Fatalf("accepted with a size that wrapped: %+v", s)
		}
		return err
	}
	if err := base(func(g *ggufBuilder) {}); err != nil {
		t.Fatalf("a large but possible model was refused: %v", err)
	}
	for name, set := range map[string]func(g *ggufBuilder){
		"embedding":  func(g *ggufBuilder) { g.u32("x.embedding_length", 4_000_000_000) },
		"kv heads":   func(g *ggufBuilder) { g.u32("x.attention.head_count_kv", 4_000_000_000) },
		"key length": func(g *ggufBuilder) { g.u32("x.attention.key_length", 4_000_000_000) },
		"per token": func(g *ggufBuilder) {
			g.u32("x.attention.head_count_kv", 1<<20)
			g.u32("x.attention.key_length", 1<<20)
		},
	} {
		if err := base(set); err == nil {
			t.Errorf("%s: an absurd value was accepted", name)
		}
	}
	// counts that do not drive the size are dropped, not refused
	g := &ggufBuilder{}
	g.str("general.architecture", "x")
	g.u32("x.block_count", 4)
	g.u32("x.embedding_length", 512)
	g.u32("x.attention.head_count", 8)
	g.u32("x.context_length", 4_000_000_000)
	g.u32("x.nextn_predict_layers", 4_000_000_000)
	s, err := ReadShape(bytes.NewReader(g.bytes()))
	if err != nil || s.TrainCtx != 0 || s.NextN != 0 {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestHostileTensorSizesAreNotUsed(t *testing.T) {
	g := &ggufBuilder{}
	g.str("general.architecture", "x")
	g.u32("x.block_count", 4)
	g.u32("x.embedding_length", 512)
	g.u32("x.attention.head_count", 8)
	g.tensor("blk.0.ffn_gate_exps.weight", 0, 1<<63+5) // wrapped to a small positive size before
	g.tensor("a", 0, 100)
	s, err := ReadShape(bytes.NewReader(g.bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if s.ExpertBytes != 0 || s.ExpertLayerBytes != nil || s.ActiveFrac != 0 {
		t.Fatalf("a tensor table with an impossible size was used: %+v", s)
	}
}

func hostileHeader(keys int, write func(b *bytes.Buffer, i int)) []byte {
	var b bytes.Buffer
	b.WriteString("GGUF")
	binary.Write(&b, binary.LittleEndian, uint32(3))
	binary.Write(&b, binary.LittleEndian, uint64(0))
	binary.Write(&b, binary.LittleEndian, uint64(keys))
	for i := 0; i < keys; i++ {
		write(&b, i)
	}
	return b.Bytes()
}

func arrayKey(b *bytes.Buffer, key string, et uint32, count uint64) {
	binary.Write(b, binary.LittleEndian, uint64(len(key)))
	b.WriteString(key)
	binary.Write(b, binary.LittleEndian, uint32(ggufArray))
	binary.Write(b, binary.LittleEndian, et)
	binary.Write(b, binary.LittleEndian, count)
}

// Every key with a short array of bytes used to keep eight bytes per byte: 1.7 GB live from a 235 MB header.
func TestHostileManyArraysStayBounded(t *testing.T) {
	arr := make([]byte, 4096)
	data := hostileHeader(8000, func(b *bytes.Buffer, i int) {
		arrayKey(b, string([]byte{'k', byte(i), byte(i >> 8)}), ggufU8, 4096)
		b.Write(arr)
	})
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	h, err := readHeader(bytes.NewReader(data), true)
	runtime.GC()
	runtime.ReadMemStats(&m1)
	if err != nil {
		t.Fatal(err)
	}
	var kept int
	for _, v := range h.meta {
		kept += len(v.nums)
	}
	if kept > maxKeptNumbers {
		t.Fatalf("%d array values kept, over the limit of %d", kept, maxKeptNumbers)
	}
	if live := int64(m1.HeapAlloc) - int64(m0.HeapAlloc); live > 32<<20 {
		t.Fatalf("%d MB of header kept %d MB live", len(data)>>20, live>>20)
	}
	runtime.KeepAlive(h)
}

// A long array of numbers was read one value at a time: 200 MB of it took most of a minute.
func TestHostileLongArrayIsSteppedOver(t *testing.T) {
	data := hostileHeader(1, func(b *bytes.Buffer, i int) {
		arrayKey(b, "k", ggufU8, 64<<20)
		b.Write(make([]byte, 64<<20))
	})
	start := time.Now()
	if _, err := readHeader(bytes.NewReader(data), true); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("stepping over a 64 MB array took %s", took)
	}
	// an array longer than any header is refused at once, not read to the end of the file
	data = hostileHeader(1, func(b *bytes.Buffer, i int) { arrayKey(b, "k", ggufU64, 1<<61) })
	if _, err := readHeader(bytes.NewReader(data), true); err == nil || !strings.Contains(err.Error(), "array") {
		t.Fatalf("err = %v", err)
	}
}
