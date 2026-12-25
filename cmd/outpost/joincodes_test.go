package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// "New code" cancels the open code it replaces, and leaves alone one that a node has just used: its dialog still says who came.
func TestNewCodeCancelsOnlyAnOpenOne(t *testing.T) {
	c := fuzzNodeController(t)
	c.joinCodes["open"] = joinCode{Expires: time.Now().Add(time.Minute)}
	c.joinCodes["used"] = joinCode{Expires: time.Now().Add(time.Minute), Node: "box", Used: time.Now()}
	for _, s := range []string{"open", "used"} {
		w := httptest.NewRecorder()
		c.handleNewToken(w, httptest.NewRequest("POST", "/api/tokens", strings.NewReader(`{"replace":"`+tokenID(s)+`"}`)))
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", s, w.Code, w.Body)
		}
	}
	status := func(id string) string {
		r := httptest.NewRequest("GET", "/api/tokens/"+id, nil)
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		c.handleTokenStatus(w, r)
		return w.Body.String()
	}
	if s := status(tokenID("open")); !strings.Contains(s, `"status":"expired"`) {
		t.Errorf("the replaced code: %s", s)
	}
	if s := status(tokenID("used")); !strings.Contains(s, `"status":"used"`) || !strings.Contains(s, `"node":"box"`) {
		t.Errorf("the used code: %s", s)
	}
	if len(c.joinCodes) != 3 {
		t.Errorf("%d codes, want the used one and two new ones", len(c.joinCodes))
	}
}
