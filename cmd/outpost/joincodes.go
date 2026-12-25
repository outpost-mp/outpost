package main

import "time"

// joinCode is one code of the Add node dialog, from the moment it is made until some time after it was used:
// c.joinCodes holds them by their secret, in memory only.
type joinCode struct {
	Expires time.Time
	Node    string    // the computer that joined with it
	Used    time.Time // zero while nobody has
}

// good reports whether a node can still join with the code: a code works once.
func (j joinCode) good(now time.Time) bool { return j.Used.IsZero() && !now.After(j.Expires) }

// over reports whether the code can be forgotten. A used one is kept for a while, so that the Add node dialog
// can say who came.
func (j joinCode) over(now time.Time) bool {
	if j.Used.IsZero() {
		return now.After(j.Expires)
	}
	return now.Sub(j.Used) > 2*joinTokenTTL
}

// tokenID names a join code without revealing its secret.
func tokenID(secret string) string { return hashSecret("token-id", secret)[:16] }
