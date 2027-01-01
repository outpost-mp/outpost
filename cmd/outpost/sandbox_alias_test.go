package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"outpost/internal/store"
)

// catalogHidden is what the catalog itself says, before TestMain shows every model.
var catalogHidden = map[string]bool{}

// The test binary doubles as the sandbox child, the same way the real binary
// does (main.go dispatches "sandbox-child"). Node exec tests that run with the
// sandbox on re-execute this binary, so without this they would re-run the
// whole suite instead of the child.
func TestMain(m *testing.M) {
	store.NoFlushInTests()                                             // first: the stand-ins below save too
	resultPageFetch = func(context.Context, string) (webPage, error) { // web_grade_test.go puts it back
		return webPage{}, errors.New("tests open no pages of the real web")
	}
	diskKeep = func(string) uint64 { return 0 } // tests set tiny disks; diskroom_test.go puts it back
	strayQuiet = 0                              // tests copy files in and add them at once
	ciSleep = sleepOrEndWatches                 // settle_test.go
	// Ignored in this process, every program a later test starts would ignore them too and not stop when asked.
	ignoreSignals = func(...os.Signal) {} // the tests that send one do it in a process of its own and put it back
	// Tests do not ask the NVIDIA driver of the machine they run on. Inside a job its nvidia-smi only prints an error, and
	// what it said stayed for the whole process, so that later tests' made-up cards counted as broken. A run that an
	// earlier test left behind could say it at any time.
	smiTool.name = "outpost-tests-have-no-nvidia-smi"
	// No test may put the machine it runs on to sleep: one that forgets its stand-in ends the run here.
	sleepSysNow.suspend = func() error { panic("a test tried to suspend this machine: give it a stand-in with setSleepSys") }
	if len(os.Args) > 1 && os.Args[1] == "sandbox-child" {
		runSandboxChild(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "script-child" {
		runScriptChild() // chat_script.go
		return
	}
	if strings.HasPrefix(filepath.Base(os.Args[0]), "llama-server") {
		runFakeLlamaServer(os.Args[1:]) // stands in for llama-server in node_llama_supersede_test.go
		return
	}
	if filepath.Base(os.Args[0]) == "sd-server" {
		runFakeSDServer(os.Args[1:]) // stands in for sd-server in node_sd_gaps_test.go
		return
	}
	switch filepath.Base(os.Args[0]) { // stand-ins for uv and vllm in node_vllm_test.go
	case "uv":
		runFakeUV(os.Args[1:])
		return
	case "vllm":
		runFakeVLLM(os.Args[1:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "browse-driver" {
		os.Exit(runBrowseDriver(os.Args[2:]))
	}
	if strings.HasPrefix(filepath.Base(os.Args[0]), "rpc-server") {
		runFakeRPCServer(os.Args[1:]) // stands in for ggml-rpc-server in node_rpc_test.go
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "pdf-text" {
		if os.Getenv("OUTPOST_TEST_PDF_HANG") == "1" {
			// stands in for a parser loop, so docextract_pdf_test.go can check the child is killed. Not select{}:
			// with nothing else running, Go on Windows reports that as a deadlock and exits at once.
			time.Sleep(time.Hour)
		}
		runPDFText()
		return
	}
	// Tests delete their temporary folders as soon as they end; a state file
	// still being written in the background would break that, so tests write
	// in place. asyncwrite_test.go tests the background writer directly.
	inPlace := false
	asyncStateWrites.p.Store(&inPlace)
	if os.Getenv("OUTPOST_OPENROUTER_URL") == "" { // no test asks the real one, whose answer or silence would decide its result
		os.Setenv("OUTPOST_OPENROUTER_URL", "http://127.0.0.1:1")
	}
	// The first node a test starts would measure the memory speed in the background: 512 MB read by every processor, which
	// under the race detector stops all of this process's tests for up to 2 seconds, long past the limits some of them check.
	memBWOnce.Do(func() {})
	pbkdf2Iter = 1000        // sign-in tests hash hundreds of passwords; pbkdf2_rounds_test.go checks the real number
	autoTitleOff.Store(true) // chat tests count the model calls; chat_title_test.go turns it on
	// The fit and placement tests use the small Qwen2.5-Coder models as stand-ins for "a coding model that
	// fits a small node"; the catalog hides them from suggestions (hidden_models_test.go checks that).
	for i := range modelCatalog {
		catalogHidden[modelCatalog[i].ID] = modelCatalog[i].Hidden
		modelCatalog[i].Hidden = false
		// The speed and fit tests expect the 3B coder to be the smallest coding model;
		// lowmem_test.go checks the 0.5B one on its own.
		if modelCatalog[i].ID == "qwen2.5-coder-0.5b-q4km" {
			modelCatalog[i].Coding = false
		}
	}
	os.Exit(m.Run())
}

func TestWithSandboxNote(t *testing.T) {
	out := &ExecOutput{SandboxDenied: true, SandboxNote: "net off"}
	if got := withSandboxNote("boom", out); got == "boom" {
		t.Errorf("note missing: %q", got)
	}
	if withSandboxNote("boom", &ExecOutput{}) != "boom" || withSandboxNote("boom", nil) != "boom" {
		t.Error("no note expected when the sandbox did not block anything")
	}
}
