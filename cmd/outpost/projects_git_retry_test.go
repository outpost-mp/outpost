package main

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

// A server error while the pull request is opened, and again while it is merged, is waited out. When the first try made
// the pull request although it answered with an error, no second one is opened.
func TestServerErrorsAreTriedAgain(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprint(lost), func(t *testing.T) {
			c, p, h := finishFixture(t)
			h.faults, h.lost = 2, lost
			if lost {
				h.faults = 1
			}
			a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
			c.exportRound(a, p)
			if _, opened := h.count(); opened != 1 || a.PR == "" || a.GitRetry != "" {
				t.Fatalf("%d opened, PR %q, retry %q\n%s", opened, a.PR, a.GitRetry, taskEvents(a))
			}
			h.set(func() { h.faults = 2 })
			waitEvent(t, a, "The checks on dev passed after pull request #1")
			if merged, _ := h.count(); merged != 1 {
				t.Errorf("%d merges", merged)
			}
		})
	}
}

// What still fails after that is kept, and "Try again" opens the pull request of the branch that was pushed already.
func TestPullRequestThatFailedGetsAButton(t *testing.T) {
	c, p, h := finishFixture(t)
	h.faults = 100
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(a, p)
	// The checks of the pushed commit are watched meanwhile, and what they say may already stand below the failure.
	waitEvent(t, a, "CI: the checks on")
	var failed TaskMessage
	a.mu.Lock()
	for _, m := range a.Messages {
		if strings.HasPrefix(m.Text, "Pull request: GitHub answered") {
			failed = m
		}
	}
	retry := a.GitRetry
	a.mu.Unlock()
	var left int
	h.set(func() { left = h.faults })
	if left != 100-1-len(hostWaits) || retry != "pull" || !failed.GitRetry {
		t.Fatalf("%d faults left, %q, %+v", left, retry, failed)
	}
	press := func() int {
		r := httptest.NewRequest("POST", "/api/tasks/"+a.ID+"/push", nil)
		r.SetPathValue("id", a.ID)
		w := httptest.NewRecorder()
		c.taskAct(c.handleTaskPush)(w, r)
		return w.Code
	}
	slot := c.taskSlot(a)
	slot <- struct{}{} // a try is still going on
	if code := press(); code != 409 {
		t.Errorf("while it works: %d", code)
	}
	<-slot
	h.set(func() { h.faults = 0 })
	if code := press(); code != 200 {
		t.Fatal(code)
	}
	waitEvent(t, a, "The checks on dev passed after pull request #1")
	if _, opened := h.count(); opened != 1 || a.GitRetry != "" {
		t.Errorf("%d opened, %q", opened, a.GitRetry)
	}
	if code := press(); code != 409 {
		t.Errorf("with nothing left to do: %d", code)
	}
}

func TestWhichGitErrorsMayPass(t *testing.T) {
	for err, want := range map[error]bool{hostRefused{500, ""}: true, hostRefused{429, ""}: true, hostRefused{403, ""}: false, hostRefused{422, ""}: false,
		noAnswer{"x"}: true, fmt.Errorf("lost: %w", noAnswer{"x"}): true, errors.New("no"): false} {
		if mayPass(err) != want {
			t.Errorf("%#v: want %v", err, want)
		}
	}
	for text, want := range map[string]bool{
		"fatal: unable to access 'https://x/': The requested URL returned error: 502": true,
		"fatal: unable to access 'https://x/': The requested URL returned error: 403": false,
		"error: RPC failed; HTTP 500 curl 22\nsend-pack: unexpected disconnect":       true,
		"fatal: unable to access 'https://x/': Could not resolve host: x":             true,
		"! [remote rejected] a -> a (refusing to allow a token to update a workflow)": false,
		"fatal: Authentication failed for 'https://x/'":                               false,
	} {
		if gitMayPass.MatchString(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}
