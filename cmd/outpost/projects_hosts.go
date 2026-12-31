package main

// Pull requests on the server a project's repository is on: GitHub (github.com or Enterprise), GitLab, Gitea and
// Forgejo. What kind of server it is, where its API is and how the token goes there comes from update_source.go. A
// server that is none of these gets branches only.
//
// The token goes to the repository's own server and nowhere else.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// repoHost is a repository on a server whose API Outpost knows. For a server that is installed under a path
// (https://example.com/git/...), src.Host includes that path.
type repoHost struct {
	src   updSource
	token string
}

// noPullsError is a server that pull requests cannot be opened on, as far as Outpost can tell.
type noPullsError struct{ host string }

func (e noPullsError) Error() string {
	return e.host + " does not look like GitHub, GitLab, Gitea or Forgejo, so Outpost cannot open pull requests there. Pushing branches works with any git server"
}

// splitRemote takes a git remote apart: the web address of its server and the path of the repository there. A remote
// over SSH says nothing about the web address, so that is taken to be https on the same host.
func splitRemote(raw string) (scheme, host string, path []string, ok bool) {
	raw = strings.TrimSpace(raw)
	rest := ""
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		scheme, host, rest = "https", u.Host, u.Path
		switch u.Scheme {
		case "https":
		case "ssh":
			host = u.Hostname()
		case "http":
			if !allowLocalGit {
				return "", "", nil, false
			}
			scheme = "http"
		default:
			return "", "", nil, false
		}
	} else if m := scpHost.FindStringSubmatch(raw); m != nil && !strings.Contains(raw, "://") {
		scheme, host, rest = "https", m[1], raw[len(m[0]):]
	} else {
		return "", "", nil, false
	}
	host = strings.ToLower(host)
	if knownHostKinds[strings.TrimPrefix(host, "www.")] != "" { // elsewhere it may be another server, and the token stays with this one
		host = strings.TrimPrefix(host, "www.")
	}
	path = strings.Split(strings.TrimSuffix(strings.Trim(rest, "/"), ".git"), "/")
	for _, s := range path {
		if s == "." || s == ".." || !srcSegRe.MatchString(s) {
			return "", "", nil, false
		}
	}
	return scheme, host, path, srcHostRe.MatchString(host) && len(path) >= 2
}

// findRepoHost says which server a git remote is on, asking the server when its name does not tell.
func findRepoHost(ctx context.Context, remote string) (updSource, error) {
	scheme, host, path, ok := splitRemote(remote)
	if !ok {
		return updSource{}, noPullsError{firstNonEmpty(gitRemoteHost(remote), "This repository's server")}
	}
	s := updSource{Kind: knownHostKinds[host], Scheme: scheme, Host: host}
	if s.Kind == "" {
		// A server may live under a path of its host, which then comes before the owner.
		for _, under := range []string{"", "/" + path[0]} {
			if under != "" && len(path) < 3 {
				break
			}
			s.Host = host + under
			if k, ok := detectedKinds.Load(s.origin()); ok {
				s.Kind = k.(string)
			} else if k, err := detectHostKind(ctx, s.origin()); err == nil {
				detectedKinds.Store(s.origin(), k)
				s.Kind = k
			} else if !errors.As(err, new(hostKindError)) {
				return updSource{}, err
			}
			if s.Kind != "" {
				if under != "" {
					path = path[1:]
				}
				break
			}
		}
	}
	if s.Kind == "" || s.Kind != kindGitLab && len(path) != 2 {
		return updSource{}, noPullsError{host}
	}
	s.Path = strings.Join(path, "/")
	return s, nil
}

// repoHost is the server of a project's repository with the project's token, which may be empty.
func (c *Controller) repoHost(ctx context.Context, p *Project) (repoHost, error) {
	p.mu.Lock()
	remote, enc := p.GitURL, p.GitTokenEnc
	p.mu.Unlock()
	src, err := findRepoHost(ctx, remote)
	if err != nil {
		return repoHost{}, err
	}
	token, _ := c.decrypt(enc)
	return repoHost{src: src, token: strings.TrimSpace(token)}, nil
}

