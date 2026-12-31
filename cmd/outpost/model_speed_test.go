package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestMeterCountsAndKeepsTheEgressWarning(t *testing.T) {
	note := &hfNote{}
	d := newDLMeter(note)
	// The warning comes with the redirect to the file, not with the file.
	redirect := &http.Response{StatusCode: 302, Header: http.Header{"X-Hf-Warning": {"egress-limits"}}}
	resp := &http.Response{StatusCode: 200, Header: http.Header{}, Request: &http.Request{Response: redirect},
		Body: io.NopCloser(strings.NewReader(strings.Repeat("x", 1000)))}
	meterResponse(withMeter(context.Background(), d), resp)
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}
	if got := d.got.Load(); got != 1000 {
		t.Fatalf("counted %d bytes, want 1000", got)
	}
	if !strings.Contains(note.shown(), "egress-limits") {
		t.Fatalf("warning not kept: %q", note.shown())
	}
	d.at = time.Now().Add(-4 * time.Second)
	if s, ok := d.speed(); !ok || s < 200 || s > 260 {
		t.Fatalf("speed %d, want about 250 B/s", s)
	}
	note.see(&http.Response{StatusCode: http.StatusPaymentRequired, Header: http.Header{}})
	if note.shown() != hfLimitSpent {
		t.Fatalf("402 not shown: %q", note.shown())
	}
	note.at = time.Now().Add(-2 * hfLimitShown)
	if note.shown() != "" {
		t.Fatal("an old warning is still shown")
	}
	var none *hfNote // a download from a web address
	none.see(&http.Response{StatusCode: 402})
}
