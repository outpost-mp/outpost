package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"outpost/internal/sandbox"
)

func envHas(env []string, kv string) bool {
	for i := len(env) - 1; i >= 0; i-- {
		if k, _, _ := strings.Cut(env[i], "="); k == strings.SplitN(kv, "=", 2)[0] {
			return env[i] == kv // the last value wins
		}
	}
	return false
}

func TestEngineEnvIsQuiet(t *testing.T) {
	t.Setenv("DO_NOT_TRACK", "0") // the service's own environment does not undo it
	for name, env := range map[string][]string{
		"llama":        llamaEnv(t.TempDir()),
		"llama-server": llamaServerEnv(t.TempDir(), "k"),
		"vllm":         vllmEnv(t.TempDir(), "k"),
	} {
		for _, kv := range []string{"DO_NOT_TRACK=1", "LLAMA_ARG_OFFLINE=1", "HF_HUB_DISABLE_TELEMETRY=1"} {
			if !envHas(env, kv) {
				t.Errorf("%s: environment lacks %s", name, kv)
			}
		}
	}
	if env := vllmInstallEnv(t.TempDir(), t.TempDir()); !envHas(env, "VLLM_NO_USAGE_STATS=1") || !envHas(env, "DO_NOT_TRACK=1") {
		t.Error("vLLM install environment reports usage")
	}
}

func TestCommandEnvIsQuiet(t *testing.T) {
	n := &Node{}
	n.dataDir = t.TempDir()
	env := n.cacheEnv(t.TempDir(), true)
	p := sandbox.Build(sandbox.Input{Mode: sandbox.Basic, Dir: t.TempDir(), CacheDir: t.TempDir(), Argv: []string{"true"}, Env: map[string]string{"NEXT_TELEMETRY_DISABLED": "0"}})
	for _, kv := range []string{"DO_NOT_TRACK=1", "GOTELEMETRY=off", "PIP_DISABLE_PIP_VERSION_CHECK=1", "DOTNET_CLI_TELEMETRY_OPTOUT=1"} {
		if !envHas(env, kv) {
			t.Errorf("unsandboxed command: environment lacks %s", kv)
		}
		if !envHas(p.Env, kv) {
			t.Errorf("sandboxed command: environment lacks %s", kv)
		}
	}
	if !envHas(p.Env, "NEXT_TELEMETRY_DISABLED=0") {
		t.Error("a task's own environment must win over the opt-outs")
	}
}

func TestOutboundArg(t *testing.T) {
	for _, bad := range [][]string{{"-hf", "a/b"}, {"--hf-repo=a/b"}, {"-c", "4096", "--model-url", "https://example.com/m.gguf"},
		{"--tools", "all"}, {"--webui-mcp-proxy"}, {"--fim-qwen-7b-default"}, {"-dr", "x"}, {"--mmproj-url", "u"}} {
		if outboundArg(bad) == "" {
			t.Errorf("%v: not refused", bad)
		}
	}
	for _, ok := range [][]string{nil, {"-ub", "512"}, {"--no-kv-offload"}, {"--spec-default"}, {"--jinja"}, {"--cache-reuse", "256"}} {
		if a := outboundArg(ok); a != "" {
			t.Errorf("%v: refused for %s", ok, a)
		}
	}
}

// engineStarts lists the node files that start a model program. Each takes its environment from
// llamaEnv, llamaServerEnv, vllmEnv or vllmInstallEnv (which carry the quiet switches).
// otherStarts are node files that start something else (system tools). A node file that starts a
// program and is in neither list fails the test until someone decides which it is.
var engineStarts = map[string]bool{
	"node_embed.go": true, "node_sd.go": true, "node_llama.go": true, "node_llama_util.go": true, "node_gpucheck.go": true,
	"node_rpc.go": true, "node_moecheck.go": true, "node_speccheck.go": true, "node_tune.go": true, "node_vllm.go": true,
}

var otherStarts = map[string]string{
	"node.go":                   "task commands: execEnv and cacheEnv, or the sandbox policy (sandbox.QuietEnv)",
	"node_awake_darwin.go":      "caffeinate",
	"node_lnp_darwin.go":        "macOS helper for the Local Network prompt",
	"node_sleep_linux.go":       "systemctl suspend and rtcwake",
	"node_toolinstall.go":       "apt and dpkg, on an admin's click",
	"node_engine_owner_unix.go": "", "node_engine_owner_windows.go": "",
}