// checkPulls refuses pull requests where none could be opened, when they are turned on and not after the first task's
// work. An address that cannot be cloned is left to the clone, which says why.
func checkPulls(ctx context.Context, remote string, hasToken bool) error {
	if filepath.IsAbs(remote) || !validGitURL(remote) { // a folder: tests only (C:\... would pass for a host named C)
		return nil
	}
	if !hasToken {
		return errors.New("opening pull requests needs an HTTPS token: paste one, or turn pull requests off")
	}
	if _, err := findRepoHost(ctx, remote); err != nil {
		return fmt.Errorf("pull requests cannot be turned on: %w", err)
	}
	return nil
}

// request is a request to the server with the token, which goes nowhere else.
func (h repoHost) request(ctx context.Context, method, rawURL string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", h.src.jsonAccept())
	req.Header.Set("User-Agent", "outpost/"+Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if h.token != "" && sameOrigin(rawURL, h.src.tokenOrigin()) {
		scheme := "Bearer "
		if h.src.Kind == kindGitea {
			scheme = "token "
		}
		req.Header.Set("Authorization", scheme+h.token)
	}
	return req, nil
}

// call asks the server's API. The answer is decoded into out for a 2xx status. Any other status is an error only in
// code: the caller may expect it.
func (h repoHost) call(ctx context.Context, method, rawURL string, in, out any) (code int, body string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var rd io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, "", err
		}
		rd = strings.NewReader(string(b))
	}
	req, err := h.request(ctx, method, rawURL, rd)
	if err != nil {
		return 0, "", err
	}
	resp, err := updClient().Do(req)
	if err != nil {
		return 0, "", noAnswer{h.scrub(err.Error())}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 == 2 && out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return resp.StatusCode, "", fmt.Errorf("%s gave an answer that Outpost cannot read", h.src.label())
		}
	}
	return resp.StatusCode, h.scrub(string(b)), nil
}

func (h repoHost) scrub(s string) string {
	if h.token == "" {
		return s
	}
	return strings.ReplaceAll(s, h.token, "***")
}

// get is call for an answer that must be there.
func (h repoHost) get(ctx context.Context, rawURL string, out any) error {
	code, body, err := h.call(ctx, "GET", rawURL, nil, out)
	if err == nil && code != 200 {
		err = h.refused(code, body)
	}
	return err
}

// refused says why the server would not, and for a refused token what the token needs.
func (h repoHost) refused(code int, body string) error {
	msg := fmt.Sprintf("%s answered %s: %s", h.src.label(), httpSays(code), firstLine(body, 200))
	if code == 401 || code == 403 || code == 404 {
		msg += " (the token needs " + map[string]string{
			kindGitHub: "Contents and Pull requests, read and write, for this repository",
			kindGitLab: "the api scope and at least the Developer role",
			kindGitea:  "the write:repository scope",
		}[h.src.Kind] + ")"
	}
	return hostRefused{code, msg}
}

// hostRefused is an answer of the server that is no: asking again gives the same one, except after 403 (too many
// requests), 429 and the server's own faults.
type hostRefused struct {
	code int
	msg  string
}

func (e hostRefused) Error() string { return e.msg }
func (e hostRefused) passes() bool  { return e.code == 403 || e.code == 429 || e.code >= 500 }

// pullsAPI is where the server's pull requests are, which GitLab calls merge requests.
func (h repoHost) pullsAPI() string {
	if h.src.Kind == kindGitLab {
		return h.src.repoAPI() + "/merge_requests"
	}
	return h.src.repoAPI() + "/pulls"
}

