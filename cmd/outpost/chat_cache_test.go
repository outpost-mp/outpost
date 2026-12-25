package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The start of the trimmed history must stay the same for several turns, or
// the node's cache of the processed prompt is useless once a chat is long.
func TestFitHistoryStableStart(t *testing.T) {
	h := []ChatMessage{{Role: "system", Content: "s"}}
	firsts := map[string]int{}
	for turn := 0; turn < 40; turn++ {
		h = append(h, ChatMessage{Role: "user", Content: strings.Repeat("u", 90) + string(rune('A'+turn%26)) + string(rune('a'+turn/26))})
		got := fitHistory(h, 1000)
		if got[0].Role != "system" || got[1].Role != "user" || got[len(got)-1].Content != h[len(h)-1].Content {
			t.Fatalf("turn %d: bad window", turn)
		}
		if size := len(got); size < 3 && turn > 5 {
			t.Fatalf("turn %d: window shrank to %d", turn, size)
		}
		firsts[got[1].Content]++
		h = append(h, ChatMessage{Role: "assistant", Content: strings.Repeat("a", 90)})
	}
	// With the cut on a grid, each start stays for several turns (one per message without it).
	for k, n := range firsts {
		if n == 1 && len(firsts) > 12 {
			t.Fatalf("start %q used once; %d different starts in 40 turns", k[len(k)-2:], len(firsts))
		}
	}
	if len(firsts) > 10 {
		t.Fatalf("%d different starts in 40 turns", len(firsts))
	}
}

func twoNodeChat(t *testing.T) *Controller {
	c := chatController(t)
	c.liveLocked("n2").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: true}
	c.nodes["n2"] = &NodeRec{ID: "n2", Name: "second", LoadPrefs: &ModelLoad{Name: "m", Ctx: 4096}}
	return c
}

func TestChatAffinity(t *testing.T) {
	old := chatAffinityWait
	chatAffinityWait = 2 * time.Second // far from "no wait at all", so a stalled box cannot confuse the two
	defer func() { chatAffinityWait = old }()
	c := twoNodeChat(t)
	c.liveLocked("n").conn, c.liveLocked("n2").conn = &nodeConn{}, &nodeConn{}
	ch := &Chat{ID: "c1"}
	c.chats["c1"] = ch
	ctx := context.Background()

	// No history of the chat: the usual choice (first by ID when equal).
	id, err := c.acquireChatNode(ctx, "c1", "auto", nil, nil, time.Second)
	if err != nil || id != "n" {
		t.Fatalf("no affinity: %q %v", id, err)
	}
	c.releaseNode(id)

	// A big prompt answered on n2: the follow-up goes back there.
	c.noteChatNode("c1", "n2", "m", 5000)
	id, err = c.acquireChatNode(ctx, "c1", "auto", nil, nil, time.Second)
	if err != nil || id != "n2" {
		t.Fatalf("affinity: %q %v", id, err)
	}
	// It is busy and stays busy: after the short wait, any node will do.
	start := time.Now()
	id2, err := c.acquireChatNode(ctx, "c1", "auto", nil, nil, time.Second)
	if err != nil || id2 != "n" || time.Since(start) < 1500*time.Millisecond {
		t.Fatalf("busy preferred node: %q %v after %s", id2, err, time.Since(start))
	}
	c.releaseNode(id2)
	c.releaseNode(id)

	// A short chat gains little: no waiting for a busy node.
	c.noteChatNode("c1", "n2", "m", 100)
	c.tryReserve("n2")
	chatAffinityWait = time.Hour
	start = time.Now()
	id, err = c.acquireChatNode(ctx, "c1", "auto", nil, nil, time.Second)
	if err != nil || id != "n" || time.Since(start) > testPatience {
		t.Fatalf("short chat waited: %q %v after %s", id, err, time.Since(start))
	}
	c.releaseNode(id)
	c.releaseNode("n2")

	// The model changed on that node, or the node is gone: any node.
	c.noteChatNode("c1", "n2", "m", 5000)
	c.peekLiveLocked("n2").hb.LoadedModel = "other"
	id, _ = c.acquireChatNode(ctx, "c1", "auto", nil, nil, time.Second)
	if id != "n" {
		t.Fatalf("model changed: %q", id)
	}
	c.releaseNode(id)
	c.peekLiveLocked("n2").hb.LoadedModel = "m"
	c.peekLiveLocked("n2").conn = nil
	id, _ = c.acquireChatNode(ctx, "c1", "auto", nil, nil, time.Second)
	if id != "n" {
		t.Fatalf("node gone: %q", id)
	}
	c.releaseNode(id)

	// A pinned node is never overridden.
	c.liveLocked("n2").conn = &nodeConn{}
	id, _ = c.acquireChatNode(ctx, "c1", "n", nil, nil, time.Second)
	if id != "n" {
		t.Fatalf("pinned: %q", id)
	}
	c.releaseNode(id)
}

