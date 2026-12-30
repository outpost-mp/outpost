package main

// Workflows: the automated checks and jobs of a repository's host (GitHub Actions, Gitea Actions,
// Forgejo Actions), which all answer the same paths. A project reaches them in two places:
//
//   - its own repository on GitHub, with the project's token;
//   - another server, when the project's owner (an admin) picks one of the HTTP APIs saved in Settings
//     and names a repository there. That is how a project whose code is on one host and whose checks
//     run on another (a mirror on an own Gitea server, say) is served. The request goes through
//     apiDo, so the token stays on the controller and is scrubbed from replies.
//
// Names, branches and file contents read here are text other people can write.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// ciServerConf is what a project remembers about the other server: a saved HTTP API and a repository
// on it. It lives in the project's folder (ciserver.json), and holds no secret.
type ciServerConf struct {
	API  string `json:"api"`  // HTTPAPI.ID
	Repo string `json:"repo"` // owner/name
}

var ciRepoRe = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*/[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)

func ciServerFile(p *Project) string { return filepath.Join(p.dir, "ciserver.json") }

func loadCIServer(p *Project) (ciServerConf, bool) {
	var conf ciServerConf
	b, err := os.ReadFile(ciServerFile(p))
	if err != nil || json.Unmarshal(b, &conf) != nil || conf.API == "" || !ciRepoRe.MatchString(conf.Repo) {
		return ciServerConf{}, false
	}
	return conf, true
}

// ciServerAPI reports whether a saved API can serve as a project's other server.
func ciServerAPI(a *HTTPAPI) bool {
	// An API set to ask before reading is left out: the chat would read it without asking.
	return a != nil && a.usable() && !a.AskReads && (a.Kind == apiKindGitea || a.Kind == apiKindGitHub || a.Kind == apiKindOther)
}

// workflowServer is one repository's workflows. do sends one request below the repository's address
// (/repos/{owner}/{repo}); same tells two servers apart, so a change while a card waits is seen.
type workflowServer struct {
	name, repo, same string
	host             string // the saved API's host name, "" for the project's own GitHub
	github           bool   // it runs .github/workflows only
	token            string // to scrub from file contents (the saved APIs' replies are scrubbed by apiDo)
	do               func(ctx context.Context, method, path string, body any) (status int, reply []byte, err error)
}

// workflowServers are the places uid may see and start this project's workflows, the other server
// first. Only the project's owner gets any: both use a saved token. The other server also needs the
// owner to be an admin, because saved APIs are the admin's.
func (c *Controller) workflowServers(p *Project, uid string) []workflowServer {
	u := c.currentUser(ownerID(uid))
	if u == nil || !owns(uid, p.Owner) {
		return nil
	}
	var out []workflowServer
	if conf, ok := loadCIServer(p); ok && u.isAdmin() {
		if a := c.apiByID(conf.API); ciServerAPI(a) {
			out = append(out, c.apiWorkflows(a, conf.Repo))
		}
	}
	if repo, token, ok := c.ciCredentials(p); ok {
		h := githubHost{repo: repo, token: token}
		out = append(out, workflowServer{name: "GitHub", github: true, repo: repo, token: token, same: "github\x00" + repo + "\x00" + token,
			do: func(ctx context.Context, method, path string, body any) (int, []byte, error) {
				var raw json.RawMessage
				status, msg, err := h.api(ctx, method, path, body, rawInto(method, &raw))
				if err != nil && msg != "" {
					err = fmt.Errorf("%w: %s", err, msg)
				}
				return status, []byte(strings.ReplaceAll(string(raw), token, "***")), err
			}})
	}
	return out
}

// rawInto is where a reply goes: nowhere for a write, which may answer with no body.
func rawInto(method string, raw *json.RawMessage) any {
	if method == http.MethodGet {
		return raw
	}
	return nil
}

func (c *Controller) apiWorkflows(a *HTTPAPI, repo string) workflowServer {
	host := ""
	if u, err := url.Parse(a.BaseURL); err == nil {
		host = strings.TrimPrefix(strings.ToLower(u.Hostname()), "api.") // api.github.com serves github.com
	}
	return workflowServer{name: a.Name, host: host, github: a.Kind == apiKindGitHub, repo: repo, same: strings.Join([]string{a.ID, a.BaseURL, a.CertPin, a.HeaderEnc, repo}, "\x00"),
		do: func(ctx context.Context, method, path string, body any) (int, []byte, error) {
			res, err := c.apiDo(ctx, a, &apiRequest{Method: method, Path: "/repos/" + repo + path, Body: body})
			switch {
			case err != nil:
				return 0, nil, err
			case res.Status/100 != 2:
				var e struct {
					Message string `json:"message"`
				}
				_ = json.Unmarshal([]byte(res.Text), &e)
				return res.Status, nil, fmt.Errorf("%s answered HTTP %d %s", a.Name, res.Status, clip(oneLine(e.Message), 200))
			case res.Truncated || res.CutShort:
				return res.Status, nil, errors.New("the reply was too long or broke off")
			}
			return res.Status, []byte(res.Text), nil
		}}
}

