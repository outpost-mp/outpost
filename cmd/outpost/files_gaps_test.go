package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Files that travel to and from nodes, builds, and the clean-up: what broken code went unnoticed
// (docs/roadmap/mutation-testing.md, fourth round).

func there(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// ---------- a job's files, on the node ----------

func TestNodeWritesJobInputs(t *testing.T) {
	n := testNode(t)
	big := []byte("the big one")
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path+"?"+r.URL.Query().Get("path"))
		if r.URL.Query().Get("path") != "data/a b.bin" {
			w.WriteHeader(404)
			return
		}
		w.Write(big)
	}))
	defer srv.Close()
	n.cfg.Controller = srv.URL
	dir := t.TempDir()
	blob := FileEntry{Path: "data/a b.bin", Blob: true, SHA256: sumHex(big), Bytes: int64(len(big))}
	if e := n.writeInputs(t.Context(), dir, "job/1", []FileEntry{inlineFile("src/x.go", []byte("package x")), blob, {Path: "plain", InlineB64: base64.StdEncoding.EncodeToString([]byte("no sum"))}}); e != nil {
		t.Fatal(e)
	}
	if textAt(filepath.Join(dir, "src/x.go")) != "package x" || textAt(filepath.Join(dir, "data/a b.bin")) != string(big) || textAt(filepath.Join(dir, "plain")) != "no sum" {
		t.Error("the files are not what was sent")
	}
	if len(asked) != 1 || asked[0] != "/v1/jobs/job/1/inputs?data/a b.bin" {
		t.Errorf("asked for %q", asked)
	}
	damaged := inlineFile("x", []byte("one"))
	damaged.InlineB64 = base64.StdEncoding.EncodeToString([]byte("two"))
	wrong := blob
	wrong.SHA256 = sumHex([]byte("another"))
	gone := blob
	gone.Path = "data/none"
	half := FileEntry{Path: "p", Blob: true, Bytes: maxJobFiles/2 + 1}
	for what, k := range map[string]struct {
		in    []FileEntry
		code  string
		again bool
	}{
		"outside the folder": {[]FileEntry{inlineFile("../x", nil)}, "path_denied", false},
		"not base64":         {[]FileEntry{{Path: "x", InlineB64: "%%"}}, "bad_request", false},
		"damaged":            {[]FileEntry{damaged}, "checksum_mismatch", true},
		"damaged download":   {[]FileEntry{wrong}, "fetch_failed", true},
		"missing download":   {[]FileEntry{gone}, "fetch_failed", true},
		"too much":           {[]FileEntry{{Path: "p", Blob: true, Bytes: maxJobFiles + 1}}, "too_large", false},
		"too much together":  {[]FileEntry{half, half}, "", false},
	} {
		e := n.writeInputs(t.Context(), t.TempDir(), "job", k.in)
		if e == nil || k.code != "" && (e.Code != k.code || e.Retryable != k.again) {
			t.Errorf("%s: %v", what, e)
		}
	}
}

func TestNodeCollectsOnlyPlainFilesOnce(t *testing.T) {
	n := testNode(t)
	dir := t.TempDir()
	writeAt(t, filepath.Join(dir, "out", "a.txt"), "A")
	writeAt(t, filepath.Join(dir, "out", "b.txt"), "B")
	os.MkdirAll(filepath.Join(dir, "out", "sub"), 0o755)
	files, e := n.collectFiles(dir, "j", []string{"out/*", "out/a.txt", "nothing/*"})
	if e != nil || len(files) != 2 || files[0].Path != "out/a.txt" || files[0].Bytes != 1 || files[0].SHA256 != sumHex([]byte("A")) || files[0].Blob {
		t.Errorf("%+v %v", files, e)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "way")); err == nil {
		if _, e := n.collectFiles(dir, "j", []string{"way"}); e == nil || e.Code != "path_denied" {
			t.Errorf("a link out of the folder: %v", e)
		}
	}
	os.WriteFile(filepath.Join(dir, "big"), make([]byte, inlineMax), 0o600)
	if files, e := n.collectFiles(dir, "j", []string{"big"}); e != nil || files[0].Blob {
		t.Errorf("exactly at the limit it travels inside the answer: %v", e)
	}
	// Small files together over the limit.
	many := t.TempDir()
	for i := 0; int64(i)*inlineMax <= collectCap; i++ {
		os.WriteFile(filepath.Join(many, fmt.Sprintf("f%02d", i)), make([]byte, inlineMax), 0o600)
	}
	if _, e := n.collectFiles(many, "j", []string{"*"}); e == nil || e.Code != "collect_too_large" || !strings.Contains(e.Message, "together") {
		t.Errorf("too much together: %v", e)
	}
	n.artifacts = map[string]string{"job1/a": "/x", "job10/a": "/y"}
	n.dropArtifacts("ws_job1")
	if _, ok := n.resolveArtifact("art/job10/a"); !ok || len(n.artifacts) != 1 {
		t.Errorf("another job's files were dropped: %v", n.artifacts)
	}
	if _, ok := n.resolveArtifact("job10/a"); ok {
		t.Error("served without its prefix")
	}
}

