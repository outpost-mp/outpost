package main

// Run code in chat (gap list item 9). A chat with "Run code" on gives the
// answering model a run_code tool: Python, Go or a shell script, sent as an
// exec job to a node that allows commands, in the same sandbox as task tests
// (no network in strict mode), with a short time limit. The chat's documents
// are in files/ next to the script; whatever the script writes to out/ comes
// back and is kept with the chat (<chat>-runs/), shown under the answer.
// Nodes keep nothing: the job's work folder is deleted as for any exec job.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// CodeRun is one run_code call, kept on the answer that made it.
type CodeRun struct {
	ID     string    `json:"id"`
	Lang   string    `json:"lang"`
	Code   string    `json:"code"`
	Node   string    `json:"node,omitempty"`
	Exit   int       `json:"exit"`
	Stdout string    `json:"stdout,omitempty"`
	Stderr string    `json:"stderr,omitempty"`
	Error  string    `json:"error,omitempty"` // the run did not happen or did not finish
	Files  []RunFile `json:"files,omitempty"`
	Ms     int64     `json:"ms"`
}

// RunFile is a file the code wrote to out/.
type RunFile struct {
	Name  string `json:"name"`
	File  string `json:"file"` // stored name in <chat>-runs/
	Bytes int64  `json:"bytes"`
	// Lost is what the document it was made from holds and this one does not (chat_run_files.go).
	Lost []string `json:"lost,omitempty"`
	// Totals are sums in it that an edit left as they were (officetotal.go).
	Totals []string `json:"totals,omitempty"`
	// Broken is a file Word, Excel or PowerPoint would call damaged (officecheck.go).
	Broken bool `json:"broken,omitempty"`
}

var chatRunTimeout = 60 * time.Second

const (
	maxRunCode     = 60000   // characters of code in one call
	maxRunsPerTurn = 6       // run_code calls in one answer
	runOutCap      = 6000    // stdout/stderr characters the model sees
	maxRunFile     = 8 << 20 // a returned file larger than this is left out
	maxRunFiles    = 12
)

// runLangs maps the tool's language to the toolchain name and the file it is written to.
var runLangs = map[string]struct{ tool, file string }{
	"python": {"python", "main.py"},
	"go":     {"go", "main.go"},
	"sh":     {"", "main.sh"},
}

func (ch *Chat) runsDir() string { return filepath.Join(ch.dir, ch.ID+"-runs") }

// codeRunner runs one answer's run_code calls.
type codeRunner struct {
	c      *Controller
	ch     *Chat
	inputs []FileEntry // the chat's documents, under files/
	names  []string    // their paths, for the tool description
	onRun  func(node string)
	mu     sync.Mutex
	runs   []CodeRun
	// carry holds the files earlier runs of this answer wrote to out/, put back in out/ for the next run, so a
	// program can open what the one before it wrote (lab run 5: models expected that). At most maxRunCarry bytes.
	carry      map[string][]byte
	carryBytes int
	// skillIn are the extra files of the skills this answer loaded, under skills/<name>/, so a program can
	// import a skill's script (office.py) instead of copying it into the code (set before each run).
	skillIn []FileEntry
	// noWeb keeps the web tools out of the run toolset: set for a chat an MCP tool started (chatAnswer).
	noWeb bool
	// stub (tests) runs the code instead of a node: Python only, on node "stub".
	stub func(lang, code string) (*ExecOutput, map[string][]byte, error)
	// confinedOnly: this answer holds text from outside (a web page, a search), so programs only run on a
	// node whose sandbox confines files, as for a plain user's work (set by chatWithToolset).
	confinedOnly bool
	// auto: Run code is on by default, not because the owner switched it on (Chat.RunCodeAuto). Nobody chose
	// to let this chat's model run programs, and what it reads (an attached document, a picture, a
	// connector) can steer it, so its programs only ever run on a node whose sandbox confines them.
	auto bool
	codeTries
	chatFiles
}

