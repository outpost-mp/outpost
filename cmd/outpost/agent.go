package main

// Agent mode (roadmap row 18). A fixer or an investigating worker gets tools
// and works in a loop: read a failing test, open the file it points at, try a
// change, run again. The controller owns the loop and the project files; the
// model only sees tool results. `run` goes to an exec node (chosen with the
// toolchain inventory), and `ask_user` posts a question in the thread and
// pauses only the agent that asked.
//
// The same loop drives three kinds of backend: a node's llama-server (started
// with --jinja, OpenAI-style tool calls), the Claude API (tool_use blocks) and
// OpenRouter (OpenAI-style tool calls). llmRequest carries neutral messages and
// each backend converts them.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxAgentCalls = 30
	maxAgentTime  = 20 * time.Minute // active time; waiting for the user does not count
	// An investigation reports what it found and changes nothing: past this, small models only repeat themselves.
	maxInvestigateCalls = 12
	maxInvestigateTime  = 8 * time.Minute
	maxSameCalls        = 3               // the same call with nothing changed in between, before the agent is stopped
	agentRunLimit       = 5 * time.Minute // one `run` command that does not run the project's tests
	agentResultCap      = 24000           // characters of one tool result for cloud models
)

// errAgentUnsupported means the model or server refused tools, so the caller
// falls back to a single-shot request.
var errAgentUnsupported = errors.New("tool calling is not supported here: pick a model that can use tools")

// ---------- neutral and wire types ----------

// openAIMessages converts neutral messages to the OpenAI chat format.
func openAIMessages(msgs []agentMsg) []ChatMessage {
	var out []ChatMessage
	for _, m := range msgs {
		switch m.Role {
		case "assistant":
			out = append(out, ChatMessage{Role: "assistant", Content: m.Text, ToolCalls: wireCalls(m.Calls)})
		case "tool":
			out = append(out, ChatMessage{Role: "tool", Content: m.Text, ToolCallID: m.CallID})
		default:
			out = append(out, ChatMessage{Role: "user", Content: m.Text})
		}
	}
	return out
}

// toolsUnsupported recognises the errors servers give when they cannot do
// tool calling, so the fixer falls back to a single-shot request.
func toolsUnsupported(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "jinja") || (strings.Contains(s, "tool") && (strings.Contains(s, "support") || strings.Contains(s, "400")))
}

// errAgentToolParse means the model kept producing tool calls whose JSON was
// cut off or malformed, even after retries. Callers fall back to a plain
// request that asks for file blocks instead of tool calls.
var errAgentToolParse = errors.New("the model's tool calls were cut off or malformed: try again, or use a bigger model or one marked as able to use tools")

// maxToolParseRetries is how many times a step is repeated, with a note to the
// model, after llama-server rejects a tool call's JSON.
const maxToolParseRetries = 2

// toolCallParseError recognises llama-server's 500 when the model's tool call
// arguments are not valid JSON. That almost always means the output hit the
// token limit in the middle of a long write_file.
func toolCallParseError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "failed to parse tool call") || (strings.Contains(s, "parse_error") && strings.Contains(s, "tool")) || droppedToolCall(err)
}

// droppedToolCall recognises llama-server's "Invalid diff: now finding less tool calls!": it saw a call begin, and could not
// read the finished one. No tool of that answer has run, because calls run only once the whole answer is there. Unlike other
// calls that cannot be read, a first one says that the model does call tools, so it is asked again.
func droppedToolCall(err error) bool {
	return err != nil && strings.Contains(err.Error(), invalidDiff) && strings.Contains(err.Error(), "tool call")
}

const toolParseNote = "Your last tool call could not be read: its JSON was cut off or badly escaped, so nothing was done. Keep each tool call short. To change part of a file, use edit_file with just the lines you change. For a new long file, call write_file with only the first part (about 60 lines), then add the rest with append_file in several calls. Avoid long single-line strings. Try again now."

// ---------- tools ----------

func objSchema(required []string, props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": required}
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

var (
	toolReadFile = agentTool{Name: "read_file", Description: "Returns the text of one project file. Use when: you know the path and need its content (start_line and end_line read part of a big file). Not for: finding which file has something (use search) or seeing what exists (use list_files).",
		Params: objSchema([]string{"path"}, map[string]any{"path": str("path relative to the project root, e.g. src/app.go"),
			"start_line": map[string]any{"type": "integer", "description": "first line to return (1-based, optional)"},
			"end_line":   map[string]any{"type": "integer", "description": "last line to return (optional)"}})}
	toolListFiles = agentTool{Name: "list_files", Description: "Returns the project's files with their sizes. Use when: you need to see what exists or a file's exact path. Not for: reading content (use read_file) or finding text (use search).",
		Params: objSchema(nil, map[string]any{"dir": str("directory relative to the project root, e.g. src (optional)")})}
	toolSearch = agentTool{Name: "search", Description: "Returns file:line: text for every match of a regular expression or plain text. Use when: you need to find where a name or phrase is used. Not for: reading a whole file (use read_file).",
		Params: objSchema([]string{"pattern"}, map[string]any{"pattern": str("regular expression or plain text, e.g. func handle"), "dir": str("limit to this directory (optional)")})}
	toolSearchDocs = agentTool{Name: "search_docs", Description: "Search the project's own documents (the searchable files kept with the project: specs, manuals, notes) and return the best matching passages with their file names. Use it for questions the code cannot answer.",
		Params: objSchema([]string{"query"}, map[string]any{"query": str("what to look for, in plain words")})}
	toolWriteFile = agentTool{Name: "write_file", Description: "Create a project file, or replace one with its complete new content. To change part of an existing file use edit_file instead: it is much faster and cannot lose the rest of the file. A rewrite that would cut a big file to less than half its size is refused unless shrink is true.",
		Params: objSchema([]string{"path", "content"}, map[string]any{"path": str("path relative to the project root"), "content": str("the complete file content"),
			"shrink": map[string]any{"type": "boolean", "description": "set true only when the file really should get much smaller (optional)"}})}
	toolEditFile = agentTool{Name: "edit_file", Description: "Change part of an existing project file: replace old_text with new_text. Use when: you change a few lines of a file that exists (read it first). Not for: new files or complete rewrites (use write_file). old_text must be copied exactly from read_file, with its spaces and indentation, and must match exactly one place in the file: include a line or two around the change to make it unique.",
		Params: objSchema([]string{"path", "old_text", "new_text"}, map[string]any{"path": str("path relative to the project root"), "old_text": str("the exact existing text to replace (must occur once)"), "new_text": str("the text that takes its place")})}
	toolAppendFile = agentTool{Name: "append_file", Description: "Add text to the end of a project file (created if missing). Use it to write a long file in several short calls: write_file the first part, then append_file the rest in order.",
		Params: objSchema([]string{"path", "content"}, map[string]any{"path": str("path relative to the project root"), "content": str("the text to add after the existing content")})}
	toolRun = agentTool{Name: "run", Description: "Run a shell command on a build node with a fresh copy of the project, and return its exit code and output. Commands start in the project folder, which is the only folder that exists there: use relative paths only. Nothing persists between runs, so chain steps with && (for example the setup command, then the tests).",
		Params: objSchema([]string{"command"}, map[string]any{"command": str("the command line")})}
	toolAskUser = agentTool{Name: "ask_user", Description: "Ask the person who started this task a question when you cannot continue without a decision. Work on other parts continues while you wait.",
		Params: objSchema([]string{"question"}, map[string]any{"question": str("one short question"),
			"options": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "suggested answers (optional)"}})}
)