func TestControllerRefusesOddJobFiles(t *testing.T) {
	c := &Controller{}
	ok := inlineFile("a", []byte("A"))
	for what, files := range map[string][]FileEntry{
		"a size below zero":           {ok, {Path: "b", Bytes: -5}},
		"over the limit":              {{Path: "a", Bytes: maxJobFiles + 1}},
		"over the limit together":     {{Path: "a", Bytes: maxJobFiles}, {Path: "b", Bytes: 1}},
		"sizes that wrap":             {{Path: "a", Bytes: 1<<63 - 1}, {Path: "b", Bytes: 1<<63 - 1}, {Path: "c", Bytes: 2}},
		"not base64":                  {{Path: "a", InlineB64: "%%"}},
		"a node that does not answer": {{Path: "a", Blob: true, Bytes: 1}},
	} {
		if arts, err := c.fetchJobFiles(t.Context(), "n", "j", files, t.TempDir(), nil); err == nil {
			t.Errorf("%s: accepted %+v", what, arts)
		}
	}
	for status, want := range map[string]string{"timed_out": "ran past its time limit", "lost": "job lost"} {
		if err := jobEndedErr(status); !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", status, err)
		}
	}
}

// ---------- builds ----------

func buildRig(t *testing.T, answer func(JobDispatch, ExecSpec) JobResult) (*Controller, *Task, *execNode) {
	c, _ := runCtl(t)
	delete(c.nodes, "win")
	p := &Project{ID: "p1"}
	c.projects = map[string]*Project{"p1": p}
	c.tasks = map[string]*Task{}
	tk := gapTask(t, c, p, "task_b", adminID, "running")
	t.Cleanup(tk.flush)
	writeAt(t, filepath.Join(tk.repoDir(), "main.py"), "print(1)")
	tk.Plan = &Plan{BuildCommand: " sh build.sh ", Artifacts: []string{" dist/* ", ""}}
	return c, tk, execNodeRig(t, c, "lin", answer)
}

func TestBuildOutcomes(t *testing.T) {
	var res JobResult
	c, tk, node := buildRig(t, func(JobDispatch, ExecSpec) JobResult { return res })
	art := func() string { return textAt(filepath.Join(tk.artifactsDir(), "dist/app")) }

	res = execDone(ExecOutput{}, inlineFile("dist/z", []byte("Z")), inlineFile("dist/app", []byte("one")))
	if !c.runBuild(t.Context(), tk) || tk.BuildStatus != "passed" || len(tk.Artifacts) != 2 || tk.Artifacts[0].Path != "dist/app" || art() != "one" {
		t.Fatalf("a build: %s %+v", tk.BuildStatus, tk.Artifacts)
	}
	job, _ := node.last(t)
	if !slices.Equal(job.Collect, []string{"dist/*"}) || job.TimeoutS != int(buildTimeout.Seconds()) || len(job.Inputs) != 1 {
		t.Errorf("job: %+v", job)
	}
	// A failed one keeps the files of the build before, and what it printed.
	res = execDone(ExecOutput{ExitCode: 2, StdoutTail: strings.Repeat("x", 13000), StderrTail: "the end"})
	if !c.runBuild(t.Context(), tk) || tk.BuildStatus != "failed" || !strings.HasSuffix(tk.BuildOutput, "the end") || !strings.HasPrefix(tk.BuildOutput, "…") || art() != "one" {
		t.Errorf("failed: %s %.40q", tk.BuildStatus, tk.BuildOutput)
	}
	bad := inlineFile("dist/app", []byte("two"))
	bad.SHA256 = sumHex([]byte("other"))
	res = execDone(ExecOutput{StdoutTail: "built"}, bad)
	if !c.runBuild(t.Context(), tk) || tk.BuildStatus != "failed" || !strings.Contains(tk.BuildOutput, "Collecting the artifacts failed") || art() != "one" {
		t.Errorf("files that did not arrive: %s %q", tk.BuildStatus, tk.BuildOutput)
	}
	res = JobResult{Status: "timed_out"}
	if !c.runBuild(t.Context(), tk) || tk.BuildStatus != "failed" || !strings.Contains(tk.BuildOutput, "timed out") {
		t.Errorf("too slow: %s %q", tk.BuildStatus, tk.BuildOutput)
	}
	res = JobResult{Status: "failed", Error: errf("exec_failed", false, "no shell")}
	if !c.runBuild(t.Context(), tk) || tk.BuildStatus != "skipped" {
		t.Errorf("the node could not run it: %s", tk.BuildStatus)
	}
	res = execDone(ExecOutput{})
	if !c.runBuild(t.Context(), tk) || tk.BuildStatus != "passed" || tk.BuildOutput != "" || len(tk.Artifacts) != 0 || there(filepath.Join(tk.artifactsDir(), "dist/app")) {
		t.Errorf("a build without files: %s %+v", tk.BuildStatus, tk.Artifacts)
	}
	if m, _ := filepath.Glob(filepath.Join(tk.dir, "artifacts*")); len(m) != 0 {
		t.Errorf("left: %v", m)
	}
	delete(c.nodes, "lin")
	if !c.runBuild(t.Context(), tk) || tk.BuildStatus != "skipped" {
		t.Errorf("no node: %s", tk.BuildStatus)
	}
	tk.Plan.BuildCommand, tk.BuildStatus = " ", ""
	if !c.runBuild(t.Context(), tk) || tk.BuildStatus != "" {
		t.Errorf("nothing to build: %s", tk.BuildStatus)
	}
}

