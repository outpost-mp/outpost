package main

import (
	"testing"

	"outpost/internal/gguf"
)

func TestGGUFSamplerPrecedence(t *testing.T) {
	f := func(x float64) *float64 { return &x }
	k := 20
	c := &Controller{models: map[string]*ModelRec{"m": {Name: "m", Shape: &ModelShape{Sampler: &gguf.Sampling{Temp: f(1.0), TopP: f(0.95), TopK: &k}}}}, lastHB: map[string]*Heartbeat{}}
	// the request's own value wins; the file fills the rest
	spec := InferenceSpec{Model: "m", Params: InferenceParams{Temperature: f(0.3)}}
	c.applyModelSampling("n", &spec)
	if *spec.Params.Temperature != 0.3 || *spec.Params.TopP != 0.95 || *spec.Params.TopK != 20 {
		t.Fatalf("%+v", spec.Params)
	}
	// an admin's per-model setting beats the file
	c.models["m"].Sampling = &Sampler{TopP: f(0.8)}
	spec = InferenceSpec{Model: "m"}
	c.applyModelSampling("n", &spec)
	if *spec.Params.TopP != 0.8 || *spec.Params.Temperature != 1.0 {
		t.Fatalf("%+v", spec.Params)
	}
	// a no-think call keeps the family's own non-thinking values
	spec = InferenceSpec{Model: "m", Params: InferenceParams{NoThink: true}}
	c.models["m"].Sampling = nil
	c.applyModelSampling("n", &spec)
	if spec.Params.Temperature != nil {
		t.Fatalf("no-think should not take the file's values: %+v", spec.Params)
	}
	// a file with an out-of-range value is not used
	bad := 5.0
	if ggufSampler(&ModelShape{Sampler: &gguf.Sampling{Temp: &bad}}) != nil {
		t.Fatal("out of range accepted")
	}
}