// agentRun is one tool-using conversation.
type agentRun struct {
	c       *Controller
	t       *Task
	label   string
	system  string
	user    string
	tools   []agentTool
	step    func(ctx context.Context, req llmRequest) (*llmResponse, error)
	subtask string // subtask id, "" for a task-level fixer
	resCap  int    // characters per tool result
	budget  int    // characters of conversation kept
	maxOut  int
	// unfinished: the run ended on an answer cut at its length limit, or at its time limit.
	unfinished bool
	// mustWrite: the run is there to change files; ending without a change gets one reminder.
	mustWrite bool
	// keepTests: the run is there to make tests or checks pass, so it deletes no test.
	keepTests bool
	calls     int           // most tool calls
	limit     time.Duration // most active time

	parseFails int // tool calls llama-server could not parse, one after the other: a step that can be read starts the count again
	msgs       []agentMsg
	seen       map[string]map[string]bool // by file: the lines the model has read or written itself (unread)
	Written    []string
	Calls      int
	Summary    string
	Stopped    string // "" when the model finished by itself, else why it was stopped
	active     time.Duration
	waited     time.Duration                        // spent in ask, waiting for the person: free, whichever tool asked
	testTime   time.Duration                        // spent in test commands that is not working time (agent_testruns.go)
	runFn      func(context.Context, string) string // stands in for run in tests; nil = run

	nudged, warned bool // reminders it has had
	cuts           int  // steps cut off before they did anything
	// agent_keep.go. keep names the agent whose question outlives a restart ("" for one whose does not), fix is its fix
	// round; kept is the question whose conversation is saved, back the one it is on its way back to.
	keep string
	fix  int
	kept string
	back string
}

// execute dispatches one tool call and returns the text the model sees.
func (a *agentRun) execute(ctx context.Context, call toolCall) string {
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Args), &args); err != nil {
		return "error: the arguments are not a JSON object: " + err.Error()
	}
	has := func(name string) bool {
		for _, t := range a.tools {
			if t.Name == name {
				return true
			}
		}
		return false
	}
	if !has(call.Name) {
		return "error: no such tool " + call.Name
	}
	s := func(k string) string { v, _ := args[k].(string); return v }
	n := func(k string) int {
		switch v := args[k].(type) {
		case float64:
			return int(v)
		case string:
			var i int
			fmt.Sscan(v, &i)
			return i
		}
		return 0
	}
	repo := a.t.repoDir()
	switch call.Name {
	case "read_file":
		p := strings.TrimPrefix(s("path"), "./")
		if why := hiddenFile(repo, p); why != "" {
			return why
		}
		if slices.Contains(a.t.deletedFiles(), p) {
			return "(this change deleted the file; it had:)\n" + a.readFile(a.t.deletedDir(), p, n("start_line"), n("end_line"))
		}
		out := a.readFile(repo, p, n("start_line"), n("end_line"))
		a.noteSeen(p, out)
		return out
	case "list_files":
		dir := strings.Trim(strings.TrimPrefix(s("dir"), "./"), "/")
		if why := hiddenFile(repo, dir); why != "" {
			return why
		}
		return listFilesText(repo, dir)
	case "search":
		dir := strings.Trim(strings.TrimPrefix(s("dir"), "./"), "/")
		if why := hiddenFile(repo, dir); why != "" {
			return why
		}
		return searchText(repo, s("pattern"), dir)
	case "search_docs":
		return a.c.searchProjectDocs(ctx, a.t, s("query"))
	case "edit_file":
		if args["dropped"] != nil {
			return droppedNote
		}
		p := strings.TrimPrefix(strings.TrimSpace(s("path")), "./")
		if p == "" {
			return "error: path is required"
		}
		if why := agentMayWrite(repo, p); why != "" {
			return why
		}
		sp, err := safeJoin(repo, p)
		if err != nil {
			return "error: " + err.Error()
		}
		old, err := os.ReadFile(sp)
		if err != nil {
			return "error: no such file " + p + " (use write_file to create it)"
		}
		if bytesLookBinary(old) {
			return "error: binary file"
		}
		content, err := applyEdit(string(old), s("old_text"), s("new_text"))
		if err != nil {
			return "error: " + err.Error()
		}
		if len(content) > maxRepoFileSize {
			return "error: file too large"
		}
		if err := a.t.writeFile(p, content); err != nil {
			return "error: " + err.Error()
		}
		a.t.touch(p)
		a.noteWritten(p)
		a.noteSeen(p, s("new_text"))
		return fmt.Sprintf("edited %s (%d bytes)", p, len(content))
	case "write_file", "append_file":
		if args["dropped"] != nil {
			return droppedNote // a copy of a shortened call (dropWritten) would empty the file
		}
		p := strings.TrimPrefix(strings.TrimSpace(s("path")), "./")
		content := s("content")
		if p == "" {
			return "error: path is required"
		}
		if why := agentMayWrite(repo, p); why != "" {
			return why
		}
		var prev []byte
		if sp, err := safeJoin(repo, p); err == nil {
			var rerr error
			if prev, rerr = os.ReadFile(sp); rerr != nil && !os.IsNotExist(rerr) && call.Name == "append_file" {
				return "error: " + p + " could not be read, so nothing was added to it" // not written again with only the new part in it
			}
		}
		if call.Name == "append_file" && len(prev) > 0 {
			if prev[len(prev)-1] != '\n' && !strings.HasPrefix(content, "\n") {
				prev = append(prev, '\n')
			}
			content = string(prev) + content
		}
		if len(content) > maxRepoFileSize {
			return "error: file too large"
		}
		if content != "" && !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		if len(prev) == 0 {
			if msg := goPackageClash(repo, p, content); msg != "" {
				return msg
			}
		}
		if call.Name == "write_file" {
			if msg := a.unread(p, string(prev)); msg != "" {
				return msg
			}
		}
		if shrink, _ := args["shrink"].(bool); call.Name == "write_file" && !shrink {
			if msg := shrinkRefusal(string(prev), content); msg != "" {
				return msg
			}
		}
		if err := a.t.writeFile(p, content); err != nil {
			return "error: " + err.Error()
		}
		a.t.touch(p)
		a.noteWritten(p)
		a.noteSeen(p, s("content"))
		return fmt.Sprintf("wrote %s (%d bytes)", p, len(content))
	case "delete_file":
		return a.deleteFile(ctx, cleanRel(s("path")))
	case "run":
		cmd := strings.TrimSpace(s("command"))
		runIt := a.run
		if a.runFn != nil {
			runIt = a.runFn
		}
		out := runIt(ctx, cmd)
		if makesProjectFile.MatchString(cmd) && strings.HasPrefix(out, "exit code 0") {
			out += "\n(Each command gets a fresh copy of the project, so files this one made are gone. Write the ones the project needs with write_file.)"
		}
		return out
	case "browse":
		return a.browse(ctx, s("target"), args["actions"])
	case "ask_user":
		var opts []string
		if arr, ok := args["options"].([]any); ok {
			for _, o := range arr {
				if v, ok := o.(string); ok && strings.TrimSpace(v) != "" {
					opts = append(opts, strings.TrimSpace(v))
				}
			}
		}
		ans, err := a.ask(ctx, s("question"), opts)
		if err != nil {
			return "error: " + err.Error()
		}
		return "The user answered: " + ans
	}
	return "error: no such tool " + call.Name
}

const droppedNote = "error: that is a shortened copy of an earlier call, with no text in it: call the tool again with the full text"

// makesProjectFile finds commands run for the project file they leave behind. A model that expected it to stay ran
// `go mod init` again and again.
var makesProjectFile = regexp.MustCompile(`\bgo mod (init|tidy)\b|\bgo get\b|\b(npm|cargo) init\b`)

// noteWritten remembers a file the agent changed, once.
func (a *agentRun) noteWritten(p string) {
	for _, w := range a.Written {
		if w == p {
			return
		}
	}
	a.Written = append(a.Written, p)
}

