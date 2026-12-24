package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// retryRig is a chat with Run code on two nodes, each answering by its script: "run:<code>" calls run_code,
// "lost" drops the answer, anything else is the answer's text. ran counts the programs that really ran.
func retryRig(t *testing.T, first, second []string) (c *Controller, ch *Chat, r *codeRunner, ran *[]string) {
	t.Helper()
	c = chatController(t)
	c.nodes["n2"] = &NodeRec{ID: "n2", Name: "other-box", LoadPrefs: &ModelLoad{Name: "m", Ctx: 4096}}
	c.liveLocked("n2").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: true}
	for id, script := range map[string][]string{"n": first, "n2": second} {
		execNodeRig(t, c, id, func(JobDispatch, ExecSpec) JobResult {
			step := "nothing left to say"
			if len(script) > 0 {
				step, script = script[0], script[1:]
			}
			if step == "lost" {
				return JobResult{Status: "failed", Error: &ErrInfo{Code: "lost", Message: "the node went away"}}
			}
			out := InferenceOutput{Text: step, FinishReason: "stop", Model: "m"}
			if code, ok := strings.CutPrefix(step, "run:"); ok {
				var tc WireToolCall
				tc.ID, tc.Type, tc.Function.Name, tc.Function.Arguments = "call_1", "function", "run_code", runCall("python", code)
				out.Text, out.ToolCalls = "", []WireToolCall{tc}
			}
			b, _ := json.Marshal(out)
			return JobResult{Status: "succeeded", Output: b}
		})
	}
	ch = putChat(c, &Chat{ID: "c1", Owner: adminID, RunCode: true})
	ran = &[]string{}
	r = &codeRunner{c: c, ch: ch, stub: func(_, code string) (*ExecOutput, map[string][]byte, error) {
		*ran = append(*ran, code)
		if code == "bad" {
			return nil, nil, errors.New("the program's node went away")
		}
		return &ExecOutput{StdoutTail: "ran " + code}, map[string][]byte{code + ".txt": []byte(code)}, nil
	}}
	return
}

func codesOf(runs []CodeRun) string {
	var s []string
	for _, r := range runs {
		s = append(s, r.Code)
	}
	return strings.Join(s, ",")
}

// CH-4: when a node drops out after programs ran, the second try gets their saved results instead of running
// them again, the answer shows each once, and what only the dropped try ran is gone with its files.
func TestRetriedAnswerDoesNotRunProgramsAgain(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second []string
		ran, shown    string
		files         int
		fails         bool
	}{
		{"the same programs", []string{"run:a", "run:b", "lost"}, []string{"run:a", "run:b", "done"}, "a,b", "a,b", 2, false},
		{"one more", []string{"run:a", "lost"}, []string{"run:a", "run:b", "done"}, "a,b", "a,b", 2, false},
		{"another one first", []string{"run:a", "run:b", "lost"}, []string{"run:c", "run:a", "done"}, "a,b,c,a", "c,a", 2, false},
		{"none", []string{"run:a", "lost"}, []string{"done"}, "a", "", 0, false},
		{"one that did not finish", []string{"run:a", "run:bad", "lost"}, []string{"run:a", "run:bad", "done"}, "a,bad,bad", "a,bad", 1, false},
		{"no try answers", []string{"run:a", "run:b", "lost"}, []string{"run:a", "lost"}, "a,b", "a,b", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, ch, r, ran := retryRig(t, tc.first, tc.second)
			msg := c.answerChatNode(t.Context(), "c1", "n", chatHistoryDocs([]ChatMsg{{Role: "user", Text: "hello"}}, nil, nil), false, r, func() {})
			if got := strings.Join(*ran, ","); got != tc.ran {
				t.Errorf("ran %q, want %q", got, tc.ran)
			}
			if got := codesOf(msg.Runs); got != tc.shown {
				t.Errorf("shown %q, want %q", got, tc.shown)
			}
			if (msg.Error != "") != tc.fails || !tc.fails && msg.Text != "done" {
				t.Errorf("text %q, error %q", msg.Text, msg.Error)
			}
			left, _ := os.ReadDir(ch.runsDir())
			if len(left) != tc.files {
				t.Errorf("%d files kept, want %d", len(left), tc.files)
			}
			for _, run := range msg.Runs {
				for _, f := range run.Files {
					if _, err := os.Stat(filepath.Join(ch.runsDir(), f.File)); err != nil {
						t.Errorf("a shown file is missing: %v", err)
					}
				}
			}
		})
	}
}

