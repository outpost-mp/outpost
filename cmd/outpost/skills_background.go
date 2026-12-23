package main

// Background skills (docs/chat-and-api.md "Background skills"): short instructions that Outpost adds to a chat on
// its own when a message needs them, so a model knows how to work with files, Run code, tools and the cluster, and
// how to answer questions about Outpost itself. They are not in the ＋ menu or on the Skills page, and nothing is
// added unless a trigger fires, so a chat that needs none pays no prompt tokens for them.
//
// Where the text goes:
//   - message triggers (words in the person's newest message, an attached document) put it just before that
//     message, never in the system message, so a node's cached prompt start stays valid from turn to turn;
//   - tool triggers (the first call of a tool in an answer) add it after that tool's result;
//   - house style is short and applies to every answer, so it is part of the system message, with the person's own
//     "Style:" memory notes after it (they win where they differ).
//
// An admin can view, edit, reset or turn off each one for everyone (Settings → Chat → Background skills); edits
// are kept in <data>/skills/background.json. bgStore.mu is a leaf lock.

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	outpost "outpost"
)

const (
	bgHouseStyle       = "house-style"
	maxBgText          = 6000 // characters an admin may save for one background skill (bgTotalChars: no more is ever used)
	maxHouseStyle      = 1500 // house style is in every system message, so it is kept short
	bgTotalChars       = 6000 // most characters added next to one message, before the context cap
	bgSmallChars       = 1800 // a small model gets one skill, cut to this
	bgLiveChars        = 1500 // the live part (cluster list) of one skill
	bgDocsChars        = 3500 // user guide excerpts for about-outpost
	maxStyleNotesChars = 1500 // a person's Style: notes in the system message
)

// bgSkill is one background skill: the text comes from skills_background/<name>.md unless an admin edited it.
type bgSkill struct {
	Name  string
	Title string
	When  string   // what loads it, as the Settings card says
	words []string // a message that holds one of these words or phrases loads it
	weak  []string // these count only when the message holds two or more of them
	// need, when set, must also hold for words to count (for example Run code is on for this answer)
	need  func(r *bgReq) bool
	tools []string // the first call of one of these tools in an answer loads it
	docs  bool     // an attached document loads it
	// live adds text worked out now (a cluster list, user guide excerpts); "" when there is none
	live func(c *Controller, r *bgReq) string
}

//go:embed skills_background
var bgDefaultFS embed.FS

func bgDefault(name string) string {
	b, _ := fs.ReadFile(bgDefaultFS, "skills_background/"+name+".md")
	return strings.TrimSpace(string(b))
}

