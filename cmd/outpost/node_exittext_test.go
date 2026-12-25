package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A model server that dies without a word (llama.cpp on a processor without AVX2 ends with "illegal instruction" and
// prints nothing): the person reads how it ended and what that means, not "stopped while loading: ".

const diesSilently = "kill -ILL $$"

// saysWhy checks the words of a load that ended with an illegal instruction and no output.
func saysWhy(t *testing.T, said, start string) {
	t.Helper()
	if !strings.Contains(said, start+" (signal: illegal instruction") || !strings.Contains(said, "it printed nothing") || !strings.Contains(said, "AVX2") {
		t.Errorf("the person reads %q", said)
	}
}

func TestLlamaServerThatDiesSilently(t *testing.T) {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	sent := recordNodeSends(t, s.Node)
	load := func() (said string) {
		before := len(statusesOf(sent(), "model.load"))
		s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
		waitFor(t, func() bool {
			for _, st := range statusesOf(sent(), "model.load")[before:] {
				if strings.HasPrefix(st, "failed") {
					said = st
				}
			}
			return said != ""
		})
		return said
	}
	s.script("llama-server", `case "$*" in *--help*|*--version*) exit 0;; esac; `+diesSilently)
	said := load()
	saysWhy(t, said, serverStoppedLoading)
	if !loadBuildFault(errors.New(said)) {
		t.Errorf("the controller would not go back a build after %q", said)
	}
	s.script("llama-server", `case "$*" in *--help*|*--version*) exit 0;; esac; echo "bad model" >&2; exit 3`)
	if said := load(); !strings.Contains(said, serverStoppedLoading+" (exit status 3): bad model") || strings.Contains(said, "AVX2") {
		t.Errorf("the person reads %q", said)
	}
}

func TestOtherServersThatDieSilently(t *testing.T) {
	t.Run("small server", func(t *testing.T) {
		s := newStartNode(t)
		s.model("small", "small.gguf")
		s.embed = newEmbedMgr(s.Node)
		t.Cleanup(s.embed.stop)
		s.script("llama-server", diesSilently)
		_, ei := s.embed.ensure(context.Background(), "small")
		if ei == nil {
			t.Fatal("a dead server is ready")
		}
		saysWhy(t, ei.Message, "server stopped while starting")
	})
	t.Run("picture server", func(t *testing.T) {
		n := sdTestNode(t, "b1")
		prog := filepath.Join(n.sdDir(), "b1-linux-x64-cpu", "sd-server")
		os.Remove(prog)
		writeAt(t, prog, "#!/bin/sh\ncase \"$*\" in *--listen-port*) ;; *) exit 0;; esac\n"+diesSilently+"\n")
		if err := os.Chmod(prog, 0o755); err != nil {
			t.Fatal(err)
		}
		res, _ := runGenJob(t, n, fluxSpec())
		if res.Error == nil || res.Error.Code != sdCrashCode {
			t.Fatalf("%+v", res)
		}
		saysWhy(t, res.Error.Message, errSDCrashed.Error()+" while loading the model")
	})
	t.Run("vLLM", func(t *testing.T) {
		n := vllmNode(t)
		if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
			t.Fatal(err)
		}
		hfFolder(t, n, "m")
		t.Setenv("FAKE_VLLM_MODE", "silent")
		vload(n, ModelLoad{Name: "m", Engine: engineVLLM})
		saysWhy(t, n.buildHeartbeat().LlamaError, "vLLM exited")
	})
	t.Run("lending server", func(t *testing.T) {
		n, bin := fakeRPCNode(t)
		if err := os.Remove(bin); err != nil {
			t.Fatal(err)
		}
		writeAt(t, bin, "#!/bin/sh\n"+diesSilently+"\n")
		if err := os.Chmod(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		err := n.rpc.launch(bin, rpcConfig{Host: "127.0.0.1", Port: 1}, 0, 0)
		if err == nil {
			t.Fatal("a dead server is ready")
		}
		saysWhy(t, err.Error(), "RPC server stopped while starting")
	})
}

func TestExitText(t *testing.T) {
	for _, tc := range []struct {
		err  error
		out  string
		want string
	}{
		{nil, "", " (exit status 0), and it printed nothing"},
		{errors.New("exit status 1"), " \n", " (exit status 1), and it printed nothing"},
		{errors.New("exit status 1"), "a\nb\nc\n", " (exit status 1): b | c"},
	} {
		if got := exitText(tc.err, tc.out, 2); got != tc.want {
			t.Errorf("%v %q: %q, want %q", tc.err, tc.out, got, tc.want)
		}
	}
	if got := exitText(errors.New("exit status 0xc000001d"), "", 2); !strings.Contains(got, "AVX2") { // Windows
		t.Error(got)
	}
}