// noteSeen remembers the lines of a file that the model was shown or wrote.
func (a *agentRun) noteSeen(rel, text string) {
	rel = shortRel(rel)
	if a.seen == nil {
		a.seen = map[string]map[string]bool{}
	}
	if a.seen[rel] == nil {
		a.seen[rel] = map[string]bool{}
	}
	for _, l := range strings.Split(text, "\n") {
		a.seen[rel][strings.TrimSpace(l)] = true
	}
}

// unread refuses to replace a file of which the model has not seen every line: what it did not see would be lost. now is
// what the file has. A small file is let through. By their text, not their numbers, because an edit moves the lines below it.
func (a *agentRun) unread(rel, now string) string {
	if isSmall(now) {
		return ""
	}
	total, unseen := 0, 0
	for _, l := range strings.Split(now, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			total++
			if !a.seen[shortRel(rel)][l] {
				unseen++
			}
		}
	}
	if unseen == 0 {
		return ""
	}
	return fmt.Sprintf("error: not written. %s exists, and you have not read %d of its %d lines, which would be lost. Change part of it with edit_file (old_text, new_text), or read all of it with read_file first.", rel, unseen, total)
}

func (a *agentRun) readFile(repo, rel string, from, to int) string {
	return readFileText(repo, rel, from, to, a.resCap)
}

// readFileText returns a text file, or lines from..to of it, clipped to resCap characters.
func readFileText(repo, rel string, from, to, resCap int) string {
	p, err := safeJoin(repo, rel)
	if err != nil {
		return "error: " + err.Error()
	}
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return "error: no such file " + rel + " (use list_files)"
	}
	if st.Size() > 4*maxRepoFileSize {
		return "error: file is too large to read"
	}
	data, _ := os.ReadFile(p)
	if bytesLookBinary(data) {
		return "error: binary file"
	}
	text := string(data)
	if from > 0 || to > 0 {
		lines := strings.Split(text, "\n")
		if from < 1 {
			from = 1
		}
		if to < from || to > len(lines) {
			to = len(lines)
		}
		if from > len(lines) {
			return fmt.Sprintf("error: the file has %d lines", len(lines))
		}
		text = strings.Join(lines[from-1:to], "\n")
		body, kept, tot, cut := clipLines(text, resCap)
		shown := to
		if cut {
			shown = from + kept - 1
		}
		out := fmt.Sprintf("(lines %d-%d of %d)\n", from, shown, len(lines)) + body
		if cut {
			out += "\n" + cutNote(body, text, kept, tot, from, fmt.Sprintf("ask for lines %d onward with start_line=%d", shown+1, shown+1))
		}
		return out
	}
	body, kept, total, cut := clipLines(text, resCap)
	if cut {
		return body + "\n" + cutNote(body, text, kept, total, 1, fmt.Sprintf("ask for the rest with start_line=%d", kept+1))
	}
	return body
}

func bytesLookBinary(b []byte) bool {
	if len(b) > 8000 {
		b = b[:8000]
	}
	for _, c := range b {
		if c == 0 {
			return true
		}
	}
	return false
}

func clipText(s string, max int) string {
	out, kept, total, cut := clipLines(s, max)
	if !cut {
		return out
	}
	return out + "\n" + cutNote(out, s, kept, total, 1, "ask for a smaller range")
}

// clipLines cuts s to at most max bytes, at a line end when one is near and never inside a character.
// kept and total are the line counts of the cut text and of s.
func clipLines(s string, max int) (out string, kept, total int, cut bool) {
	total = strings.Count(s, "\n") + 1
	if max <= 0 || len(s) <= max {
		return s, total, total, false
	}
	n := cutRune(s, max)
	if i := strings.LastIndexByte(s[:n], '\n'); i > n*3/4 {
		n = i
	}
	out = s[:n]
	kept = strings.Count(out, "\n") + 1
	if kept > 1 && s[n] != '\n' {
		kept-- // the last line is only half there, so it is still to be read
	}
	return out, kept, total, true
}

// cutNote tells the model what a cut result holds and how to get the rest. first is the file line number of
// the first line of s (1 when s starts at the top); hint says how to ask for more.
func cutNote(out, whole string, kept, total, first int, hint string) string {
	if total <= 1 {
		return fmt.Sprintf("[Cut: showing the first %s of %s characters; %s.]", commaInt(len(out)), commaInt(len(whole)), hint)
	}
	return fmt.Sprintf("[Cut: showing lines %s-%s of %s (%s of %s characters); %s.]",
		commaInt(first), commaInt(first+kept-1), commaInt(first+total-1), commaInt(len(out)), commaInt(len(whole)), hint)
}

func commaInt(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// listFilesText lists the files an agent may see.
func listFilesText(repo, dir string) string {
	files, hidden := visibleFiles(repo)
	if dir != "" {
		hidden = 0 // they may be anywhere
	}
	return hiddenNote(hidden) + listFilesIn(files, dir) // in front, where a long list that is cut keeps it
}

func listFilesIn(files []repoFile, dir string) string {
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	var b strings.Builder
	n := 0
	for _, f := range files {
		if dir != "" && !strings.HasPrefix(f.Path, dir+"/") && f.Path != dir {
			continue
		}
		if n >= 400 {
			b.WriteString("…(more files; give a dir to narrow)\n")
			break
		}
		fmt.Fprintf(&b, "%s (%d bytes)\n", f.Path, f.Bytes)
		n++
	}
	if n == 0 {
		return "no files"
	}
	return b.String()
}

func searchText(repo, pattern, dir string) string {
	files, hidden := visibleFiles(repo)
	out := searchIn(repo, files, pattern, dir)
	if out == "no matches" && dir == "" && hidden > 0 {
		out += "\n" + hiddenNote(hidden)
	}
	return out
}

func searchIn(repo string, files []repoFile, pattern, dir string) string {
	if pattern == "" {
		return "error: pattern is required"
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		re = regexp.MustCompile(regexp.QuoteMeta(pattern))
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	var b strings.Builder
	hits := 0
	for _, f := range files {
		if (dir != "" && !strings.HasPrefix(f.Path, dir+"/") && f.Path != dir) || f.Bytes > maxRepoFileSize {
			continue
		}
		data, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(f.Path)))
		if err != nil || bytesLookBinary(data) {
			continue
		}
		for i, line := range strings.Split(string(data), "\n") {
			if re.MatchString(line) {
				if hits++; hits > 60 {
					b.WriteString("…(more matches; narrow the pattern or dir)\n")
					return b.String()
				}
				if len(line) > 240 {
					line = line[:cutRune(line, 240)] + "…"
				}
				fmt.Fprintf(&b, "%s:%d: %s\n", f.Path, i+1, strings.TrimSpace(line))
			}
		}
	}
	if hits == 0 {
		return "no matches"
	}
	return b.String()
}

// dropRepeatedSetup takes the setup command off the front of a command that chains it itself, as the run tool's
// description and the failing command a fixer is shown suggest: a second "uv venv" fails.
func dropRepeatedSetup(command, setup string) string {
	if rest, ok := strings.CutPrefix(strings.TrimSpace(command), setup); ok && setup != "" {
		if rest, ok = strings.CutPrefix(strings.TrimSpace(rest), "&&"); ok && strings.TrimSpace(rest) != "" {
			return strings.TrimSpace(rest)
		}
	}
	return command
}

