package llm

import (
	"errors"
	"strings"
)

// The ways a cloud call fails that pass by themselves or that the account's owner can mend. The same request may work
// later, so a task that waits for it loses nothing.
const (
	AwayCredit = "credit" // the account cannot pay: no credit left, or a spending limit reached
	AwayDown   = "down"   // the service is busy or failing, or cannot be reached
)

// downError is a call that did not get through or whose answer broke off.
type downError struct{ err error }

func (e *downError) Error() string { return e.err.Error() }
func (e *downError) Unwrap() error { return e.err }

// streamError is an error the Claude API sent part way through an answer.
type streamError struct{ kind, message string }

func (e *streamError) Error() string { return "the Claude API stopped with an error: " + e.message }

// passes: not the request's own fault.
func (e *streamError) passes() bool {
	switch e.kind {
	case "invalid_request_error", "authentication_error", "permission_error", "not_found_error", "request_too_large":
		return false
	}
	return true
}

// Away says why a call failed, AwayCredit or AwayDown, or "" for an error that sending it again would not mend.
func Away(err error) string {
	var status int
	var message string
	var ce *claudeError
	var oe *openRouterError
	switch {
	case errors.As(err, &ce):
		if ce.Type == "billing_error" || ce.Code == "enforced_spend_limit_reached" {
			return AwayCredit
		}
		status, message = ce.Status, strings.ToLower(ce.Message)
	case errors.As(err, &oe):
		status, message = oe.Status, strings.ToLower(oe.Message)
	}
	switch {
	case status == 402:
		return AwayCredit
	case status == 400 || status == 403 || status == 429:
		// Anthropic refuses an empty account and a reached limit with a plain invalid_request_error or
		// rate_limit_error, so only the words tell.
		for _, s := range []string{"credit balance", "api usage limits", "spend limit", "key limit exceeded"} {
			if strings.Contains(message, s) {
				return AwayCredit
			}
		}
	}
	var down *downError
	if status == 429 || status >= 500 || errors.As(err, &down) {
		return AwayDown
	}
	return ""
}