// quiet reports whether Run code was switched on by default rather than by the owner, so a missing node
// or a model that cannot call tools says nothing under the answer.
func (r *codeRunner) quiet() bool {
	if r.ch == nil {
		return false
	}
	r.ch.mu.Lock()
	defer r.ch.mu.Unlock()
	return r.ch.RunCodeAuto
}

// setOutside marks that the answer holds outside text from now on.
func (r *codeRunner) setOutside() {
	r.mu.Lock()
	r.confinedOnly = true
	r.mu.Unlock()
}

// maxRunOrigTotal caps the uploaded files one answer's runs get as they are; past it, files go as text
// only. All inputs travel inline in one job message, so this keeps it well under the node's read limit.
const maxRunOrigTotal = 32 << 20

// maxRunCarry caps the out/ files carried from one run to the next within an answer.
const maxRunCarry = 16 << 20

// newCodeRunner returns nil when the chat does not run code.
func (c *Controller) newCodeRunner(ch *Chat, onRun func(string)) *codeRunner {
	ch.mu.Lock()
	if !ch.RunCode {
		ch.mu.Unlock()
		return nil
	}
	r := &codeRunner{c: c, ch: ch, onRun: onRun, auto: ch.RunCodeAuto, confinedOnly: ch.RunCodeAuto}
	var docs []DocInfo
	for _, m := range ch.Messages {
		docs = append(docs, m.Docs...)
		for _, d := range m.Docs {
			if d.Orig != "" && !strings.ContainsAny(d.Orig, `/\`) {
				r.addAttached(ch, d, strings.ReplaceAll(filepath.Base(d.Name), " ", "_"))
			}
		}
		for _, run := range m.Runs {
			r.addMade(ch, run)
			r.prior = append(r.prior, run)
		}
	}
	ch.mu.Unlock()
	// The files are read without the chat's lock: they are written once and never changed.
	used := map[string]bool{}
	origLeft := int64(maxRunOrigTotal)
	for i := len(docs) - 1; i >= 0; i-- { // newest first, so the newest files keep their originals when the cap is reached
		d := docs[i]
		var ins []FileEntry
		var names []string
		add := func(name string, data []byte) {
			used[name] = true
			ins, names = append(ins, inlineEntry(name, data)), append(names, name)
		}
		base := "files/" + strings.ReplaceAll(filepath.Base(d.Name), " ", "_")
		textToo := true
		// The uploaded file itself, so code can edit a Word, Excel or CSV file in place (kept since 2026-12-12).
		if !used[base] && d.Orig != "" && !strings.ContainsAny(d.Orig, `/\`) {
			if st, err := os.Stat(filepath.Join(ch.docsDir(), d.Orig)); err == nil && st.Size() <= origLeft {
				if orig := ch.docOrig(d); orig != nil {
					origLeft -= int64(len(orig))
					add(base, orig)
					textToo = d.Kind != "csv" && d.Kind != "text" // otherwise its text is the file
				}
			}
		}
		name := base
		if d.Kind != "csv" && d.Kind != "text" || used[name] {
			name += ".txt"
		}
		if textToo && !used[name] && d.File != "" {
			if text := ch.docText(d); !strings.HasPrefix(text, "(the text of this document") {
				add(name, []byte(text))
			}
		}
		// Kept in the order the files were sent.
		r.inputs, r.names = append(ins, r.inputs...), append(names, r.names...)
	}
	r.room = min(maxRunCarry, int(origLeft))
	return r
}

func inlineEntry(name string, data []byte) FileEntry {
	return FileEntry{Path: name, SHA256: sha256Hex(data), Bytes: int64(len(data)), Mode: "0644", InlineB64: base64.StdEncoding.EncodeToString(data)}
}

// langs lists the languages some online exec node can run now, and where.
func (r *codeRunner) langs() map[string][]string {
	out := map[string][]string{}
	if r.stub != nil {
		return map[string][]string{"python": {"stub"}}
	}
	execs := r.c.execNodes()
	if r.ch != nil {
		execs = r.c.execNodesForOwner(r.ch.Owner)
	}
	if r.auto {
		execs = r.c.confinedNodes(execs)
	}
	for _, id := range execs {
		tools, known := r.c.nodeTools(id)
		for lang, l := range runLangs {
			switch {
			case l.tool == "" && r.c.nodeShell(id) == shellSh:
				out[lang] = append(out[lang], id)
			case l.tool != "" && known && hasTool(tools, l.tool):
				out[lang] = append(out[lang], id)
			}
		}
	}
	return out
}

func langList(m map[string][]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// tool is the run_code definition for the languages available now; ok is false when none is.
func (r *codeRunner) tool() (agentTool, bool) {
	langs := langList(r.langs())
	if len(langs) == 0 {
		return agentTool{}, false
	}
	desc := fmt.Sprintf("Run a short program on a cluster machine and get its output. Languages available now: %s. "+
		"Use it to compute, check or test something instead of guessing, or to make a chart or a file, and for any exact data (hex or binary such as an EDID, checksums, hashes, encodings, conversions). "+
		"The program runs in an empty folder with a %d-second limit and, where the machine's sandbox can turn it off, no network; print results to stdout. "+
		"Write files the user should get (charts as PNG or SVG, CSV, text) into the out/ folder; files written there are in out/ again for later runs in this chat. "+
		"Go: a single main package file. Python: only the standard library and what the machine has installed; to start Python from inside a program use sys.executable (there may be no \"python\" command).",
		strings.Join(langs, ", "), int(chatRunTimeout.Seconds()))
	if r.stub == nil && len(r.c.pyLibsFirstOnly(r.langs()["python"])) > 0 {
		desc += " In Python, openpyxl (Excel) and python-docx (Word, imported as docx) are installed: use them for .xlsx and .docx files instead of building the zip by hand."
	}
	if len(r.names) > 0 {
		desc += " The user's attached files are at: " + strings.Join(r.names, ", ") + " (a name ending in .txt is the text Outpost read from the file of the same name; to change a file, write its new version to out/, by editing it or by building it again)."
	}
	return agentTool{Name: "run_code", Description: desc, Params: objSchema([]string{"language", "code"}, map[string]any{
		"language": map[string]any{"type": "string", "enum": langs, "description": "the language of the code"},
		"code":     str("the whole program"),
	})}, true
}

// run executes one call and returns the text the model sees.
func (r *codeRunner) run(ctx context.Context, argsJSON string) string {
	var args struct {
		Language string `json:"language"`
		Code     string `json:"code"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "Error: the arguments were not valid JSON."
	}
	r.mu.Lock()
	n := len(r.runs)
	r.mu.Unlock()
	if n >= maxRunsPerTurn {
		return fmt.Sprintf("Error: at most %d programs run per answer. Answer with what you have.", maxRunsPerTurn)
	}
	lang := strings.ToLower(strings.TrimSpace(args.Language))
	switch lang {
	case "python3", "py":
		lang = "python"
	case "bash", "shell":
		lang = "sh"
	case "golang":
		lang = "go"
	}
	l, ok := runLangs[lang]
	if !ok {
		return "Error: language must be one of python, go or sh."
	}
	if strings.TrimSpace(args.Code) == "" || len(args.Code) > maxRunCode {
		return fmt.Sprintf("Error: the code must be between 1 and %d characters.", maxRunCode)
	}
	if text, ok := r.replay(lang, args.Code); ok {
		return text
	}
	run := CodeRun{ID: newID("run"), Lang: lang, Code: args.Code}
	start := time.Now()
	text := r.exec(ctx, &run, l.tool, l.file)
	run.Ms = time.Since(start).Milliseconds()
	r.mu.Lock()
	r.runs = append(r.runs, run)
	r.ranLocked(run, text)
	r.mu.Unlock()
	return text
}

func (r *codeRunner) exec(ctx context.Context, run *CodeRun, tool, file string) string {
	nodes := r.langs()[run.Lang]
	r.mu.Lock()
	confined := r.confinedOnly
	r.mu.Unlock()
	if confined && r.stub == nil {
		nodes = r.c.confinedNodes(nodes)
	}
	if len(nodes) == 0 {
		run.Error = "No node that allows commands can run " + run.Lang + " right now."
		switch {
		case r.auto:
			run.Error = "Run code is on by default in this chat, so programs only run on a node whose sandbox confines files (Linux), and none is available now. Switch Run code on for this chat yourself to use your other nodes."
		case confined:
			run.Error = "This answer holds text from the web, so programs only run on a node whose sandbox confines files (Linux), and none is available."
		}
		return "Error: " + run.Error + " Answer without running it, and say so."
	}
	if r.stub != nil {
		run.Node = "stub"
		out, files, err := r.stub(run.Lang, run.Code)
		if err != nil {
			run.Error = explainErr(err)
			return "Error: the program did not finish on stub: " + run.Error
		}
		var res JobResult
		for name, data := range files {
			res.Files = append(res.Files, FileEntry{Path: "out/" + name, Bytes: int64(len(data)), InlineB64: base64.StdEncoding.EncodeToString(data)})
		}
		return r.report(run, out, &res, "")
	}
	if tool == "python" {
		nodes = r.c.pyLibsFirst(nodes)
	}
	node := r.c.leastBusy(nodes)
	run.Node = r.c.nodeLabel(node)
	var argv []string
	if tool == "" {
		argv = []string{"sh", file}
	} else {
		tools, _ := r.c.nodeTools(node)
		var bin string
		for _, t := range tools {
			if t.Name == tool {
				bin = firstNonEmpty(t.Path, t.Cmd)
			}
		}
		if tool == "go" {
			argv = []string{bin, "run", file}
		} else {
			argv = []string{bin, file}
		}
	}
	if r.onRun != nil {
		r.onRun(run.Node)
	}
	inputs := r.runInputs(file, run.Code)
	// The network stays closed unless the chat's owner opened it for this chat (ownnet.go), and even then
	// not for an answer that holds text from outside, which could have told the model what to send where.
	runJob := r.c.runExecJobFilesNoNet
	r.mu.Lock()
	confinedRun := r.confinedOnly
	r.mu.Unlock()
	if !confinedRun && r.c.chatNetOpen(r.ch) {
		runJob = r.c.runExecJobFilesNet
		markActed(ctx) // with the network open it may change something elsewhere: no second try on its own
	}
	out, res, err := runJob(ctx, node, argv, inputs, nil, []string{"out/*"}, "Chat: run "+run.Lang, chatRunTimeout)
	if err != nil {
		r.c.releaseJobFiles(node, res)
		run.Error = explainErr(err)
		if (res != nil && res.Status == "timed_out") || strings.Contains(err.Error(), "timeout") || strings.Contains(err.Error(), "timed out") {
			run.Error = fmt.Sprintf("Stopped after the %d-second limit.", int(chatRunTimeout.Seconds()))
		}
		if out != nil { // what it printed until then says where it was
			run.Stdout, run.Stderr = clipTail(out.StdoutTail, 20000), clipTail(out.StderrTail, 20000)
		}
		return "Error: the program did not finish on " + run.Node + ": " + run.Error + printedBefore(out, runOutCap)
	}
	r.fetchRunFiles(ctx, node, res)
	return r.report(run, out, res, node)
}

var (
	runFetchDial = 5 * time.Second // to reach the node's file server at all
	runFetchMax  = time.Minute     // for all of a run's files: somebody waits for the answer
)

// fetchRunFiles gets the files that are too big for the job's own message (over 1 MiB), up to the size a chat keeps.
// One that is here already is not fetched again. One that cannot be fetched stays marked as it was, and report says so.
func (r *codeRunner) fetchRunFiles(ctx context.Context, node string, res *JobResult) {
	var big []FileEntry
	blobs := *res // releaseJobFiles looks for what came as a blob
	blobs.Files = slices.Clone(res.Files)
	at := map[string]int{} // path: its place in res.Files. The node chose that list, so nothing in it is taken twice.
	for i, f := range res.Files {
		if !f.Blob || f.Bytes > maxRunFile || len(at) >= maxRunFiles {
			continue
		}
		if _, twice := at[f.Path]; twice {
			continue
		}
		at[f.Path] = i
		if data := r.held(runFileName(path.Base(f.Path)), f); data != nil {
			res.Files[i].Blob, res.Files[i].InlineB64 = false, base64.StdEncoding.EncodeToString(data)
			continue
		}
		big = append(big, f)
	}
	if len(big) == 0 {
		r.c.releaseJobFiles(node, &blobs) // nothing more is taken from the node
		return
	}
	failed := func(err error) { log.Printf("chat: the files of a program were not fetched: %v", explainErr(err)) }
	peer, _, err := r.c.peerFor(node)
	if err != nil {
		failed(err)
		return
	}
	conn, err := net.DialTimeout("tcp", peer.Addr, runFetchDial) // a fetch tries a closed port for a minute and a half
	if err != nil {
		failed(err)
		return
	}
	conn.Close()
	tmp, err := os.MkdirTemp(r.c.dataDir, ".inputs-run-") // dropOldPacks removes it after a crash
	if err != nil {
		failed(err)
		return
	}
	defer os.RemoveAll(tmp)
	ctx, cancel := context.WithTimeout(ctx, runFetchMax)
	defer cancel()
	if _, err := r.c.fetchJobFiles(ctx, node, res.JobID, big, tmp, nil); err != nil {
		failed(err)
	}
	for _, f := range big {
		p, err := safeJoin(tmp, f.Path)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue // not fetched: it stays marked
		}
		i := at[f.Path]
		res.Files[i].Blob, res.Files[i].InlineB64 = false, base64.StdEncoding.EncodeToString(data)
	}
}

// held is a file of an earlier run when the one the node has is the same, nil otherwise.
func (r *codeRunner) held(name string, f FileEntry) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadMade()
	for _, data := range [][]byte{r.carry[name], r.made[name]} {
		if data != nil && int64(len(data)) == f.Bytes && strings.EqualFold(sha256Hex(data), f.SHA256) {
			return data
		}
	}
	return nil
}