// run executes a command on an exec node that has the tools it names.
func (a *agentRun) run(ctx context.Context, command string) string {
	if command == "" {
		return "error: command is required"
	}
	c, t := a.c, a.t
	command = dropJobFolderCd(command, func(jobID string) bool { return c.jobOf(jobID, t.ID) })
	command, sh, hid, n, late := rewriteOwnPaths(command, func(jobID string) bool { return c.jobOf(jobID, t.ID) })
	if w := outsideWorkspace(command); w != "" {
		t.logf("info", "%s: skipped a command outside the project (%s): %s", a.label, w, commandLine(command, 120))
		return scopeRefusal(command, w)
	}
	if w := showsHidden(t.repoDir(), hid); w != "" {
		return hiddenFile(t.repoDir(), w)
	}
	risks := commandRisks(command)
	if len(risks) > 0 {
		t.logf("warn", "%s: risky command (%s): %s", a.label, strings.Join(risks, "; "), commandLine(command, 160))
	}
	if ok, said := a.mayRun(ctx, command, risks); !ok {
		t.mu.Lock()
		t.Declined = true
		t.mu.Unlock()
		if said != "" {
			return commandDeclined + " The person said: " + said
		}
		return commandDeclined
	}
	setup := c.agentSetupCommand(t)
	command = dropRepeatedSetup(command, setup)
	sh = dropRepeatedSetup(sh, setup)
	execs := c.execNodesFor(t)
	if len(execs) == 0 {
		note := c.noExecNote(t, "commands cannot run")
		return "error: " + strings.ToLower(note[:1]) + note[1:] + " Reason from the code instead."
	}
	capable, missing := c.nodesForCommand(ctx, t, execs, strings.TrimPrefix(setup+" && "+command, " && "))
	if len(capable) == 0 {
		return "error: no node that runs commands has " + missing + ". Reason from the code instead."
	}
	execs = capable
	node := c.leastBusyFrom(execs, a.Calls)
	inputs, srcs, _ := repoJobInputs(t.repoDir())
	testCmd := c.agentTestCommand(t)
	isTest := commandRunsTests(command, testCmd)
	limit, apart := a.commandLimit(ctx, isTest)
	t.logf("info", "%s: run on %s: %s", a.label, c.nodeLabel(node), commandLine(command, 160))
	send := command // what was checked
	if n > 0 && sh != "" && c.shellOf(node) == shellSh {
		send = inRunningCopy(sh)
	} else if late {
		return "skipped: this command was not run because it uses a full path into the project after changing folder. Use a path relative to the folder you are in."
	}
	done := func() {}
	if isTest {
		done = t.testUnderWay(limit)
	}
	began := time.Now()
	out, res, err := c.runExecJobFiles(ctx, node, c.setupArgv(node, setup != "", setup, send), inputs, srcs, nil, t.Title+" · agent run", limit)
	done()
	if apart {
		a.testTime += time.Since(began)
	}
	status := ""
	if res != nil {
		status = res.Status
	}
	if ctx.Err() != nil {
		return "error: cancelled"
	}
	if err != nil {
		if status == "timed_out" {
			msg := fmt.Sprintf("error: the command timed out after %s", limit.Round(time.Second))
			if testCmd != "" && strings.Contains(command, testCmd) {
				msg += ". " + strings.TrimSuffix(runsTestsItself, ".")
			}
			if isTest && !apart {
				msg += ". No time is left for long test runs, so it had the limit of any other command."
			}
			return msg + printedBefore(out, a.resCap)
		}
		return "error: could not run: " + err.Error()
	}
	text := strings.TrimSpace(out.StdoutTail + "\n" + out.StderrTail)
	if len(text) > a.resCap {
		text = "…" + strings.ToValidUTF8(text[len(text)-a.resCap:], "")
	}
	text = withSandboxNote(text, out)
	if setup != "" { // so a failure of the setup is not taken for one of the command
		text = "(the project's setup command runs before every command, so do not repeat it: " + firstLine(setup, 200) + ")\n" + text
	}
	return fmt.Sprintf("exit code %d\n%s", out.ExitCode, text) + noSuchFolderNote(command, text)
}

// longTestNote tells an agent not to run the whole test command when a run of it does not fit into the time one
// command of an agent that runs tests gets: it would wait for its limit and learn nothing. "" otherwise.
func (t *Task) longTestNote() string {
	t.mu.Lock()
	took := t.testTook
	t.mu.Unlock()
	limit := t.agentTestLimit()
	if took <= limit*4/5 { // near the limit: a busier node is over it
		return ""
	}
	return fmt.Sprintf("The whole test command took %s, and a command of yours that runs tests is stopped after %s at the most, so do not run it whole. %s\n",
		took.Round(time.Second), limit, runsTestsItself)
}

// runsTestsItself is what an agent is told in place of running all the tests.
const runsTestsItself = "Outpost runs the whole test command itself after your change: run only the tests that concern it."

// ---------- asking the user ----------

// unattendedAnswer is the reply to ask_user when nobody is there to answer (nobodyWatches).
const unattendedAnswer = "Nobody is watching this run (a schedule started it, or Outpost is finishing its own pull request), so nobody can answer. Decide yourself with a sensible default, carry on, and say what you assumed in your final answer."

// ask posts a question in the thread and waits for the answer. The wait does
// not count against the agent's time limit.
func (a *agentRun) ask(ctx context.Context, question string, options []string) (string, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return "", errors.New("question is required")
	}
	t := a.t
	alone := a.c.nobodyWatches(t)
	t.mu.Lock()
	id, answer, answered := a.askedBeforeLocked(question) // under one lock with the wait below, or an answer could fall between
	if answered || alone {
		if !answered && id != "" {
			t.closeAskLocked(id)
		}
		t.mu.Unlock()
	}
	if answered {
		return answer, nil
	}
	if alone {
		// Waiting would hold the task forever: every later run of a schedule would be skipped as "still going", and a
		// pull request that was to be reviewed or merged would stay as it is.
		t.logf("info", "%s wanted to ask (%s); nobody is watching this run, so it decides itself.", a.label, firstLine(question, 200))
		t.mu.Lock()
		if !t.Unattended { // the thread is read later
			t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Outpost went on without an answer, because it works on this pull request by itself. It wanted to ask: " + firstLine(question, 300)})
		}
		t.mu.Unlock()
		return unattendedAnswer, nil
	}
	ch := make(chan string, 1)
	if t.asks == nil {
		t.asks = map[string]chan string{}
	}
	again := id != ""
	if !again {
		t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "agent_question", Text: question, Pending: true, Subtask: a.subtask,
			Questions: []Question{{ID: "aq", Question: question, Options: options}}})
		id = t.Messages[len(t.Messages)-1].ID
	}
	for i := range t.Messages {
		if t.Messages[i].ID == id {
			t.Messages[i].Pending = true
		}
	}
	t.asks[id] = ch
	if st := t.subtaskIfAny(a.subtask); st != nil {
		st.Waiting = true
	}
	t.saveLocked()
	t.mu.Unlock()
	t.logf("info", "%s asks: %s", a.label, firstLine(question, 200))
	if !again {
		a.keepAsk(id, 1)
	}
	if a.c != nil && !again { // else it was told before the restart
		go func() {
			if !a.c.answerTaskKnown(t) {
				a.c.threadTaskNeeds(t)
			}
			t.askTold(id)
		}()
	}
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("ask", p)()
		}

		t.mu.Lock()
		delete(t.asks, id)
		for i := range t.Messages { // a cancelled or redone worker no longer waits: its question is not open any more
			if t.Messages[i].ID == id {
				t.Messages[i].Pending = false
			}
		}
		if st := t.subtaskIfAny(a.subtask); st != nil {
			st.Waiting = false
		}
		t.saveLocked()
		t.mu.Unlock()
	}()
	since := time.Now()
	defer func() { a.waited += time.Since(since) }()
	select {
	case <-ctx.Done():
		t.mu.Lock()
		t.dropKeptLocked(id)
		t.mu.Unlock()
		return "", errCancelled
	case ans := <-ch:
		// The controller is about to be replaced: what the agent began now would be cut off, and done again afterwards.
		for a.c.restarting() {
			select {
			case <-ctx.Done():
				return "", errCancelled
			case <-time.After(holdPoll):
			}
		}
		return ans, nil
	}
}

