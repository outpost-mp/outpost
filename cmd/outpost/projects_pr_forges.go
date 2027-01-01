package main

// GitLab, Gitea and Forgejo behind codeHost (projects_pr.go), on top of repoHost (projects_hosts.go), which keeps the
// token with the repository's own server.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type forgeHost struct{ repoHost }

func (h forgeHost) Label() string { return h.src.label() }
func (h forgeHost) Repo() string  { return h.src.Path }
func (h forgeHost) gitlab() bool  { return h.src.Kind == kindGitLab }

// unknownHosts remembers for a while which servers did not say what they are, so that every message in a project chat
// does not ask again.
var unknownHosts sync.Map

const unknownHostFor = 10 * time.Minute

// errNoHost is a project whose pull requests and checks Outpost cannot follow. Any other error of host may pass.
var errNoHost = errors.New("this project has no repository with a token on a server that Outpost can follow")

// host is the server of a project's repository for the checks and the project chat. A server that is not known by name
// is asked what it is, so no lock may be held. A plain git server has none, nor has GitHub Enterprise, whose checks are
// not read yet.
func (c *Controller) host(ctx context.Context, p *Project) (codeHost, error) {
	if repo, token, ok := c.ciCredentials(p); ok {
		return githubHost{repo: repo, token: token}, nil
	}
	p.mu.Lock()
	remote, has := p.GitURL, p.GitTokenEnc != ""
	p.mu.Unlock()
	if at, ok := unknownHosts.Load(remote); !has || ok && time.Since(at.(time.Time)) < unknownHostFor {
		return nil, errNoHost
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	h, err := c.repoHost(ctx, p)
	switch {
	case errors.As(err, new(noPullsError)):
		unknownHosts.Store(remote, time.Now())
		return nil, errNoHost
	case err != nil:
		return nil, err
	case h.token == "" || h.src.Kind == kindGitHub:
		return nil, errNoHost
	}
	return forgeHost{h}, nil
}

// refusedLook is a refused look at the checks or the pull requests, with what the token needs.
type refusedLook struct {
	msg string
	as  error
}

func (e refusedLook) Error() string        { return e.msg }
func (e refusedLook) Is(target error) bool { return target == e.as }

// read is get, with a refusal as the error that the callers of codeHost know.
func (h forgeHost) read(ctx context.Context, rawURL string, as error, out any) error {
	code, body, err := h.call(ctx, "GET", rawURL, nil, out)
	switch {
	case err != nil:
		return err
	case code == 401 || code == 403 || code == 404:
		return refusedLook{h.refused(code, oneLine(body)).Error(), as}
	case code != 200:
		return fmt.Errorf("%s answered %s", h.Label(), httpSays(code))
	}
	return nil
}

func (h forgeHost) pull(a pullAnswer) hostPull {
	pr := hostPull{Number: a.Number, Title: a.Title, Body: a.Body, URL: h.link(a), Branch: a.Head.Ref, SHA: a.Head.SHA, Base: a.Base.Ref,
		SameRepo: strings.EqualFold(a.Head.Repo.Name, h.src.Path), Open: a.State == "open", Merged: a.Merged, Draft: a.Draft}
	if h.gitlab() {
		pr.Number, pr.Body, pr.Branch, pr.SHA, pr.Base = a.IID, a.Description, a.Source, a.SHA, a.Target
		pr.SameRepo = a.SourceID != 0 && a.SourceID == a.TargetID
		pr.Open, pr.Merged = a.State == "opened", a.State == "merged"
		pr.Conflicts = a.Conflicts || a.Status == "conflict"
		pr.MergeUnknown = !pr.Conflicts && slices.Contains([]string{"checking", "unchecked", "preparing"}, a.Status)
		// Anything else that keeps it from being merged is a rule: an approval, a pipeline, an open discussion.
		pr.Blocked = !pr.Conflicts && a.Status != "" && !slices.Contains([]string{"mergeable", "checking", "unchecked", "preparing", "approvals_syncing", "draft_status", "not_open"}, a.Status)
	}
	return pr
}

func (h forgeHost) OpenPulls(ctx context.Context) ([]hostPull, bool, error) {
	q, page := "?state=open&limit=50", 50 // as many as Gitea gives unless its admin allows more
	if h.gitlab() {
		q, page = "?state=opened&order_by=created_at&sort=desc&per_page=100", 100
	}
	var list []pullAnswer
	if err := h.read(ctx, h.pullsAPI()+q, errPullUnreadable, &list); err != nil {
		return nil, false, err
	}
	out := make([]hostPull, len(list))
	for i, a := range list {
		out[i] = h.pull(a)
	}
	return out, len(list) < page, nil
}

func (h forgeHost) Pull(ctx context.Context, n int) (hostPull, error) {
	for try := 1; ; try++ {
		var a pullAnswer
		code, body, err := h.call(ctx, "GET", h.pullsAPI()+"/"+strconv.Itoa(n), nil, &a)
		switch {
		case err != nil:
			return hostPull{}, err
		case code == 404:
			return hostPull{}, errNoPull
		case code == 401 || code == 403:
			return hostPull{}, refusedLook{h.refused(code, oneLine(body)).Error(), errPullUnreadable}
		case code != 200:
			return hostPull{}, fmt.Errorf("%s answered %s", h.Label(), httpSays(code))
		}
		pr := h.pull(a)
		if h.gitlab() || !pr.Open || pr.Draft || a.Mergeable == nil || *a.Mergeable {
			return pr, nil
		}
		// Gitea says "not mergeable" for conflicts, and also for a moment after every push while it looks.
		if try == 3 {
			pr.Conflicts = true
			return pr, nil
		}
		select {
		case <-ctx.Done():
			return hostPull{}, ctx.Err()
		case <-time.After(forgeRecheck):
		}
	}
}

var forgeRecheck = 2 * time.Second

// forgeStatus is what ran on a commit: a job of the server's own, or what another program reported.
type forgeStatus struct {
	ID          int64  `json:"id"`      // GitLab: the job's
	Context     string `json:"context"` // Gitea's name for it
	Name        string `json:"name"`    // GitLab's
	Status      string `json:"status"`
	Description string `json:"description"`
	MayFail     bool   `json:"allow_failure"`
	TargetURL   string `json:"target_url"` // Gitea: the job's page
}

func (h forgeHost) Checks(ctx context.Context, sha string) (ciResult, error) {
	var res ciResult
	list, err := h.statuses(ctx, sha, &res)
	if err != nil {
		return res, err
	}
	settled := !slices.ContainsFunc(list, func(s forgeStatus) bool {
		switch s.Status {
		case "success", "warning", "skipped", "manual":
			return false
		case "failed":
			return !s.MayFail
		}
		return true
	})
	if h.gitlab() && settled { // before saying that nothing failed: a pipeline of the merged result is not among the commit's own
		more, err := h.mergedJobs(ctx, sha)
		if err != nil {
			return res, err
		}
		list = append(list, more...)
	}
	ran := 0
	var pages []string // of res.Failed, in the same order
	for _, s := range list {
		name := firstNonEmpty(s.Name, s.Context)
		switch s.Status {
		case "success", "warning":
			res.Passed = append(res.Passed, name)
		case "skipped", "manual": // it did not run and is not going to by itself
			continue
		case "failed", "failure", "error":
			if s.MayFail {
				break
			}
			res.Failed = append(res.Failed, ciFailure{Name: name, Text: s.Description})
			pages = append(pages, s.TargetURL)
			if h.gitlab() && len(res.Failed) <= 5 {
				if log := h.log(ctx, fmt.Sprintf("%s/jobs/%d/trace", h.src.repoAPI(), s.ID)); log != "" {
					res.Failed[len(res.Failed)-1].Text = log
				}
			}
		case "canceled", "cancelled":
			res.Ended = append(res.Ended, name)
		default: // created, pending, running and the like, and words that are not known yet
			res.Pending = true
		}
		ran++
	}
	res.None = ran == 0 && res.Unread == ""
	if len(res.Failed) > 0 && !h.gitlab() {
		h.giteaLogs(ctx, sha, res.Failed, pages)
	}
	return res, nil
}

// statuses reads everything reported on a commit. Neither server says reliably how much there is: Gitea's total counts
// the page. So it asks for pages until one brings nothing new.
func (h forgeHost) statuses(ctx context.Context, sha string, res *ciResult) (list []forgeStatus, err error) {
	seen := map[string]bool{}
	for page := 1; page <= 20; page++ {
		var got []forgeStatus
		if h.gitlab() {
			err = h.read(ctx, fmt.Sprintf("%s/repository/commits/%s/statuses?per_page=100&page=%d", h.src.repoAPI(), url.PathEscape(sha), page), errCIUnreadable, &got)
		} else {
			var st struct {
				Statuses []forgeStatus `json:"statuses"`
			}
			err = h.read(ctx, fmt.Sprintf("%s/commits/%s/status?limit=50&page=%d", h.src.repoAPI(), url.PathEscape(sha), page), errCIUnreadable, &st)
			got = st.Statuses
		}
		if err != nil {
			return nil, err
		}
		before := len(list)
		for _, s := range got {
			if k := fmt.Sprint(s.ID, " ", s.Context); !seen[k] {
				seen[k] = true
				list = append(list, s)
			}
		}
		if len(list) == before {
			return list, nil
		}
	}
	res.Unread = fmt.Sprintf("checks past the first %d", len(list))
	return list, nil
}

// mergedJobs is the jobs of a merge request's own pipeline, which GitLab can run on the merged result and so on another
// commit than the branch's.
func (h forgeHost) mergedJobs(ctx context.Context, sha string) ([]forgeStatus, error) {
	var in []struct {
		IID   int    `json:"iid"`
		State string `json:"state"`
		SHA   string `json:"sha"`
	}
	if err := h.read(ctx, h.src.repoAPI()+"/repository/commits/"+url.PathEscape(sha)+"/merge_requests", errCIUnreadable, &in); err != nil {
		return nil, err
	}
	var all []forgeStatus
	for _, mr := range in {
		if mr.State != "opened" || mr.SHA != sha {
			continue
		}
		var one struct {
			Pipeline *struct {
				ID  int64  `json:"id"`
				SHA string `json:"sha"`
			} `json:"head_pipeline"`
		}
		if err := h.read(ctx, h.pullsAPI()+"/"+strconv.Itoa(mr.IID), errCIUnreadable, &one); err != nil {
			return nil, err
		}
		if one.Pipeline == nil || one.Pipeline.SHA == sha {
			continue
		}
		for page := 1; page <= 20; page++ {
			var jobs []forgeStatus
			if err := h.read(ctx, fmt.Sprintf("%s/pipelines/%d/jobs?per_page=100&page=%d", h.src.repoAPI(), one.Pipeline.ID, page), errCIUnreadable, &jobs); err != nil {
				return nil, err
			}
			all = append(all, jobs...)
			if len(jobs) < 100 {
				break
			}
		}
	}
	return all, nil
}

// giteaLogs adds the logs of failed Actions jobs, where the server has a way to get them (Gitea from 1.25 on; Forgejo
// has none yet). A status is named "<workflow> / <job> (<event>)" and links to its job's page (pages, as long as
// failed). Two workflows may have a job of the same name, so the page decides; the name only where it can mean one job.
func (h forgeHost) giteaLogs(ctx context.Context, sha string, failed []ciFailure, pages []string) {
	var runs struct {
		List []struct {
			ID int64 `json:"id"`
		} `json:"workflow_runs"`
	}
	api := h.src.repoAPI() + "/actions"
	if h.get(ctx, api+"/runs?limit=20&head_sha="+url.QueryEscape(sha), &runs) != nil {
		return
	}
	type job struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		Conclusion string `json:"conclusion"`
		Page       string `json:"html_url"`
	}
	var all []job
	for _, r := range runs.List {
		var jobs struct {
			List []job `json:"jobs"`
		}
		if h.get(ctx, fmt.Sprintf("%s/runs/%d/jobs?limit=50", api, r.ID), &jobs) != nil {
			continue
		}
		for _, j := range jobs.List {
			if j.Conclusion == "failure" {
				all = append(all, j)
			}
		}
	}
	named := func(name string, j job) bool { return strings.Contains(name, "/ "+j.Name+" (") }
	left := 5
	for i := range failed {
		k := slices.IndexFunc(all, func(j job) bool {
			return pages[i] != "" && j.Page != "" && strings.HasSuffix(j.Page, "/"+strings.TrimPrefix(pages[i], "/"))
		})
		if k < 0 {
			same := func(j job) bool { return named(failed[i].Name, j) }
			k = slices.IndexFunc(all, same)
			if k < 0 || slices.ContainsFunc(all[k+1:], same) || slices.ContainsFunc(failed, func(f ciFailure) bool { return f.Name != failed[i].Name && named(f.Name, all[k]) }) {
				continue
			}
		}
		if left == 0 {
			break
		}
		left--
		if log := h.log(ctx, fmt.Sprintf("%s/jobs/%d/logs", api, all[k].ID)); log != "" {
			failed[i].Text = log
		}
	}
}

