package main

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// conceptEmbed is a stand-in embedding model that knows a few synonyms: texts about the same thing in other words
// get close vectors, which plain word matching cannot do. It records what it was asked to embed.
type conceptEmbed struct {
	mu    sync.Mutex
	texts []string
	fail  error
}

var recallConcepts = map[string]int{
	"runner": 0, "worker": 0, "agent": 0, "gitea": 0, "ci": 0,
	"soup": 1, "stew": 1, "broth": 1, "tomato": 1,
	"secrets": 2, "token": 2, "password": 2, "hunter2": 2,
}

func (f *conceptEmbed) embed(c *Controller, ctx context.Context, role string, texts []string) (*EmbedResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, f.fail
	}
	if role == "document" {
		f.texts = append(f.texts, texts...)
	}
	res := &EmbedResult{Model: "nomic-embed-text-v1.5-q8"}
	for _, t := range texts {
		v := make([]float32, 4)
		v[3] = 0.05 // never a zero vector
		for _, w := range tokenize(t) {
			if k, ok := recallConcepts[w]; ok {
				v[k]++
			}
		}
		normalize(v)
		res.Vectors = append(res.Vectors, v)
	}
	return res, nil
}

func (f *conceptEmbed) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.texts)
}

func recallEmbedFixture(t *testing.T) (*Controller, *Chat, *conceptEmbed) {
	t.Helper()
	c, u := recallFixture(t)
	c.models["nomic-embed-text-v1.5-q8"] = &ModelRec{Name: "nomic-embed-text-v1.5-q8", Status: "ready", Embedding: true}
	f := &conceptEmbed{}
	old := recallEmbedFn
	recallEmbedFn = f.embed
	t.Cleanup(func() { recallEmbedFn = old })
	return c, u, f
}

func TestRecallFindsChatsByMeaning(t *testing.T) {
	c, u, _ := recallEmbedFixture(t)
	ctx := context.Background()
	if more := c.recallIndexPass(ctx); more {
		t.Fatal("one pass should do it all")
	}
	// Only sam's chats (recall on) are indexed; the admin's (recall off) are not.
	if c.recallIx.get("chat_s1") == nil || c.recallIx.get("chat_s2") == nil || c.recallIx.get("chat_x") != nil {
		t.Fatalf("indexed: %v", c.recallIx.chats)
	}
	if _, err := os.Stat(c.recallFile("chat_s1")); err != nil {
		t.Fatal("vectors not saved:", err)
	}
	b, _ := os.ReadFile(c.recallFile("chat_s1"))
	if strings.Contains(string(b), "gitea") || strings.Contains(string(b), "lab runner") {
		t.Fatal("the vectors file holds chat text or its title")
	}
	ct := recallCT(c, u.ID)
	// "worker" is in no chat: words alone find nothing, meaning finds the runner chat.
	out := ct.run(ctx, toolCall{Name: toolSearchChats, Args: `{"query":"ci worker"}`}, 20000)
	if !strings.Contains(out, "chat_s1") || strings.Contains(out, "chat_s2") || !strings.Contains(out, "close in meaning") || !strings.Contains(out, "by meaning and by words") {
		t.Fatalf("meaning search:\n%s", out)
	}
	// Another person's chat never comes back by meaning, even when indexed.
	c.setChatRecall(adminID, true)
	c.recallIndexPass(ctx)
	if c.recallIx.get("chat_x") == nil {
		t.Fatal("admin's chat should be indexed once their recall is on")
	}
	if out := ct.run(ctx, toolCall{Name: toolSearchChats, Args: `{"query":"password"}`}, 20000); strings.Contains(out, "chat_x") || strings.Contains(out, "hunter2") {
		t.Fatalf("another person's chat by meaning:\n%s", out)
	}
	// Another person's closer chat does not push this person's own match out: the cut relative to the closest
	// chat counts only chats the search may return. (The admin's chat is the closest to this question by far.)
	if out := ct.run(ctx, toolCall{Name: toolSearchChats, Args: `{"query":"gitea worker token password stew broth"}`}, 20000); !strings.Contains(out, "chat_s2") || strings.Contains(out, "chat_x") {
		t.Fatalf("own match lost to another person's closer chat:\n%s", out)
	}
	// Word matches still count and rank with meaning.
	if out := ct.run(ctx, toolCall{Name: toolSearchChats, Args: `{"query":"tomato stew"}`}, 20000); !strings.Contains(out, "chat_s2") {
		t.Fatalf("soup chat:\n%s", out)
	}
}

