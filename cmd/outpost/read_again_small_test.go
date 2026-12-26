package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// A time with something behind it was read up to there: "7:30 PM" ran in the morning.
func TestTimesAreReadWhole(t *testing.T) {
	for s, want := range map[string]int{"07:30": 450, " 7:30 ": 450, "0:00": 0, "23:59": 1439} {
		if m, err := parseHM(s); err != nil || m != want {
			t.Errorf("%q: %d %v", s, m, err)
		}
	}
	for _, s := range []string{"7:30 PM", "7:30pm", "7:30:15", "7", "", "24:00", "7:60", "-1:00"} {
		if m, err := parseHM(s); err == nil {
			t.Errorf("%q was taken for minute %d", s, m)
		}
	}
}

func TestTriggerNamesInAnyCase(t *testing.T) {
	tr := Trigger{Event: "artifact_added", Match: "*.csv"}
	if !tr.eventMatches(ctlEvent{Kind: "artifact_added", Paths: []string{"in/REPORT.CSV"}}) {
		t.Error("*.csv does not match REPORT.CSV")
	}
	if tr.eventMatches(ctlEvent{Kind: "artifact_added", Paths: []string{"in/REPORT.TXT"}}) {
		t.Error("*.csv matches REPORT.TXT")
	}
}

// OpenAI's limit is 2,048 texts a call, and its clients count on it: LangChain sends 1,000 at a time.
func TestEmbeddingsTakeAThousandTexts(t *testing.T) {
	c, _, _ := embedController(t)
	texts := make([]string, 1000)
	for i := range texts {
		texts[i] = "ab"
	}
	b, _ := json.Marshal(map[string]any{"model": "auto", "input": texts})
	rec := httptest.NewRecorder()
	c.handleV1Embeddings(rec, httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(string(b))))
	if rec.Code != 200 || strings.Count(rec.Body.String(), `"index"`) != 1000 {
		t.Errorf("%d %.200s", rec.Code, rec.Body)
	}
}
