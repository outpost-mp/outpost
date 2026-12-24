package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
)

// llama-server streams tool calls as fragments; chatT hands each one on as it arrives and still
// returns the assembled calls (two calls, the second one split over three pieces).
func TestChatToolDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(s string) { fmt.Fprintf(w, "data: %s\n\n", s); w.(http.Flusher).Flush() }
		send(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c0","function":{"name":"read","arguments":""}}]}}]}`)
		send(`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"p\":1}"}}]}}]}`)
		send(`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"c1","function":{"name":"write","arguments":"{\"a\""}}]}}]}`)
		send(`{"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":":\"x\""}}]}}]}`)
		send(`{"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}`)
		send(`[DONE]`)
	}))
	defer srv.Close()
	var port int
	fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)
	l := newLlamaMgr(nil)
	l.cmd, l.ready, l.port, l.model = &exec.Cmd{}, true, port, "m"
	var got []ToolDelta
	out, e := l.chatT(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "x"}}}, func(bool, string) {}, nil,
		func(d ToolDelta) { got = append(got, d) })
	if e != nil {
		t.Fatal(e)
	}
	if len(got) != 5 || got[0].ID != "c0" || got[0].Name != "read" || got[3].Args != ":\"x\"" || got[3].Index != 1 {
		t.Fatalf("deltas %+v", got)
	}
	if len(out.ToolCalls) != 2 || out.ToolCalls[1].Function.Name != "write" || out.ToolCalls[1].Function.Arguments != `{"a":"x"}` {
		t.Fatalf("assembled %+v", out.ToolCalls)
	}
	// Without a callback nothing changes.
	if _, e := l.chatT(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "x"}}}, func(bool, string) {}, nil, nil); e != nil {
		t.Fatal(e)
	}
}

// The controller turns the node's "tools" stream into tool events, and ignores junk lines.
func TestLiveHubToolEvents(t *testing.T) {
	h := newLiveHub()
	lh := h.begin("api_1", "", "API", "n", false)
	_, ch, cancel := h.subscribe("api_1")
	defer cancel()
	lh.bindJob("job1")
	h.jobOutput(JobOutput{JobID: "job1", Stream: "tools", Data: `{"i":0,"id":"c0","name":"read"}` + "\n" + "garbage\n" + `{"i":0,"args":"{}"}` + "\n" + `{"i":128,"args":"x"}` + "\n"})
	a, b := <-ch, <-ch
	if a.T != "tool" || a.Tool.ID != "c0" || a.Tool.Name != "read" || b.Tool.Args != "{}" {
		t.Fatalf("events %+v %+v", a, b)
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected event %+v", ev)
	default:
	}
}

// The first fragment of a call announces id, type and name; later ones only add arguments.
func TestToolDeltaChunk(t *testing.T) {
	first := toolDeltaChunk(&ToolDelta{Index: 1, ID: "c1", Name: "write", Args: "{"}, true)
	if first["id"] != "c1" || first["type"] != "function" || first["index"] != 1 || first["function"].(map[string]any)["name"] != "write" {
		t.Fatalf("first %v", first)
	}
	next := toolDeltaChunk(&ToolDelta{Index: 1, Args: "}"}, false)
	if _, ok := next["id"]; ok || next["type"] != nil {
		t.Fatalf("later fragment repeats id or type: %v", next)
	}
	if _, ok := next["function"].(map[string]any)["name"]; ok {
		t.Fatalf("later fragment repeats name: %v", next)
	}
	if id := toolDeltaChunk(&ToolDelta{Index: 0}, true)["id"]; id == "" || id == nil {
		t.Fatal("a call with no id from the model gets one")
	}
}