// report keeps the run's output and files and writes what the model sees.
func (r *codeRunner) report(run *CodeRun, out *ExecOutput, res *JobResult, node string) string {
	run.Exit, run.Stdout, run.Stderr = out.ExitCode, clipTail(out.StdoutTail, 20000), clipTail(out.StderrTail, 20000)
	var skipped, problems []string
	if res != nil {
		var blobs bool
		for _, f := range res.Files {
			// The name comes from a node: cleaned before it is used in a path (a backslash is a folder
			// separator when the controller runs on Windows) or shown.
			name := runFileName(path.Base(f.Path))
			if name == ".keep" {
				continue
			}
			if f.Blob || f.InlineB64 == "" && f.Bytes > 0 { // an empty file comes back inline, with nothing in it
				blobs = true
				why := " (too big to return)"
				if f.Blob && f.Bytes <= maxRunFile {
					why = " (over 1 MB, and the controller could not fetch it from the node within a minute: is the node's port 8444 open to it?)"
				}
				skipped = append(skipped, name+why)
				if r.held(name, f) == nil && r.drop(name) {
					problems = append(problems, notCarried(name))
				}
				continue
			}
			data, err := base64.StdEncoding.DecodeString(f.InlineB64)
			if err != nil || len(data) > maxRunFile || len(run.Files) >= maxRunFiles {
				skipped = append(skipped, name)
				f.Bytes, f.SHA256 = int64(len(data)), sha256Hex(data)
				if r.held(name, f) == nil && r.drop(name) {
					problems = append(problems, notCarried(name))
				}
				continue
			}
			r.mu.Lock()
			old := r.untouched(run, name, data)
			r.mu.Unlock()
			if old {
				continue
			}
			if !r.keep(name, data) {
				problems = append(problems, notCarried(name))
			}
			broken := officeFileProblem(name, data)
			if broken != "" {
				problems = append(problems, fmt.Sprintf("out/%s would not open properly in Word, Excel or PowerPoint: %s. Fix the program and write the file again.", name, broken))
			}
			lost, totals, tell := r.checkEdit(name, data)
			problems = append(problems, tell...)
			rf := RunFile{Name: name, File: run.ID + "-" + name, Bytes: int64(len(data)), Lost: lost, Totals: totals, Broken: broken != ""}
			if os.MkdirAll(r.ch.runsDir(), 0o700) == nil && writeFileAtomic(filepath.Join(r.ch.runsDir(), rf.File), data, 0o600) == nil {
				run.Files = append(run.Files, rf)
			}
		}
		if blobs && node != "" {
			r.c.releaseJobFiles(node, res)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Ran on %s. Exit code %d.\n", run.Node, run.Exit)
	if out.SandboxDenied {
		b.WriteString("The sandbox seems to have blocked something (no network, files only in the work folder). " + out.SandboxNote + "\n")
	}
	for _, p := range problems { // before the output, whose end is cut when the whole is too long
		b.WriteString("Problem: " + p + "\n")
	}
	if s := strings.TrimSpace(run.Stdout); s != "" {
		b.WriteString("stdout:\n" + clipTail(s, runOutCap) + "\n")
	} else {
		b.WriteString("(nothing on stdout)\n")
	}
	if s := strings.TrimSpace(run.Stderr); s != "" {
		b.WriteString("stderr:\n" + clipTail(s, runOutCap/2) + "\n")
	}
	if len(run.Files) > 0 {
		var names []string
		for _, f := range run.Files {
			names = append(names, fmt.Sprintf("out/%s (%s)", f.Name, humanBytes(f.Bytes)))
		}
		b.WriteString("Files returned to the user (shown under your answer): " + strings.Join(names, ", ") + ". They are in out/ again for your next run in this answer.\n")
	}
	if len(skipped) > 0 {
		b.WriteString("Not returned: " + strings.Join(skipped, ", ") + "\n")
	}
	return b.String()
}

// runInputs are one run's files: the program, out/ with what earlier runs of this answer wrote, and files/.
func (r *codeRunner) runInputs(file, code string) []FileEntry {
	inputs := append([]FileEntry{inlineEntry(file, []byte(code)), inlineEntry("out/.keep", nil)}, r.inputs...)
	r.mu.Lock()
	defer r.mu.Unlock()
	inputs = append(inputs, r.skillIn...)
	inputs = append(inputs, r.earlierFiles()...)
	names := make([]string, 0, len(r.carry))
	for name, data := range r.carry {
		if data != nil {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		inputs = append(inputs, inlineEntry("out/"+name, r.carry[name]))
	}
	return inputs
}

// setSkills sets the loaded skills' files for the next runs.
func (r *codeRunner) setSkills(in []FileEntry) {
	r.mu.Lock()
	r.skillIn = in
	r.mu.Unlock()
}

// keep remembers a file a run wrote to out/ for the answer's next runs (replacing an older one of the same name). It
// reports false for one there is no room for: the next run then gets no version of it, rather than the one before, which
// carry notes as a nil entry.
func (r *codeRunner) keep(name string, data []byte) bool {
	name = runFileName(name)
	if strings.HasPrefix(name, ".") {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	old := len(r.carry[name])
	if r.carryBytes-old+len(data) > maxRunCarry {
		r.dropLocked(name)
		return false
	}
	if r.carry == nil {
		r.carry = map[string][]byte{}
	}
	if data == nil {
		data = []byte{}
	}
	r.carry[name], r.carryBytes = data, r.carryBytes-old+len(data)
	return true
}

// drop forgets the version of a file that a run has replaced with one that is not carried on. It reports whether there
// was one.
func (r *codeRunner) drop(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dropLocked(name)
}

func (r *codeRunner) dropLocked(name string) bool {
	r.loadMade()
	if _, had := r.carry[name]; !had && r.made[name] == nil {
		return false
	}
	if r.carry == nil {
		r.carry = map[string][]byte{}
	}
	r.carryBytes -= len(r.carry[name])
	r.carry[name] = nil
	return true
}

func notCarried(name string) string {
	return fmt.Sprintf("out/%s is too large to carry on: it will not be in out/ for the next run.", name)
}

// runFileName makes the name of a file a program wrote safe to store and to send in a header. The name
// comes from a node: path.Base does not cut at a backslash, which is a folder separator when the
// controller runs on Windows, so everything but letters, digits, dots, dashes, underscores and spaces
// becomes an underscore.
func runFileName(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case r == '.' || r == '-' || r == '_' || r == ' ', unicode.IsLetter(r), unicode.IsDigit(r):
			return r
		}
		return '_'
	}, name)
	if r := []rune(name); len(r) > 100 {
		name = string(r[len(r)-100:]) // the end holds the extension
	}
	if strings.Trim(name, ". ") == "" {
		return "file"
	}
	return name
}

// clipTail keeps the end of s, where errors are.
func clipTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + strings.ToValidUTF8(s[len(s)-n:], "")
}

