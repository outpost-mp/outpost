package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Grades web search and research on saved pages (testing/web_grade): questions with known answers over a small made-up web,
// served from here, so that a result does not change with the live web. TestWebGradeReading needs no model and runs with the
// unit tests: does what a chat gets from read_page hold the answer? TestWebGradeModel asks a real model; see
// testing/web_grade/README.md.

type webGradePage struct {
	URL, File, Title, Snippet, Type string
	Boost                           float64
	Status                          int
	body                            []byte
	words                           map[string]int
	n                               int
}

type webGradeQuestion struct {
	ID, Kind, Q string
	Want, Not   []string
	Held        bool
	Evidence    []struct{ URL, Text string }
}

const webGradeDir = "../../testing/web_grade"

func webGradeQuestions(t testing.TB) []webGradeQuestion {
	t.Helper()
	var qs []webGradeQuestion
	b, err := os.ReadFile(filepath.Join(webGradeDir, "questions.json"))
	if err == nil {
		err = json.Unmarshal(b, &qs)
	}
	if err != nil {
		t.Fatal(err)
	}
	return qs
}

// webGradeSite puts the saved pages where the internet was: every address a lookup connects to is this server, and the
// search engine is a results page in DuckDuckGo's layout that ranks the saved pages by words.
func webGradeSite(t testing.TB) map[string]*webGradePage {
	t.Helper()
	var list []*webGradePage
	b, err := os.ReadFile(filepath.Join(webGradeDir, "site.json"))
	if err == nil {
		err = json.Unmarshal(b, &list)
	}
	if err != nil {
		t.Fatal(err)
	}
	words := regexp.MustCompile(`[\p{L}\p{N}]+`)
	split := func(s string) []string {
		var out []string
		for _, w := range words.FindAllString(strings.ToLower(s), -1) {
			if len(w) > 3 {
				w = strings.TrimSuffix(w, "s")
			}
			out = append(out, w)
		}
		return out
	}
	pages, df := map[string]*webGradePage{}, map[string]int{}
	for _, p := range list {
		if p.body, err = os.ReadFile(filepath.Join(webGradeDir, "site", p.File)); err != nil {
			t.Fatal(err)
		}
		p.words = map[string]int{}
		text := strings.Repeat(p.Title+" ", 3) + strings.Repeat(p.Snippet+" ", 2)
		if strings.HasPrefix(p.Type, "text/") {
			text += reTag.ReplaceAllString(string(p.body), " ")
		}
		for _, w := range split(text) {
			p.words[w]++
			p.n++
		}
		for w := range p.words {
			df[w]++
		}
		pages[p.URL] = p
	}
	search := func(q string) []*webGradePage {
		score := map[*webGradePage]float64{}
		for _, w := range split(q) {
			for _, p := range list {
				if tf := float64(p.words[w]); tf > 0 {
					score[p] += math.Log(1+float64(len(list))/float64(df[w])) * tf / (tf + 0.5 + float64(p.n)/400) * p.Boost
				}
			}
		}
		var out []*webGradePage
		for _, p := range list {
			if score[p] > 1.5 {
				out = append(out, p)
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return score[out[i]] > score[out[j]] })
		return out[:min(len(out), 10)]
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "search.example" {
			fmt.Fprint(w, "<html><body>")
			res := search(r.FormValue("q"))
			for _, p := range res {
				fmt.Fprintf(w, `<div class="result"><a rel="nofollow" class="result__a" href="//duckduckgo.com/l/?uddg=%s">%s</a><a class="result__snippet" href="x">%s</a></div>`,
					url.QueryEscape(p.URL), html.EscapeString(p.Title), html.EscapeString(p.Snippet))
			}
			if len(res) == 0 {
				fmt.Fprint(w, `<div class="no-results">No results.</div>`)
			}
			return
		}
		p := pages["http://"+r.Host+r.URL.Path]
		if p == nil {
			http.Error(w, "404 page not found", 404)
			return
		}
		w.Header().Set("Content-Type", p.Type)
		w.WriteHeader(p.Status)
		w.Write(p.body)
	}))
	t.Cleanup(srv.Close)
	oldDial, oldDDG, oldGap, oldNow, oldOpen := webDial, ddgURL, ddgGap, chatNow, resultPageFetch
	t.Cleanup(func() { webDial, ddgURL, ddgGap, chatNow, resultPageFetch = oldDial, oldDDG, oldGap, oldNow, oldOpen })
	webDial = func(*net.Dialer) func(context.Context, string, string) (net.Conn, error) {
		return func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, srv.Listener.Addr().String())
		}
	}
	resultPageFetch = func(ctx context.Context, address string) (webPage, error) {
		return fetchWebPageMax(ctx, address, false, resultsPageMax, resultsDocMax)
	}
	ddgURL, ddgGap = "http://search.example/html/", 0
	chatNow = func() time.Time { return time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC) }
	searchState.Lock()
	searchState.blockedUntil, searchState.noNetUntil = time.Time{}, time.Time{}
	searchState.Unlock()
	return pages
}

func webGradeRead(c *Controller, u, ask string, capChars int) string {
	args, _ := json.Marshal(map[string]string{"url": u})
	var call WireToolCall
	call.Function.Name, call.Function.Arguments = "read_page", string(args)
	return c.runChatTool(context.Background(), call, capChars, &webStats{ask: ask})
}

