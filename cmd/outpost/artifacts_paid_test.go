package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPaidAdvisorIsKeptFromArtifacts(t *testing.T) {
	for name, m := range map[string]ChatMsg{
		"searched passages": {Searched: "Searched x", Sources: []StashSource{{N: 1}}},
		"a project's file":  {Reads: []string{"Read main.go", "Read Artifacts/prices.csv"}},
		"the list of files": {Reads: []string{"Listed Artifacts"}},
	} {
		t.Run(name, func(t *testing.T) {
			c, ch, do, _, big, mu := opinionRig(t)
			// The answer that used them is an earlier one: the advisor would read it all the same.
			ch.mu.Lock()
			m.ID, m.Role, m.Text = "early", "assistant", "the pro plan costs 29"
			ch.Messages = append([]ChatMsg{{ID: "q0", Role: "user", Text: "price?"}, m}, ch.Messages...)
			id := ch.Messages[3].ID
			ch.mu.Unlock()
			ask := `{"msg_id":"` + id + `"}`
			c.mu.Lock()
			c.settings.Advisor = "claude:" + defaultClaudeModel
			c.mu.Unlock()
			if code, body := do("opinion", ask); code != 409 || !strings.Contains(body, "never sent to paid models") {
				t.Fatalf("a paid advisor: %d %s", code, body)
			}
			if ch.msgCopy(3).Opinion != nil {
				t.Fatal("the refusal left an opinion on the answer")
			}
			// A model on a node still reads it.
			c.mu.Lock()
			c.settings.Advisor = "model:big-one"
			c.mu.Unlock()
			if code, body := do("opinion", ask); code != 200 {
				t.Fatalf("a node's model: %d %s", code, body)
			}
			if op := waitOpinion(t, ch, 3); op.State != "done" {
				t.Fatalf("%+v", op)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(*big) != 1 {
				t.Fatalf("%d calls", len(*big))
			}
		})
	}
	if usedArtifacts([]ChatMsg{{Text: "x", Reads: []string{"Read main.go", "Listed the project"}}, {Role: "user", Text: "Artifacts"}}) {
		t.Error("project code counts as Artifacts")
	}
	if usedArtifacts([]ChatMsg{{Searched: "Could not search"}}) {
		t.Error("a search that failed counts as Artifacts")
	}
	// An answer that looked at so much that its list of notes is full.
	pr := &projectReads{}
	for range maxProjectReadNotes + 5 {
		pr.note("Read main.go")
	}
	pr.note(noteReadArtifact + "prices.csv")
	pr.note(noteReadArtifact + "more.csv")
	if len(pr.Notes) != maxProjectReadNotes+1 || !usedArtifacts([]ChatMsg{{Reads: pr.Notes}}) {
		t.Errorf("a full list of notes hides the Artifacts: %q", pr.Notes)
	}
}

// The advisor can be changed to a paid one between the click and the call.
func TestPaidAdvisorChosenMeanwhile(t *testing.T) {
	c := testController(t)
	c.settings.Advisor = "claude:" + defaultClaudeModel
	_, err := c.advise(context.Background(), adviceAsk{nodesOnly: true, user: func(int) string { t.Error("the text was asked for"); return "" }})
	if !errors.Is(err, errAdvisorHeld) {
		t.Fatal(err)
	}
}

func TestPaidPlannerCannotOpenArtifacts(t *testing.T) {
	call := func(name, input string) string {
		return `{"content":[{"type":"tool_use","id":"t","name":"` + name + `","input":` + input + `}],"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":2}}`
	}
	c, p, pc, bodies := projectWebRig(t, false, call("list_artifacts", `{}`), call("read_artifact", `{"path":"prices.csv"}`),
		`{"content":[{"type":"text","text":"I cannot see that file."}],"usage":{"input_tokens":10,"output_tokens":2}}`)
	os.MkdirAll(p.artifactsDir(), 0o755)
	if err := os.WriteFile(filepath.Join(p.artifactsDir(), "prices.csv"), []byte("plan,price\npro,MARMOT\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	msg := c.answerProjectChat(context.Background(), p, pc)
	if msg.Error != "" || msg.Held != artifactsHeldNote {
		t.Fatalf("%+v", msg)
	}
	sent := bodies()
	if len(sent) != 3 {
		t.Fatalf("%d calls", len(sent))
	}
	last := string(mustJSON(t, sent[2]))
	if strings.Contains(last, "MARMOT") || strings.Contains(string(mustJSON(t, sent[1])), "prices.csv") || !strings.Contains(last, "never sent to paid models") {
		t.Fatalf("the paid model was sent: %s", last)
	}
	if usedArtifacts([]ChatMsg{chatFromProjectMsg(msg)}) || chatFromProjectMsg(msg).Held != msg.Held {
		t.Errorf("as a chat message: %+v", chatFromProjectMsg(msg))
	}
}