// leastBusy picks the node with the fewest running jobs; the first of ids on a tie.
func (c *Controller) leastBusy(ids []string) string { return c.leastBusyFrom(ids, 0) }

// leastBusyFrom is leastBusy with ids starting at number first (counted on past the end), so that the next round or
// call of the same work goes to another node when several are free.
func (c *Controller) leastBusyFrom(ids []string, first int) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	best, bestN := "", -1
	for i := range ids {
		id := ids[(first+i)%len(ids)]
		if n := c.runningLocked(id); bestN < 0 || n < bestN {
			best, bestN = id, n
		}
	}
	return best
}

// leastBusyWith is leastBusy among the nodes that report the tool.
func (c *Controller) leastBusyWith(ids []string, tool string) (string, ToolInfo, bool) {
	found := map[string]ToolInfo{}
	var have []string
	for _, id := range ids {
		tools, _ := c.nodeTools(id)
		if i := slices.IndexFunc(tools, func(t ToolInfo) bool { return t.Name == tool }); i >= 0 {
			found[id], have = tools[i], append(have, id)
		}
	}
	if len(have) == 0 {
		return "", ToolInfo{}, false
	}
	id := c.leastBusy(have)
	return id, found[id], true
}

func (r *codeRunner) done() []CodeRun {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return onlyNewest(slices.Clone(r.runs))
}

