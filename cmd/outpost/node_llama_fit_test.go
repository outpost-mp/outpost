package main

import (
	"testing"

	"outpost/internal/gguf"
)

func TestFitKV(t *testing.T) {
	shape := &gguf.Shape{FullBytesPerToken: 98 << 10} // about 98 KB per token, as qwen3-coder-30b
	const gib = 1 << 30
	ml := ModelLoad{Ctx: 262144}
	if no, c, _ := fitKV(shape, ml, 8*gib, 121*gib, false); !no || c != 0 {
		t.Errorf("256k on an 8 GiB card with 121 GiB RAM: want KV in RAM, got %v %d", no, c)
	}
	ml.Ctx = 16384
	if no, c, _ := fitKV(shape, ml, 8*gib, 121*gib, false); no || c != 0 {
		t.Errorf("16k fits the card: want no change, got %v %d", no, c)
	}
	ml.Ctx = 262144
	if no, c, _ := fitKV(shape, ml, 8*gib, 16*gib, false); !no || c == 0 || c >= 262144 {
		t.Errorf("256k with 16 GiB RAM: want a lower context in RAM, got %v %d", no, c)
	}
	if no, c, _ := fitKV(shape, ml, 0, 121*gib, false); no || c != 0 {
		t.Error("no GPU: nothing to fit")
	}
	ml.GPULayers = "0"
	if no, c, _ := fitKV(shape, ml, 8*gib, 121*gib, false); no || c != 0 {
		t.Error("gpu layers 0: nothing to fit")
	}
	ml.GPULayers = ""
	ml.ExtraArgs = []string{"--no-kv-offload"}
	if no, _, _ := fitKV(shape, ml, 8*gib, 121*gib, false); no {
		t.Error("already chosen by the user")
	}
}

func TestFitKVTriesEightBitFirst(t *testing.T) {
	shape := &gguf.Shape{FullBytesPerToken: 98 << 10}
	const gib = 1 << 30
	ml := ModelLoad{Ctx: 65536} // about 6 GiB at 16 bit: over half of an 8 GiB card; about 3.2 GiB at 8 bit
	if no, c, kv := fitKV(shape, ml, 8*gib, 121*gib, true); no || c != 0 || kv != "q8_0" {
		t.Errorf("8-bit cache keeps it on the card: got %v %d %q", no, c, kv)
	}
	if no, _, kv := fitKV(shape, ml, 8*gib, 121*gib, false); !no || kv != "" {
		t.Errorf("without the 8-bit step the cache goes to RAM: got %v %q", no, kv)
	}
	ml.CacheType = "q4_0"
	if _, _, kv := fitKV(shape, ml, 8*gib, 121*gib, true); kv != "" {
		t.Error("a chosen cache type is kept")
	}
	ml.CacheType, ml.FlashAttn = "", "off"
	if _, _, kv := fitKV(shape, ml, 8*gib, 121*gib, true); kv != "" {
		t.Error("flash attention off: no compressed cache")
	}
}
