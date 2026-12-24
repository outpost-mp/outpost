package main

// What a chat still gets right once it has grown past the model's context. The conversations and the questions
// about them are in testing/chat_memory/ (README.md there says how to run this against a real model). Without
// OUTPOST_MEMORY_URL only the files are checked, and no model is asked.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const memoryDir = "../../testing/chat_memory"

type memQuestion struct {
	kind, ask string
	want, not []*regexp.Regexp
}

func (q memQuestion) right(answer string) bool {
	for _, r := range q.want {
		if !r.MatchString(answer) {
			return false
		}
	}
	for _, r := range q.not {
		if r.MatchString(answer) {
			return false
		}
	}
	return strings.TrimSpace(answer) != ""
}

type memTalk struct {
	name  string
	turns []ChatMessage // the messages, or Role "fill" with the number of exchanges about something else
	asks  []memQuestion
}

// readMemTalk reads a conversation file: "U:" and "A:" messages (they may run over several lines), "fill N", then "Q kind:" with "want:" and "not:" patterns.
func readMemTalk(t *testing.T, path string) memTalk {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := memTalk{name: strings.TrimSuffix(filepath.Base(path), ".txt")}
	for n, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		key, rest, _ := strings.Cut(line, ": ")
		last := len(m.asks) - 1
		switch {
		case key == "U":
			m.turns = append(m.turns, ChatMessage{Role: "user", Content: rest})
		case key == "A":
			m.turns = append(m.turns, ChatMessage{Role: "assistant", Content: rest})
		case strings.HasPrefix(line, "fill "):
			m.turns = append(m.turns, ChatMessage{Role: "fill", Content: line[5:]})
		case strings.HasPrefix(key, "Q "):
			m.asks = append(m.asks, memQuestion{kind: key[2:], ask: rest})
		case key == "want" && last >= 0:
			m.asks[last].want = append(m.asks[last].want, regexp.MustCompile(rest))
		case key == "not" && last >= 0:
			m.asks[last].not = append(m.asks[last].not, regexp.MustCompile(rest))
		case last < 0 && len(m.turns) > 0:
			m.turns[len(m.turns)-1].Content += "\n" + line
		default:
			t.Fatalf("%s line %d: %q", path, n+1, line)
		}
	}
	for i := range m.turns {
		m.turns[i].Content = strings.TrimSpace(m.turns[i].Content)
	}
	return m
}

// messages is the conversation with its fillers, taken from the bank from exchange `from` on.
func (m memTalk) messages(bank []ChatMessage, from, times int) []ChatMessage {
	var out []ChatMessage
	at := from * 2
	for _, t := range m.turns {
		if t.Role != "fill" {
			out = append(out, t)
			continue
		}
		n, _ := strconv.Atoi(t.Content)
		for range n * times {
			out = append(out, bank[at%len(bank)], bank[(at+1)%len(bank)])
			at += 2
		}
	}
	return out
}

func memTalks(t *testing.T) (bank []ChatMessage, talks []memTalk) {
	t.Helper()
	files, _ := filepath.Glob(memoryDir + "/*-*.txt")
	for _, f := range files {
		talks = append(talks, readMemTalk(t, f))
	}
	return readMemTalk(t, memoryDir+"/filler.txt").turns, talks
}

func TestChatMemoryFiles(t *testing.T) {
	bank, talks := memTalks(t)
	if len(talks) < 6 || len(bank) < 40 {
		t.Fatalf("%d conversations, %d filler messages", len(talks), len(bank))
	}
	var filler strings.Builder
	for _, m := range bank {
		filler.WriteString(m.Content + "\n")
	}
	for _, m := range talks {
		var said strings.Builder
		for i, c := range m.messages(bank, 0, 1) {
			if want := []string{"user", "assistant"}[i%2]; c.Role != want {
				t.Fatalf("%s: message %d is from %s", m.name, i, c.Role)
			}
			said.WriteString(c.Content + "\n")
		}
		for _, q := range m.asks {
			if len(q.want) == 0 {
				t.Errorf("%s: %q has no answer", m.name, q.ask)
			}
			for _, w := range q.want {
				if q.kind != "instruction" && !w.MatchString(said.String()) {
					t.Errorf("%s: %q: the conversation does not say %s", m.name, q.ask, w)
				}
			}
		}
	}
}

// memModel sends one request to the real model, with the settings a node would use.
func memModel(url, model string, seed int, spec InferenceSpec) (string, error) {
	msgs := make([]map[string]any, len(spec.Messages))
	for i, m := range spec.Messages {
		msgs[i] = map[string]any{"role": m.Role, "content": m.Content}
	}
	body := map[string]any{"model": model, "messages": msgs, "max_tokens": spec.Params.MaxTokens, "seed": seed, "chat_template_kwargs": map[string]any{"enable_thinking": false}}
	if t := spec.Params.Temperature; t != nil {
		body["temperature"] = *t
	}
	applySampling(body, model, true)
	b, _ := json.Marshal(body)
	req, err := http.NewRequest("POST", strings.TrimRight(url, "/")+"/v1/chat/completions", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if key := os.Getenv("OUTPOST_MEMORY_KEY"); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &out) != nil || len(out.Choices) == 0 {
		return "", fmt.Errorf("%s: %s", resp.Status, clip(string(raw), 300))
	}
	return out.Choices[0].Message.Content, nil
}

