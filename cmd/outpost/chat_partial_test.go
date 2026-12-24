package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// brokenNode connects a node that streams and ends its calls as answer says: a nil result leaves the call hanging.
func brokenNode(t *testing.T, c *Controller, id string, answer func(spec InferenceSpec, send func(stream, text string)) *JobResult) {
	t.Helper()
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
	ws.SetReadLimit(64 << 20)
	go func() {
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			var jd JobDispatch
			var spec InferenceSpec
			if json.Unmarshal(b, &env); env.Type != "job.dispatch" {
				continue
			}
			json.Unmarshal(env.Body, &jd)
			json.Unmarshal(jd.Spec, &spec)
			res := answer(spec, func(stream, text string) {
				o, _ := json.Marshal(JobOutput{JobID: jd.JobID, Stream: stream, Data: text, Tokens: 1})
				c.handleNodeMessage(id, &Envelope{Type: "job.output", Body: o})
			})
			if res != nil {
				res.JobID = jd.JobID
				rb, _ := json.Marshal(res)
				c.handleNodeMessage(id, &Envelope{Type: "job.result", Body: rb})
			}
		}
	}()
	waitUntil(t, "the node to connect", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.peekLiveLocked(id).conn != nil
	})
}

func answered(out InferenceOutput) *JobResult {
	b, _ := json.Marshal(out)
	return &JobResult{Status: "succeeded", Output: b}
}

// askBroken sends one message to a chat whose node behaves as answer says and returns the answer.
func askBroken(t *testing.T, c *Controller, text string) (*Chat, ChatMsg) {
	t.Helper()
	ch := &Chat{ID: newID("chat"), dir: c.chatsDir(), Title: "t"}
	c.chatMu.Lock()
	c.chats[ch.ID] = ch
	c.chatMu.Unlock()
	if !c.startChatReply(ch, text) {
		t.Fatal("the chat did not start")
	}
	waitChatIdle(t, ch, 2)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch, ch.Messages[1]
}

// What a failed answer had written is kept, shown to the model next time as its own words, and never a blank bubble.
func TestAFailedAnswerKeepsWhatItWrote(t *testing.T) {
	c := chatController(t)
	var calls atomic.Int32
	var again atomic.Pointer[InferenceSpec]
	brokenNode(t, c, "n", func(spec InferenceSpec, send func(string, string)) *JobResult {
		if calls.Add(1) > 1 {
			again.Store(&spec)
			return answered(InferenceOutput{Text: "Fine now.", FinishReason: "stop"})
		}
		send("reasoning", "hm")
		send("tokens", "The first \x1b[31mhalf")
		return &JobResult{Status: "failed", Error: errf("inference_failed", false, "model server: out of memory")}
	})
	ch, m := askBroken(t, c, "hello")
	if m.Error != "model server: out of memory" || m.Partial != "The first half" || m.Text != "" {
		t.Fatalf("error %q, kept %q, text %q", m.Error, m.Partial, m.Text)
	}
	if !c.startChatReply(ch, "go on") {
		t.Fatal("the chat did not go on")
	}
	waitChatIdle(t, ch, 4)
	var roles []string
	for _, x := range again.Load().Messages[1:] {
		roles = append(roles, x.Role+":"+x.Content)
	}
	if got := strings.Join(roles, "|"); got != "user:hello|assistant:The first half|user:go on" {
		t.Fatalf("the next request: %s", got)
	}
}

func TestStopKeepsWhatWasWritten(t *testing.T) {
	c := chatController(t)
	sent := make(chan struct{})
	brokenNode(t, c, "n", func(_ InferenceSpec, send func(string, string)) *JobResult {
		send("tokens", "Some words")
		close(sent)
		return nil
	})
	ch := &Chat{ID: newID("chat"), dir: c.chatsDir(), Title: "t"}
	c.chats[ch.ID] = ch
	c.startChatReply(ch, "hello")
	<-sent
	ch.mu.Lock()
	stop := ch.cancel
	ch.mu.Unlock()
	stop()
	waitChatIdle(t, ch, 2)
	if m := ch.Messages[1]; m.Error != "stopped" || m.Partial != "Some words" {
		t.Fatalf("error %q, kept %q", m.Error, m.Partial)
	}
}

// A model stuck repeating itself is stopped in a chat as it is in a task, and the answer says so.
func TestARepeatingChatAnswerIsStopped(t *testing.T) {
	old := repeatEvery
	repeatEvery = 10 * time.Millisecond
	defer func() { repeatEvery = old }()
	c := chatController(t)
	brokenNode(t, c, "n", func(_ InferenceSpec, send func(string, string)) *JobResult {
		send("tokens", "Here it is.\n"+strings.Repeat("Again and again.\n", 600))
		return nil
	})
	_, m := askBroken(t, c, "hello")
	if m.Error != "" || !strings.HasPrefix(m.Text, "Here it is.\nAgain and") || len(m.Text) > 50 || m.Partial != "" || !strings.Contains(m.Note, repeatNote) {
		t.Fatalf("error %q, text %.80q, kept %q, note %q", m.Error, m.Text, m.Partial, m.Note)
	}
}