// silentNode accepts the controller's connection and never answers a job. The channel closes when it got one.
func silentNode(t *testing.T, c *Controller, id string) <-chan struct{} {
	gotJob := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.mu.Lock()
		c.liveLocked(id).conn = &nodeConn{conn: conn}
		c.mu.Unlock()
		holdConn(conn)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		var once sync.Once
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(b, &env) == nil && env.Type == "job.dispatch" {
				once.Do(func() { close(gotJob) })
			}
		}
	}()
	for i := 0; i < 3000; i++ { // 30 s, as waitChatIdle
		c.mu.Lock()
		ok := c.peekLiveLocked(id).conn != nil
		c.mu.Unlock()
		if ok {
			return gotJob
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("node did not connect")
	return nil
}

// A node that drops out mid-answer must not kill the chat: another node answers
// from the history the controller holds.
func TestChatNodeDropsMidReply(t *testing.T) {
	c := twoNodeChat(t)
	c.nodeGone = [2]time.Duration{300 * time.Millisecond, 50 * time.Millisecond} // set before any chat runs
	var specs []InferenceSpec
	var mu sync.Mutex
	gotJob := silentNode(t, c, "n")
	fakeInferNode(t, c, "n2", &specs, &mu)
	c.chats["c1"] = &Chat{ID: "c1"}
	go func() { // the first node's connection drops while it works
		<-gotJob
		c.mu.Lock()
		c.peekLiveLocked("n").conn = nil
		c.mu.Unlock()
	}()
	start := time.Now()
	msg := c.answerChatRun(context.Background(), "c1", "auto", chatHistoryDocs([]ChatMsg{{Role: "user", Text: "hello"}}, nil, nil), false, nil, func() {})
	if msg.Error != "" || msg.Text != "echo: hello" || msg.Node != "second" {
		t.Fatalf("answer %+v", msg)
	}
	if !strings.Contains(msg.Note, "dropped out") {
		t.Fatalf("note %q", msg.Note)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
	if c.peekLiveLocked("n").reserved != 0 || c.peekLiveLocked("n2").reserved != 0 {
		t.Fatalf("slots not released: %v", reservedView(c))
	}
	if ch := c.getChat("c1"); ch.aff.node != "n2" {
		t.Fatalf("affinity %+v", ch.aff)
	}
}

// A long message must be cut the same way on the next turn while the chat
// still fits, so the prompt keeps its start and the node's cache holds (it
// used to be cut to a quarter as soon as it was not the newest). Once the
// chat no longer fits, older long messages go to the quarter, and stay there.
func TestClipForContextKeepsThePromptStart(t *testing.T) {
	long := strings.Repeat("item ", 2000) // 10,000 characters
	turn := func(extra ...ChatMessage) []ChatMessage {
		msgs := append([]ChatMessage{{Role: "system", Content: "s"}, {Role: "user", Content: long}}, extra...)
		clipForContext(msgs, 4000, 6000)
		return msgs
	}
	t1 := turn()
	if len(t1[1].Content) <= 4000 || len(t1[1].Content) > 4200 || !strings.Contains(t1[1].Content, "cut here") {
		t.Fatalf("first turn: %d characters", len(t1[1].Content))
	}
	t2 := turn(ChatMessage{Role: "assistant", Content: "299"}, ChatMessage{Role: "user", Content: "Which colour is item 7?"})
	if t2[1].Content != t1[1].Content {
		t.Fatal("the long message changed on the second turn although the chat still fits")
	}
	if !kvContinues(kvMarks(t1), kvMarks(t2)) {
		t.Fatal("the chat's cache would be dropped on the second turn")
	}
	// The chat outgrows the budget: the older long message is cut to the quarter, the same on every later turn.
	grow := []ChatMessage{{Role: "assistant", Content: strings.Repeat("a", 2500)}, {Role: "user", Content: "more"}}
	t3 := turn(grow...)
	if len(t3[1].Content) > 1200 || !strings.HasPrefix(t1[1].Content, t3[1].Content[:1000]) {
		t.Fatalf("over budget: %d characters", len(t3[1].Content))
	}
	t4 := turn(append(grow, ChatMessage{Role: "assistant", Content: "b"}, ChatMessage{Role: "user", Content: "again"})...)
	if t4[1].Content != t3[1].Content {
		t.Fatal("the cut changed again after the chat was over budget")
	}
	// The newest message keeps the full limit even then, and budget 0 is the older rule.
	last := turn(append(grow, ChatMessage{Role: "user", Content: long})...)
	if n := len(last[len(last)-1].Content); n <= 4000 {
		t.Fatalf("newest message cut to %d", n)
	}
	old := []ChatMessage{{Role: "system", Content: "s"}, {Role: "user", Content: long}, {Role: "user", Content: "q"}}
	clipForContext(old, 4000, 0)
	if len(old[1].Content) > 1200 {
		t.Fatal("budget 0 must cut older messages to the quarter")
	}
}
