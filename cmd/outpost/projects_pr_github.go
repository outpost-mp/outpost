package main

// GitHub behind codeHost (projects_pr.go). Every call reaches only the repository the project is
// connected to, with the token saved in that project.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type githubHost struct{ repo, token string }

func (h githubHost) Label() string { return "GitHub" }
func (h githubHost) Repo() string  { return h.repo }

type ghPull struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	State   string `json:"state"`
	Draft   bool   `json:"draft"`
	Merged  bool   `json:"merged"`
	HTMLURL string `json:"html_url"`
	// Mergeable is nil while GitHub has not worked it out yet (and in lists).
	Mergeable      *bool  `json:"mergeable"`
	MergeableState string `json:"mergeable_state"`
	Head           struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

func (h githubHost) pull(p ghPull) hostPull {
	return hostPull{Number: p.Number, Title: p.Title, Body: p.Body, URL: p.HTMLURL, Branch: p.Head.Ref, SHA: p.Head.SHA, Base: p.Base.Ref,
		SameRepo: p.Head.Repo != nil && strings.EqualFold(p.Head.Repo.FullName, h.repo),
		Open:     p.State == "open", Merged: p.Merged, Draft: p.Draft,
		Conflicts: p.Mergeable != nil && !*p.Mergeable, Blocked: p.MergeableState == "blocked", Behind: p.MergeableState == "behind", Unsettled: p.MergeableState == "" || p.MergeableState == "unknown",
		MergeUnknown: p.State == "open" && p.Mergeable == nil && p.MergeableState == "unknown"}
}

// api is one GitHub API call that says what GitHub answered. The token is taken out of every error text.
func (h githubHost) api(ctx context.Context, method, path string, in, out any) (status int, message string, err error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, "", err
		}
		body = strings.NewReader(string(b))
	}
	hr, err := http.NewRequestWithContext(ctx, method, githubAPI()+"/repos/"+h.repo+path, body)
	if err != nil {
		return 0, "", err
	}
	hr.Header.Set("Authorization", "Bearer "+h.token)
	hr.Header.Set("Accept", "application/vnd.github+json")
	hr.Header.Set("User-Agent", "outpost/"+Version)
	// No redirects: a write must go where it says, and a renamed repository should be connected again.
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(hr)
	if err != nil {
		return 0, "", noAnswer{strings.ReplaceAll(err.Error(), h.token, "***")}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if _, limited := githubLimit(resp.StatusCode, resp.Header, b); limited {
		// Not the token's fault: 429 whatever GitHub sent, so no caller takes it for a refusal.
		return http.StatusTooManyRequests, "", errCILimited{}
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e)
		return resp.StatusCode, clip(oneLine(strings.ReplaceAll(e.Message, h.token, "***")), 200), fmt.Errorf("GitHub answered %s", httpSays(resp.StatusCode))
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return resp.StatusCode, "", errors.New("GitHub's answer could not be read")
		}
	}
	return resp.StatusCode, "", nil
}

func (h githubHost) OpenPulls(ctx context.Context) ([]hostPull, bool, error) {
	var list []ghPull
	if status, _, err := h.api(ctx, "GET", "/pulls?state=open&per_page=100", nil, &list); err != nil {
		if status == 401 || status == 403 || status == 404 {
			return nil, false, errPullUnreadable
		}
		return nil, false, err
	}
	out := make([]hostPull, len(list))
	for i, p := range list {
		out[i] = h.pull(p)
	}
	return out, len(list) < 100, nil
}

func (h githubHost) Pull(ctx context.Context, n int) (hostPull, error) {
	var p ghPull
	status, _, err := h.api(ctx, "GET", "/pulls/"+strconv.Itoa(n), nil, &p)
	switch {
	case status == 404:
		return hostPull{}, errNoPull
	case status == 401 || status == 403:
		return hostPull{}, errPullUnreadable
	case err != nil:
		return hostPull{}, err
	}
	return h.pull(p), nil
}

func (h githubHost) Checks(ctx context.Context, sha string) (ciResult, error) {
	return ciChecks(ctx, h.repo, h.token, sha)
}

func (h githubHost) MergeMethod(ctx context.Context) string {
	var r struct {
		Squash bool `json:"allow_squash_merge"`
		Merge  bool `json:"allow_merge_commit"`
		Rebase bool `json:"allow_rebase_merge"`
	}
	_, _, err := h.api(ctx, "GET", "", nil, &r)
	switch {
	case err != nil:
		return "merge"
	case r.Squash:
		return "squash"
	case !r.Merge && r.Rebase:
		return "rebase"
	}
	return "merge"
}

func (h githubHost) Merge(ctx context.Context, n int, sha, method string) error {
	status, msg, err := h.api(ctx, "PUT", fmt.Sprintf("/pulls/%d/merge", n), map[string]string{"sha": sha, "merge_method": method}, nil)
	switch {
	case err == nil:
		return nil
	case status == 409:
		return errors.New("its branch changed just now, so it was not merged: ask again to see the new state")
	case status == 401 || status == 403 || status == 404:
		return errors.New("GitHub refused: the project's token may not merge in this repository (it needs write access to contents and pull requests)")
	case status == 429 || status >= 500:
		return hostRefused{status, err.Error()}
	case msg != "":
		return fmt.Errorf("GitHub refused: %s", msg)
	case status == 0:
		return fmt.Errorf("no answer from GitHub, so it may or may not have been merged: %w", err)
	}
	return err
}
