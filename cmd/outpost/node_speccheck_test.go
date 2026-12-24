package main

import (
	"io"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"

	"outpost/internal/gguf"
)

func TestParseSpecHelp(t *testing.T) {
	help := "-t, --threads N   threads\n--spec-type none,draft-simple,draft-mtp,ngram-simple,ngram-mod   kinds\n--other draft-mtp not a spec flag\n"
	got := parseSpecHelp(help)
	if !got[specTypeMTP] || !got[specTypeNgram] || len(got) != 2 {
		t.Fatalf("%v", got)
	}
	if len(parseSpecHelp("--model-draft FNAME  draft model\n")) != 0 {
		t.Fatal("an old build lists no spec types")
	}
}

func TestChooseSpecType(t *testing.T) {
	both := map[string]bool{specTypeMTP: true, specTypeNgram: true}
	ngramOnly := map[string]bool{specTypeNgram: true}
	mtp := &gguf.Shape{NextN: 1}
	plain := &gguf.Shape{}
	cases := []struct {
		name    string
		ml      ModelLoad
		shape   *gguf.Shape
		sup     map[string]bool
		weights int64
		want    string
	}{
		{"mtp model", ModelLoad{}, mtp, both, 1 << 30, specTypeMTP},
		{"mtp model on a build without mtp", ModelLoad{}, mtp, ngramOnly, 1 << 30, specTypeNgram},
		{"plain model", ModelLoad{}, plain, both, 1 << 30, specTypeNgram},
		{"unreadable header", ModelLoad{}, nil, both, 1 << 30, specTypeNgram},
		{"old build", ModelLoad{}, mtp, nil, 1 << 30, ""},
		{"person chose a draft model", ModelLoad{Draft: "small"}, mtp, both, 1 << 30, ""},
		{"automatic draft model", ModelLoad{DraftPath: "/x"}, mtp, both, 1 << 30, ""},
		{"spec-type in the extra arguments", ModelLoad{ExtraArgs: []string{"--spec-type", "none"}}, mtp, both, 1 << 30, ""},
		{"pooled", ModelLoad{RPC: []string{"h:1"}}, mtp, both, 1 << 30, ""},
		{"vision", ModelLoad{MMProj: "/p"}, mtp, both, 1 << 30, ""},
		{"embedding", ModelLoad{ExtraArgs: []string{"--embedding"}}, plain, both, 1 << 30, ""},
		{"too big to check", ModelLoad{}, mtp, both, specMaxWeights + 1, ""},
	}
	for _, c := range cases {
		if got := chooseSpecType(c.ml, c.shape, c.sup, c.weights); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSpecKeep(t *testing.T) {
	cases := []struct {
		name        string
		plain, spec []float64
		want        bool
	}{
		{"clear win", []float64{10, 10}, []float64{20, 12}, true},
		{"just enough", []float64{10, 10}, []float64{11, 11}, true},
		{"too small a gain", []float64{10, 10}, []float64{10.5, 10.5}, false},
		{"one prompt gets slower", []float64{10, 10}, []float64{25, 9}, false},
		{"a slight dip is allowed", []float64{10, 10}, []float64{20, 9.6}, true},
		{"a missing timing", []float64{10, 0}, []float64{20, 20}, false},
		{"different lengths", []float64{10}, []float64{20, 20}, false},
		{"nothing", nil, nil, false},
	}
	for _, c := range cases {
		if got := specKeep(c.plain, c.spec); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestServingArgsSpecType(t *testing.T) {
	mtp := servingArgs(ModelLoad{SpecType: specTypeMTP})
	if !reflect.DeepEqual(mtp, []string{"--spec-type", "draft-mtp", "--spec-draft-n-max", "3"}) {
		t.Fatalf("%v", mtp)
	}
	if got := servingArgs(ModelLoad{SpecType: specTypeNgram}); !reflect.DeepEqual(got, []string{"--spec-type", "ngram-mod"}) {
		t.Fatalf("%v", got)
	}
	if got := servingArgs(ModelLoad{}); len(got) != 0 {
		t.Fatalf("no spec type, no flags: %v", got)
	}
	if got := servingArgs(ModelLoad{SpecType: specTypeNgram, DraftPath: "/d", GPULayers: "0"}); strings.Contains(strings.Join(got, " "), "--spec-type") {
		t.Fatalf("a draft model and a spec type must not mix: %v", got)
	}
}

func TestSpecVerdicts(t *testing.T) {
	n := testNode(t)
	rt := &runtimeRecord{}
	rt.Variant, rt.Build = "linux-x64-vulkan", "b100"
	gpus := []GPUInfo{{Name: "GPU A", VRAMBytes: 8 << 30}}
	key := specKey(rt, gpus, ModelLoad{Name: "m"}, specTypeNgram)
	if key == specKey(rt, gpus, ModelLoad{Name: "m", GPULayers: "0"}, specTypeNgram) || key == specKey(rt, gpus, ModelLoad{Name: "other"}, specTypeNgram) || key == specKey(rt, gpus, ModelLoad{Name: "m"}, specTypeMTP) {
		t.Fatal("the key must tell CPU runs, models and kinds apart")
	}
	if n.savedSpecVerdict(key, "b100") != nil {
		t.Fatal("no verdict yet")
	}
	n.saveSpecVerdict(key, specVerdict{Model: "m", Type: specTypeNgram, Keep: true, SpecTPS: 20, PlainTPS: 10, Build: "b100"})
	if v := n.savedSpecVerdict(key, "b200"); v == nil || !v.Keep {
		t.Fatal("a kept verdict stays on a newer build")
	}
	key2 := key + "x"
	n.saveSpecVerdict(key2, specVerdict{Model: "m2", Type: specTypeMTP, Note: specNoStart, Build: "b100"})
	if n.savedSpecVerdict(key2, "b100") == nil {
		t.Fatal("a failed try is not repeated on the same build")
	}
	if n.savedSpecVerdict(key2, "b200") != nil {
		t.Fatal("a failed try is repeated on a newer build")
	}
	n.noteSpecTooSlow(io.EOF, key2+"y", "m3", specTypeNgram, "b100")
	if n.savedSpecVerdict(key2+"y", "b100") != nil {
		t.Fatal("a check that broke off for another reason is tried again")
	}
	n.noteSpecTooSlow(&url.Error{Op: "Post", Err: os.ErrDeadlineExceeded}, key2, "m2", specTypeMTP, "b100")
	if v := n.savedSpecVerdict(key2, "b100"); v == nil || v.Keep || v.Note != specTooSlow {
		t.Fatalf("a node too slow for the check waits for it on every load: %+v", v)
	}
	if n.savedSpecVerdict(key2, "b200") != nil {
		t.Fatal("a newer build may be faster")
	}
	if got := n.specChecks(); len(got) != 2 || got[0].Model != "m" || !got[0].Keep {
		t.Fatalf("%+v", got)
	}
	n.clearSpecVerdicts()
	if n.savedSpecVerdict(key, "b100") != nil || len(n.specChecks()) != 0 {
		t.Fatal("clearing forgets every verdict")
	}
}

func TestSpecBenchLeavesBusyAlone(t *testing.T) {
	n := testNode(t)
	l := n.llama
	l.mu.Lock()
	l.epoch = 3
	l.mu.Unlock()
	if _, err := l.specBench(2); err != errSuperseded {
		t.Fatalf("a different epoch is a replaced load: %v", err)
	}
	l.mu.Lock()
	l.busy = 1
	l.mu.Unlock()
	if _, err := l.specBench(3); err != errSpecInconclusive {
		t.Fatalf("a request in progress is inconclusive: %v", err)
	}
	l.mu.Lock()
	if l.busy != 1 {
		t.Fatal("the timing must not change busy")
	}
	l.mu.Unlock()
}
