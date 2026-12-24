package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ggufPart is a GGUF v3 header of a tiny mixture-of-experts model: with the model's settings, or with tensors.
// Every tensor has 256 Q4_K elements per 144 bytes.
func ggufPart(settings bool, tensors map[string]uint64) []byte {
	var b bytes.Buffer
	put := func(vs ...any) {
		for _, v := range vs {
			if s, ok := v.(string); ok {
				binary.Write(&b, binary.LittleEndian, uint64(len(s)))
				b.WriteString(s)
			} else {
				binary.Write(&b, binary.LittleEndian, v)
			}
		}
	}
	b.WriteString("GGUF")
	const u32, str = uint32(4), uint32(8)
	keys := uint64(0)
	if settings {
		keys = 6
	}
	put(uint32(3), uint64(len(tensors)), keys)
	if settings {
		put("general.architecture", str, "qwen3moe")
		put("qwen3moe.block_count", u32, uint32(2), "qwen3moe.embedding_length", u32, uint32(256), "qwen3moe.attention.head_count", u32, uint32(4))
		put("qwen3moe.expert_count", u32, uint32(100), "qwen3moe.expert_used_count", u32, uint32(5))
	}
	for name, elems := range tensors {
		put(name, uint32(1), elems, uint32(12), uint64(0))
	}
	return b.Bytes()
}

// A split model on Hugging Face says how its experts are laid out only in its later files. Without them it
// counts as dense, which is far too slow (qwen3.5-122b, qwen4 and GLM 5.3 were).
func TestShapeOfASplitModelOnHuggingFace(t *testing.T) {
	parts := map[string][]byte{
		"/acme/big/resolve/main/Q4/big-00001-of-00002.gguf": ggufPart(true, nil),
		"/acme/big/resolve/main/Q4/big-00002-of-00002.gguf": ggufPart(false, map[string]uint64{"output.weight": 256 * 100, "blk.0.ffn_up_exps.weight": 256 * 2000}),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := parts[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
		w.Write([]byte(strings.Repeat("tensor data", 100)))
	}))
	defer srv.Close()
	useHF(t, srv)
	c := &Controller{}
	s, err := c.readShapeFromHF(context.Background(), "acme/big", "Q4/big-00001-of-00002.gguf")
	if err != nil {
		t.Fatal(err)
	}
	if s.ExpertBytes != 288000 || s.WeightBytes != 302400 || s.ActiveBytes(1<<30) != 14400+14400 {
		t.Errorf("%+v", s)
	}
	delete(parts, "/acme/big/resolve/main/Q4/big-00002-of-00002.gguf")
	if _, err := c.readShapeFromHF(context.Background(), "acme/big", "Q4/big-00001-of-00002.gguf"); err == nil {
		t.Error("half a model was taken for all of it")
	}
}