// pullAnswer is a pull request as the servers describe it. Gitea and Forgejo use GitHub's names.
type pullAnswer struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	Draft  bool   `json:"draft"`
	URL    string `json:"html_url"`
	State  string `json:"state"`
	Merged bool   `json:"merged"`
	Commit string `json:"merge_commit_sha"`
	Head   struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			Name string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`

	Mergeable *bool `json:"mergeable"` // not GitLab

	// GitLab
	IID         int    `json:"iid"`
	Description string `json:"description"`
	Squash      string `json:"squash_commit_sha"`
	SHA         string `json:"sha"`
	Source      string `json:"source_branch"`
	Target      string `json:"target_branch"`
	SourceID    int64  `json:"source_project_id"`
	TargetID    int64  `json:"target_project_id"`
	Conflicts   bool   `json:"has_conflicts"`
	Status      string `json:"detailed_merge_status"`
}

// link is the pull request's page. It is put together here, because what a server says goes into the UI as a link, and
// a self-hosted one often gives an address that only works on the server itself.
func (h repoHost) link(a pullAnswer) string {
	n, page := a.Number, "/pull/"
	switch h.src.Kind {
	case kindGitLab:
		n, page = a.IID, "/-/merge_requests/"
	case kindGitea:
		page = "/pulls/"
	}
	if n == 0 {
		n, _ = strconv.Atoi(a.URL[strings.LastIndexByte(a.URL, '/')+1:])
	}
	if n <= 0 {
		return ""
	}
	return h.src.URL() + page + strconv.Itoa(n)
}

// openPull opens a pull request. For a branch that has one open it returns that one's address, or "" when the server
// does not say.
func (h repoHost) openPull(ctx context.Context, pr pullRequest) (string, error) {
	title := strings.ToValidUTF8(firstLine(pr.Title, 200), "")
	in := map[string]string{"title": title, "head": pr.Head, "base": pr.Base, "body": pr.Body}
	if h.src.Kind == kindGitLab {
		in = map[string]string{"title": title, "source_branch": pr.Head, "target_branch": pr.Base, "description": pr.Body}
	}
	var a pullAnswer
	code, body, err := h.call(ctx, "POST", h.pullsAPI(), in, &a)
	switch {
	case err != nil:
		return "", err
	case code == 201:
		return h.link(a), nil
	case code == 409 && h.src.Kind != kindGitHub, code == 422 && strings.Contains(body, "already exists"):
		return h.findPull(ctx, pr.Head), nil // the push updated the one that is open
	}
	return "", h.refused(code, body)
}

// findPull is the address of the open pull request from a branch of the repository, or "".
func (h repoHost) findPull(ctx context.Context, head string) string {
	link, _ := h.lookForPull(ctx, head)
	return link
}

// lookForPull is findPull that tells "there is none" from "the server did not say".
func (h repoHost) lookForPull(ctx context.Context, head string) (string, error) {
	q := url.Values{"state": {"open"}}
	switch h.src.Kind {
	case kindGitHub:
		owner, _, _ := strings.Cut(h.src.Path, "/")
		q.Set("head", owner+":"+head)
	case kindGitLab:
		q = url.Values{"state": {"opened"}, "source_branch": {head}}
	case kindGitea: // it cannot look for a branch, but the push just made this one the newest
		q.Set("sort", "recentupdate")
		q.Set("limit", "50")
	}
	var open []pullAnswer
	if err := h.get(ctx, h.pullsAPI()+"?"+q.Encode(), &open); err != nil {
		return "", err
	}
	if h.src.Kind == kindGitea {
		for _, a := range open {
			if a.Head.Ref == head && strings.EqualFold(a.Head.Repo.Name, h.src.Path) {
				return h.link(a), nil
			}
		}
		return "", nil
	}
	if len(open) != 1 {
		return "", nil
	}
	return h.link(open[0]), nil
}

// pullFacts is what became of a pull request.
type pullFacts struct {
	Merged   bool
	Closed   bool   // without being merged
	Head     string // the newest commit in it
	MergedAs string // the commit that brought it into the base branch
	Base     string
	Link     string
}

var errNotItsPull = errors.New("that is not a pull request of this repository")

// pullFacts looks up a pull request by its address, which must be one of this repository's.
func (h repoHost) pullFacts(ctx context.Context, link string) (pullFacts, error) {
	n, err := strconv.Atoi(link[strings.LastIndexByte(link, '/')+1:])
	if err != nil || !strings.EqualFold(link, h.link(pullAnswer{Number: n, IID: n})) {
		return pullFacts{}, errNotItsPull
	}
	var a pullAnswer
	if err := h.get(ctx, h.pullsAPI()+"/"+strconv.Itoa(n), &a); err != nil {
		return pullFacts{}, err
	}
	if h.src.Kind == kindGitLab { // without a merge commit it was squashed, or its commits were put on top as they are
		return pullFacts{Merged: a.State == "merged", Closed: a.State == "closed", Head: a.SHA, MergedAs: firstNonEmpty(a.Commit, a.Squash, a.SHA), Base: a.Target, Link: link}, nil
	}
	return pullFacts{Merged: a.Merged, Closed: a.State == "closed" && !a.Merged, Head: a.Head.SHA, MergedAs: a.Commit, Base: a.Base.Ref, Link: link}, nil
}

var (
	accountName  = regexp.MustCompile(`^[A-Za-z0-9._-]+(\[bot\])?$`)
	accountEmail = regexp.MustCompile(`^[^\s<>@]+@[^\s<>@]+$`)
)

// account is whose the token is, as a commit's author: a name and an address that the server takes for that account
// and that the account's owner does not hide. "" when the server does not say.
func (h repoHost) account(ctx context.Context) string {
	var u struct {
		Login    string `json:"login"`
		Username string `json:"username"` // GitLab
		ID       int64  `json:"id"`
		Email    string `json:"email"`
		Commit   string `json:"commit_email"` // GitLab: the address picked for commits
		Public   string `json:"public_email"` // GitLab: the one its owner shows
	}
	if h.get(ctx, h.src.apiBase()+"/user", &u) != nil || u.ID == 0 {
		return ""
	}
	name, email := u.Login, ""
	switch h.src.Kind {
	case kindGitHub:
		if h.src.Host == "github.com" {
			email = fmt.Sprintf("%d+%s@users.noreply.github.com", u.ID, u.Login)
		}
	case kindGitLab:
		name = u.Username
		if u.Commit == u.Public || strings.Contains(u.Commit, "@users.noreply.") {
			email = u.Commit
		}
	case kindGitea: // the account itself always sees its address, so ask whether others may
		var s struct {
			Hide *bool `json:"hide_email"`
		}
		if h.get(ctx, h.src.apiBase()+"/user/settings", &s) == nil && s.Hide != nil && !*s.Hide {
			email = u.Email
		}
	}
	if !accountName.MatchString(name) || !accountEmail.MatchString(email) {
		return ""
	}
	return name + " <" + email + ">"
}

// tokenOwners remembers whose each github.com project's token is, by the encrypted token. Elsewhere the address depends
// on what its owner shows, which can change.
var tokenOwners sync.Map

// tokenOwner is the account a project's token belongs to, as a commit's author, so that the commits count as that
// person's on the server; Outpost stays the committer. "" when the server does not say.
func (c *Controller) tokenOwner(ctx context.Context, p *Project) string {
	p.mu.Lock()
	enc := p.GitTokenEnc
	p.mu.Unlock()
	if enc == "" {
		return ""
	}
	if v, ok := tokenOwners.Load(enc); ok {
		return v.(string)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	h, err := c.repoHost(ctx, p)
	if err != nil || h.token == "" {
		return ""
	}
	who := h.account(ctx)
	if who != "" && h.src.Host == "github.com" {
		tokenOwners.Store(enc, who)
	}
	return who
}

// openPullRequest opens a pull request for a project's branch (see openPull).
func (c *Controller) openPullRequest(ctx context.Context, p *Project, pr pullRequest) (string, error) {
	h, err := c.repoHost(ctx, p)
	if err != nil {
		return "", err
	}
	if h.token == "" {
		return "", errors.New("opening a pull request needs an HTTPS token with repo access")
	}
	if pr.Head == pr.Base {
		return "", errors.New("the project commits straight to its base branch, " + pr.Base + ", so there is nothing to compare")
	}
	return h.openPull(ctx, pr)
}