var bgSkills = []bgSkill{
	{Name: "files", Title: "Files in and out", When: "A document is attached, or the message talks about files",
		docs:  true,
		words: []string{"file", "files", "attach", "attached", "attachment", "upload", "uploaded", "download", "pdf", "docx", "xlsx", "pptx", "csv", "tsv", "epub", "rtf", "odt", "zip", "xls", "doc", "ppt", "ods", "eml", "spreadsheet", "spreadsheets", "workbook", "sheet", "slides", "document", "documents", "artifacts", "excel", "powerpoint"}},
	{Name: "run-code", Title: "Run code environment", When: "The first run_code call, or code words while Run code is on",
		tools: []string{"run_code"},
		need:  func(r *bgReq) bool { return r.runOn },
		words: []string{"python", "script", "program", "code", "compute", "calculate", "plot", "chart", "graph", "checksum", "hash", "sha256", "md5", "hex", "regex", "parse", "convert"}},
	{Name: "tools", Title: "Tools and permissions", When: "The first ssh_run, api_request or connector call, or server words when those are offered",
		tools: []string{toolSSHRun, toolAPIRequest},
		need:  func(r *bgReq) bool { return r.serverTools },
		words: []string{"ssh", "server", "servers", "api", "gitea", "forgejo", "github", "proxmox", "restart", "deploy", "systemctl", "service", "runner", "workflow", "repo", "repository", "snapshot", "vm"}},
	{Name: "cluster", Title: "Cluster awareness", When: "The message is about models, nodes or speed, or the first cluster tool call",
		tools: []string{"cluster_status", "list_models", "estimate_speed", actLoadModel, actUnload},
		words: []string{"nodes", "gpu", "gpus", "vram", "cluster", "unload", "which model", "what model", "this model", "load model", "load the model", "switch model", "vision model", "bigger model", "smaller model", "too slow", "tokens per second", "tok s", "quant", "quantization", "gguf", "llama", "qwen"},
		weak:  []string{"model", "models", "node", "load", "loaded", "faster", "vision", "slow", "memory"}, // count only two or more together
		live:  bgClusterLive},
	{Name: "about-outpost", Title: "About Outpost", When: "A question about Outpost itself (adds the matching parts of the user guide)",
		words: []string{"outpost"}, live: bgDocsLive},
	{Name: "long-work", Title: "Big requests", When: "The message asks for a whole program, many files or a long piece of work",
		words: []string{"whole program", "whole app", "whole project", "entire app", "entire project", "full app", "complete app", "all the files", "refactor", "migrate", "end to end", "from scratch", "multiple files", "many files", "repository", "codebase", "code base"}},
	{Name: "model-limits", Title: "Model limits", When: "The chat and its files fill more than half the model's context, or the message is about context or length",
		words: []string{"context window", "context length", "context limit", "too long", "cut off", "truncated", "you forgot", "ran out of context", "whole document", "whole file", "entire document", "token limit"},
		live:  bgModelLive},
	{Name: "projects", Title: "Working in a project", When: "The first message of a chat in a project, or a project message about its files or instructions",
		words: []string{"project files", "the project", "this project", "instructions", "readme"}},
	{Name: "citations", Title: "Citing sources", When: "The first web search or page read, or the message asks for sources",
		tools: []string{"web_search", "read_page"},
		words: []string{"source", "sources", "cite", "citing", "citation", "citations", "where did you get", "what is your source"}},
	{Name: "cluster-safety", Title: "Safety on the cluster", When: "The first load, unload or SSH command, or the message is about deleting, restarting or updating",
		tools: []string{actLoadModel, actUnload, toolSSHRun},
		need: func(r *bgReq) bool {
			return r.clusterOn && (r.serverTools || bgHits(bgNorm(r.text), clusterThings) > 0)
		},
		words: []string{"delete", "remove", "wipe", "restart", "reboot", "shutdown", "shut down", "update", "upgrade", "reinstall", "kill"}},
	{Name: "asking", Title: "Asking or assuming", When: "A short request to make, write, build or fix something",
		need:  func(r *bgReq) bool { return len(strings.Fields(r.text)) <= 15 },
		words: []string{"make", "write", "build", "create", "fix", "set up", "setup", "design", "plan", "draft", "configure", "install"}},
	{Name: bgHouseStyle, Title: "House style", When: "Every answer (each person can add their own Style: notes in Settings → Memory)"},
}

func bgSkillByName(name string) *bgSkill {
	for i := range bgSkills {
		if bgSkills[i].Name == name {
			return &bgSkills[i]
		}
	}
	return nil
}

// ---- admin edits ----

// bgEdit is an admin's change to one skill; Text "" means the default text.
type bgEdit struct {
	Text    string    `json:"text,omitempty"`
	Off     bool      `json:"off,omitempty"`
	By      string    `json:"by,omitempty"`
	Updated time.Time `json:"updated"`
}

type bgStore struct {
	mu     sync.Mutex
	path   string
	edits  map[string]bgEdit
	loaded bool
}

var bgDB bgStore

func (c *Controller) bgStore() *bgStore {
	s := &bgDB
	s.mu.Lock()
	defer s.mu.Unlock()
	p := filepath.Join(c.dataDir, "skills", "background.json")
	if !s.loaded || s.path != p { // tests use several data folders
		s.path, s.edits, s.loaded = p, map[string]bgEdit{}, true
		if b, err := os.ReadFile(p); err == nil {
			if err := json.Unmarshal(b, &s.edits); err != nil {
				log.Printf("background skills: %s could not be read (%v); using the defaults", p, explainErr(err))
				s.edits = map[string]bgEdit{}
			}
		}
	}
	return s
}

func (s *bgStore) get(name string) bgEdit {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.edits[name]
}

