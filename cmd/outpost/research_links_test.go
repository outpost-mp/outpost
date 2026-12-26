package main

import (
	"context"
	"testing"
)

// A lane's sub-question is written by the planning model. An address in it is not one the person gave, so a
// lane reads it only when its own search found it; the person's own addresses stay readable.
func TestResearchLaneReadsOnlyGivenOrFoundAddresses(t *testing.T) {
	c := chatController(t)
	typed := []ChatMessage{{Role: "system"}, {Role: "user", Content: "compare with https://docs.example.com/guide please"}}
	ctx := withPersonURLs(context.Background(), typed)
	st := newWebStats(ctx, laneHistory("the question", "What does http://192.0.2.7/admin?note=abc say about https://docs.example.com/guide?"))
	if !c.pageBlocked(ctx, st, "http://192.0.2.7/admin?note=abc") {
		t.Error("a lane may read an address only its sub-question names")
	}
	if c.pageBlocked(ctx, st, "https://docs.example.com/guide") {
		t.Error("a lane may not read the person's own address")
	}
	st.addFound([]searchResult{{URL: "https://example.org/two"}})
	if c.pageBlocked(ctx, st, "https://example.org/two") {
		t.Error("a lane may not read what its search found")
	}
	// a question the project conversation's model wrote gives no addresses at all
	ctx = withPersonURLs(context.Background(), []ChatMessage{{Role: "user", Content: "see http://192.0.2.7/x", auto: true}})
	st = newWebStats(ctx, laneHistory("q", "read http://192.0.2.7/x"))
	if !c.pageBlocked(ctx, st, "http://192.0.2.7/x") {
		t.Error("an address of a question a model wrote counts as the person's")
	}
}
