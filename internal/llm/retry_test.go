package llm

import (
	"context"
	"testing"
	"time"
)

// No wait after the last try: there is nothing left to wait for.
func TestNoWaitAfterTheLastTry(t *testing.T) {
	start := time.Now()
	if err := waitRetry(context.Background(), maxTries-1); err != nil || time.Since(start) > time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if waitRetry(ctx, 0) == nil {
		t.Fatal("a cancelled call must not go on")
	}
}
