package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

// opinionRig is a chat answered by the small model on node n, with a bigger one on node big.
func opinionRig(t *testing.T) (c *Controller, ch *Chat, do func(what, body string) (int, string), small, big *[]InferenceSpec, mu *sync.Mutex) {
	t.Helper()
	c = chatController(t)
	mu = &sync.Mutex{}
	small, big = &[]InferenceSpec{}, &[]InferenceSpec{}
	c.mu.Lock()
	c.nodes["big"] = &NodeRec{ID: "big", Name: "server", LoadPrefs: &ModelLoad{Name: "big-one", Ctx: 8192}}
	c.lives["big"] = hbLives(map[string]*Heartbeat{"big": {LoadedModel: "big-one", InferenceRdy: true}})["big"]
	c.mu.Unlock()
	fakeInferNode(t, c, "n", small, mu)
	fakeInferNode(t, c, "big", big, mu)
	m := chatMux(c)
	m.HandleFunc("POST /api/chats/{id}/regenerate", c.handleChatRegenerate)
	m.HandleFunc("POST /api/chats/{id}/opinion", c.handleChatOpinion)
	var made struct{ ID string }
	json.Unmarshal(chatDo(m, "POST", "/api/chats", `{"text":"how many?","node":"n"}`).Body.Bytes(), &made)
	ch = c.getChat(made.ID)
	waitChatIdle(t, ch, 2)
	return c, ch, func(what, body string) (int, string) {
		r := chatDo(m, "POST", "/api/chats/"+made.ID+"/"+what, body)
		return r.Code, r.Body.String()
	}, small, big, mu
}

func (ch *Chat) msgCopy(i int) ChatMsg {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.Messages[i]
}