// workflowRun is one run of a workflow.
type workflowRun struct {
	Name, Branch, SHA, State, URL string
	Job, Event                    string // Job is set where the server lists jobs rather than runs
	Number                        int
}

// runsPage is how many runs are asked for at once; a server may give fewer.
const runsPage = 50

// Runs lists recent runs, newest first. branch and sha narrow the list when given. cut is how many runs of the
// server were looked at when it has more than those, else 0: a run that is not in the list may then still exist.
func (s workflowServer) Runs(ctx context.Context, branch, sha string) (runs []workflowRun, cut int, err error) {
	q := url.Values{"per_page": {strconv.Itoa(runsPage)}, "limit": {strconv.Itoa(runsPage)}} // GitHub's name and Gitea's
	if branch != "" {
		q.Set("branch", branch)
	}
	if sha != "" {
		q.Set("head_sha", sha)
	}
	type run struct {
		Name       string `json:"name"`
		Title      string `json:"display_title"`
		Path       string `json:"path"`
		WorkflowID any    `json:"workflow_id"`
		Branch     string `json:"head_branch"`
		SHA        string `json:"head_sha"`
		CommitSHA  string `json:"commit_sha"`
		Event      string `json:"event"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		URL        string `json:"html_url"`
		OtherURL   string `json:"url"`
		Number     int    `json:"run_number"`
	}
	var list struct {
		Total *int  `json:"total_count"`
		Runs  []run `json:"workflow_runs"`
	}
	jobs := false
	status, b, err := s.do(ctx, http.MethodGet, "/actions/runs?"+q.Encode(), nil)
	if status == 404 {
		jobs = true // older Gitea and Forgejo list runs under this name only
		status, b, err = s.do(ctx, http.MethodGet, "/actions/tasks?limit="+strconv.Itoa(runsPage), nil)
	}
	if err != nil {
		return nil, 0, err
	}
	if json.Unmarshal(b, &list) != nil || list.Runs == nil && list.Total == nil { // {} is no empty list
		return nil, 0, fmt.Errorf("%s's list of runs could not be read (HTTP %d)", s.name, status)
	}
	// The count is the server's own, and tells a full page from the whole list where the server sends it.
	if n := len(list.Runs); list.Total != nil && *list.Total > n || n >= runsPage && (list.Total == nil || *list.Total != n) {
		cut = n
	}
	for _, r := range list.Runs {
		r.SHA = firstNonEmpty(r.SHA, r.CommitSHA)
		if (branch != "" && r.Branch != branch) || (sha != "" && r.SHA != sha) { // not every server filters
			continue
		}
		file, _, _ := strings.Cut(r.Path, "@")
		id, _ := r.WorkflowID.(string)
		if file != "" {
			file = filepath.Base(file)
		}
		job := ""
		if jobs {
			job = r.Name
		}
		runs = append(runs, workflowRun{Name: firstNonEmpty(file, id, r.Name, r.Title), Job: job, Event: r.Event, Branch: r.Branch, SHA: r.SHA,
			State: firstNonEmpty(r.Conclusion, r.Status), URL: firstNonEmpty(r.URL, r.OtherURL), Number: r.Number})
	}
	return runs, cut, nil
}

var workflowDirs = []string{".gitea/workflows", ".forgejo/workflows", ".github/workflows"}

// workflowNameRe is a workflow's file name, which is how all three hosts address it.
var workflowNameRe = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,99}\.ya?ml$`)

// Files finds the workflow files of a branch ("" the default branch): file name to path.
func (s workflowServer) Files(ctx context.Context, branch string) (map[string]string, error) {
	q := ""
	if branch != "" {
		q = "?ref=" + url.QueryEscape(branch)
	}
	out := map[string]string{}
	dirs := workflowDirs
	if s.github {
		dirs = []string{".github/workflows"} // the other folders mean nothing there
	}
	for _, dir := range dirs {
		status, b, err := s.do(ctx, http.MethodGet, "/contents/"+dir+q, nil)
		if status == 404 {
			continue
		}
		if err != nil {
			return nil, err
		}
		var list []struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(b, &list) != nil {
			continue
		}
		for _, f := range list {
			if _, have := out[f.Name]; !have && workflowNameRe.MatchString(f.Name) {
				out[f.Name] = dir + "/" + f.Name
			}
		}
		if dir != ".github/workflows" && len(out) > 0 {
			break // a Gitea or Forgejo folder of its own replaces GitHub's
		}
	}
	return out, nil
}

// File reads one workflow file, so that its inputs can be known.
func (s workflowServer) File(ctx context.Context, path, branch string) (string, error) {
	q := ""
	if branch != "" {
		q = "?ref=" + url.QueryEscape(branch)
	}
	_, b, err := s.do(ctx, http.MethodGet, "/contents/"+path+q, nil)
	if err != nil {
		return "", err
	}
	var f struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if json.Unmarshal(b, &f) != nil {
		return "", errors.New("the file could not be read")
	}
	text := f.Content
	if f.Encoding == "base64" { // a saved API's reply comes decoded already (apiDecodeContent)
		raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(text, "\n", ""))
		if err != nil {
			return "", errors.New("the file could not be read")
		}
		text = string(raw)
	}
	if s.token != "" {
		text = strings.ReplaceAll(text, s.token, "***")
	}
	return text, nil
}