func TestRecallIndexIsIncrementalAndSettles(t *testing.T) {
	c, _, f := recallEmbedFixture(t)
	ctx := context.Background()
	c.recallIndexPass(ctx)
	first := f.count()
	if first == 0 {
		t.Fatal("nothing embedded")
	}
	c.recallIndexPass(ctx)
	if f.count() != first {
		t.Fatal("an unchanged chat was embedded again")
	}
	ch := c.chats["chat_s1"]
	ch.mu.Lock()
	ch.Messages = append(ch.Messages, ChatMsg{ID: "m3", Role: "user", Text: "And the agent on the second host?", At: time.Now()})
	ch.Updated = time.Now() // just changed: not settled yet
	ch.mu.Unlock()
	c.recallIndexPass(ctx)
	if f.count() != first {
		t.Fatal("a chat still being written was indexed")
	}
	ch.mu.Lock()
	ch.Updated = time.Now().Add(-time.Hour)
	ch.mu.Unlock()
	c.recallIndexPass(ctx)
	if got := f.count() - first; got != 1 {
		t.Fatalf("only the new turn should be embedded, got %d texts", got)
	}
	// A reload reads the saved vectors back.
	c.recallIx = recallIndex{}
	c.recallLoad()
	if rv := c.recallIx.get("chat_s1"); rv == nil || len(rv.Hash) != 3 || len(rv.vecs) != 3*rv.Dim {
		t.Fatalf("reloaded: %+v", rv)
	}
}

func TestRecallVectorsGoWithChatOrSetting(t *testing.T) {
	c, _, _ := recallEmbedFixture(t)
	ctx := context.Background()
	c.recallIndexPass(ctx)
	if !c.removeChat("chat_s2") {
		t.Fatal("remove")
	}
	if c.recallIx.get("chat_s2") != nil {
		t.Fatal("vectors kept after the chat was deleted")
	}
	if _, err := os.Stat(c.recallFile("chat_s2")); !os.IsNotExist(err) {
		t.Fatal("vectors file kept after the chat was deleted")
	}
	c.setChatRecall("u1", false)
	c.recallIndexPass(ctx)
	c.recallIx.mu.Lock()
	indexed := len(c.recallIx.chats)
	c.recallIx.mu.Unlock()
	if indexed != 0 {
		t.Fatal("vectors kept after recall was turned off")
	}
	if _, err := os.Stat(c.recallFile("chat_s1")); !os.IsNotExist(err) {
		t.Fatal("vectors file kept after recall was turned off")
	}
}

func TestRecallFallsBackToWords(t *testing.T) {
	c, u := recallFixture(t) // no embedding model in the library
	ctx := context.Background()
	c.recallIndexPass(ctx)
	ct := recallCT(c, u.ID)
	out := ct.run(ctx, toolCall{Name: toolSearchChats, Args: `{"query":"gitea runner"}`}, 20000)
	if !strings.Contains(out, "chat_s1") || !strings.Contains(out, "words only (no embedding model") {
		t.Fatalf("words only:\n%s", out)
	}
	// With a model that fails, the search still answers by words.
	c2, u2, f := recallEmbedFixture(t)
	c2.recallIndexPass(ctx)
	f.mu.Lock()
	f.fail = context.DeadlineExceeded
	f.mu.Unlock()
	out = recallCT(c2, u2.ID).run(ctx, toolCall{Name: toolSearchChats, Args: `{"query":"gitea runner"}`}, 20000)
	if !strings.Contains(out, "chat_s1") || !strings.Contains(out, "could not be used") {
		t.Fatalf("failing model:\n%s", out)
	}
}

