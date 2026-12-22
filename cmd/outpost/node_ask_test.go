package main

import (
	"encoding/json"
	"testing"
)

// Only the node that was asked may answer a node.ask: another node that sends the same request id is ignored.
func TestAnswerFromAnotherNodeIsDropped(t *testing.T) {
	c := &Controller{}
	ch := make(chan AskAnswer, 1)
	c.asks.m = map[string]askWaiter{"ask_1": {node: "n1", ch: ch}}
	body, _ := json.Marshal(AskAnswer{Req: "ask_1", Data: json.RawMessage(`{"text":"forged"}`)})
	c.deliverAnswer("n2", body)
	select {
	case a := <-ch:
		t.Fatalf("another node's answer was delivered: %s", a.Data)
	default:
	}
	c.deliverAnswer("n1", body)
	select {
	case <-ch:
	default:
		t.Fatal("the asked node's answer was not delivered")
	}
}
