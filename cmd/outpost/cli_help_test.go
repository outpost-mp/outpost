package main

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// Help that was asked for goes to stdout with exit code 0; a mistake goes to stderr with 2 and names itself.
func TestCLIHelp(t *testing.T) {
	launchEnvClean(t)
	for _, c := range []struct {
		args string
		want []string
		not  string
	}{
		{"task --help", []string{"outpost task run", "outpost task answer", "exit codes"}, "outpost nodes"},
		{"nodes help", []string{"nodes resume|restart|wake", "nodes logs"}, "outpost task"},
		{"task run --help", []string{"--attach FILE", "--wait ", "--timeout DURATION", "(default 2h)", "--controller ADDRESS"}, "exit codes"},
		{"status -h", []string{"usage: outpost status", "--json"}, ""},
		{"exec --help", []string{"--timeout"}, "--json"},
		{"launch claude --help", []string{"--dry-run"}, "error"},
	} {
		code, out, errOut := runWith(t, strings.Fields(c.args)...)
		if code != cliOK || errOut != "" || c.not != "" && strings.Contains(out, c.not) {
			t.Errorf("%s: exit %d, stderr %q\n%s", c.args, code, errOut, out)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s does not say %q:\n%s", c.args, w, out)
			}
		}
	}
	for args, want := range map[string]string{
		"task cancle x": `no "cancle": it has list`, "nodes foo": `no "foo"`, "models rm x": `no "rm"`, "saved foo": `no "foo"`, "projects foo": `no "foo"`,
		"stauts": `"stauts" is not an outpost command`, "task get": "usage: outpost task get ID", "status --jsn": "error: flag provided but not defined",
		"nodes pause box --for 30d": "like 90s, 30m or 2h", "nodes pause": "outpost nodes pause --help", "status extra": `"extra" is not expected`,
	} {
		code, out, errOut := runWith(t, strings.Fields(args)...)
		if code != 2 || out != "" || !strings.Contains(errOut, want) || strings.Count(errOut, "\n") > 3 {
			t.Errorf("%s: exit %d, want %q\nout %q\nerr %q", args, code, want, out, errOut)
		}
	}
}

func TestHelpForTheOtherCommands(t *testing.T) {
	for args, want := range map[string]string{"install": "install controller --restore", "install node": "--join TOKEN", "repin": "the controller has a new address", "version": "outpost version"} {
		var out, errOut bytes.Buffer
		if code := runHelp(strings.Fields(args), &out, &errOut); code != cliOK || !strings.Contains(out.String(), want) || strings.Contains(out.String(), "outpost hwinfo") || strings.Contains(out.String(), "foreground") {
			t.Errorf("outpost help %s: exit %d %s\n%s", args, code, errOut.String(), out.String())
		}
	}
	var out, errOut bytes.Buffer
	if code := runHelp([]string{"nosuch"}, &out, &errOut); code != 2 || out.Len() > 0 {
		t.Errorf("outpost help nosuch: exit %d %q", code, out.String())
	}
}

// Every command and subcommand has its lines in the help, and every line in the help is a command.
func TestCLIHelpCoversEveryCommand(t *testing.T) {
	for cmd, subs := range cliCommands {
		if cmd == "version" || cmd == "help" {
			continue
		}
		var out, errOut bytes.Buffer
		if code := runHelp([]string{cmd}, &out, &errOut); code != cliOK {
			t.Errorf("outpost help %s: %s", cmd, errOut.String())
		}
		for _, s := range subs {
			if s != "list" && cliHelpLines(cmd+" "+s) == "" {
				t.Errorf("outpost help %s %s has nothing", cmd, s)
			}
		}
	}
	for _, ln := range strings.Split(cliHelpText, "\n") {
		if rest, ok := strings.CutPrefix(ln, "  outpost "); ok {
			if _, known := cliCommands[strings.Fields(rest)[0]]; !known {
				t.Errorf("%q is not a command", ln)
			}
		}
	}
}

// In a terminal a row stays one line, with the name in it whole; anywhere else nothing is cut, because a script needs the whole name.
func TestCLITable(t *testing.T) {
	long := strings.Repeat("very-long-model-name-", 5)
	rows := func() [][]string {
		return [][]string{{"NODE", "STATE", "MODEL"}, {"box", "idle", long}, {"Büro-2", "busy", "模型\x1b[31m\nx"}}
	}
	var b bytes.Buffer
	cliTable(&b, rows())
	if !strings.Contains(b.String(), long) || strings.Contains(b.String(), "\x1b") || strings.Count(b.String(), "\n") != 3 {
		t.Errorf("in a pipe:\n%q", b.String())
	}
	was := cliWidth
	defer func() { cliWidth = was }()
	for _, width := range []int{120, 80, 40, 30, 5} {
		cliWidth = func(io.Writer) int { return width }
		b.Reset()
		cliTable(&b, rows())
		for _, ln := range strings.Split(strings.TrimRight(b.String(), "\n"), "\n") {
			if width >= 30 && columns(ln) > width {
				t.Errorf("%d columns: %d in %q", width, columns(ln), ln)
			}
		}
		if !strings.Contains(b.String(), "Büro-2 ") || width >= 30 && !strings.Contains(b.String(), "idle") {
			t.Errorf("%d columns: a short column was cut:\n%s", width, b.String())
		}
	}
}