func TestRecallFailedChatDoesNotBlockOthers(t *testing.T) {
	c, _, f := recallEmbedFixture(t)
	recallEmbedFn = func(c *Controller, ctx context.Context, role string, texts []string) (*EmbedResult, error) {
		for _, x := range texts {
			if strings.Contains(x, "Soup") {
				return nil, os.ErrInvalid
			}
		}
		return f.embed(c, ctx, role, texts)
	}
	c.chats["chat_s2"].Updated = time.Now().Add(-time.Minute * 3) // newest: tried first
	c.recallIndexPass(context.Background())
	if c.recallIx.get("chat_s1") == nil || c.recallIx.get("chat_s2") != nil {
		t.Fatalf("indexed: %v", c.recallIx.chats)
	}
	if !c.recallIx.leftAlone("chat_s2", time.Now()) || c.recallIx.leftAlone("chat_s2", time.Now().Add(2*recallRetry)) {
		t.Fatal("a failed chat should be left alone for a while, then tried again")
	}
}

func TestRecallChunksAndDamagedFile(t *testing.T) {
	long := strings.Repeat("word ", 400)
	ch := &Chat{Title: "T", Messages: []ChatMsg{{Role: "user", Text: "q1"}, {Role: "assistant", Text: "a1"}, {Role: "assistant", Text: ""}, {Role: "user", Text: long}}}
	cks := recallChunks(ch)
	if cks[0].msg != -1 || cks[1].msg != 0 || !strings.Contains(cks[1].text, "Person: q1") || !strings.Contains(cks[1].text, "Assistant: a1") || cks[len(cks)-1].msg != 3 {
		t.Fatalf("chunks: %+v", cks)
	}
	for i := 0; i < 200; i++ {
		ch.Messages = append(ch.Messages, ChatMsg{Role: "user", Text: "question"}, ChatMsg{Role: "assistant", Text: "answer"})
	}
	if n := len(recallChunks(ch)); n != recallIdxMaxChunks {
		t.Fatalf("a long chat has %d pieces", n)
	}
	dir := t.TempDir()
	p := dir + "/x.recall"
	os.WriteFile(p, []byte(`{"model":"m","dim":4,"hash":[1],"msg":[0]}`+"\n"+"abc"), 0o600)
	if _, err := readRecall(p); err == nil {
		t.Fatal("a damaged file was read")
	}
}

// With another embedding model in the library, chats nobody writes in any more are indexed with it; with none, what is
// there stays for the day one is added.
func TestRecallIndexesOldChatsForANewModel(t *testing.T) {
	c, u, f := recallEmbedFixture(t)
	ctx := context.Background()
	c.recallIndexPass(ctx)
	n := f.count()
	delete(c.models, "nomic-embed-text-v1.5-q8")
	if c.recallIndexPass(ctx); f.count() != n || c.recallIx.get("chat_s1") == nil {
		t.Fatal("without a model the vectors are to stay as they are")
	}
	c.models["my-embedding-b"] = &ModelRec{Name: "my-embedding-b", Status: "ready", Embedding: true}
	recallEmbedFn = func(c *Controller, ctx context.Context, role string, texts []string) (*EmbedResult, error) {
		r, err := f.embed(c, ctx, role, texts)
		if r != nil {
			r.Model = "my-embedding-b"
		}
		return r, err
	}
	c.recallIndexPass(ctx)
	if got := c.recallIx.get("chat_s1").Model; got != "my-embedding-b" {
		t.Fatalf("indexed with %q", got)
	}
	if out := recallCT(c, u.ID).run(ctx, toolCall{Name: toolSearchChats, Args: `{"query":"ci worker"}`}, 20000); !strings.Contains(out, "chat_s1") {
		t.Errorf("not found by meaning: %s", out)
	}
	n = f.count()
	if c.recallIndexPass(ctx); f.count() != n {
		t.Error("indexed again though nothing changed")
	}
}