func TestPublishBuildOutputs(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}, releases: map[string]*Release{}}
	tk := &Task{ID: "t1", dir: filepath.Join(c.dataDir, "tasks", "t1")}
	c.tasks["t1"] = tk
	call := func(id string, who *User) (int, string) {
		r := httptest.NewRequest("POST", "/x", nil)
		r.SetPathValue("id", id)
		if who != nil {
			c.withUser(r, who)
		}
		w := httptest.NewRecorder()
		c.handlePublishArtifacts(w, r)
		return w.Code, w.Body.String()
	}
	if code, _ := call("t1", &User{ID: "u1", Role: roleUser}); code != 403 {
		t.Errorf("a plain user: %d", code)
	}
	if code, _ := call("no", nil); code != 404 {
		t.Errorf("no task: %d", code)
	}
	if code, _ := call("t1", nil); code != 400 {
		t.Errorf("nothing to publish: %d", code)
	}
	put := func(name, text string) {
		writeAt(t, filepath.Join(tk.artifactsDir(), name), text)
		tk.Artifacts = append(tk.Artifacts, Artifact{Path: name, SHA256: sumHex([]byte(text))})
	}
	put("dist/outpost-linux-amd64", "no program")
	put("dist/readme", "x")
	put("dist/outpost-linux-arm64", "a program")
	os.WriteFile(filepath.Join(tk.artifactsDir(), "dist/outpost-linux-arm64"), []byte("changed since"), 0o600)
	tk.Artifacts = append(tk.Artifacts, Artifact{Path: "../outpost-darwin-arm64"}, Artifact{Path: "outpost-windows-amd64.exe"})
	code, out := call("t1", nil)
	var v struct {
		Published []*Release
		Refused   map[string]string
	}
	json.Unmarshal([]byte(out), &v)
	if code != 200 || len(v.Published) != 0 || len(v.Refused) != 4 || !strings.Contains(v.Refused["dist/outpost-linux-arm64"], "changed since the build") || !strings.Contains(v.Refused["../outpost-darwin-arm64"], "path") {
		t.Errorf("%d %s", code, out)
	}
	if m, _ := filepath.Glob(filepath.Join(c.releasesDir(), ".upload-*")); len(m) != 0 {
		t.Errorf("copies left: %v", m)
	}
	for name, want := range map[string]string{"dist/outpost-linux-amd64": "linux-amd64", "outpost-windows-arm64.exe": "windows-arm64", "outpost-windows-amd64": "", "outpost-linux-amd64.exe": "", "outpost-plan9-amd64": "", "other-linux-amd64": ""} {
		if got := buildArtifactPlatform(name); got != want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestZipHasTheFilesAsTheyAre(t *testing.T) {
	c := &Controller{tasks: map[string]*Task{}}
	tk := &Task{ID: "t1", Title: "Demo", dir: t.TempDir()}
	c.tasks["t1"] = tk
	call := func(h http.HandlerFunc, id string) int {
		r := httptest.NewRequest("GET", "/x", nil)
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		h(w, r)
		return w.Code
	}
	for _, h := range []http.HandlerFunc{c.handleTaskArtifactsZip, c.handleTaskZip, c.handleTaskArtifact} {
		if code := call(h, "no"); code != 404 {
			t.Errorf("no such task: %d", code)
		}
	}
	if code := call(c.handleTaskArtifactsZip, "t1"); code != 404 {
		t.Errorf("no artifacts: %d", code)
	}
}

// ---------- editing a file ----------

func TestApplyEditKeepsTheRest(t *testing.T) {
	for _, k := range []struct{ content, old, new, want string }{
		{"a\nb\nc\n", "b", "B", "a\nB\nc\n"},
		{"a\r\nb\r\nc\r\n", "a\nb", "a\nx\nb", "a\r\nx\r\nb\r\nc\r\n"},
		{"a\r\nb\r\nc\r\n", "b\r\nc", "d", "a\r\nd\r\n"},
		{"a\r\nb\nc\n", "b\nc", "d\ne", "a\r\nd\ne\n"},
		{"a\nb\n", "a\r\nb", "c\r\nd", "c\nd\n"},
		{"x\n", "x\n", "", ""},
	} {
		if got, err := applyEdit(k.content, k.old, k.new); err != nil || got != k.want {
			t.Errorf("%q: %q to %q gave %q %v", k.content, k.old, k.new, got, err)
		}
	}
	for _, k := range []struct{ content, old, new, want string }{
		{"a", " \n", "b", "old_text is empty"},
		{"a", "a", "a", "are the same"},
		{"x = 1\ny\nx = 1\nx = 1\n", "x = 1", "x = 2", "matches 3 places (lines 1, 3, 4)"},
		{strings.Repeat("x\n", 9), "x", "y", "(lines 1, 2, 3, 4, 5, 6)"},
		{"alpha\nbeta\ncompute_total(a, b)\ndelta\ne\nf\ng\nh\n", "\n  compute_total(a, c)", "x", "line 3: \"compute_total(a, b)\". Read lines 1-6"},
		{"def start():\nx", "def start():\n  y", "x", "line 1: \"def start():\". Read lines 1-2"},
		{"abc\ndef", "nothing alike", "x", "Nothing like it is in the file"},
	} {
		if got, err := applyEdit(k.content, k.old, k.new); err == nil || !strings.Contains(err.Error(), k.want) {
			t.Errorf("%q in %q: %q %v", k.old, k.content, got, err)
		}
	}
	forty := strings.Repeat("a line\n", shrinkGuardLines)
	if shrinkRefusal(forty, "gone") == "" || shrinkRefusal(forty, forty[:len(forty)/2]) != "" || shrinkRefusal(forty[7:], "gone") != "" {
		t.Error("when a much shorter file is refused")
	}
	if s := shrinkRefusal(forty, forty[:len(forty)/2-1]); !strings.Contains(s, "280 bytes") || !strings.Contains(s, "only 139") {
		t.Errorf("refusal: %q", s)
	}
}

func TestFileOpsOncePerApproval(t *testing.T) {
	c := &Controller{}
	at := time.Now()
	tk := &Task{ID: "t", Round: 1, dir: t.TempDir(), Approved: &at}
	defer tk.flush()
	repo := tk.repoDir()
	writeAt(t, filepath.Join(repo, "run.sh"), "#!/bin/sh")
	os.Chmod(filepath.Join(repo, "run.sh"), 0o755)
	writeAt(t, filepath.Join(repo, "old.txt"), "old")
	plan := &Plan{Delete: []string{"old.txt"}, Rename: []PlanRename{{From: "run.sh", To: "bin/run.sh"}}}
	tk.Plan = plan
	if err := c.applyFileOps(tk, plan); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(repo, "bin/run.sh")); err != nil || unixModes() && st.Mode().Perm()&0o100 == 0 {
		t.Errorf("the script lost its mode: %v", err)
	}
	if got := tk.deletedFiles(); !slices.Equal(got, []string{"old.txt"}) {
		t.Errorf("deleted: %v", got)
	}
	if b, err := tk.deletedFile("old.txt"); err != nil || string(b) != "old" {
		t.Errorf("what it had: %q %v", b, err)
	}
	if _, err := tk.deletedFile("../../x"); err == nil {
		t.Error("a path outside")
	}
	// Made again by a fix: Resume leaves it, a new approval deletes it.
	writeAt(t, filepath.Join(repo, "old.txt"), "made again")
	if err := c.applyFileOps(tk, plan); err != nil || textAt(filepath.Join(repo, "old.txt")) != "made again" {
		t.Errorf("deleted on Resume: %v", err)
	}
	if got := tk.deletedFiles(); len(got) != 0 {
		t.Errorf("it is there again: %v", got)
	}
	later := at.Add(time.Minute)
	tk.Approved = &later
	if err := c.applyFileOps(tk, plan); err != nil || there(filepath.Join(repo, "old.txt")) {
		t.Errorf("kept after a new approval: %v", err)
	}
	// A rename never writes over a file.
	next := later.Add(time.Minute)
	tk.Approved = &next
	writeAt(t, filepath.Join(repo, "run.sh"), "new")
	if err := c.applyFileOps(tk, plan); err == nil || !strings.Contains(err.Error(), "already exists") || textAt(filepath.Join(repo, "bin/run.sh")) != "#!/bin/sh" {
		t.Errorf("wrote over a file: %v", err)
	}
}