// runsSummaryHead starts the block later turns see of an answer's runs. A model sometimes copies it
// instead of calling run_code; chatWithToolset asks again then, and stripFakeRunSummary keeps a copy
// out of the answer.
const runsSummaryHead = "[Code run for this answer:"

// stripFakeRunSummary removes run summary blocks a model wrote into its own answer: the real summary
// is added to the history by Outpost, never shown, so one in the answer text is always a copy.
func stripFakeRunSummary(s string) string {
	out := s
	for {
		i := strings.Index(out, runsSummaryHead+"\n- ")
		if i < 0 {
			break
		}
		// The block is the header, then "- " lines (each run's output is on one line); it ends with the
		// first such line whose last character is "]". Anything else is not a copied block: keep it.
		lines := strings.Split(out[i:], "\n")
		end := -1
		for k := 1; k < len(lines); k++ {
			if !strings.HasPrefix(lines[k], "- ") {
				break
			}
			if strings.HasSuffix(strings.TrimRight(lines[k], " "), "]") && (k+1 == len(lines) || !strings.HasPrefix(lines[k+1], "- ")) {
				end = k
				break
			}
		}
		if end < 0 {
			break
		}
		out = strings.TrimSpace(strings.TrimSpace(out[:i]) + "\n\n" + strings.TrimSpace(strings.Join(lines[end+1:], "\n")))
	}
	if out == "" { // nothing but the copy: leave it rather than show an empty answer
		return s
	}
	return out
}