// TestWebGradeReading: the page that holds the answer gives it to the model at the first read, in a chat with an 8,192 token
// context, and a page that could not be read says so instead of passing for one.
func TestWebGradeReading(t *testing.T) {
	pages := webGradeSite(t)
	c := chatController(t)
	const capChars = 7168 // what chatWithToolset gives one result there
	for _, q := range webGradeQuestions(t) {
		for _, e := range q.Evidence {
			if pages[e.URL] == nil {
				t.Errorf("%s: no page %s", q.ID, e.URL)
				continue
			}
			if got := webGradeRead(c, e.URL, q.Q, capChars); !regexp.MustCompile(e.Text).MatchString(got) {
				t.Errorf("%s (%s): %s does not give %q:\n%s", q.ID, q.Kind, e.URL, e.Text, searchClip(got, 300))
			}
		}
	}
	for u, p := range pages {
		if strings.HasPrefix(p.Title, "Just a") || p.Title == "SeaBus" || p.Title == "Log in" || p.Status != 200 || strings.Contains(string(p.body), "could not be found") {
			if got := webGradeRead(c, u, "", capChars); !strings.HasPrefix(got, "Error: ") {
				t.Errorf("%s cannot be read, but the model is given: %s", u, searchClip(got, 300))
			}
		}
	}
}

// TestWebGradeModel asks a llama-server (started with --jinja) the questions and writes what it answered to a file, for
// testing/grade_web.py to mark.
//
//	OUTPOST_WEB_GRADE_URL=http://127.0.0.1:9110 OUTPOST_WEB_GRADE_OUT=/tmp/new.jsonl go test ./cmd/outpost -run TestWebGradeModel -v -timeout 0
//
// _TIMES sets the rounds (default 1), _ONLY names questions, _PART is tuned (default), held or all, _MODE is chat (default),
// once (what models of about 3B get) or research, _LABEL goes into the file. A run started again goes on where it stopped.
func TestWebGradeModel(t *testing.T) {
	env := func(k, def string) string { return firstNonEmpty(os.Getenv(k), def) }
	base := strings.TrimRight(env("OUTPOST_WEB_GRADE_URL", ""), "/")
	if base == "" {
		t.Skip("set OUTPOST_WEB_GRADE_URL to a llama-server started with --jinja")
	}
	webGradeSite(t)
	mode, part, label, file := env("OUTPOST_WEB_GRADE_MODE", "chat"), env("OUTPOST_WEB_GRADE_PART", "tuned"), env("OUTPOST_WEB_GRADE_LABEL", ""), env("OUTPOST_WEB_GRADE_OUT", "/tmp/web-grade.jsonl")
	times, _ := strconv.Atoi(env("OUTPOST_WEB_GRADE_TIMES", "1"))
	only := env("OUTPOST_WEB_GRADE_ONLY", "")
	done := map[string]bool{}
	key := func(id string, round int) string { return fmt.Sprint(mode, " ", id, " ", round) }
	if b, err := os.ReadFile(file); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			var r struct {
				ID, Mode string
				Round    int
			}
			if json.Unmarshal([]byte(l), &r) == nil && r.ID != "" {
				done[fmt.Sprint(r.Mode, " ", r.ID, " ", r.Round)] = true
			}
		}
	}
	for round := 1; round <= times; round++ {
		for _, q := range webGradeQuestions(t) {
			if part != "all" && q.Held != (part == "held") || only != "" && !strings.Contains(","+only+",", ","+q.ID+",") || done[key(q.ID, round)] {
				continue
			}
			var mu sync.Mutex
			var tools []string
			stat := &probeStat{}
			ask := probeInfer(base, false, stat)
			infer := func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
				mu.Lock()
				defer mu.Unlock()
				out, err := ask(ctx, spec)
				if err == nil {
					for _, tc := range out.ToolCalls {
						tools = append(tools, tc.Function.Name+" "+tc.Function.Arguments)
					}
				}
				return out, err
			}
			start := time.Now()
			hist := []ChatMessage{{Role: "system", Content: chatBase()}, {Role: "user", Content: q.Q}}
			text, note, fail := "", "", ""
			var lanes []ResearchLane
			if mode == "research" {
				c := chatController(t)
				c.peekLiveLocked("n").hb.LoadedModel = "qwen3.5-4b"
				c.nodes["n"].LoadPrefs.Ctx = 8192
				modelNode(t, c, "n", infer)
				msg := c.runResearch(context.Background(), &researchState{liveKey: "x"}, hist, func() {})
				text, note, fail, lanes = msg.Text, msg.Note, msg.Error, msg.Research.Lanes
			} else {
				c := chatController(t)
				model := "qwen3.5-4b"
				if mode == "once" {
					model = "qwen3.5-2b"
				}
				out, n, err := c.answerWithWeb(context.Background(), infer, model, hist, 8192, 1024)
				note = n
				if err != nil {
					fail = err.Error()
				} else {
					text = out.Text
				}
			}
			b, _ := json.Marshal(map[string]any{"id": q.ID, "kind": q.Kind, "mode": mode, "label": label, "round": round, "answer": text, "note": note, "error": fail,
				"tools": tools, "lanes": lanes, "secs": math.Round(time.Since(start).Seconds()), "prompt": stat.promptSum, "out": stat.outSum})
			f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			f.Write(append(b, '\n'))
			f.Close()
			t.Logf("%-16s %3.0fs %v | %s | %s %s", q.ID, time.Since(start).Seconds(), tools, clip(oneLine(text), 400), note, fail)
		}
	}
}