func TestFileOpsLimits(t *testing.T) {
	var many []string
	for i := 0; i < maxFileOps; i++ {
		many = append(many, fmt.Sprintf("f%d", i))
	}
	p := &Plan{Delete: append([]string{" ./f0 ", ""}, many[1:maxFileOps-1]...)}
	if err := validateFileOps(p, nil); err != nil || p.Delete[0] != "f0" || len(p.Delete) != maxFileOps-1 {
		t.Errorf("at the limit: %v, %d", err, len(p.Delete))
	}
	if validateFileOps(&Plan{Delete: many, Rename: []PlanRename{{From: "a", To: "b"}}}, nil) == nil {
		t.Error("over the limit")
	}
	for what, ren := range map[string][]PlanRename{"no new name": {{From: "a"}}, "no old name": {{To: "a"}}, "outside": {{From: "../a", To: "b"}}, "to outside": {{From: "a", To: "/b"}},
		"one name twice": {{From: "a", To: "c"}, {From: "b", To: "c"}}, "a chain": {{From: "a", To: "b"}, {From: "b", To: "c"}}} {
		if validateFileOps(&Plan{Rename: ren}, nil) == nil {
			t.Errorf("%s was accepted", what)
		}
	}
	p = &Plan{Delete: []string{"x", "x"}, Rename: []PlanRename{{}, {From: "same", To: "./same"}, {From: "./a", To: " b "}}}
	if err := validateFileOps(p, nil); err != nil || len(p.Delete) != 1 || len(p.Rename) != 1 || p.Rename[0] != (PlanRename{From: "a", To: "b"}) {
		t.Errorf("cleaned: %+v %v", p, err)
	}
}