func envInt(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return def
}

func TestChatMemoryGrade(t *testing.T) {
	url := os.Getenv("OUTPOST_MEMORY_URL")
	if url == "" {
		t.Skip("set OUTPOST_MEMORY_URL to a llama-server (testing/chat_memory/README.md)")
	}
	defer func(d time.Duration) { notesWait = d }(notesWait)
	notesWait = time.Hour // the test measures what is remembered, not how fast this machine is
	model := firstNonEmpty(os.Getenv("OUTPOST_MEMORY_MODEL"), "qwen3.5")
	ctxTok, runs, first, times := envInt("OUTPOST_MEMORY_CTX", 8192), envInt("OUTPOST_MEMORY_RUNS", 1), envInt("OUTPOST_MEMORY_FIRST", 1), envInt("OUTPOST_MEMORY_FILL", 1)
	mode := firstNonEmpty(os.Getenv("OUTPOST_MEMORY_MODE"), "chat") // chat: as Outpost answers; full: everything is sent; cut: old messages are dropped
	set := os.Getenv("OUTPOST_MEMORY_SET")                          // start of the file names: tune, held, or one conversation
	bank, talks := memTalks(t)
	talks = slices.DeleteFunc(talks, func(m memTalk) bool { return !strings.HasPrefix(m.name, set) })

	var log *os.File
	if p := os.Getenv("OUTPOST_MEMORY_LOG"); p != "" {
		var err error
		if log, err = os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err != nil {
			t.Fatal(err)
		}
		defer log.Close()
	}
	record := func(v map[string]any) {
		if log != nil {
			b, _ := json.Marshal(v)
			log.Write(append(b, '\n'))
		}
	}
	type score struct{ right, all int }
	byKind, bySeed := map[string]*score{}, map[string]*score{}
	add := func(m map[string]*score, k string, ok bool) {
		if m[k] == nil {
			m[k] = &score{}
		}
		m[k].all++
		if ok {
			m[k].right++
		}
	}
	for seed := first; seed < first+runs; seed++ {
		for n, talk := range talks {
			c := chatController(t)
			c.nodes["n"].LoadPrefs.Ctx = ctxTok
			var specs []InferenceSpec
			var mu sync.Mutex
			fakeInferNode(t, c, "n", &specs, &mu)
			var sumTime time.Duration
			sums := 0
			hold := func(spec InferenceSpec) string { // the only call made through the node here is the summary
				start := time.Now()
				out, err := memModel(url, model, seed, spec)
				if err != nil {
					t.Errorf("summary: %v", err)
				}
				sums++
				sumTime += time.Since(start)
				record(map[string]any{"talk": talk.name, "seed": seed, "request": spec.Messages[len(spec.Messages)-1].Content, "summary": out})
				return out
			}
			fakeInferHold.Store(&hold)
			ch := &Chat{ID: "chat_mem", Node: "auto", Created: time.Now(), Updated: time.Now(), dir: c.chatsDir()}
			c.chats[ch.ID] = ch
			maxOut := chatOutCap(ctxTok, 0)
			most := (ctxTok - maxOut) * 3
			budget := most / 2 // as in a chat with tools, which is the usual one
			view := func(hist []ChatMessage) []ChatMessage {
				switch mode {
				case "full":
					return hist
				case "chat":
					hist, _ = c.withSummary(t.Context(), ch.ID, "n", hist, budget, most)
				}
				return fitHistoryIn(hist, budget, most)
			}
			hist := []ChatMessage{{Role: "system", Content: c.chatSystemPrompt("", "")}}
			for _, m := range talk.messages(bank, 5*n+7*seed, times) {
				hist = append(hist, m)
				if m.Role == "user" { // the chat grew message by message, and its summary with it
					view(append([]ChatMessage(nil), hist...))
				}
			}
			for _, q := range talk.asks {
				spec := InferenceSpec{Messages: view(append(append([]ChatMessage(nil), hist...), ChatMessage{Role: "user", Content: q.ask})), Params: InferenceParams{MaxTokens: 250}}
				answer, err := memModel(url, model, seed, spec)
				if err != nil {
					t.Fatalf("%s: %v", q.ask, err)
				}
				ok := q.right(answer)
				add(byKind, q.kind, ok)
				add(bySeed, fmt.Sprintf("%s run %d", talk.name, seed), ok)
				record(map[string]any{"talk": talk.name, "seed": seed, "kind": q.kind, "ask": q.ask, "right": ok, "answer": answer, "chars": chatChars(spec.Messages)})
			}
			fakeInferHold.Store(nil)
			s := bySeed[fmt.Sprintf("%s run %d", talk.name, seed)]
			t.Logf("%-13s run %d: %d of %d right, %d summaries in %s", talk.name, seed, s.right, s.all, sums, sumTime.Round(time.Second))
		}
	}
	var kinds []string
	total := score{}
	for k, s := range byKind {
		kinds = append(kinds, k)
		total.right += s.right
		total.all += s.all
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		t.Logf("%-12s %3d of %3d", k, byKind[k].right, byKind[k].all)
	}
	t.Logf("%s, context %d, mode %s: %d of %d right (%d%%)", model, ctxTok, mode, total.right, total.all, 100*total.right/max(total.all, 1))
}
