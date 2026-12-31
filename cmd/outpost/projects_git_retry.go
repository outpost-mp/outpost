package main

// A git server that does not answer, or answers with a fault of its own, is asked again after a while: when a round is
// pushed, when its pull request is opened, and when it is merged (projects_finish.go). What still fails after that is
// remembered in Task.GitRetry: the thread gets a button, and the task's next round tries it too.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"
)

// hostWaits are the pauses before a git server is asked again.
var hostWaits = []time.Duration{5 * time.Second, 20 * time.Second, time.Minute, 2 * time.Minute}

// noAnswer is a request that got no answer, so whether the server did it is unknown.
type noAnswer struct{ msg string }

func (e noAnswer) Error() string { return e.msg }

// mayPass reports whether err is the server's trouble and not its no.
func mayPass(err error) bool {
	if r, ok := errors.AsType[hostRefused](err); ok {
		return r.code == http.StatusTooManyRequests || r.code >= 500
	}
	_, lost := errors.AsType[noAnswer](err)
	return lost
}

// gitMayPass is the same for what the git command says.
var gitMayPass = regexp.MustCompile(`(?i)returned error: (5\d\d|429)|HTTP (5\d\d|429)|could not resolve host|failed to connect|couldn't connect|connection (reset|refused|timed out|closed)|operation timed out|timed out after|early EOF|unexpected disconnect|hung up unexpectedly|internal server error|gnutls_handshake|SSL_ERROR_SYSCALL`)

// tryAgain does it, and again after each of hostWaits while passes says that its error may pass. what goes into the
// thread, once: "push" or "open the pull request".
func (t *Task) tryAgain(ctx context.Context, what string, passes func(error) bool, do func() error) error {
	for n := 0; ; n++ {
		err := do()
		if err == nil || n >= len(hostWaits) || ctx.Err() != nil || !passes(err) {
			return err
		}
		if n == 0 {
			t.gitNote("info", "The server could not %s just now (%s). Trying again by itself.", what, firstLine(err.Error(), 160))
		} else {
			t.logf("info", "Git: %s failed again: %v", what, err)
		}
		select {
		case <-time.After(hostWaits[n]):
		case <-ctx.Done():
			return err
		}
	}
}

// setGitRetry remembers that a round's push or pull request is missing ("" once it is there).
func (t *Task) setGitRetry(what string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.GitRetry != what {
		t.GitRetry = what
		t.saveLocked()
	}
}

// gitFailed says in the thread what did not reach the server, with a button that tries it again.
func (t *Task) gitFailed(what, f string, a ...any) {
	t.setGitRetry(what)
	msg := fmt.Sprintf(f, a...)
	t.logf("warn", "%s", msg)
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: msg, GitRetry: true})
}

// openPull opens the round's pull request. Before every further try it looks whether the one before made it after all.
func (c *Controller) openPull(ctx context.Context, p *Project, t *Task, pr pullRequest) (link string, err error) {
	first := true
	err = t.tryAgain(ctx, "open the pull request", mayPass, func() (err error) {
		if !first {
			h, err := c.repoHost(ctx, p)
			if err != nil {
				return err
			}
			if link, err = h.lookForPull(ctx, pr.Head); err != nil || link != "" {
				return err
			}
		}
		first = false
		link, err = c.openPullRequest(ctx, p, pr)
		return err
	})
	return link, err
}

// handleTaskPush: POST /api/tasks/{id}/push pushes the task's work and opens its pull request after that failed.
func (c *Controller) handleTaskPush(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": msgNotFound})
		return
	}
	p := c.getProject(t.ProjectID)
	t.mu.Lock()
	waits := t.Status == "done" && t.GitRetry != ""
	t.mu.Unlock()
	if p == nil || p.GitURL == "" || !waits {
		writeJSON(w, 409, map[string]string{"error": "nothing of this task waits to be pushed"})
		return
	}
	release, err := c.holdProject(t) // refused while a try is still going on
	if err != nil {
		writeFilesErr(w, err)
		return
	}
	go func() {
		defer release()
		c.exportRound(t, p)
	}()
	writeJSON(w, 200, map[string]bool{"ok": true})
}