func (t *Task) subtaskIfAny(id string) *SubtaskState {
	if id == "" {
		return nil
	}
	for _, s := range t.Subtasks {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// deliverAnswer hands the user's answer to the waiting agent.
func (t *Task) deliverAnswer(msgID, answer string) error {
	return t.deliverAnswerFor(msgID, answer, nil)
}

// deliverAnswerFor is deliverAnswer; known is set when the project chat answers for the owner (project_known.go).
func (t *Task) deliverAnswerFor(msgID, answer string, known *KnownAnswer) error {
	if known != nil {
		answer = known.text()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ch, open := t.asks[msgID], false
	for i := range t.Messages {
		if t.Messages[i].ID == msgID {
			open = t.Messages[i].Pending
			if ch != nil || t.kept[msgID] != nil {
				t.Messages[i].Pending = false
			}
		}
	}
	if ch == nil && (!open || t.kept[msgID] == nil) { // kept: the agent takes the answer when it is back (agent_keep.go)
		return errors.New("nobody is waiting for that answer any more")
	}
	delete(t.asks, msgID)
	t.addMsgLocked(TaskMessage{Role: "user", Kind: "agent_answer", Text: answer, For: msgID, Known: known})
	if ch != nil {
		ch <- answer
	}
	return nil
}

func (t *Task) hasPendingAsk() bool {
	for _, m := range t.Messages {
		if m.Pending {
			return true
		}
	}
	return false
}

// ---------- the loop ----------

// compact drops the oldest tool output, then what old write calls sent, once the conversation outgrows the
// model's window, keeping the first prompt and the newest turns.
// It reports whether it dropped any. Once over budget it makes room for several
// turns: a local model has to read everything after a changed message again, minutes
// on a slow node, so that must not happen on every turn.
func compactMsgs(msgs []agentMsg, budget int) (dropped bool) {
	total := func() int {
		n := 0
		for _, m := range msgs {
			n += len(m.Text)
			for _, c := range m.Calls {
				n += len(c.Args)
			}
		}
		return n
	}
	if total() <= budget {
		return false
	}
	for i := 1; i < len(msgs)-4 && total() > budget*2/3; i++ {
		if msgs[i].Role == "tool" && len(msgs[i].Text) > 80 {
			msgs[i].Text = "(earlier output dropped to save room)"
			dropped = true
		}
	}
	for i := 1; i < len(msgs)-4 && total() > budget*2/3; i++ {
		for j, c := range msgs[i].Calls {
			if short := dropWritten(c); len(short) < len(c.Args) {
				msgs[i].Calls[j].Args = short
				dropped = true
			}
		}
	}
	return dropped
}

// dropWritten is the arguments of a call that wrote a file without the text it wrote, which is in the file now.
func dropWritten(c toolCall) string {
	var args struct {
		Path string `json:"path"`
	}
	switch c.Name {
	case "write_file", "append_file", "edit_file":
		if len(c.Args) > 300 && json.Unmarshal([]byte(c.Args), &args) == nil {
			b, _ := json.Marshal(map[string]string{"path": args.Path, "dropped": "the text was left out to save room"})
			return string(b)
		}
	}
	return c.Args
}

// noChangeNote is the one reminder a fixer gets when it ends without having changed a file.
const noChangeNote = "You have not changed any file, so the tests still fail. Describing a fix does not make it: call edit_file or write_file now. Only if you are sure that nothing in the project can be changed to fix this, say so in one sentence."

// stepCutNote follows a step that stopped at the length limit before it was done, at most maxStepCutRetries times when it
// made no tool call.
const stepCutNote = "Your answer reached the length limit and was cut off, so what was unfinished has not been done. Do it now in smaller steps: think briefly, change an existing file with edit_file and only the lines that change, and write a long new file as a first part with write_file, then the rest with append_file."

const maxStepCutRetries = 2

// halfWayNote is told once to a fixer that has used half its calls or most of its time without writing anything.
// Local models ran a small test after another until the round's limit, the cause long found.
const halfWayNote = "\n(Much of this round is used up and you have changed no file. Write your best fix now with edit_file or write_file, then run the tests once to check it.)"

// lastTryNote opens the last turn of a fixer that was stopped before it wrote anything.
const lastTryNote = "You are being stopped because %s, and you have changed no file, so the tests still fail. This is your last chance: write your best fix now with edit_file or write_file (read_file first if you need the exact text). Commands are not run any more. If nothing in the project can be changed to fix this, say what you found in two or three sentences."

// maxLastSteps is how many answers that last turn may take: a read, an edit and a second try at it.
const maxLastSteps = 3

// lastTry gives a stopped fixer that wrote nothing a short turn to write its fix. done is true when the model answered
// without a tool call: that answer is the round's summary.
func (a *agentRun) lastTry(ctx context.Context) (done bool, err error) {
	a.t.logf("info", "%s: %s and no file was changed; asking the model to write its best fix now.", a.label, a.Stopped)
	a.msgs = append(a.msgs, agentMsg{Role: "user", Text: fmt.Sprintf(lastTryNote, a.Stopped)})
	for i := 0; i < maxLastSteps && len(a.Written) == 0; i++ {
		compactMsgs(a.msgs, a.budget)
		var capped time.Duration
		start := time.Now()
		resp, err := a.step(context.WithValue(ctx, capWaitKey{}, &capped), llmRequest{System: a.system, Msgs: a.msgs, Tools: a.tools, MaxTokens: a.maxOut, Temperature: 0.2, Label: a.label + " (last try)"})
		a.active += time.Since(start) - capped
		if ctx.Err() != nil || errors.Is(err, errCancelled) {
			return false, errCancelled
		}
		if err != nil {
			a.t.logf("warn", "%s: the last try failed: %v", a.label, err)
			return false, nil
		}
		a.unfinished = a.unfinished || resp.Cut
		if len(resp.Calls) == 0 {
			a.Summary = strings.TrimSpace(resp.Text)
			return true, nil
		}
		a.msgs = append(a.msgs, agentMsg{Role: "assistant", Text: resp.Text, Calls: resp.Calls})
		for _, call := range resp.Calls {
			var out string
			switch call.Name {
			case "list_files", "read_file", "search", "edit_file", "write_file", "append_file", "delete_file":
				a.Calls++
				a.t.logf("info", "%s: %s %s", a.label, call.Name, firstLine(call.Args, 140))
				a.noteCall(call, "")
				if resp.Cut && !json.Valid([]byte(call.Args)) {
					out = "error: " + stepCutNote
				} else {
					out = a.execute(ctx, call)
				}
				a.noteCall(call, out)
				if call.Name != "read_file" { // it cuts its own text
					out = clipText(out, a.resCap)
				}
			default:
				out = "error: not run. Only reading and writing files is possible now."
			}
			a.msgs = append(a.msgs, agentMsg{Role: "tool", CallID: call.ID, Text: firstNonEmpty(strings.TrimSpace(out), "(empty)")})
		}
	}
	return false, nil
}

// capWaitKey marks a call's context with where to add up the time it stood paused at a spending cap.
type capWaitKey struct{}

// countCapWait is deferred by pauseForCap.
func countCapWait(ctx context.Context, since time.Time) {
	if d, ok := ctx.Value(capWaitKey{}).(*time.Duration); ok {
		*d += time.Since(since)
	}
}

// loop runs the conversation until the model answers without a tool call, or
// a limit is reached.
func (a *agentRun) loop(ctx context.Context) error {
	a.msgs = []agentMsg{{Role: "user", Text: a.user}}
	same, repeated := map[string]int{}, false // calls made since a file last changed
	// do runs the calls of one step.
	do := func(calls []toolCall, cut bool) error {
		for _, call := range calls {
			if a.Calls >= a.calls {
				a.msgs = append(a.msgs, agentMsg{Role: "tool", CallID: call.ID, Text: "error: out of tool calls"})
				continue
			}
			a.Calls++
			a.t.logf("info", "%s: %s %s", a.label, call.Name, firstLine(call.Args, 140))
			a.noteCall(call, "")
			t0, waited, tested := time.Now(), a.waited, a.testTime
			var out string
			if cut && !json.Valid([]byte(call.Args)) {
				out = "error: " + stepCutNote // "not a JSON object" had the model send the same long call again
			} else {
				out = a.execute(ctx, call)
			}
			a.noteCall(call, out)
			a.active += max(0, time.Since(t0)-(a.waited-waited)-(a.testTime-tested)) // waiting for the user is free, also for a yes to a command; test time does not use up working time
			if ctx.Err() != nil {
				return errCancelled
			}
			if strings.TrimSpace(out) == "" {
				out = "(empty)"
			}
			note := ""
			switch call.Name {
			case "ask_user":
			case "edit_file", "write_file", "append_file", "delete_file":
				if !strings.HasPrefix(out, "error:") {
					clear(same)
					break
				}
				fallthrough
			default:
				k := call.Name + " " + call.Args
				if same[k]++; same[k] > 1 {
					note = "\n(You already made exactly this call and no file has changed since. Do not repeat it: take the next step, or give your final answer.)"
				}
				// A command that was refused as outside the project did nothing: trying it again is not being stuck in a loop,
				// and the round's calls still bound it.
				// A paid model is still stopped: each of its turns costs money.
				refusedRun := call.Name == "run" && strings.HasPrefix(out, "skipped") && !strings.HasPrefix(out, commandDeclined) && !a.t.cloudPlanner()
				repeated = repeated || same[k] >= maxSameCalls && !refusedRun
			}
			if call.Name != "read_file" && call.Name != "run" {
				// Those two cut their own text and say how to get the rest. A second cut took that line away, and the
				// end of a command's output, where its verdict is.
				out = clipText(out, a.resCap)
			}
			a.msgs = append(a.msgs, agentMsg{Role: "tool", CallID: call.ID, Text: out + note})
			if a.kept != "" { // it has its answer: a restart from here on does no call of this step a second time
				a.keepAsk(a.kept, 0)
			}
			a.t.mu.Lock()
			if st := a.t.subtaskIfAny(a.subtask); st != nil {
				st.AgentCalls = a.Calls
			}
			a.t.mu.Unlock()
		}
		return nil
	}
	if left, ok := a.takeUp(); ok {
		err := do(left, false)
		if a.back != "" { // it did not ask again: the command needs no yes any more
			a.t.settleAsk(a.back)
			a.back = ""
		}
		if err != nil {
			return err
		}
	}
	for {
		if a.Calls >= a.calls {
			a.Stopped = fmt.Sprintf("it used all %d tool calls", a.calls)
			break
		}
		if a.active >= a.limit {
			a.Stopped, a.unfinished = fmt.Sprintf("it ran for %d minutes", int(a.limit.Minutes())), true
			break
		}
		if repeated {
			a.Stopped = "it kept making the same tool call"
			break
		}
		if compactMsgs(a.msgs, a.budget) {
			clear(same) // reading a dropped file again is no repeat
		}
		if a.subtask == "" {
			a.t.actBeginQ(fmt.Sprintf("%s: the planner is working out the next step (%d tool calls so far)", a.label, a.Calls), "", true)
		}
		start := time.Now()
		var capped time.Duration
		resp, err := a.step(context.WithValue(ctx, capWaitKey{}, &capped), llmRequest{System: a.system, Msgs: a.msgs, Tools: a.tools, MaxTokens: a.maxOut, Temperature: 0.2, Label: a.label})
		a.active += time.Since(start) - capped // paused at a spending cap is waiting for the person too
		if toolCallParseError(err) {
			a.parseFails++
			a.t.logf("warn", "%s: the model's tool call was cut off (%d of %d tries).", a.label, a.parseFails, maxToolParseRetries+1)
			if a.parseFails > maxToolParseRetries {
				return fmt.Errorf("%w: %v", errAgentToolParse, err)
			}
			a.msgs = append(a.msgs, agentMsg{Role: "user", Text: toolParseNote})
			continue
		}
		if err != nil {
			if a.Calls == 0 && toolsUnsupported(err) {
				return errAgentUnsupported
			}
			return err
		}
		// The tries are per step. Counted over the whole run, the third cut-off call of a long piece of work ended
		// it, however many good steps lay between, and what the agent had worked out so far was thrown away.
		a.parseFails = 0
		if a.kept != "" { // from here on it has done more than it had when it asked
			a.t.mu.Lock()
			a.t.dropKeptLocked(a.kept)
			a.t.mu.Unlock()
			a.kept = ""
		}
		a.unfinished = resp.Cut
		if resp.Cut {
			a.t.logf("warn", "%s: the answer was cut off: %s.", a.label, cutReason(resp))
		} else if refused(resp) {
			a.t.logf("warn", "%s: the model refused to answer (%s).", a.label, resp.StopReason)
		}
		if len(resp.Calls) == 0 {
			// Cut off before it did anything: ending here threw the whole step away.
			if a.mustWrite && resp.Cut && !resp.Looped && a.cuts < maxStepCutRetries && len(parseFileBlocks(resp.Text)) == 0 {
				a.cuts++
				a.msgs = append(a.msgs, agentMsg{Role: "assistant", Text: firstNonEmpty(tailBytes(resp.Text, 2000), "(cut off)")}, agentMsg{Role: "user", Text: stepCutNote})
				continue
			}
			if a.mustWrite && !a.nudged && len(a.Written) == 0 && len(parseFileBlocks(resp.Text)) == 0 {
				// Local models often end with a description of the fix instead of making it, and the task then ended with failing tests.
				a.nudged = true
				a.t.logf("info", "%s: the model stopped without changing a file; asking it to make the change.", a.label)
				a.msgs = append(a.msgs, agentMsg{Role: "assistant", Text: firstNonEmpty(resp.Text, "(no answer)")}, agentMsg{Role: "user", Text: noChangeNote})
				continue
			}
			a.Summary = strings.TrimSpace(resp.Text)
			return nil
		}
		a.msgs = append(a.msgs, agentMsg{Role: "assistant", Text: resp.Text, Calls: resp.Calls})
		if err := do(resp.Calls, resp.Cut); err != nil {
			return err
		}
		if a.mustWrite && !a.warned && len(a.Written) == 0 && (a.Calls >= a.calls/2 || a.active >= a.limit*3/5) && len(a.msgs) > 0 {
			a.warned = true
			a.msgs[len(a.msgs)-1].Text += halfWayNote
		}
	}
	if a.mustWrite && len(a.Written) == 0 {
		if done, err := a.lastTry(ctx); done || err != nil {
			return err
		}
	}
	// Out of budget: ask for a wrap-up. The tools are sent all the same: they are the start of the prompt, and without
	// them a paid model's cache (and a local model's) misses on the whole conversation. A call it makes anyway is not run.
	a.msgs = append(a.msgs, agentMsg{Role: "user", Text: "You are out of budget (" + a.Stopped + "). Do not call tools. In a few sentences, say what you found or changed and what is still open."})
	resp, err := a.step(ctx, llmRequest{System: a.system, Msgs: a.msgs, Tools: a.tools, MaxTokens: a.maxOut, Temperature: 0.2, Label: a.label + " (wrap-up)"})
	if err == nil {
		if len(resp.Calls) == 0 { // text beside a tool call only announces it
			a.Summary = strings.TrimSpace(resp.Text)
		}
	} else if errors.Is(err, errCancelled) || ctx.Err() != nil {
		return errCancelled
	}
	if a.Summary == "" {
		a.Summary = "Stopped: " + a.Stopped + "."
	}
	return nil
}

// newAgent sizes the conversation to the model that will run it. node is a
// worker node's id, or "" for the task's planner (cloud or local).
func (c *Controller) newAgent(t *Task, node, label, system, user, subtask string, tools []agentTool) *agentRun {
	a := &agentRun{c: c, t: t, label: label, system: system, user: user, tools: tools, subtask: subtask, resCap: agentResultCap, budget: 600000, maxOut: 8000,
		calls: maxAgentCalls, limit: maxAgentTime}
	local := node
	if node == "" {
		t.mu.Lock()
		planner := t.Planner
		t.mu.Unlock()
		if !isCloudPlanner(planner) {
			local = strings.TrimPrefix(planner, "node:")
		} else {
			a.maxOut = cloudWriteOut
		}
		a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) { return c.plannerCall(ctx, t, req) }
	} else {
		a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
			return c.nodeCall(ctx, t, node, req, false)
		}
	}
	if local != "" { // a local model has a small window: shorter answers, results and history
		ctxTokens := c.nodeCtx(local)
		a.maxOut = 4096 // a whole small file must fit in one write_file call
		if a.maxOut > ctxTokens/3 {
			a.maxOut = ctxTokens / 3
		}
		a.budget = (ctxTokens-a.maxOut)*3 - len(system) - 3000
		a.resCap = a.budget / 4
		if a.resCap < 1500 {
			a.resCap = 1500
		}
		if a.resCap > agentResultCap {
			a.resCap = agentResultCap
		}
	}
	if t != nil {
		for _, tool := range tools {
			if tool.Name == "run" {
				if c.agentTestCommand(t) != "" {
					a.user += "\n" + t.runLimitsNote()
				} else { // no test command is known, so no command gets the test limit
					a.user += "\nA command of yours is stopped after " + countOf(int(agentRunLimit/time.Minute), "minute") + ".\n"
				}
				break
			}
		}
	}
	return a
}

func (c *Controller) agentEnabled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.settings.AgentOff
}