// runsSummary is what later turns see of an answer's runs.
func runsSummary(runs []CodeRun) string {
	if len(runs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n" + runsSummaryHead)
	for _, r := range runs {
		fmt.Fprintf(&b, "\n- %s on %s: ", r.Lang, firstNonEmpty(r.Node, "no node"))
		if r.Error != "" {
			b.WriteString(r.Error)
			continue
		}
		fmt.Fprintf(&b, "exit %d", r.Exit)
		if s := strings.TrimSpace(r.Stdout); s != "" {
			b.WriteString(", output: " + strings.ReplaceAll(clipTail(s, 300), "\n", " / "))
		}
		for _, f := range r.Files {
			b.WriteString(", wrote out/" + f.Name)
		}
	}
	b.WriteString("]")
	return b.String()
}

// handleChatRunCode turns running code on or off for a chat.
func (c *Controller) handleChatRunCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		On bool `json:"on"`
	}
	ch := c.chatForChange(w, r, &req)
	if ch == nil {
		return
	}
	ch.mu.Lock()
	ch.RunCode, ch.RunCodeAuto = req.On, false
	ch.saveLocked()
	ch.mu.Unlock()
	taskLive.changed("chat_" + ch.ID)
	writeJSON(w, 200, map[string]any{"ok": true, "langs": c.runLangNames()})
}

