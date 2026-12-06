package main

import (
	"reflect"
	"testing"
)

func TestTensorSplitOK(t *testing.T) {
	two := []GPUInfo{{Name: "a", Backend: "cuda"}, {Name: "b", Backend: "cuda"}}
	ml := ModelLoad{SplitMode: "tensor"}
	if !tensorSplitOK(ml, two) {
		t.Fatal("two GPUs, defaults: allowed")
	}
	cases := map[string]ModelLoad{
		"layers":         {},
		"cpu run":        {SplitMode: "tensor", GPULayers: "0"},
		"pooled":         {SplitMode: "tensor", RPC: []string{"h:1"}},
		"flash off":      {SplitMode: "tensor", FlashAttn: "off"},
		"8-bit cache":    {SplitMode: "tensor", CacheType: "q8_0"},
		"experts in ram": {SplitMode: "tensor", ExtraArgs: []string{"--cpu-moe"}},
	}
	for name, m := range cases {
		if tensorSplitOK(m, two) {
			t.Errorf("%s should not use a tensor split", name)
		}
	}
	if tensorSplitOK(ml, two[:1]) || tensorSplitOK(ml, nil) {
		t.Fatal("one GPU or none: no split")
	}
}

func TestDiscreteGPUs(t *testing.T) {
	got := discreteGPUs([]GPUInfo{{Name: "a", Backend: "cuda"}, {Name: "igpu", Integrated: true, Backend: "vulkan"}, {Name: "m", Vendor: "apple", Backend: "metal"}, {Name: "nobuild"}, {Name: "b", Backend: "vulkan"}})
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" {
		t.Fatalf("%+v", got)
	}
}

func TestServingArgsSplitMode(t *testing.T) {
	got := servingArgs(ModelLoad{SplitMode: "tensor", FlashAttn: "on"})
	if !reflect.DeepEqual(got, []string{"-fa", "on", "-sm", "tensor"}) && !reflect.DeepEqual(got, []string{"-sm", "tensor", "-fa", "on"}) {
		t.Fatalf("%v", got)
	}
	if got := servingArgs(ModelLoad{}); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

func TestValidSplitMode(t *testing.T) {
	for in, want := range map[string]bool{"": true, "layer": true, "tensor": true, "row": false, "x": false} {
		v := in
		if got := validSplitMode(&v); got != want {
			t.Errorf("%q: %v", in, got)
		}
		if in == "layer" && v != "" {
			t.Error("layer is the default and is stored as empty")
		}
	}
}

func TestSpecNotWithTensorSplit(t *testing.T) {
	if chooseSpecType(ModelLoad{SplitMode: "tensor"}, nil, map[string]bool{specTypeNgram: true}, 1<<30) != "" {
		t.Fatal("drafting without a model is not tried with a tensor split")
	}
}