// set changes one skill's edit (nil text keeps the text, nil off keeps the switch, reset drops the text).
func (s *bgStore) set(name, by string, text *string, off *bool, reset bool) (bgEdit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, had := s.edits[name]
	e := old
	if reset {
		e.Text = ""
	}
	if text != nil {
		t := strings.TrimSpace(strings.ReplaceAll(*text, "\r\n", "\n"))
		if t == bgDefault(name) {
			t = ""
		}
		e.Text = t
	}
	if off != nil {
		e.Off = *off
	}
	e.By, e.Updated = by, time.Now()
	if e.Text == "" && !e.Off {
		delete(s.edits, name)
	} else {
		s.edits[name] = e
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return old, err
	}
	b, _ := json.MarshalIndent(s.edits, "", "  ")
	if err := writeFileAtomic(s.path, b, 0o600); err != nil {
		if had {
			s.edits[name] = old
		} else {
			delete(s.edits, name)
		}
		return old, err
	}
	return e, nil
}

// bgText is the text a skill uses now and whether it is on.
func (c *Controller) bgText(name string) (string, bool) {
	e := c.bgStore().get(name)
	if e.Text != "" {
		return e.Text, !e.Off
	}
	return bgDefault(name), !e.Off
}

// ---- which skills one message loads ----

// bgReq is what one chat answer knows for the triggers. It travels in the context from the chat to answerChatOnce
// and to the tool loop; loaded remembers what was added, so nothing is added twice in one answer.
type bgReq struct {
	uid         string
	text        string // the person's newest message as typed
	docs        bool   // it has documents attached
	runOn       bool   // Run code is on for this answer
	serverTools bool   // ssh_run or api_request is offered
	clusterOn   bool   // cluster tools are on (the live cluster list is shown then only)
	small       bool   // a small model answers: at most one skill
	project     bool   // the chat is in a project
	first       bool   // the person's first message in this chat
	model       string // the model answering, its context (tokens) and speed (tokens/s), and how full the request is
	ctxTok      int
	tps         float64
	used        int // characters of the request (system message, history, files)
	mu          sync.Mutex
	toolLeft    int    // characters tool notes may still add in this answer (set by bgForMessage)
	notes       string // the notes put after the newest message for this try (chat.go), so a tool request can take them out again (fitExtras)
	loaded      map[string]bool
}

// start begins one try at an answer (a retry on another node starts again with nothing loaded).
func (r *bgReq) start(small, clusterOn, serverTools bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.small, r.clusterOn, r.serverTools, r.loaded, r.toolLeft, r.notes = small, clusterOn, serverTools, nil, 0, ""
}

// toolsOpened: the cluster tools held back on a slow node were brought in during the answer (chat_slow.go).
func (r *bgReq) toolsOpened(clusterOn, serverTools bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.clusterOn, r.serverTools = clusterOn, clusterOn && serverTools
	r.mu.Unlock()
}

// setNotes records the notes put after the newest message for this try.
func (r *bgReq) setNotes(t string) {
	r.mu.Lock()
	r.notes = t
	r.mu.Unlock()
}

// sentNotes is the notes put after the newest message for this try, or "".
func (r *bgReq) sentNotes() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.notes
}

// added reports whether any notes went into this answer (the memory question then reads the chat as typed).
func (r *bgReq) added() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.loaded) > 0
}

// bgMarks are the strings that frame Outpost's notes. Text from outside (a page, a document, a tool result) that
// holds one is changed, so it cannot pass itself off as notes from Outpost.
var bgMarks = []string{"Notes from Outpost", "The person's message:"}

// bgDefang changes any framing string in outside text.
func bgDefang(s string) string {
	for _, m := range bgMarks {
		if strings.Contains(s, m) {
			s = strings.ReplaceAll(s, m, "(quoted) "+strings.ToLower(m[:1])+m[1:])
		}
	}
	return s
}

// fill reports how much of the model's context the request takes, 0 to 1 (0 when unknown).
func (r *bgReq) fill() float64 {
	if r.ctxTok <= 0 {
		return 0
	}
	return float64(r.used) / 3 / float64(r.ctxTok)
}

type bgKey struct{}

func bgFrom(ctx context.Context) *bgReq {
	r, _ := ctx.Value(bgKey{}).(*bgReq)
	return r
}