// runLangNames lists what the cluster can run now, for the UI.
func (c *Controller) runLangNames() []string {
	return langList((&codeRunner{c: c}).langs())
}

// handleChatRunFile serves a file a run returned.
func (c *Controller) handleChatRunFile(w http.ResponseWriter, r *http.Request) {
	ch := c.getChat(r.PathValue("id"))
	if ch == nil {
		writeJSON(w, 404, map[string]string{"error": gone("chat")})
		return
	}
	name := filepath.Base(r.URL.Query().Get("file"))
	raw, err := os.ReadFile(filepath.Join(ch.runsDir(), name))
	if name == "." || name == "/" || err != nil {
		writeJSON(w, 404, map[string]string{"error": gone("file")})
		return
	}
	ext := strings.ToLower(path.Ext(name))
	ctype := map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".svg": "image/svg+xml"}[ext]
	if ctype == "" {
		ctype = "application/octet-stream"
		if t := mime.TypeByExtension(ext); strings.HasPrefix(t, "text/") || ext == ".csv" || ext == ".json" {
			ctype = "text/plain; charset=utf-8"
		}
	}
	if r.URL.Query().Get("download") != "" || ctype == "application/octet-stream" {
		_, own, _ := strings.Cut(name, "-")
		setDownload(w, firstNonEmpty(own, name))
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:")
	w.Write(raw)
}