func TestRepeatsInACodeBlockGetMoreRoom(t *testing.T) {
	old := repeatEvery
	repeatEvery = 5 * time.Millisecond
	defer func() { repeatEvery = old }()
	for name, tc := range map[string]struct {
		text string
		stop bool
	}{
		"a matrix in a block": {"```\n" + strings.Repeat("0, 0, 0,\n", 900), false},
		"after the block":     {"```\nx\n```\n" + strings.Repeat("0, 0, 0,\n", 900), true},
		"for ever in a block": {"```\n" + strings.Repeat("0, 0, 0,\n", 4000), true},
	} {
		live := taskLive.begin(newID("t"), "", "t", "n", false)
		_, err := withChatRepeatStop(func(ctx context.Context, _ InferenceSpec) (*InferenceOutput, error) {
			live.with(func(_ *liveTask, lc *liveCall) { lc.abuf = []byte(tc.text) })
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(200 * time.Millisecond):
				return nil, errRequeue
			}
		}, live)(context.Background(), InferenceSpec{})
		live.End()
		if (err == nil) != tc.stop {
			t.Errorf("%s: %v", name, err)
		}
	}
	if think, rest := splitClosedThink("<<<FILE a.txt>>>\nx\n</think>\ny\n<<<END>>>"); think != "" || !strings.HasPrefix(rest, "<<<FILE") {
		t.Errorf("a file was taken for thinking: %q", think)
	}
}

func TestABlankAnswerSaysWhy(t *testing.T) {
	c := chatController(t)
	var out atomic.Pointer[InferenceOutput]
	brokenNode(t, c, "n", func(InferenceSpec, func(string, string)) *JobResult { return answered(*out.Load()) })
	for _, x := range []struct {
		out  InferenceOutput
		want string
	}{
		{InferenceOutput{Text: " \n", FinishReason: "stop"}, emptyAnswerError},
		{InferenceOutput{Text: "\x1b[2J", FinishReason: "stop"}, emptyAnswerError},
		{InferenceOutput{FinishReason: "length"}, emptyAnswerError},
		{InferenceOutput{Reasoning: "hm", FinishReason: "stop"}, "never wrote an answer"},
		{InferenceOutput{ToolCalls: []WireToolCall{{ID: "a", Type: "function"}}, FinishReason: "stop"}, emptyAnswerError}, // a call without a name is no call
	} {
		out.Store(&x.out)
		if _, m := askBroken(t, c, "hello"); !strings.Contains(m.Error, x.want) || m.Text != "" {
			t.Errorf("%+v: error %q, text %q", x.out, m.Error, m.Text)
		}
	}
	if got := blankAnswerError(&InferenceOutput{}, true); !strings.Contains(got, "kept asking for tools") {
		t.Errorf("after tools: %q", got)
	}
}

// A node whose server just failed a call is left alone for a moment: it fails at once, so it is always free and would take, and
// fail, every call that waits.
func TestABrokenNodeDoesNotTakeTheNextCall(t *testing.T) {
	c := chatController(t)
	var code atomic.Value
	code.Store("inference_failed")
	brokenNode(t, c, "n", func(InferenceSpec, func(string, string)) *JobResult {
		return &JobResult{Status: "failed", Error: errf(code.Load().(string), true, "no")}
	})
	rests := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return time.Now().Before(c.peekLiveLocked("n").cooldown)
	}
	for _, x := range []struct {
		code string
		rest bool
	}{{"inference_failed", false}, {"busy", false}, {"inference_unavailable", true}} {
		code.Store(x.code)
		c.runInferenceJob(context.Background(), "n", InferenceSpec{}, "t", time.Minute)
		if rests() != x.rest {
			t.Errorf("after %s the node rests: %v, want %v", x.code, !x.rest, x.rest)
		}
	}
	long := time.Now().Add(time.Hour)
	c.liveLocked("n").cooldown = long
	c.restBroken("n", errf("model_hung", true, "no"))
	if !c.peekLiveLocked("n").cooldown.Equal(long) {
		t.Error("a longer rest was cut short")
	}
}

func TestPlainText(t *testing.T) {
	for in, want := range map[string]string{
		"a\tb\nc é 日本 🙂":                 "a\tb\nc é 日本 🙂",
		"one\x00two\x1b[31mred\x1b[2J\a": "onetwored",
		"line\r\nnext\rover":             "line\nnextover",
		"\x1b]0;title\x07x\x1b(Bz\u009b": "x(Bz",
		"half \x1b[":                     "half [",
	} {
		if got := plainText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := cleanChatTitle("\x1b[1mSorting lists\x1b[0m\n"); got != "Sorting lists" {
		t.Errorf("title %q", got)
	}
}