// ---------- fixer ----------

const agentFixSystem = `You are the lead engineer integrating code written by several small models. The project's tests fail. Find the cause and fix it, working like a developer at a terminal.

You have tools: list_files, read_file and search to look around, edit_file to change part of a file that exists (old_text copied exactly from read_file, new_text; it must match one place, so include a line or two of context), write_file to create a file or rewrite a small one (always the complete new content; for a long new file write the first part, then add the rest with append_file in short calls), delete_file to remove a file that should not exist any more, run to execute a command on a build node (each run starts from a fresh copy of the project, so chain setup and tests with &&), and ask_user only if a decision is truly the user's. You have at most 30 tool calls and 20 minutes.

Your whole world is the project folder: every run starts inside it, and nothing else exists on the build node. Use relative paths only. Never run find or ls on /, never cd elsewhere, never use ../ or /tmp; such commands are refused. If the project has no tests folder or test files, it has no tests: do not search for them, just say so in your answer.

Method: read the failing test and the file its error points at, make the smallest change that fixes the cause (edit_file for a file over about 100 lines: never write a big file out again for a small change), then run the tests again to check. The tests describe the intended behaviour: fix the code to match them, and change a test only when the test itself is clearly wrong. If earlier fix rounds are listed and the tests still failed, their approach did not work; look for a different cause.

When you are done, answer in two or three sentences saying what was wrong and what you changed. Do not paste files into your answer.`

