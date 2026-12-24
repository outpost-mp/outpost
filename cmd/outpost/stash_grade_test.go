package main

// Grades the search in Artifacts over testing/kb_grade: does the passage that holds the answer reach the chat? The words-only
// half runs with the other tests. With an embedding model it is run by hand, against the servers a node would start:
//
//	OUTPOST_KB_EMBED=http://127.0.0.1:9101 OUTPOST_KB_MODEL=nomic-embed-text-v1.5-q8 \
//	  [OUTPOST_KB_RERANK=http://127.0.0.1:9103] [OUTPOST_KB_MORE=other.pdf:files.md] [OUTPOST_KB_OUT=asked.jsonl] \
//	  go test ./cmd/outpost -run TestStashGradeModel -v
//
// See testing/kb_grade/README.md.

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

type gradeQuestion struct {
	ID, Kind, Q, Before string
	Want, Not           []string
	Held                bool // written after the tuning: says whether it helps with questions it has not seen
	Evidence            []struct{ File, Text string }
}

type gradeSet struct {
	qs []gradeQuestion
	ix *stashIndex

	near float64
}

func loadGradeSet(t *testing.T) *gradeSet {
	t.Helper()
	dir := filepath.Join("..", "..", "testing", "kb_grade")
	raw, err := os.ReadFile(filepath.Join(dir, "questions.json"))
	if err != nil {
		t.Fatal(err)
	}
	g := &gradeSet{ix: &stashIndex{}}
	if err := json.Unmarshal(raw, &g.qs); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "docs", "*"))
	sort.Strings(files)
	for _, f := range append(files, filepath.SplitList(os.Getenv("OUTPOST_KB_MORE"))...) {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(f)
		text := string(data)
		if docKind(name) != "" {
			if text, _, err = extractDocument(name, data); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		g.ix.ps = append(g.ix.ps, cutPassages(name, name, text, 0, stashOverlapDefault)...)
	}
	return g
}

// gradePost calls a llama-server.
func gradePost(t *testing.T, url string, body any, out any) {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("%s: %s", url, raw)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatal(err)
	}
}

// gradeEmbedder returns vectors for texts and keeps them in a file, so that a second run with other settings is quick.
func gradeEmbedder(t *testing.T, base, model string) func(role string, texts []string) [][]float32 {
	path := filepath.Join(os.TempDir(), "outpost-kb-"+filepath.Base(model)+".gob")
	kept := map[string][]float32{}
	if f, err := os.Open(path); err == nil {
		_ = gob.NewDecoder(f).Decode(&kept)
		f.Close()
	}
	return func(role string, texts []string) [][]float32 {
		var need []string
		for i, s := range texts {
			texts[i] = embedPrefix(model, role) + clipForEmbed(s)
			if kept[texts[i]] == nil {
				need = append(need, texts[i])
			}
		}
		for len(need) > 0 {
			n := min(len(need), 32)
			var r struct {
				Data []struct {
					Index     int
					Embedding []float32
				}
			}
			gradePost(t, base+"/v1/embeddings", map[string]any{"input": need[:n]}, &r)
			for _, d := range r.Data {
				normalize(d.Embedding)
				kept[need[d.Index]] = d.Embedding
			}
			if need = need[n:]; len(need) == 0 {
				if f, err := os.Create(path); err == nil {
					_ = gob.NewEncoder(f).Encode(kept)
					f.Close()
				}
			}
		}
		out := make([][]float32, len(texts))
		for i, s := range texts {
			out[i] = kept[s]
		}
		return out
	}
}

// gradeResult is what one question's search gave the chat.
type gradeResult struct {
	q     gradeQuestion
	given []StashHit
	chat  []ChatMessage // what the model is sent
	ranks []int         // place of each piece of evidence among the passages given, 0 for not there
}

func (r gradeResult) found() bool {
	for _, n := range r.ranks {
		if n == 0 {
			return false
		}
	}
	return len(r.ranks) > 0
}