// bgNorm turns text into " word word " (lower case, letters and digits only), for whole-word matching.
func bgNorm(s string) string {
	var b strings.Builder
	b.WriteByte(' ')
	space := true
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127 && !isSpaceRune(r) {
			b.WriteRune(r)
			space = false
		} else if !space {
			b.WriteByte(' ')
			space = true
		}
	}
	if !space {
		b.WriteByte(' ')
	}
	return b.String()
}

func isSpaceRune(r rune) bool {
	return r == '\u00a0' || r == '\u2009' || r == '\u202f' || r == '\u3000'
}

// bgHits counts the words and phrases of list found in norm (from bgNorm).
func bgHits(norm string, list []string) int {
	n := 0
	for _, w := range list {
		if p, ok := strings.CutSuffix(w, "*"); ok { // a prefix: "node*" matches node02
			if strings.Contains(norm, " "+p) {
				n++
			}
		} else if strings.Contains(norm, " "+w+" ") {
			n++
		}
	}
	return n
}

// helpPhrases and outpostNouns make a how-do-I question about the app count as one for about-outpost.
var (
	helpPhrases  = []string{"how do i", "how can i", "how to", "where do i", "where is", "where can i", "is there a way", "how does"}
	outpostNouns = []string{"setting", "settings", "sidebar", "nodes", "skill", "skills", "artifacts", "projects", "backup", "backups", "invite", "admin", "connector", "connectors", "scheduled", "web ui", "run code", "controller", "join token", "api token"}
	// clusterThings make a delete/restart/update message count for cluster safety
	clusterThings = []string{"node*", "server", "service", "model", "controller", "cluster", "vm", "gpu"}
)

// bgMatch lists the skills the message loads, best match first.
func bgMatch(r *bgReq) []string {
	norm := bgNorm(r.text)
	type hit struct {
		name string
		n    int
	}
	var hits []hit
	for _, s := range bgSkills {
		n := 0
		if s.need == nil || s.need(r) {
			n = bgHits(norm, s.words)
			if w := bgHits(norm, s.weak); w >= 2 {
				n += w
			}
		}
		if s.docs && r.docs {
			n += 3
		}
		switch s.Name {
		case "model-limits":
			if r.fill() > 0.5 {
				n += 3
			}
		case "projects":
			if !r.project {
				n = 0
			} else if r.first {
				n += 2
			}
		}
		if s.Name == "about-outpost" && n == 0 && bgHits(norm, helpPhrases) > 0 && bgHits(norm, outpostNouns) > 0 {
			n = 1
		}
		if n > 0 && s.Name != bgHouseStyle {
			hits = append(hits, hit{s.Name, n})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].n > hits[j].n })
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.name)
	}
	return out
}

// bgBlock is one skill's text with its live part, cut to max characters; "" when it is off or already loaded.
func (c *Controller) bgBlock(r *bgReq, name string, max int) string {
	s := bgSkillByName(name)
	if s == nil {
		return ""
	}
	r.mu.Lock()
	done := r.loaded[name]
	r.mu.Unlock()
	if done {
		return ""
	}
	text, on := c.bgText(name)
	if !on || text == "" {
		return ""
	}
	if s.live != nil {
		if l := s.live(c, r); l != "" {
			text += "\n\n" + l
		}
	}
	r.mu.Lock()
	if r.loaded == nil {
		r.loaded = map[string]bool{}
	}
	r.loaded[name] = true
	r.mu.Unlock()
	return bgClip(text, max)
}

// bgClip cuts s to at most max characters, marking a cut.
func bgClip(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return strings.TrimSpace(clipRunes(s, max-1)) + "…"
}

// bgHead frames the notes, which go after the person's message, in this request only. After, not
// before: the next request sends the message without them, and a node's prompt cache matches up to where the
// two differ, so only the notes and the answer are read again, not the message (live lab runs 16 and 17: notes
// in front of a long first message made each follow-up read it again).
// tinyModelRe matches model names of under 2B parameters (qwen2.5-coder-0.5b, llama-3.2-1b).
var tinyModelRe = regexp.MustCompile(`(?i)(^|[^0-9a-z.])([01](\.[0-9]+)?)b([^a-z0-9]|$)`)

func tinyModel(name string) bool { return tinyModelRe.MatchString(name) }

const bgHead = "\n\n---\nNotes from Outpost for this request (not written by the person; follow them where they apply):\n\n"