// answerWithRun answers with the run_code tool (and web search when that is on).
// ran is false when the tools could not be used; note then says why, and the
// caller answers the usual way.
func (c *Controller) answerWithRun(ctx context.Context, infer inferFn, model string, hist []ChatMessage, ctxTok, maxOut int, run *codeRunner) (*InferenceOutput, string, bool, error) {
	quiet := run.quiet()
	say := func(s string) string {
		if quiet {
			return ""
		}
		return s
	}
	tool, ok := run.tool()
	if !ok {
		return nil, say("Code was not run: no online node that allows commands has Python or Go (or a POSIX shell)."), false, nil
	}
	if smallModel(model) {
		return nil, say("Code was not run: this model is too small to call tools reliably."), false, nil
	}
	out, st, err := c.chatWithToolset(ctx, infer, hist, ctxTok, maxOut, chatToolset{web: c.chatToolsOn() && !run.noWeb, run: run, runTool: tool})
	if errors.Is(err, errAgentUnsupported) {
		return nil, say("Code was not run: this model or its server cannot call tools."), false, nil
	}
	return out, st.note(), true, err
}

func joinNotes(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "" || strings.Contains(a, b):
		return a
	}
	return a + " " + b
}

// confinedNodes keeps the nodes whose sandbox confines commands to their own files and closes the network
// (Linux with Landlock); a web page must not get a program run anywhere else.
func (c *Controller) confinedNodes(ids []string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, id := range ids {
		if n := c.nodes[id]; n != nil && c.nodeConfinesLocked(n) {
			out = append(out, id)
		}
	}
	return out
}