// grade asks every question of the set. vec and score may be nil: no embedding model, no reranker.
func (g *gradeSet) grade(vec func(q string) []float32, score func(q string, docs []string) []float64) (out []gradeResult) {
	for _, q := range g.qs {
		var hist []ChatMessage
		if q.Before != "" {
			hist = append(hist, ChatMessage{Role: "user", Content: q.Before}, ChatMessage{Role: "assistant", Content: "That is in the documents; see the passage named there."})
		}
		ask := stashQuestion(append(hist, ChatMessage{Role: "user", Content: q.Q}))
		var qv []float32
		if vec != nil {
			qv = vec(ask)
		}
		k := stashChatK
		if score != nil {
			k = rerankMaxDocs
		}
		hits := g.ix.search(ask, qv, k)
		if score != nil {
			var cand []StashHit
			var docs []string
			for _, h := range hits {
				if h.relevant() {
					cand, docs = append(cand, h), append(docs, clipRunes(h.Text, rerankDocChars))
				}
			}
			if len(cand) > 1 {
				s := score(ask, docs)
				at := make([]int, len(cand))
				for i := range at {
					at[i] = i
				}
				sort.SliceStable(at, func(a, b int) bool { return s[at[a]] > s[at[b]] })
				hits = nil
				for _, i := range at {
					hits = append(hits, cand[i])
				}
			}
			hits = hits[:min(len(hits), stashChatK)]
		}
		r := gradeResult{q: q, ranks: make([]int, len(q.Evidence))}
		var views []hitView
		for _, h := range hits {
			h.near = g.near
			views = append(views, hitView{h, h.Res})
		}
		if !aboutStash(views) {
			views = nil
		}
		given, text := passagesFor(views, stashChatUse, stashChatChars, func(hitView) string { return "Documents" })
		r.chat = append([]ChatMessage{{Role: "system", Content: chatBase()}}, hist...)
		if len(given) > 0 {
			text = passagesPrompt("Documents", text)
		} else {
			text = nothingFoundPrompt("Documents")
		}
		r.chat = withSearchBrief(append(r.chat, ChatMessage{Role: "user", Content: q.Q}), text)
		for _, h := range given {
			r.given = append(r.given, h.StashHit)
			for i, e := range q.Evidence {
				if r.ranks[i] == 0 && h.Res == e.File && regexp.MustCompile(e.Text).MatchString(h.searched()) {
					r.ranks[i] = len(r.given)
				}
			}
		}
		out = append(out, r)
	}
	return out
}

func onlyHeld(rs []gradeResult, held bool) (out []gradeResult) {
	for _, r := range rs {
		if r.q.Held == held {
			out = append(out, r)
		}
	}
	return out
}

func gradeTable(rs []gradeResult) (found, asked int, table string) {
	type row struct{ n, found, first int }
	kinds, names := map[string]*row{}, []string{}
	var missed []string
	mrr, offered, all := 0.0, 0, 0
	for _, r := range rs {
		all += len(r.given)
		if len(r.q.Evidence) == 0 {
			offered += len(r.given)
			continue
		}
		k := kinds[r.q.Kind]
		if k == nil {
			k = &row{}
			kinds[r.q.Kind] = k
			names = append(names, r.q.Kind)
		}
		k.n, asked = k.n+1, asked+1
		if r.ranks[0] == 1 {
			k.first++
		}
		if r.ranks[0] > 0 {
			mrr += 1 / float64(r.ranks[0])
		}
		if r.found() {
			k.found, found = k.found+1, found+1
		} else {
			missed = append(missed, r.q.ID)
		}
	}
	var b strings.Builder
	for _, n := range names {
		fmt.Fprintf(&b, "  %-10s found %2d of %2d, first %2d\n", n, kinds[n].found, kinds[n].n, kinds[n].first)
	}
	fmt.Fprintf(&b, "  all        found %d of %d, mean reciprocal rank %.2f; passages given where there is no answer: %d, else %.1f\n  missed: %s\n", found, asked, mrr/float64(asked), offered, float64(all-offered)/float64(asked), strings.Join(missed, " "))
	return found, asked, b.String()
}