// A saved result puts back out/ as it was, so the next program finds what the ones before it wrote.
func TestSavedRunBringsItsFilesBack(t *testing.T) {
	_, _, r, _ := retryRig(t, nil, nil)
	r.run(t.Context(), runCall("python", "a"))
	r.run(t.Context(), runCall("python", "b"))
	r.newTry()
	if len(r.carry) != 0 || r.carryBytes != 0 || len(r.done()) != 0 {
		t.Fatalf("a new try begins with %d files, %d runs", len(r.carry), len(r.done()))
	}
	out := r.run(t.Context(), runCall("py", "a"))
	if !strings.Contains(out, "ran a") || string(r.carry["a.txt"]) != "a" || len(r.carry) != 1 || r.carryBytes != 1 {
		t.Fatalf("%q, out/ holds %v", out, r.carry)
	}
	r.newTry() // a third try: what the second had not come to is still there
	r.run(t.Context(), runCall("python", "a"))
	if r.run(t.Context(), runCall("python", "b")); len(r.carry) != 2 || len(r.again) != 0 {
		t.Errorf("out/ holds %v, %d left", r.carry, len(r.again))
	}
	var none *codeRunner // a chat without Run code
	none.newTry()
	none.endTries(&ChatMsg{})
}

// CH-4: a program that ran with the network open may have changed something elsewhere, so the answer is not
// tried again on its own.
func TestProgramWithTheNetworkOpenCountsAsAnAction(t *testing.T) {
	for _, open := range []bool{false, true} {
		c, ch := runCtl(t)
		execNodeRig(t, c, "lin", func(JobDispatch, ExecSpec) JobResult { return execDone(ExecOutput{}) })
		c.settings.OwnNet, ch.NetOpen = ownNetChat, open
		acted := &actedFlag{}
		c.newCodeRunner(ch, nil).run(context.WithValue(t.Context(), actedKey{}, acted), runCall("sh", "x"))
		if acted.get() != open {
			t.Errorf("network open %v: acted %v", open, acted.get())
		}
	}
}

// CH-4: the paid web search of an answer is made once, however many nodes try to answer.
func TestRetriedAnswerSearchesOnce(t *testing.T) {
	var searches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		searches.Add(1)
		fmt.Fprint(w, `{"content":[{"type":"text","text":"Lions won."}],"usage":{"input_tokens":1000,"output_tokens":500}}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	c, _, r, _ := retryRig(t, []string{"lost"}, []string{"done"})
	key, err := c.encrypt("sk-test")
	if err != nil {
		t.Fatal(err)
	}
	c.users = []*User{{ID: adminID, Role: roleAdmin}}
	c.settings.AnthropicKeyEnc, c.settings.ChatWebSearch, c.settings.ClaudeModel = key, true, "claude-sonnet-4-5"
	msg := c.answerChatNode(t.Context(), "c1", "n", chatHistoryDocs([]ChatMsg{{Role: "user", Text: "who won?"}}, nil, nil), false, r, func() {})
	if msg.Text != "done" || !strings.Contains(msg.Note, "Searched the web") || !strings.Contains(msg.Note, "answered again") {
		t.Errorf("%+v", msg)
	}
	if n := searches.Load(); n != 1 {
		t.Errorf("searched %d times", n)
	}
}
