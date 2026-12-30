package llm

import (
	"errors"
	"fmt"
	"testing"
)

func TestAway(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{claudeErrorOf(400, []byte(`{"error":{"type":"invalid_request_error","message":"Your credit balance is too low"}}`)), AwayCredit},
		{claudeErrorOf(400, []byte(`{"error":{"message":"You have reached your specified API usage limits."}}`)), AwayCredit},
		{claudeErrorOf(400, []byte(`{"error":{"message":"prompt is too long"}}`)), ""},
		{claudeErrorOf(401, []byte(`{"error":{"type":"authentication_error","message":"invalid x-api-key"}}`)), ""},
		{claudeErrorOf(429, []byte(`{"error":{"type":"rate_limit_error","message":"This request would exceed your rate limit"}}`)), AwayDown},
		{claudeErrorOf(529, []byte(`{"error":{"message":"Overloaded"}}`)), AwayDown},
		{&openRouterError{Status: 402, Message: "Insufficient credits"}, AwayCredit},
		{&openRouterError{Status: 403, Message: "Key limit exceeded (total limit)"}, AwayCredit},
		{&openRouterError{Status: 403, Message: "flagged by moderation"}, ""},
		{&openRouterError{Status: 502, Message: "bad gateway"}, AwayDown},
		{fmt.Errorf("call: %w", &downError{errors.New("connection refused")}), AwayDown},
		{errors.New("no Claude API key"), ""},
	} {
		if got := Away(c.err); got != c.want {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
}