func TestStashGradeWords(t *testing.T) {
	g := loadGradeSet(t)
	for _, q := range g.qs { // the set itself: every answer is in a passage of its document
		for _, w := range append(q.Want, q.Not...) {
			if strings.LastIndex(w, "(?i)") > 0 { // the grader is in Python, which takes a flag at the beginning only
				t.Errorf("%s: %s", q.ID, w)
			}
		}
		for _, e := range q.Evidence {
			ok := false
			for _, p := range g.ix.ps {
				ok = ok || p.Res == e.File && regexp.MustCompile(e.Text).MatchString(p.searched())
			}
			if !ok {
				t.Errorf("%s: no passage of %s holds %s", q.ID, e.File, e.Text)
			}
		}
	}
	rs := g.grade(nil, nil)
	n, _, tuned := gradeTable(onlyHeld(rs, false))
	h, _, held := gradeTable(onlyHeld(rs, true))
	if n < 69 || h < 30 { // 71 and 31 when this was written; 56 and 26 before headings and tables were kept together
		t.Errorf("the search finds less than it did: %d and %d of the held-out ones", n, h)
	}
	t.Logf("%d passages, by words only:\n%sheld-out questions:\n%s", len(g.ix.ps), tuned, held)
}

func TestStashGradeModel(t *testing.T) {
	base, model := os.Getenv("OUTPOST_KB_EMBED"), os.Getenv("OUTPOST_KB_MODEL")
	if base == "" || model == "" {
		t.Skip("needs an embedding server: see the top of this file")
	}
	g := loadGradeSet(t)
	embed := gradeEmbedder(t, base, model)
	texts := make([]string, len(g.ix.ps))
	for i, p := range g.ix.ps {
		texts[i] = p.searched()
	}
	vecs := embed("document", texts)
	g.ix.dim, g.near = len(vecs[0]), nearFor(model)
	for _, v := range vecs {
		g.ix.vecs = append(g.ix.vecs, v...)
	}
	vec := func(q string) []float32 { return embed("query", []string{q})[0] }
	rs := g.grade(vec, nil)
	_, _, tuned := gradeTable(onlyHeld(rs, false))
	_, _, held := gradeTable(onlyHeld(rs, true))
	t.Logf("%d passages, with %s:\n%sheld-out questions:\n%s", len(g.ix.ps), model, tuned, held)
	raw, err := os.ReadFile(filepath.Join("..", "..", "testing", "kb_grade", "unrelated.txt"))
	if err != nil {
		t.Fatal(err)
	}
	other := &gradeSet{ix: g.ix, near: g.near}
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		other.qs = append(other.qs, gradeQuestion{Q: l})
	}
	with := 0
	for _, r := range other.grade(vec, nil) {
		if len(r.given) > 0 {
			with++
		}
	}
	t.Logf("questions that have nothing to do with the documents: %d of %d were given passages", with, len(other.qs))
	if out := os.Getenv("OUTPOST_KB_OUT"); out != "" { // for grade_answers.py ask
		var b bytes.Buffer
		for _, r := range rs {
			files := []string{}
			for _, h := range r.given {
				files = append(files, h.Res)
			}
			_ = json.NewEncoder(&b).Encode(map[string]any{"id": r.q.ID, "found": r.found(), "files": files, "messages": r.chat})
		}
		if err := os.WriteFile(out, b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if url := os.Getenv("OUTPOST_KB_RERANK"); url != "" {
		_, _, table := gradeTable(g.grade(vec, func(q string, docs []string) []float64 {
			var r json.RawMessage
			gradePost(t, url+"/v1/rerank", map[string]any{"query": q, "documents": docs}, &r)
			s, err := parseRerank(r, len(docs))
			if err != nil {
				t.Fatal(err)
			}
			return s
		}))
		t.Logf("and a reranker:\n%s", table)
	}
}