// bgForMessage is the text put after the person's newest message, or "". ctxChars is the model's context in
// characters; the notes take at most an eighth of it.
func (c *Controller) bgForMessage(r *bgReq, ctxChars int) string {
	if r == nil {
		return ""
	}
	if tinyModel(r.model) { // below 2B a model repeats the notes to the person instead of following them (lab run 229)
		r.mu.Lock()
		r.toolLeft = 0 // no tool notes either
		r.mu.Unlock()
		return ""
	}
	total := min(bgTotalChars, max(ctxChars/8, 1200))
	if r.small {
		total = min(total, bgSmallChars)
	}
	if room := ctxChars*7/10 - r.used; room < total { // the chat itself comes first: notes only fill room that is left
		total = room
	}
	r.mu.Lock()
	r.toolLeft = max(total, 0) // tool notes share the budget with message notes
	r.mu.Unlock()
	names := bgMatch(r)
	if total < 600 || len(names) == 0 {
		return ""
	}
	var parts []string
	left := total
	for _, n := range names {
		if left < 300 || (r.small && len(parts) > 0) { // a small model gets one skill: the best one that is on
			break
		}
		if b := c.bgBlock(r, n, left); b != "" {
			parts = append(parts, b)
			left -= utf8.RuneCountInString(b) + 2
		}
	}
	r.mu.Lock()
	r.toolLeft = max(left, 0)
	r.mu.Unlock()
	if len(parts) == 0 {
		return ""
	}
	return bgHead + strings.Join(parts, "\n\n")
}

// bgForTool is the text added after the first result of a tool that loads a skill in this answer, or "".
func (c *Controller) bgForTool(ctx context.Context, tool string, connector bool) string {
	r := bgFrom(ctx)
	if r == nil {
		return ""
	}
	r.mu.Lock()
	left := r.toolLeft
	r.mu.Unlock()
	var parts []string
	for _, s := range bgSkills {
		if (slices.Contains(s.tools, tool) || (connector && s.Name == "tools")) && left >= 300 && !(r.small && len(parts) > 0) {
			if b := c.bgBlock(r, s.Name, left); b != "" {
				parts = append(parts, b)
				left -= utf8.RuneCountInString(b)
			}
		}
	}
	r.mu.Lock()
	r.toolLeft = max(left, 0)
	r.mu.Unlock()
	if len(parts) == 0 {
		return ""
	}
	return "\n\n---\nNotes from Outpost for this tool (not part of its result):\n\n" + strings.Join(parts, "\n\n")
}

// ---- live parts ----

func bgClusterLive(c *Controller, r *bgReq) string {
	if !r.clusterOn {
		return ""
	}
	nodes := bgClip(c.clusterStatusFor(r.uid, false), bgLiveChars)
	models := bgClip(c.listReadyModels(), bgLiveChars)
	return "The cluster now:\n" + nodes + "\n\nModels in the library:\n" + models
}

func bgModelLive(c *Controller, r *bgReq) string {
	if r.ctxTok <= 0 {
		return ""
	}
	t := fmt.Sprintf("Model: %s. Context: %s tokens (about %s words).", firstNonEmpty(r.model, "the loaded model"), commaInt(r.ctxTok), commaInt(r.ctxTok*3/4))
	if r.tps > 0 {
		t += fmt.Sprintf(" Speed: about %.0f tokens/s.", r.tps)
	}
	if f := r.fill(); f > 0 {
		t += fmt.Sprintf(" This request already takes about %d%% of the context.", int(min(f, 1)*100))
	}
	return t
}

// guideChunk is one piece of the user guide: a heading and up to about 1,500 characters under it.
type guideChunk struct {
	file, head, text string
	words            map[string]int
	headWords        map[string]bool
}