// ---------- the disk ----------

func TestStorageNumbersAndSettings(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}, nodes: map[string]*NodeRec{}}
	for p, n := range map[string]int{"tasks/t/a": 10, "models/m/x": 20, "releases/r": 30, "agent/a": 5, "projects/p": 40, "stash/s": 50, "chats/c.json": 7, "chats/c-images/i": 8, "chats/c-docs/d": 9, "chats/c-runs/r": 11, "settings-old": 3, "strange/x": 4} {
		writeAt(t, filepath.Join(c.dataDir, p), strings.Repeat("x", n))
	}
	call := func(h http.HandlerFunc, method, q, body string) (int, storageInfo, string) {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(method, "/api/storage"+q, strings.NewReader(body)))
		var v storageInfo
		json.Unmarshal(w.Body.Bytes(), &v)
		return w.Code, v, w.Body.String()
	}
	_, v, _ := call(c.handleStorage, "GET", "", "")
	want := map[string]int64{"tasks": 10, "models": 20, "releases": 35, "projects": 40, "stash": 50, "chats": 7, "chat_images": 8, "chat_docs": 9, "chat_runs": 11, "other": 7}
	if fmt.Sprint(v.Parts) != fmt.Sprint(want) || v.Free == 0 || v.Total < v.Free || v.Reclaimable != 0 {
		t.Errorf("parts: %v", v.Parts)
	}
	writeAt(t, filepath.Join(c.dataDir, "models/m/y"), "12345")
	if _, v, _ := call(c.handleStorage, "GET", "", ""); v.Parts["models"] != 20 {
		t.Error("measured again at once")
	}
	if _, v, _ := call(c.handleStorage, "GET", "?refresh=1", ""); v.Parts["models"] != 25 {
		t.Error("refresh did not measure again")
	}
	c.storage.measured = time.Now().Add(-storageMaxAge - time.Second)
	writeAt(t, filepath.Join(c.dataDir, "models/m/z"), "1")
	if _, v, _ := call(c.handleStorage, "GET", "", ""); v.Parts["models"] != 26 {
		t.Error("an old measurement was used")
	}

	for _, body := range []string{`{`, `{"cleanup_days":-1}`, `{"cleanup_days":3651}`} {
		if code, _, _ := call(c.handleStorageSettings, "POST", "", body); code != 400 {
			t.Errorf("%s: %d", body, code)
		}
	}
	ended := time.Now().Add(-10 * 24 * time.Hour)
	tk := &Task{ID: "t", Status: "failed", Ended: &ended, dir: filepath.Join(c.dataDir, "tasks", "t"), Artifacts: []Artifact{{Path: "bin"}}}
	defer tk.flush()
	c.tasks["t"] = tk
	writeAt(t, filepath.Join(tk.dir, "rounds/1/a"), "12345678")
	writeAt(t, filepath.Join(tk.dir, "artifacts/bin"), "123")
	if code, v, out := call(c.handleStorageSettings, "POST", "", `{"cleanup_days":9}`); code != 200 || v.CleanupDays != 9 || v.Reclaimable != 8 || v.LastCleanup != nil {
		t.Errorf("only saved: %d %s", code, out)
	}
	if code, v, out := call(c.handleStorageSettings, "POST", "", `{"cleanup_days":11,"run":true}`); code != 200 || v.LastFreed != 0 || v.LastTasks != 0 || v.LastCleanup == nil {
		t.Errorf("nothing that old: %d %s", code, out)
	}
	if _, v, _ := call(c.handleStorageSettings, "POST", "", `{"cleanup_days":0,"run":true}`); v.LastFreed != 0 || !there(filepath.Join(tk.dir, "rounds/1/a")) {
		t.Error("cleaned with 0 days, which means never")
	}
	if code, v, out := call(c.handleStorageSettings, "POST", "", `{"cleanup_days":9,"cleanup_builds":true,"run":true}`); code != 200 || v.LastFreed != 11 || v.LastTasks != 1 || !v.CleanupBuilds || v.Reclaimable != 0 {
		t.Errorf("cleaned: %d %s", code, out)
	}
	var kept struct {
		Days   int  `json:"cleanup_days"`
		Builds bool `json:"cleanup_builds"`
	}
	b, _ := os.ReadFile(filepath.Join(c.dataDir, "settings.json"))
	if json.Unmarshal(b, &kept); kept.Days != 9 || !kept.Builds {
		t.Errorf("on disk: %s", b)
	}
}