// Names work where only IDs did, and what is no name goes on as it was typed.
func TestCLITaskRunTakesNames(t *testing.T) {
	routes := map[string]any{"POST /api/tasks": jm{"id": "task_1"}, "GET /api/state": jm{"nodes": []jm{cliNodeJSON("nd_1", "Gpu-Box", nil)}},
		"GET /api/projects": []jm{{"id": "prj_1", "name": "My Site"}, {"id": "prj_2", "name": "Twin"}, {"id": "prj_3", "name": "twin"}}}
	for _, c := range []struct{ project, planner, wantProject, wantPlanner string }{
		{"my site", "gpu-box", "prj_1", "node:nd_1"},
		{"prj_2", "node:nd_1", "prj_2", "node:nd_1"},
		{"prj_9", "auto", "prj_9", "auto"},
	} {
		r := newCLIRig(t, routes)
		r.wantRun(cliOK, "task_1", "task", "run", "do it", "--project", c.project, "--planner", c.planner)
		r.mu.Lock()
		sent := r.body["POST /api/tasks"]
		r.mu.Unlock()
		if !strings.Contains(sent, fmt.Sprintf(`"planner":%q`, c.wantPlanner)) || !strings.Contains(sent, fmt.Sprintf(`"project":%q`, c.wantProject)) {
			t.Errorf("%+v sent %s", c, sent)
		}
	}
	r := newCLIRig(t, routes)
	r.wantRun(cliFailed, "2 projects are called", "task", "run", "do it", "--project", "TWIN")
	r.wantRun(cliFailed, "no node called", "task", "run", "do it", "--planner", "nosuch")
	if r.calls("POST /api/tasks") != 0 {
		t.Error("a task was started")
	}
}

// What a task waits for, and what to type, is in `task get`.
func TestCLITaskGetSaysWhatIsNext(t *testing.T) {
	for status, want := range map[string]string{"awaiting_approval": "task approve t1", "awaiting_answers": "1. Which?", "failed": "task logs t1", "paused_cap": "spending cap", "interrupted": "resume it", "running": ""} {
		r := newCLIRig(t, map[string]any{"GET /api/tasks/t1": jm{"id": "t1", "prompt": "make it\nnow", "status": status,
			"messages": []jm{{"kind": "questions", "questions": []Question{{ID: "q", Question: "Which?"}}}}}})
		out, _ := r.wantRun(cliOK, want, "task", "get", "t1")
		if !strings.HasPrefix(out, "make it\nstatus: ") || strings.Contains(out, "next:") != (want != "") {
			t.Errorf("%s:\n%s", status, out)
		}
	}
}

// A controller that is away for a while (an update) does not end a wait that already worked; one that never answered does.
func TestCLIWaitOutlastsARestart(t *testing.T) {
	wait := func(patience time.Duration, down int) (int, string) {
		r := newCLIRig(t, map[string]any{"GET /api/tasks/t1": func(n int) any {
			switch {
			case n == 1:
				return jm{"id": "t1", "status": "running"}
			case n <= 1+down:
				return cliReply{502, ""}
			}
			return jm{"id": "t1", "status": "done"}
		}})
		cliPatience = patience
		var out strings.Builder
		code := r.client().waitTask("t1", false, time.Minute, time.Millisecond, false, &out, &out)
		return code, out.String()
	}
	if code, out := wait(time.Minute, 4*waitMaxFailures); code != cliOK || strings.Count(out, "could not reach") != 1 || !strings.Contains(out, "answers again") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	if code, out := wait(0, 4*waitMaxFailures); code != cliConnError {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

// `outpost exec box -- tail -f log | head`: when nobody reads the output any more, the command on the node is cancelled.
func TestCLIExecStopsWhenNobodyReads(t *testing.T) {
	r := newCLIRig(t, map[string]any{"GET /api/jobs/job_1": jm{"status": "running", "chunks": []jm{{"seq": 0, "data": "x"}}}, "POST /api/jobs/job_1/cancel": jm{"ok": true}})
	pr, pw := io.Pipe()
	pr.Close()
	if code := r.client().followJob("job_1", time.Minute, time.Millisecond, nil, pw, io.Discard); code != cliNoReader || r.calls("POST /api/jobs/job_1/cancel") != 1 {
		t.Errorf("exit %d, cancelled %d times", code, r.calls("POST /api/jobs/job_1/cancel"))
	}
}

func TestCLIRefusesNumbersThatMeanNothing(t *testing.T) {
	r := newCLIRig(t, map[string]any{})
	r.wantRun(2, "2026-11", "spending", "--month", "november")
	r.wantRun(2, "--lines", "nodes", "logs", "box", "--lines", "-5")
	r.wantRun(2, "--ctx", "models", "load", "m", "--ctx", "-4")
	if len(r.seen) != 0 {
		t.Errorf("sent %q", r.seen)
	}
}