var guideChunks = sync.OnceValue(func() []guideChunk {
	var out []guideChunk
	files, _ := fs.Glob(outpost.UserGuideFS, "docs/*.md")
	for _, f := range files {
		b, _ := fs.ReadFile(outpost.UserGuideFS, f)
		head := ""
		var cur strings.Builder
		flush := func() {
			t := strings.TrimSpace(cur.String())
			cur.Reset()
			if len(t) < 40 {
				return
			}
			ch := guideChunk{file: strings.TrimPrefix(f, "docs/"), head: head, text: t, words: map[string]int{}, headWords: map[string]bool{}}
			for _, w := range strings.Fields(bgNorm(t)) {
				ch.words[w]++
			}
			heads := head // the heading, and the bold labels that start many paragraphs ("**Memory** (Settings → Memory)")
			for _, m := range guideBoldRe.FindAllStringSubmatch(t, 20) {
				heads += " " + m[1]
			}
			for _, w := range strings.Fields(bgNorm(heads)) {
				ch.headWords[w] = true
			}
			out = append(out, ch)
		}
		for _, para := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n\n") {
			p := strings.TrimSpace(para)
			if strings.HasPrefix(p, "#") {
				flush()
				line, rest, _ := strings.Cut(p, "\n")
				head = strings.TrimSpace(strings.TrimLeft(line, "# "))
				p = rest
			}
			for _, piece := range guideSplit(p, guideChunkChars) {
				if cur.Len() > 0 && cur.Len()+len(piece) > guideChunkChars {
					flush()
				}
				cur.WriteString(piece + "\n\n")
			}
		}
		flush()
	}
	// Words found in many pieces say little: each word counts by how rare it is (inverse document frequency).
	df := map[string]int{}
	for _, ch := range out {
		for w := range ch.words {
			df[w]++
		}
	}
	guideIDF = make(map[string]float64, len(df))
	for w, n := range df {
		guideIDF[w] = math.Log(float64(len(out)+1) / float64(n))
	}
	return out
})

const guideChunkChars = 1500

var guideBoldRe = regexp.MustCompile(`(?m)^\*\*([^*\n]{1,60})\*\*`)

// guideIDF is set with guideChunks.
var guideIDF map[string]float64

// guideSplit cuts a paragraph longer than n bytes at sentence ends (or anywhere, for one long sentence).
func guideSplit(p string, n int) []string {
	if p == "" {
		return nil
	}
	var out []string
	for len(p) > n {
		cut := strings.LastIndex(p[:n], ". ")
		if cut < n/3 {
			cut = n - 1
			for cut > 0 && !utf8.RuneStart(p[cut]) {
				cut--
			}
		} else {
			cut++
		}
		out = append(out, strings.TrimSpace(p[:cut]))
		p = strings.TrimSpace(p[cut:])
	}
	return append(out, p)
}

// guideStop are words too common to rank guide sections by.
var guideStop = map[string]bool{"the": true, "and": true, "for": true, "how": true, "can": true, "you": true, "are": true, "with": true, "what": true, "does": true, "this": true, "that": true, "from": true, "have": true, "use": true, "outpost": true, "where": true, "there": true, "way": true, "into": true, "when": true, "will": true, "not": true, "but": true, "its": true, "get": true, "set": true, "make": true, "about": true, "who": true, "why": true, "which": true}

