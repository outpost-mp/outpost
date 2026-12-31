package main

import (
	"strings"
	"testing"
	"time"
)

func TestProjectorOnCPU(t *testing.T) {
	for _, tc := range []struct {
		layers string
		extra  string
		want   bool
	}{
		{"0", "", true},
		{"", "", false},
		{"20", "", false},
		{"0", "--mmproj-offload", false},
		{"0", "--no-mmproj-offload", false}, // not twice
		{"0", "-ngl 99", false},
		{"", "--n-gpu-layers 0", true},
		{"20", "--gpu-layers=0", true},
		{"0", "-ngl", true},
	} {
		if got := projectorOnCPU(tc.layers, strings.Fields(tc.extra)); got != tc.want {
			t.Errorf("layers %q, extra %q: %v", tc.layers, tc.extra, got)
		}
	}
}

// A model that runs on the processor keeps its picture part off the card too, on a llama.cpp that can be told to.
func TestPicturePartStaysOffTheCard(t *testing.T) {
	for _, known := range []bool{true, false} {
		s := newStartNode(t)
		help := ""
		if known {
			help = `echo "  --mmproj-offload, --no-mmproj-offload";`
		}
		s.script("llama-server", `case "$*" in *--help*) `+help+` exit 0;; *--version*) exit 0;; esac
echo "$*" >> "$d/started"
exec "$d/real/llama-server" "$@"`)
		start := func(layers string) string {
			epoch, ok := s.llama.stopIf(s.llama.begin())
			if !ok {
				t.Fatal("superseded")
			}
			if err := s.llama.start(s.rt, ModelLoad{Name: "m", MMProj: "/models/p.gguf", GPULayers: layers}, "/models/m.gguf", 0, epoch); err != nil {
				t.Fatal(err)
			}
			if err := s.llama.waitReady(epoch, 30*time.Second); err != nil {
				t.Fatal(err)
			}
			lines := s.started()
			return lines[len(lines)-1]
		}
		if got := start("0"); strings.Contains(got, noMMProjOffload) != known {
			t.Errorf("on the processor, flag known %v: %s", known, got)
		}
		if got := start("20"); strings.Contains(got, noMMProjOffload) {
			t.Errorf("on the card: %s", got)
		}
	}
}

func TestExitTextKeepsTheReasonBeforeATrace(t *testing.T) {
	reason := "ggml-metal.m:1: GGML_ASSERT(x) failed"
	for name, trace := range map[string]string{
		"macOS": "WARNING: Using native backtrace. Set GGML_BACKTRACE_LLDB for more info.\n" +
			"0   libggml-base.0.dylib   0x000000010a1b2c3d ggml_print_backtrace + 276\n1   libggml-base.0.dylib   0x000000010a1b2c40 ggml_abort + 152\n" +
			"2   llama-server   0x000000010a000000 main + 1\n3   dyld   0x00007ff800000000 start + 2\n4   ??? 0x0 0x0 + 0",
		"Linux": "/opt/llama/libggml-base.so(+0x17d2b)[0x7f0000000001]\n/opt/llama/libggml-base.so(ggml_abort+0x158)[0x7f0000000002]\nllama-server(main+0x1)[0x55d000000000]\n/lib/libc.so.6(+0x2a1ca)[0x7f0000000003]\nllama-server[0x55d000000001]",
		"gdb":   "[New LWP 123]\n[Thread debugging using libthread_db enabled]\n0x00007f in ?? ()\n#0  0x00007f in ?? ()\n#1  0x00007f in ggml_abort ()\n[Inferior 1 (process 1) detached]",
		"lldb":  "(lldb) process attach --pid 1\n* thread #1\n  * frame #0: 0x1\n    frame #1: 0x2\n    frame #2: 0x3\n    frame #3: 0x4",
	} {
		got := lastSaid("loading the model\n"+reason+"\n"+trace+"\n", 4)
		if got != ": loading the model | "+reason {
			t.Errorf("%s: %q", name, got)
		}
		got = lastSaid(reason+"\n"+trace+"\nlibc++abi: terminating due to uncaught exception\n", 4)
		if got != ": "+reason+" | libc++abi: terminating due to uncaught exception" {
			t.Errorf("%s, uncaught: %q", name, got)
		}
		if got := lastSaid(trace, 1); got == "" {
			t.Errorf("%s with nothing before it: nothing is said", name)
		}
	}
	if got := lastSaid("a\nb\nc", 2); got != ": b | c" {
		t.Errorf("no trace: %q", got)
	}
}