func TestDiskWarningTurnsOnAndOff(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	// Tests that ran before in this process may have left saves that failed: drop them, and one that works ends the count.
	forgetUnsaved(filepath.Dir(filepath.Dir(c.dataDir)))
	if err := writeFileAtomic(filepath.Join(c.dataDir, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := c.diskWarning(); s != "" {
		t.Errorf("without trouble: %q", s)
	}
	c.storage.low = true
	if s := c.diskWarning(); !strings.Contains(s, "Settings → Storage and backup") {
		t.Errorf("low: %q", s)
	}
	free, total := diskFree(c.dataDir), diskTotal(c.dataDir)
	c.checkDisk()
	if c.storage.low == diskRecovered(free, total) {
		t.Errorf("after a check: low is %v", c.storage.low)
	}
}

func TestProjectFileCountIsKeptForAWhile(t *testing.T) {
	dir := t.TempDir()
	writeAt(t, filepath.Join(dir, "a"), "")
	writeAt(t, filepath.Join(dir, "sub", "b"), "")
	writeAt(t, filepath.Join(dir, ".git", "c"), "")
	if n := countRepoFiles(dir); n != 2 {
		t.Fatalf("%d files", n)
	}
	writeAt(t, filepath.Join(dir, "d"), "")
	if n := countRepoFiles(dir); n != 2 {
		t.Errorf("counted again at once: %d", n)
	}
	repoCounts.mu.Lock()
	repoCounts.m[dir] = repoCount{2, time.Now().Add(-repoCountTTL)}
	repoCounts.mu.Unlock()
	if n := countRepoFiles(dir); n != 3 {
		t.Errorf("an old count was used: %d", n)
	}
}

// ---------- screenshots ----------

func TestPreviewOfAnApp(t *testing.T) {
	png := string([]byte("\x89PNG\r\n\x1a\n1234"))
	var res JobResult
	var onJob func() JobResult
	c, tk, node := buildRig(t, func(JobDispatch, ExecSpec) JobResult {
		if onJob != nil {
			return onJob()
		}
		return res
	})
	c.nodes["lin"].Hello.Tools = []ToolInfo{{Name: "chromium", Cmd: "chromium"}}
	plan := &Plan{PreviewCommand: "python3 app.py", PreviewURL: "http://127.0.0.1:5000/"}
	targets := previewTargets(tk, plan)
	if len(targets) != 1 || targets[0].Cmd != "python3 app.py" || targets[0].URL != plan.PreviewURL {
		t.Fatalf("targets: %+v", targets)
	}
	res = execDone(ExecOutput{}, inlineFile("shot-desktop.png", []byte(png)), inlineFile("shot-phone.png", []byte(png)))
	shots, err := c.renderShots(t.Context(), tk, targets)
	if err != nil || len(shots) != 1 || shots[0].Page != plan.PreviewURL || textAt(filepath.Join(tk.shotsDir(), shots[0].Desktop)) != png || textAt(filepath.Join(tk.shotsDir(), shots[0].Phone)) != png || shots[0].Desktop == shots[0].Phone {
		t.Fatalf("shots: %+v %v", shots, err)
	}
	job, spec := node.last(t)
	if a := spec.Argv; a[4] != "chromium" || a[5] != "python3 app.py" || a[6] != plan.PreviewURL || !strings.HasPrefix(a[7], "--proxy-pac-url") || len(job.Collect) != 2 {
		t.Errorf("command: %q, collects %v", spec.Argv, job.Collect)
	}
	if s := c.appBroken(t.Context(), tk, plan); s != "" {
		t.Errorf("it works: %q", s)
	}
	// It does not start because of its own code: that is worth a fix round. A missing module on the node is not.
	res = execDone(ExecOutput{ExitCode: 97, StderrTail: "nothing answers\n" + strings.Repeat("x", 3000) + "\nKeyError: 'port'\n"})
	if s := c.appBroken(t.Context(), tk, plan); !strings.Contains(s, "`python3 app.py`") || !strings.Contains(s, "KeyError: 'port'") || strings.Contains(s, "nothing answers") {
		t.Errorf("broken: %.200q", s)
	}
	if _, err := c.renderShots(t.Context(), tk, targets); err == nil || !strings.Contains(err.Error(), "did not start") {
		t.Errorf("broken: %v", err)
	}
	res = execDone(ExecOutput{ExitCode: 97, StderrTail: "nothing answers\nModuleNotFoundError: flask"})
	if s := c.appBroken(t.Context(), tk, plan); s != "" {
		t.Errorf("not its fault: %q", s)
	}
	res = execDone(ExecOutput{ExitCode: 1, StderrTail: "chrome crashed\nmore"})
	if _, err := c.renderShots(t.Context(), tk, targets); err == nil || !strings.Contains(err.Error(), "the browser failed on lin (exit 1): chrome crashed") {
		t.Errorf("browser: %v", err)
	}
	noise := "[1:2:ERROR:dbus/bus.cc:405] Failed to connect to the bus: x\n"
	for tail, want := range map[string]string{noise: "it did not say why", noise + "odd\n[1:2:FATAL:zygote.cc:1] no memory\nmore": "[1:2:FATAL:zygote.cc:1] no memory", noise + "odd": "odd"} {
		if got := browserFailed("n1", &ExecOutput{ExitCode: 134, StderrTail: tail}).Error(); got != "the browser failed on n1 (exit 134): "+want {
			t.Errorf("%q", got)
		}
	}
	// A page's screenshot: a browser that crashed once is asked once more, one that keeps crashing is not.
	crashes, calls := 1, 0
	onJob = func() JobResult {
		if calls++; calls <= crashes {
			return execDone(ExecOutput{ExitCode: 134, StderrTail: noise})
		}
		return execDone(ExecOutput{}, inlineFile("shot-desktop.png", []byte(png)), inlineFile("shot-phone.png", []byte(png)))
	}
	page := []shotTarget{{Label: "index.html", Page: "index.html"}}
	if shots, err := c.renderShots(t.Context(), tk, page); err != nil || len(shots) != 1 || calls != 3 {
		t.Errorf("one crash: %+v %v after %d jobs", shots, err, calls)
	}
	crashes, calls = 9, 0
	if _, err := c.renderShots(t.Context(), tk, page); err == nil || !strings.Contains(err.Error(), "exit 134") || calls != 2 {
		t.Errorf("it keeps crashing: %v after %d jobs", err, calls)
	}
	onJob = nil
	if s := c.appBroken(t.Context(), tk, &Plan{PreviewPage: "index.html"}); s != "" {
		t.Errorf("a page is no program: %q", s)
	}
	c.nodes["lin"].Hello.Shell = "powershell"
	if _, err := c.renderShots(t.Context(), tk, targets); err == nil || !strings.Contains(err.Error(), "Linux or macOS") {
		t.Errorf("Windows: %v", err)
	}
	c.nodes["lin"].Hello.SandboxLayers = nil
	tk.Owner = "u1"
	if _, err := c.renderShots(t.Context(), tk, targets); err == nil || !strings.Contains(err.Error(), "allow it per node") {
		t.Errorf("a plain user: %v", err)
	}
	if appFault(appNoStart{"nothing answers"}, "go run .") != "" || appFault(appNoStart{"nothing answers\npanic"}, "go run .") == "" || appFault(appNoStart{"nothing answers"}, "./app") == "" {
		t.Error("a program that may still be compiling")
	}
}

func TestPickAVariantStartsTheBuild(t *testing.T) {
	c, _ := runCtl(t)
	c.tasks, c.projects = map[string]*Task{}, map[string]*Project{"p1": {ID: "p1"}}
	tk := gapTask(t, c, c.projects["p1"], "task_m", adminID, "done")
	t.Cleanup(tk.flush)
	retireTasksAtCleanup(t, c)
	tk.Mockup, tk.Plan = true, &Plan{Mockup: true}
	shots := func(p string) []Shot { return []Shot{{Page: p}} }
	tk.Messages = []TaskMessage{{ID: "m1", Kind: "mockup", Shots: shots("mockups/older.html")}, {ID: "m2", Kind: "mockup", Shots: append(shots("mockups/a.html"), Shot{Page: "mockups/b.html"})}, {ID: "m3", Kind: "event"}}
	pick := func(id, body string) int {
		r := httptest.NewRequest("POST", "/x", strings.NewReader(body))
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		c.handlePickVariant(w, r)
		return w.Code
	}
	if a, b, d := pick("no", `{}`), pick("task_m", `{`), pick("task_m", `{"page":"mockups/older.html"}`); a != 404 || b != 400 || d != 409 {
		t.Errorf("refused with %d %d %d", a, b, d)
	}
	if code := pick("task_m", `{"page":"mockups/a.html"}`); code != 200 {
		t.Fatalf("pick: %d", code)
	}
	tk.mu.Lock()
	round, mock := tk.Round, tk.Mockup
	var said string
	for _, m := range tk.Messages {
		said += m.Text + "\n"
	}
	tk.mu.Unlock()
	if mock || round != 2 || !strings.Contains(said, "from the mockup mockups/a.html") || !strings.Contains(said, "Prompt of task_m") {
		t.Errorf("round %d, mockup %v, said %q", round, mock, said)
	}
	if pick("task_m", `{"page":"mockups/b.html"}`) != 409 {
		t.Error("a second pick was taken")
	}
}

// The count on a project's card is that of its file list, which leaves links out.
func TestFileCountLeavesOutLinks(t *testing.T) {
	dir := t.TempDir()
	writeAt(t, filepath.Join(dir, "a.txt"), "a")
	if err := os.Symlink("a.txt", filepath.Join(dir, "b.txt")); err != nil {
		t.Skip(err)
	}
	if n := countRepoFiles(dir); n != 1 || n != len(listRepo(dir)) {
		t.Errorf("%d", n)
	}
}

// "./gradlew test" needs the file to be executable where it runs, whichever way it got there.
func TestScriptsStayExecutableOnTheNode(t *testing.T) {
	if !unixModes() {
		t.Skip("no execute bits here")
	}
	repo := t.TempDir()
	put := func(name string, mode os.FileMode, body string) {
		if err := errors.Join(os.WriteFile(filepath.Join(repo, name), []byte(body), 0o600), os.Chmod(filepath.Join(repo, name), mode)); err != nil {
			t.Fatal(err)
		}
	}
	put("gradlew", 0o755, "#!/bin/sh\n")
	put("plain.txt", 0o644, "x")
	odd := os.FileMode(0o711)
	if probe := filepath.Join(t.TempDir(), "p"); os.WriteFile(probe, nil, 0o600) == nil && os.Chmod(probe, os.ModeSetuid|odd) == nil {
		odd |= os.ModeSetuid // Outpost's own sandbox refuses this bit
	}
	put("odd", odd, "x")
	check := func(how, dir string) {
		t.Helper()
		for name, want := range map[string]os.FileMode{"gradlew": 0o755, "plain.txt": 0o644, "odd": 0o755} {
			if st, err := os.Stat(filepath.Join(dir, name)); err != nil || st.Mode()&0o111 != want&0o111 || st.Mode()&os.ModeSetuid != 0 {
				t.Errorf("%s: %s is %v, %v", how, name, st, err)
			}
		}
	}
	in, _, _ := repoJobInputs(repo)
	dir := t.TempDir()
	if e := (&Node{}).writeInputs(t.Context(), dir, "j", in); e != nil {
		t.Fatal(e)
	}
	check("in the message", dir)

	srcs := map[string]string{}
	for i := range in {
		srcs[in[i].Path] = filepath.Join(repo, in[i].Path)
	}
	pack := filepath.Join(t.TempDir(), "p.tar.gz")
	if err := writePack(t.Context(), pack, in, srcs); err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	if _, e := unpackInputs(dir, pack, 1<<20); e != nil {
		t.Fatal(e)
	}
	check("in the archive", dir)

	// Out as a zip, and in again with a new task.
	z := filepath.Join(t.TempDir(), "r.zip")
	if err := zipDir(repo, z); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(z)
	dir = t.TempDir()
	if _, err := unpackAttachedZip(data, dir); err != nil {
		t.Fatal(err)
	}
	check("attached", dir)
	dir = t.TempDir()
	if err := unzipReader(bytes.NewReader(data), int64(len(data)), dir); err != nil {
		t.Fatal(err)
	}
	check("unzipped by the command line", dir)
}