// agentFix runs one fix round as an agent. It returns the files changed, with an error the ones changed before it.
func (c *Controller) agentFix(ctx context.Context, t *Task, plan *Plan, cmd, output string, history []string, round int) ([]string, error) {
	var b strings.Builder
	b.WriteString(t.instructionsBlock() + c.limitsBlock(t))
	fmt.Fprintf(&b, "Project: %s\n%s\n%s\nTest command: %s\n", plan.Title, plan.Summary, fixRequest(t, c.plannerBudget(t)), cmd)
	b.WriteString(t.longTestNote())
	shown := output
	if len(shown) > 8000 {
		shown = "…" + strings.ToValidUTF8(shown[len(shown)-8000:], "")
	}
	old := t.beforeToldText()
	if old == "" { // else the first failure may be one that was there before
		shown = withFocus(output, shown)
	}
	fmt.Fprintf(&b, "\nTest output:\n%s%s\n", shown, old)
	b.WriteString(t.theFixAid().brief)
	if len(history) > 0 {
		b.WriteString("\nEarlier fix rounds (the tests still failed after each):\n")
		for _, h := range history {
			b.WriteString("- " + h + "\n")
		}
	}
	b.WriteString("\nProject files:\n" + clipText(listFilesText(t.repoDir(), ""), 6000))
	b.WriteString(t.steeringText())
	tools := c.withBrowseTool(t, c.withDocsTool(t, "", []agentTool{toolListFiles, toolReadFile, toolSearch, toolEditFile, toolWriteFile, toolAppendFile, toolDeleteFile, toolRun, toolAskUser}))
	a := c.newAgent(t, "", fmt.Sprintf("Fix round %d", round+1), agentFixSystem+c.toolsPrompt(), b.String(), "", tools)
	t.mu.Lock()
	a.mustWrite, a.keepTests = !t.mayChangeNothing, true
	if a.fix = round; t.TryNow == 0 { // a restart puts the files of a further try back: nothing to go on from
		a.keep = keepFix
	}
	t.mu.Unlock()
	if err := a.loop(ctx); err != nil {
		return a.Written, err
	}
	changed := append([]string(nil), a.Written...)
	// A model that ignored the tools may still have answered with file blocks.
	for _, blk := range parseFileBlocks(a.Summary) {
		p := strings.TrimPrefix(blk.Path, "./")
		if why := agentMayWrite(t.repoDir(), p); why != "" {
			t.logf("warn", "Ignored a fix for %s: it is hidden from models by %s, or that file itself.", p, ignoreFileName)
			continue
		}
		if cur, err := safeJoin(t.repoDir(), p); err == nil {
			old, err := os.ReadFile(cur)
			if err != nil && !os.IsNotExist(err) || a.unread(p, string(old)) != "" || shrinks(string(old), blk.Content) {
				t.logf("warn", "Ignored a fix for %s: the model had not read all of the file, or would have removed most of it.", p)
				continue
			}
		}
		if err := t.writeFile(p, blk.Content); err != nil {
			t.logf("warn", "Ignored a fix for %s: %v", p, err)
			continue
		}
		t.touch(p)
		changed = append(changed, p)
	}
	if said := strings.TrimSpace(a.Summary); said != "" && !strings.HasPrefix(said, "Stopped: ") && len(parseFileBlocks(said)) == 0 {
		t.mu.Lock()
		t.roundSaid, t.FixNote = said, said
		t.mu.Unlock()
	}
	note := firstLine(a.Summary, 300)
	if a.Stopped != "" {
		note = "stopped because " + a.Stopped + ". " + note
	}
	t.logf("info", "Fix round %d agent: %d tool call(s). %s", round+1, a.Calls, note)
	// A node's round that was stopped (the same call over again, out of calls or time) says nothing about whether there
	// is a fix, so the rounds that are left still run.
	if len(changed) == 0 && (a.unfinished || a.Stopped != "") && !t.cloudPlanner() {
		return nil, errFixUnfinished
	}
	return changed, nil
}

// ---------- investigate subtasks ----------

const agentInvestigateSystem = `You are an investigator on a software team. Your job is to find things out, not to write the project's code: read the files, search, and run commands to answer the question you are given, so that the workers who write code afterwards start from facts.

You have tools: list_files, read_file and search to look through the project, run to execute a command on a build node (each run starts from a fresh copy of the project; chain steps with &&), and ask_user only if you need a decision from the person. You cannot change files. You have at most 12 tool calls and 8 minutes, so stop as soon as you know the cause: do not try the same thing in many variations, and do not ask whether to fix something.

When you are done, answer with a short report: what you found, with file paths and line numbers, the cause or the facts that matter, and what you recommend changing. Under 400 words.`