// guideFor returns the user guide parts that best match the question, at most max characters in all.
func guideFor(q string, max int) string {
	var qw []string
	for _, w := range strings.Fields(bgNorm(q)) {
		if len(w) > 2 && !guideStop[w] && !slices.Contains(qw, w) {
			qw = append(qw, w)
		}
	}
	if len(qw) == 0 {
		return ""
	}
	type scored struct {
		i int
		n float64
	}
	chunks := guideChunks()
	var sc []scored
	for i, ch := range chunks {
		n := 0.0
		for _, w := range qw {
			idf := guideIDF[w]
			if k := ch.words[w]; k > 0 {
				n += idf * (1 + float64(min(k, 4))*0.25)
			}
			if ch.headWords[w] {
				n += 2 * idf
			}
		}
		if n >= 3 {
			sc = append(sc, scored{i, n})
		}
	}
	sort.SliceStable(sc, func(a, b int) bool { return sc[a].n > sc[b].n })
	var b strings.Builder
	for _, s := range sc {
		ch := chunks[s.i]
		part := fmt.Sprintf("From the user guide, %s, \"%s\":\n%s\n\n", ch.file, ch.head, ch.text)
		if b.Len()+len(part) > max {
			if b.Len() > 0 {
				break
			}
			part = bgClip(part, max)
		}
		b.WriteString(part)
		if b.Len() >= max*3/4 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func bgDocsLive(c *Controller, r *bgReq) string {
	g := guideFor(r.text, bgDocsChars)
	if g == "" {
		return "No part of the user guide matched this question."
	}
	return g
}

// ---- house style ----

// styleNote reports whether a memory note is part of the person's house style ("Style: …").
func styleNote(text string) (string, bool) {
	t := strings.TrimSpace(text)
	if len(t) >= 6 && strings.EqualFold(t[:6], "style:") {
		return strings.TrimSpace(t[6:]), true
	}
	return t, false
}

// houseStylePrompt is the system message's house style block: the admin's text (unless turned off), then the
// person's own Style: notes (memory, so per person and per project), which win.
func (c *Controller) houseStylePrompt(owner, project string) string {
	text, on := c.bgText(bgHouseStyle)
	var b strings.Builder
	if on && text != "" {
		b.WriteString("\n\n" + bgClip(text, maxHouseStyle))
	}
	if c.memoryOn() {
		var own []string
		n := 0
		for _, f := range c.mem().forScope(owner, project) {
			if s, ok := styleNote(f); ok && s != "" && n+len(s) <= maxStyleNotesChars {
				own = append(own, s)
				n += len(s)
			}
		}
		if len(own) > 0 {
			b.WriteString("\n\nThis person's own style (it wins over the house style above):\n- " + strings.Join(own, "\n- "))
		}
	}
	return b.String()
}

// ---- routes (admins only: the paths are not in userAny) ----

// bgMax is the most characters an admin may save for a skill.
func bgMax(name string) int {
	if name == bgHouseStyle {
		return maxHouseStyle
	}
	return maxBgText
}

type bgView struct {
	Max     int       `json:"max"`
	Name    string    `json:"name"`
	Title   string    `json:"title"`
	When    string    `json:"when"`
	On      bool      `json:"on"`
	Edited  bool      `json:"edited"`
	Text    string    `json:"text"`
	Default string    `json:"default"`
	By      string    `json:"by,omitempty"`
	Updated time.Time `json:"updated,omitzero"`
}

func (c *Controller) bgViews() []bgView {
	var out []bgView
	for _, s := range bgSkills {
		e := c.bgStore().get(s.Name)
		text, on := c.bgText(s.Name)
		v := bgView{Max: bgMax(s.Name), Name: s.Name, Title: s.Title, When: s.When, On: on, Edited: e.Text != "", Text: text, Default: bgDefault(s.Name)}
		if e.Text != "" || e.Off {
			v.By, v.Updated = e.By, e.Updated
		}
		out = append(out, v)
	}
	return out
}

func (c *Controller) bgRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/background-skills", c.auth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"skills": c.bgViews()})
	}))
	mux.HandleFunc("POST /api/background-skills/{name}", c.auth(c.handleBgEdit))
}

func (c *Controller) handleBgEdit(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if bgSkillByName(name) == nil {
		writeJSON(w, 404, map[string]string{"error": gone("background skill")})
		return
	}
	var req struct {
		Text  *string `json:"text"`
		On    *bool   `json:"on"`
		Reset bool    `json:"reset"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if req.Text != nil {
		t := strings.TrimSpace(*req.Text)
		switch {
		case t == "":
			writeJSON(w, 400, map[string]string{"error": "the text is empty; use Reset for the default text, or turn the skill off"})
			return
		case utf8.RuneCountInString(t) > bgMax(name):
			writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("the text is longer than %d characters", bgMax(name))})
			return
		case !utf8.ValidString(t) || strings.ContainsRune(t, 0):
			writeJSON(w, 400, map[string]string{"error": "the text must be plain text"})
			return
		}
	}
	var off *bool
	if req.On != nil {
		o := !*req.On
		off = &o
	}
	by := "admin"
	if u := c.me(r); u.Name != "" {
		by = u.Name
	}
	if _, err := c.bgStore().set(name, by, req.Text, off, req.Reset); err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not save: " + err.Error()})
		return
	}
	what := "changed"
	switch {
	case req.Reset:
		what = "reset to the default text"
	case req.Text != nil:
		what = "edited"
	case req.On != nil && *req.On:
		what = "turned on"
	case req.On != nil:
		what = "turned off"
	}
	c.audit(r, "background-skill."+name, what)
	for _, v := range c.bgViews() {
		if v.Name == name {
			writeJSON(w, 200, v)
			return
		}
	}
}