func TestEngineStartsUseQuietEnv(t *testing.T) {
	files, _ := filepath.Glob("node*.go")
	envRe := regexp.MustCompile(`llamaEnv\(|llamaServerEnv\(|vllmEnv\(|vllmInstallEnv\(`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		n := strings.Count(string(b), "exec.Command(") + strings.Count(string(b), "exec.CommandContext(")
		if n == 0 {
			continue
		}
		_, other := otherStarts[f]
		switch {
		case engineStarts[f]:
			if m := len(envRe.FindAllString(string(b), -1)); m < n-strings.Count(string(b), "func runStep(") {
				t.Errorf("%s: %d program starts but only %d take a quiet environment", f, n, m)
			}
		case !other:
			t.Errorf("%s starts a program: if it is a model program give it llamaEnv or vllmEnv and add it to engineStarts, otherwise add it to otherStarts", f)
		}
	}
}

func TestLockEngineNet(t *testing.T) {
	n := &Node{}
	cmd := exec.Command("/bin/true", "a")
	n.lockEngineNet(cmd, 1)
	if cmd.Path != "/bin/true" {
		t.Fatal("locked although the setting is off")
	}
	n.netLock.Store(true)
	n.lockEngineNet(cmd, 5000)
	if ok, _ := sandbox.NetLockAvailable(); ok {
		if len(cmd.Args) < 6 || cmd.Args[1] != "sandbox-child" || cmd.Args[3] != "5000" || cmd.Args[4] != "/bin/true" || cmd.Args[5] != "a" {
			t.Fatalf("args = %v", cmd.Args)
		}
		if err := cmd.Run(); err != nil { // the test binary is the sandbox child (sandbox_alias_test.go)
			t.Fatalf("a locked program did not run: %v", err)
		}
	} else if cmd.Path != "/bin/true" {
		t.Fatal("a machine that cannot lock must run the program as before")
	}
	if got := addrPorts([]string{"127.0.0.1:5001", "node02.example.local:50052", "bad"}); len(got) != 2 || got[0] != 5001 || got[1] != 50052 {
		t.Fatalf("addrPorts = %v", got)
	}
}

// A running llama-server records whether it was started behind the lock, and a change of the
// setting (or the first time the node hears it) reloads it at the first moment nothing is running.
func TestRelockLoaded(t *testing.T) {
	if ok, why := sandbox.NetLockAvailable(); !ok {
		t.Skip("no network lock here: " + why)
	}
	l, rt, _ := fakeLlamaProc(t)
	n := l.n
	n.vllm = newVLLMMgr(n)
	defer l.stop()
	n.netLock.Store(true)
	e, _ := l.stopIf(l.begin())
	if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, e); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	locked := l.locked
	l.mu.Unlock()
	if !locked {
		t.Fatal("started with the setting on, but not recorded as locked")
	}
	if err := l.waitReady(e, 10*time.Second); err != nil {
		t.Fatal(err)
	}

	oldWait, oldGive, oldLoad := relockWait, relockGiveUp, relockLoad
	defer func() { relockWait, relockGiveUp, relockLoad = oldWait, oldGive, oldLoad }()
	relockWait, relockGiveUp = 20*time.Millisecond, 2*time.Second
	var reloads []string
	relockLoad = func(_ *llamaMgr, ml ModelLoad) { reloads = append(reloads, ml.Name) }

	n.relockLoaded() // matches the setting: nothing to do
	if len(reloads) != 0 {
		t.Fatalf("reloaded although it matched: %v", reloads)
	}
	n.netLock.Store(false)
	l.mu.Lock()
	l.busy = 1 // an answer is running: wait for it
	l.mu.Unlock()
	go func() {
		time.Sleep(150 * time.Millisecond)
		l.mu.Lock()
		l.busy = 0
		l.mu.Unlock()
	}()
	start := time.Now()
	n.relockLoaded()
	if len(reloads) != 1 || reloads[0] != "m" {
		t.Fatalf("reloads = %v, want one of m", reloads)
	}
	if time.Since(start) < 140*time.Millisecond {
		t.Fatal("reloaded while an answer was running")
	}
}