// agentSoloSystem is for the single-agent fallback plan (tasks_plan.go): the
// planner could not split the request, so one agent does all of it.
const agentSoloSystem = `You are a software engineer working alone on a request, like a developer at a terminal. The request could not be split into a plan, so you do all of it yourself.

You have tools: list_files, read_file and search to look through the project, edit_file to change part of a file that exists (old_text copied exactly from read_file, new_text; it must match one place, so include a line or two of context), write_file to create a file or rewrite a small one (always the complete new content; for a long new file write the first part, then add the rest with append_file in short calls), delete_file to remove a file that should not exist any more, run to execute a command on a build node (each run starts from a fresh copy of the project; chain steps with &&), and ask_user only if a decision is truly the person's. You have at most 30 tool calls and 20 minutes.

Method: look at what exists, make the changes the request asks for and nothing more, add a README.md if the project has none, and run the code or its tests to check your work. Use relative paths only. Keep each tool call short.

When you are done, answer in a few sentences saying what you built or changed and how to run it. Do not paste files into your answer.`

// investigate runs an investigate subtask. node is the worker node, or "" to
// let the planner do it. The report is stored on the subtask and given to the
// subtasks that depend on it.
func (c *Controller) investigate(ctx context.Context, t *Task, spec PlanSubtask, node string) error {
	var b strings.Builder
	b.WriteString(t.instructionsBlock() + c.limitsBlock(t))
	t.mu.Lock()
	plan := t.Plan
	t.mu.Unlock()
	fmt.Fprintf(&b, "Project: %s\n%s\n", plan.Title, plan.Summary)
	if plan.TestCommand != "" {
		fmt.Fprintf(&b, "Tests run with: %s\n", plan.TestCommand)
	}
	fmt.Fprintf(&b, "\nYour investigation %s: %s\n%s\n", spec.ID, spec.Title, spec.Instructions)
	b.WriteString(c.dependencyReports(t, spec))
	b.WriteString("\nProject files:\n" + clipText(listFilesText(t.repoDir(), ""), 6000))
	b.WriteString(t.steeringText())
	system := agentInvestigateSystem
	base := []agentTool{toolListFiles, toolReadFile, toolSearch, toolRun, toolAskUser}
	if spec.Edits {
		system = agentSoloSystem
		base = []agentTool{toolListFiles, toolReadFile, toolSearch, toolEditFile, toolWriteFile, toolAppendFile, toolDeleteFile, toolRun, toolAskUser}
	}
	tools := c.withBrowseTool(t, c.withDocsTool(t, node, base))
	label := fmt.Sprintf("%s · %s", t.Title, spec.ID)
	who := "the planner"
	if node != "" {
		who = c.nodeLabel(node)
	}
	if spec.Edits {
		t.logf("info", "%s: working on the whole request alone, on %s", spec.ID, who)
	} else {
		t.logf("info", "%s: investigating on %s", spec.ID, who)
	}
	a := c.newAgent(t, node, label, system+c.toolsPrompt(), b.String(), spec.ID, tools)
	if !spec.Edits {
		a.calls, a.limit = maxInvestigateCalls, maxInvestigateTime
	}
	a.keep = keepSub + spec.ID
	err := a.loop(ctx)
	t.endKept(ctx, a.keep, err)
	if err != nil {
		if errors.Is(err, errAgentUnsupported) {
			return fmt.Errorf("%s cannot use tools (is the model one that supports tool calling?)", who)
		}
		return err
	}
	report := a.Summary
	if a.Stopped != "" {
		report = "(Stopped because " + a.Stopped + ".)\n" + report
	}
	if spec.Edits && len(a.Written) > 0 && strings.TrimSpace(a.Summary) == "" {
		report += "Changed " + strings.Join(a.Written, ", ") + "."
	}
	if strings.TrimSpace(report) == "" {
		return errors.New("the investigation produced no report: try again, or use a bigger model")
	}
	heading := "Findings from "
	if spec.Edits {
		heading = "Finished: "
	}
	t.mu.Lock()
	st := t.subtask(spec.ID)
	now := time.Now()
	st.Report, st.Attempts, st.AgentCalls = report, st.Attempts+1, a.Calls
	st.Status, st.Ended = "written", &now
	t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "text", Text: heading + spec.Title + ":\n" + report, Subtask: spec.ID})
	t.mu.Unlock()
	t.logf("info", "%s: investigation finished after %d tool call(s).", spec.ID, a.Calls)
	return nil
}

// dependencyReports puts the findings of finished investigations a subtask
// depends on into its prompt.
func (c *Controller) dependencyReports(t *Task, spec PlanSubtask) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var b strings.Builder
	for _, d := range spec.DependsOn {
		if st := t.subtaskIfAny(d); st != nil && st.Report != "" {
			if b.Len() == 0 {
				b.WriteString("\nFindings from earlier investigations (treat as facts to build on):\n")
			}
			fmt.Fprintf(&b, "--- %s ---\n%s\n", d, clipText(st.Report, 4000))
		}
	}
	return b.String()
}

const plannerInvestigateHelp = `

Investigate subtasks: when the request needs digging before code can be written (find the cause of a bug, understand unfamiliar code, check what a tool or library does here), you may add one subtask with "kind": "investigate" and "files": []. An investigator reads the project, searches and runs commands, and writes a short report; it changes no files. Make the subtasks that need its findings depend on it with depends_on, and they will receive the report. Do not investigate what the request and the files shown to you already explain: put the cause and the change straight into the instructions of the subtask that fixes it. For ordinary subtasks leave "kind" out.`

// noteCall puts a fixer tool call on the activity card: before it runs (out is
// "") as the running step, after it as a finished one. Investigate subtasks
// have their own rows and are not shown here.
func (a *agentRun) noteCall(call toolCall, out string) {
	if a.subtask != "" || a.t == nil {
		return
	}
	var args map[string]any
	_ = json.Unmarshal([]byte(call.Args), &args)
	s := func(k string) string { v, _ := args[k].(string); return strings.TrimSpace(v) }
	var doing, did, node string
	switch call.Name {
	case "read_file":
		doing, did = "reading "+s("path"), "read "+s("path")
	case "list_files":
		doing, did = "listing the project files", "listed the project files"
	case "search":
		doing, did = "searching for "+firstLine(s("pattern"), 60), "searched for "+firstLine(s("pattern"), 60)
	case "search_docs":
		doing, did = "searching the project's documents for "+firstLine(s("query"), 60), "searched the project's documents for "+firstLine(s("query"), 60)
	case "write_file", "edit_file", "append_file":
		doing, did = "editing "+s("path"), "edited "+s("path")
	case "delete_file":
		doing, did = "deleting "+s("path"), "deleted "+s("path")
	case "run":
		doing, did = "running "+firstLine(s("command"), 80), "ran "+firstLine(s("command"), 80)
	case "browse":
		doing, did = "opening "+firstLine(s("target"), 80)+" in a browser", "opened "+firstLine(s("target"), 80)+" in a browser"
	case "ask_user":
		doing, did = "waiting for your answer", "asked you a question"
	default:
		return
	}
	_ = node
	if out == "" {
		a.t.actBegin(fmt.Sprintf("%s: %s", a.label, doing), "")
		return
	}
	st := "ok"
	if strings.HasPrefix(out, "skipped") {
		st = "warn"
		did = "skipped " + firstLine(s("command"), 80)
		if strings.HasPrefix(out, commandDeclined) {
			did += " (not approved)"
		} else {
			did += " (outside the project)"
		}
	} else if strings.HasPrefix(out, "error") {
		st = "bad"
		did += " (" + firstLine(out, 80) + ")"
	} else if call.Name == "run" {
		var code int
		if n, _ := fmt.Sscanf(out, "exit code %d", &code); n == 1 {
			did += ": " + testSummary(strings.TrimPrefix(out, fmt.Sprintf("exit code %d\n", code)), code)
			if code != 0 {
				st = "bad"
			}
		}
	}
	a.t.actEnd(st, strings.ToUpper(did[:1])+did[1:])
}