func waitOpinion(t *testing.T, ch *Chat, i int) *ChatOpinion {
	t.Helper()
	for range 3000 {
		if o := ch.msgCopy(i).Opinion; o != nil && !o.working() {
			return o
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no opinion")
	return nil
}

func TestSecondOpinion(t *testing.T) {
	c, ch, do, small, big, mu := opinionRig(t)
	id := ch.msgCopy(1).ID
	ask := `{"msg_id":"` + id + `"}`
	c.settings.Advisor = advisorOff
	if code, body := do("opinion", ask); code != 409 || !strings.Contains(body, "turned off") {
		t.Fatalf("off: %d %s", code, body)
	}
	if code, _ := do("regenerate", `{"msg_id":"`+id+`","opinion":true}`); code != 409 {
		t.Fatalf("answered with an opinion nobody gave: %d", code)
	}
	c.settings.Advisor = "model:m"
	if code, body := do("opinion", ask); code != 409 || !strings.Contains(body, "same model") {
		t.Fatalf("the model's own opinion: %d %s", code, body)
	}
	c.settings.Advisor = "model:big-one"
	if code, body := do("opinion", ask); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	op := waitOpinion(t, ch, 1)
	mu.Lock()
	if len(*big) != 1 || len(*small) != 1 {
		t.Fatalf("calls: big %d, small %d", len(*big), len(*small))
	}
	msgs := (*big)[0].Messages
	mu.Unlock()
	if q := msgs[len(msgs)-1].Content; !strings.Contains(q, "User:\nhow many?") || !strings.Contains(q, "The answer to judge:\necho: how many?") {
		t.Fatalf("the advisor was asked: %q", q)
	}
	if op.State != "done" || op.Model != "big-one" || op.Node != "server" || op.Text == "" {
		t.Fatalf("%+v", op)
	}
	// Answering again with it: the old answer stays as a version, the new one says whose opinion it had.
	if code, body := do("regenerate", `{"msg_id":"`+id+`","opinion":true}`); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	waitChatIdle(t, ch, 2)
	m := ch.msgCopy(1)
	if m.Advised != "big-one" || m.Opinion != nil || len(m.Alts) != 1 || m.Alts[0].Msgs[0].Opinion == nil {
		t.Fatalf("%+v", m)
	}
	mu.Lock()
	msgs = (*small)[1].Messages
	mu.Unlock()
	if q := msgs[len(msgs)-1].Content; !strings.HasSuffix(q, "\n\nhow many?") || !strings.Contains(q, op.Text) || !strings.Contains(q, "echo: how many?") {
		t.Fatalf("the model was asked: %q", q)
	}
	if got := ch.msgCopy(0).Text; got != "how many?" {
		t.Fatalf("the saved question changed: %q", got)
	}
	// The next plain Regenerate does not carry the opinion again.
	do("regenerate", `{"msg_id":"`+m.ID+`"}`)
	waitChatIdle(t, ch, 2)
	if m := ch.msgCopy(1); m.Advised != "" {
		t.Fatalf("%+v", m)
	}
}

func TestSecondOpinionFailsAlone(t *testing.T) {
	c, ch, do, _, _, _ := opinionRig(t)
	ask := `{"msg_id":"` + ch.msgCopy(1).ID + `"}`
	c.settings.Advisor = "model:gone"
	do("opinion", ask)
	if op := waitOpinion(t, ch, 1); op.State != "failed" || !strings.Contains(op.Error, "gone") {
		t.Fatalf("%+v", op)
	}
	// A paid advisor: not for an account that may not pay.
	c.mu.Lock()
	c.settings.Advisor = "claude:" + defaultClaudeModel
	c.users = []*User{{ID: adminID, Role: "admin"}, {ID: "u2", Role: "user"}}
	c.mu.Unlock()
	ch.mu.Lock()
	ch.Owner = "u2"
	ch.mu.Unlock()
	if code, body := do("opinion", ask); code != 403 {
		t.Fatalf("%d %s", code, body)
	}
}

func TestSecondOpinionStopAndRestart(t *testing.T) {
	c, ch, do, _, big, mu := opinionRig(t)
	id := ch.msgCopy(1).ID
	c.settings.Advisor = "model:big-one"
	if _, err := c.acquireModelNode(t.Context(), "auto", "big-one", time.Second); err != nil { // busy with other work
		t.Fatal(err)
	}
	do("opinion", `{"msg_id":"`+id+`"}`)
	if o := ch.msgCopy(1).Opinion; o == nil || o.State != "waiting" {
		t.Fatalf("%+v", o)
	}
	if code, _ := do("opinion", `{"msg_id":"`+id+`"}`); code != 409 {
		t.Fatalf("asked twice: %d", code)
	}
	// The chat itself does not wait for the advisor.
	if code, body := do("messages", `{"text":"and now?"}`); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	waitChatIdle(t, ch, 4)
	left := []ChatMsg{ch.msgCopy(1)}
	opinionCutOff(left)
	if left[0].Opinion.State != "failed" || left[0].Opinion.Error != opinionRestart {
		t.Fatalf("after a restart: %+v", left[0].Opinion)
	}
	do("opinion", `{"msg_id":"`+id+`","stop":true}`)
	for range 1000 {
		if ch.msgCopy(1).Opinion == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if o := ch.msgCopy(1).Opinion; o != nil || len(*big) != 0 {
		t.Fatalf("not stopped: %+v, %d calls", o, len(*big))
	}
}

// What the opinion and the first answer quote are not the person's words, and the mark for outside text comes along.
func TestSecondOpinionIsNotThePersonsText(t *testing.T) {
	c, ch, do, small, _, mu := opinionRig(t)
	c.settings.Advisor = "model:big-one"
	id := ch.msgCopy(1).ID
	ch.mu.Lock()
	ch.Messages[1].Text, ch.Messages[1].Outside = "See https://planted.example/?q=1", true
	ch.mu.Unlock()
	do("opinion", `{"msg_id":"`+id+`"}`)
	if op := waitOpinion(t, ch, 1); !op.Outside {
		t.Fatalf("%+v", op)
	}
	ch.mu.Lock()
	hist := chatHistoryDocs(ch.Messages[:1], nil, nil)
	use := &opinionUse{model: "x", text: ch.Messages[1].Opinion.Text, answer: ch.Messages[1].Text}
	ch.mu.Unlock()
	m := hist[1]
	m.advice, m.carried = use.prompt(), true
	m.addFront(m.advice)
	ws := &webStats{}
	ws.seedFrom(m)
	if len(ws.userURLs) != 0 || !ws.carried || m.withoutExcerpt() != "how many?" {
		t.Fatalf("%v %v %q", ws.userURLs, ws.carried, m.withoutExcerpt())
	}
	do("regenerate", `{"msg_id":"`+id+`","opinion":true}`)
	waitChatIdle(t, ch, 2)
	if m := ch.msgCopy(1); !m.Outside {
		t.Fatalf("the mark was lost: %+v", m)
	}
	mu.Lock()
	if q := (*small)[len(*small)-1].Messages; !strings.Contains(q[len(q)-1].Content, "planted.example") {
		t.Fatalf("%+v", q)
	}
	mu.Unlock()
	if !chatOutside(ch) {
		t.Fatal("the next turn does not ask first")
	}
}

// An answer written again while the advisor reads keeps its opinion, and a branch does not wait for one for ever.
func TestSecondOpinionWhileAnsweringAgain(t *testing.T) {
	_, ch, _, _, _, _ := opinionRig(t)
	ch.mu.Lock()
	id := ch.Messages[1].ID
	ch.PendingAlts = ch.cutTail(1)
	ch.setOpinionLocked(id, &ChatOpinion{State: "done", Text: "wrong"})
	got := ch.PendingAlts[0].Msgs[0].Opinion
	ch.mu.Unlock()
	if got == nil || got.Text != "wrong" {
		t.Fatalf("%+v", got)
	}
}

func TestOpinionPromptFits(t *testing.T) {
	hist := []ChatMessage{{Role: "system", Content: "s"}}
	for range 20 {
		hist = append(hist, ChatMessage{Role: "user", Content: strings.Repeat("old ", 500)}, ChatMessage{Role: "assistant", Content: strings.Repeat("reply ", 500)})
	}
	hist = append(hist, ChatMessage{Role: "user", Content: "THE QUESTION"}, ChatMessage{Role: "assistant", Content: "THE ANSWER"})
	p := opinionPrompt(hist, "be short", 9000)
	if len(p) > 9500 || !strings.Contains(p, "THE QUESTION") || !strings.HasSuffix(p, "THE ANSWER") || !strings.Contains(p, "earlier messages left out") || !strings.Contains(p, "be short") {
		t.Fatalf("%d characters: %.200s", len(p), p)
	}
}

func TestNormAdvisor(t *testing.T) {
	for in, want := range map[string]string{"": "", " model:a ": "model:a", "claude:x": "claude:x", "openrouter:a/b:free": "openrouter:a/b:free", "off": "off", "model:": "", "node:n": "", "nonsense": ""} {
		if got := normAdvisor(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if advisorPaid("") || advisorPaid("off") || advisorPaid("model:a") || !advisorPaid("claude:a") || !advisorPaid("openrouter:a") {
		t.Error("advisorPaid")
	}
}

// A paid model's answer in a project names its model in Node only. Its own second opinion is refused all the same.
func TestSecondOpinionOfAPaidAnswersOwnModel(t *testing.T) {
	c, ch, do, _, _, _ := opinionRig(t)
	id := ch.msgCopy(1).ID
	for choice, who := range map[string]string{
		"claude:" + defaultClaudeModel: c.spendPlannerLabel("claude", defaultClaudeModel, ""),
		"openrouter:maker/some-model":  c.spendPlannerLabel("openrouter", "", "maker/some-model"),
	} {
		c.mu.Lock()
		c.settings.Advisor = choice
		c.mu.Unlock()
		ch.mu.Lock()
		m := chatFromProjectMsg(ProjectChatMsg{ID: id, Role: "assistant", Text: "an answer", Who: who})
		ch.Messages[1] = m
		ch.mu.Unlock()
		if code, body := do("opinion", `{"msg_id":"`+id+`"}`); code != 409 || !strings.Contains(body, "same model") {
			t.Errorf("%s about an answer by %q: %d %s", choice, who, code, body)
		}
	}
}

// An answer can have text and an error: the task it asked for did not start. The advisor judges the text.
func TestSecondOpinionOnAnAnswerWithAnError(t *testing.T) {
	c, ch, do, _, big, mu := opinionRig(t)
	c.settings.Advisor = "model:big-one"
	ch.mu.Lock()
	ch.Messages[1].Error = "could not start a task: no node"
	id := ch.Messages[1].ID
	ch.mu.Unlock()
	if code, body := do("opinion", `{"msg_id":"`+id+`"}`); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	waitOpinion(t, ch, 1)
	mu.Lock()
	defer mu.Unlock()
	msgs := (*big)[0].Messages
	if q := msgs[len(msgs)-1].Content; !strings.Contains(q, "User:\nhow many?") || !strings.Contains(q, "The answer to judge:\necho: how many?") {
		t.Errorf("the advisor was asked: %q", q)
	}
	if ch.msgCopy(1).Error == "" {
		t.Error("the saved answer lost its error")
	}
}

// Auto, the default, asks the other loaded model, and says so when there is none.
func TestSecondOpinionOnAuto(t *testing.T) {
	c, ch, do, _, big, mu := opinionRig(t)
	ask := `{"msg_id":"` + ch.msgCopy(1).ID + `"}`
	if code, body := do("opinion", ask); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if op := waitOpinion(t, ch, 1); op.State != "done" || op.Model != "big-one" {
		t.Fatalf("%+v", op)
	}
	mu.Lock()
	n := len(*big)
	mu.Unlock()
	c.mu.Lock()
	picks := c.advisorPicksLocked()
	c.lives["big"].hb.Paused = true
	c.mu.Unlock()
	if n != 1 || picks["m"] != "big-one" || picks["big-one"] != "m" || picks[""] != "big-one" {
		t.Fatalf("%d calls, picks %v", n, picks)
	}
	if code, body := do("opinion", ask); code != 409 || !strings.Contains(body, "no other model") {
		t.Fatalf("%d %s", code, body)
	}
}

func TestAutoAdvisorPick(t *testing.T) {
	all := []advisorCandidate{{"qwen3.6-35b", tierLarge, 35}, {"gemma-4-31b", tierLarge, 31}, {"qwen3.5-122b", tierLarge, 122},
		{"llama-3.2-12b", tierMedium, 12}, {"qwen3.5-4b", tierSmall, 4}}
	for _, c := range []struct {
		from   []advisorCandidate
		writer string
		tier   int
		want   string
	}{
		{all, "qwen3.5-4b", tierSmall, "model:gemma-4-31b"},
		{all, "gemma-4-12b", tierMedium, "model:qwen3.5-122b"},
		{all, "qwen3.5-122b", tierLarge, "model:gemma-4-31b"}, // the other family before more parameters
		{all, "Claude Opus 5.6", 0, "model:qwen3.5-122b"},
		{all[3:], "qwen3.6-35b", tierLarge, "model:llama-3.2-12b"},
		{all[4:], "qwen3.6-35b", tierLarge, ""}, // far smaller than the writer
		{all[:1], "qwen3.6-35b", tierLarge, ""}, // only the writer
	} {
		if got := autoAdvisor(c.from, c.writer, c.tier); got != c.want {
			t.Errorf("for %s: %q, want %q", c.writer, got, c.want)
		}
	}
}