// Start asks the server to run a workflow on a branch.
func (s workflowServer) Start(ctx context.Context, workflow, branch string, inputs map[string]string) error {
	body := map[string]any{"ref": branch}
	if len(inputs) > 0 {
		body["inputs"] = inputs
	}
	status, _, err := s.do(ctx, http.MethodPost, "/actions/workflows/"+workflow+"/dispatches", body)
	switch {
	case err == nil:
		return nil
	case status == 401 || status == 403:
		return fmt.Errorf("%s refused: the saved token may not start workflows there", s.name)
	case status == 404:
		return fmt.Errorf("%s knows no workflow %s in %s that can be started on %s (it needs workflow_dispatch)", s.name, workflow, s.repo, branch)
	case status == 0:
		return fmt.Errorf("no answer from %s, so it may or may not have started: look at the runs before trying again (%w)", s.name, err)
	}
	return err
}

// ---- the project setting ----

type ciServerView struct {
	API  string           `json:"api"`
	Repo string           `json:"repo"`
	APIs []ciServerChoice `json:"apis"`
}

type ciServerChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// handleCIServer: GET and POST /api/projects/{id}/ci-server. The owner only (projectshare.go), and an
// admin only, because it hands a saved API to the project.
func (c *Controller) handleCIServer(w http.ResponseWriter, r *http.Request) {
	u := c.me(r)
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": msgNotFound})
		return
	}
	if !u.isAdmin() || !owns(u.ID, p.Owner) {
		writeJSON(w, 403, map[string]string{"error": "only an admin who owns the project can connect it to a saved API"})
		return
	}
	if r.Method == http.MethodPost {
		var req ciServerConf
		if err := readJSONBody(w, r, &req); err != nil {
			writeJSON(w, 400, map[string]string{"error": msgBadRequest})
			return
		}
		req.Repo = strings.Trim(strings.TrimSpace(req.Repo), "/")
		var err error
		switch {
		case req.API == "":
			if err = os.Remove(ciServerFile(p)); errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		case !ciServerAPI(c.apiByID(req.API)):
			writeJSON(w, 400, map[string]string{"error": "pick a saved Gitea, Forgejo or GitHub API that chats may use without asking before reads (Settings → Connections → HTTP APIs)"})
			return
		case !ciRepoRe.MatchString(req.Repo):
			writeJSON(w, 400, map[string]string{"error": "name the repository there as owner/name"})
			return
		default:
			b, _ := json.Marshal(req)
			err = writeFileAtomic(ciServerFile(p), b, 0o600)
		}
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": explainErr(err)})
			return
		}
		c.auditAs(u.ID, u.Name, "", "project.ci_server", p.ID+" "+req.API+" "+req.Repo)
	}
	conf, _ := loadCIServer(p)
	view := ciServerView{API: conf.API, Repo: conf.Repo, APIs: []ciServerChoice{}}
	view.APIs = append(view.APIs, c.ciServerChoices()...)
	writeJSON(w, 200, view)
}

// ciServerChoices are the saved APIs a project can be connected to.
func (c *Controller) ciServerChoices() []ciServerChoice {
	c.apis.mu.Lock()
	defer c.apis.mu.Unlock()
	c.apiLoadLocked()
	var out []ciServerChoice
	for _, a := range c.apis.items {
		if ciServerAPI(a) {
			out = append(out, ciServerChoice{ID: a.ID, Name: a.Name})
		}
	}
	return out
}
