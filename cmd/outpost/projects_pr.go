package main

// The project's own pull requests: which are open, what their checks say, and merging one. Used by the
// project chat tools in projects_pr_chat.go. codeHost is the part that knows a particular service
// (projects_pr_github.go, projects_pr_forges.go). Titles, check names and logs are text other people can write: callers treat
// them as outside text.

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

const maxListedPulls = 10

// hostPull is a pull request as the chat tools see it, whatever hosts the repository.
type hostPull struct {
	Number              int
	Title, Body, URL    string
	Branch, SHA, Base   string
	SameRepo            bool // its branch is in the repository itself, not in a fork
	Open, Merged, Draft bool
	Conflicts           bool // it cannot be merged as it is
	Blocked             bool // a rule of the repository (a required review or check) is not met yet
	Behind              bool // its branch must have the newest base branch first
	Unsettled           bool // the host has not yet worked out whether its rules are met
	MergeUnknown        bool // the host is still working out whether it conflicts
}

// codeHost is one repository on the service that hosts it. The chat tools use only this, so another
// service is one more implementation and a case in hostFor. A value is comparable: two are equal when
// they reach the same repository with the same sign-in.
type codeHost interface {
	Label() string // the service's name, for messages
	Repo() string  // "owner/name"
	// OpenPulls lists the repository's open pull requests, newest first; all is false when there are more.
	OpenPulls(ctx context.Context) (pulls []hostPull, all bool, err error)
	Pull(ctx context.Context, n int) (hostPull, error)
	// Checks says what ran on a commit. What could not be read is named in ciResult.Unread.
	Checks(ctx context.Context, sha string) (ciResult, error)
	// MergeMethod is how this repository lets a pull request be merged ("squash", "merge" or "rebase").
	MergeMethod(ctx context.Context) string
	// Merge merges pull request n only while its branch is still at sha.
	Merge(ctx context.Context, n int, sha, method string) error
}

// hostFor is the project's repository host, false when the project is not connected to one Outpost can
// talk to with a token. A server that is not known by name is asked what it is, so no lock may be held.
func (c *Controller) hostFor(ctx context.Context, p *Project) (codeHost, bool) {
	h, err := c.host(ctx, p)
	return h, err == nil
}

var errPullUnreadable = errors.New("the repository's host would not show the pull requests (the project's token needs access to this repository's pull requests)")

var errNoPull = errors.New("no such pull request")

// ownPull reports whether a pull request is one of this project's: its branch is in the project's own
// repository (never a fork), and it is the project's branch or the branch of one of its tasks. Both
// are the controller's own records: what a pull request says about itself does not count.
func (c *Controller) ownPull(p *Project, pr hostPull) bool {
	if !pr.SameRepo || pr.Branch == "" {
		return false
	}
	p.mu.Lock()
	id, branch := p.ID, p.GitBranch
	p.mu.Unlock()
	if pr.Branch == branch {
		return true
	}
	c.mu.Lock()
	tasks := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock()
	for _, t := range tasks { // c.mu is let go first: a task's lock is never taken under it
		t.mu.Lock()
		own := t.ProjectID == id && t.GitBranch == pr.Branch
		t.mu.Unlock()
		if own {
			return true
		}
	}
	return false
}

// openPulls lists the project's own open pull requests, newest first. more says the list may be short.
func (c *Controller) openPulls(ctx context.Context, p *Project, h codeHost) (own []hostPull, more bool, err error) {
	all, complete, err := h.OpenPulls(ctx)
	if err != nil {
		return nil, false, err
	}
	for _, pr := range all {
		if !c.ownPull(p, pr) {
			continue
		}
		if len(own) == maxListedPulls {
			return own, true, nil
		}
		own = append(own, pr)
	}
	return own, !complete, nil
}

// getPull reads one pull request and refuses one that is not the project's own.
func (c *Controller) getPull(ctx context.Context, p *Project, h codeHost, n int) (hostPull, error) {
	pr, err := h.Pull(ctx, n)
	switch {
	case errors.Is(err, errNoPull):
		return pr, fmt.Errorf("there is no pull request #%d in %s, or the project's token cannot see it", n, h.Repo())
	case err != nil:
		return pr, err
	case !c.ownPull(p, pr):
		return pr, fmt.Errorf("pull request #%d is not one this project opened, so it is left alone (handle it on %s)", n, h.Label())
	}
	return pr, nil
}

// checkState is what the checks of a commit say, in a few words. passed is true only when every check
// finished and none failed.
func checkState(res ciResult, err error) (text string, passed bool) {
	names := func(n []string) string {
		if len(n) > 5 {
			n = append(n[:5:5], fmt.Sprintf("%d more", len(n)-5))
		}
		return clip(strings.Join(n, ", "), 200)
	}
	switch {
	case err != nil:
		return "could not be read (" + err.Error() + ")", false
	case res.None && res.Unread != "":
		return "unknown: none seen, and these could not be read: " + res.Unread, false
	case res.None:
		return "none ran on this commit", false
	}
	var failed []string
	for _, f := range res.Failed {
		failed = append(failed, oneLine(f.Name))
	}
	switch {
	case len(failed) > 0 && res.Pending:
		return "failing: " + names(failed) + "; others are still running", false
	case len(failed) > 0:
		return "failing: " + names(failed), false
	case res.Pending:
		return "still running", false
	case len(res.Ended) > 0:
		return "cancelled, so no result: " + names(res.Ended), false
	}
	if res.Unread != "" {
		return "unknown: what was read passed, but these could not be read: " + res.Unread, false
	}
	return "all passed", true
}

var mergeMethodWords = map[string]string{"squash": "as one commit (squash)", "merge": "with a merge commit", "rebase": "by rebasing its commits"}