// log is the end of a job's log, or "".
func (h forgeHost) log(ctx context.Context, rawURL string) string {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := h.request(ctx, "GET", rawURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Accept", "*/*")
	resp, err := updClient().Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	return strings.TrimSpace(h.scrub(string(tailOf(resp.Body, ciLogTail))))
}

func (h forgeHost) MergeMethod(ctx context.Context) string {
	var r struct {
		Squash bool `json:"allow_squash_merge"`
		Merge  bool `json:"allow_merge_commits"`
		Rebase bool `json:"allow_rebase"`

		SquashOption string `json:"squash_option"` // GitLab
		Method       string `json:"merge_method"`
	}
	if h.get(ctx, h.src.repoAPI(), &r) != nil {
		return "merge"
	}
	if h.gitlab() {
		r.Squash = r.SquashOption != "" && r.SquashOption != "never"
		r.Rebase = r.Method == "ff"
		r.Merge = !r.Rebase
	}
	switch {
	case r.Squash:
		return "squash"
	case !r.Merge && r.Rebase:
		return "rebase"
	}
	return "merge"
}

func (h forgeHost) Merge(ctx context.Context, n int, sha, method string) error {
	verb, in := "POST", map[string]any{"Do": method, "head_commit_id": sha}
	if h.gitlab() { // how it merges is the project's setting; only squashing is asked for
		verb, in = "PUT", map[string]any{"sha": sha, "squash": method == "squash"}
	}
	code, body, err := h.call(ctx, verb, fmt.Sprintf("%s/%d/merge", h.pullsAPI(), n), in, nil)
	switch {
	case err != nil:
		return fmt.Errorf("no answer from %s, so it may or may not have been merged: %w", h.Label(), err)
	case code/100 == 2:
		return nil
	case code == 409:
		return errors.New("its branch changed just now, so it was not merged: ask again to see the new state")
	case code == 405 || code == 422:
		return fmt.Errorf("%s refused: the pull request cannot be merged as it is (a conflict, a check, or a rule of the repository): %s", h.Label(), clip(oneLine(body), 200))
	}
	return h.refused(code, clip(oneLine(body), 200))
}
