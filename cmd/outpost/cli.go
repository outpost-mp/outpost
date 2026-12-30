package main

// Command line client: `outpost status`, `outpost task …`, `outpost models …` and the rest of
// `outpost help`. It talks to a controller over HTTPS with an
// API token (OUTPOST_TOKEN) and needs no new server routes. The controller's certificate is self-signed, so the client
// pins it by SHA-256 fingerprint (flag, OUTPOST_FINGERPRINT, or trust on first use with --trust).

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// Exit codes of `outpost task run --wait` (and the other commands where they apply).
const (
	cliOK        = 0
	cliFailed    = 1 // the task failed, was cancelled, or its tests fail
	cliNeedsYou  = 2 // stopped for a person: questions to answer, or a plan to approve
	cliConnError = 3 // connection, TLS, or token problem
	cliTimeout   = 4 // --timeout passed; the task keeps running
)

type cliClient struct {
	base   string
	token  string
	http   *http.Client
	out    io.Writer
	errOut io.Writer
	follow bool   // waitTask also prints the task's new log lines (--follow)
	pinned bool   // the certificate is trusted by its fingerprint, not by the system's roots
	oldOp  string // when the node's last operation from before this load was noted: it says nothing about the load (waitLoaded)
}

type cliCommon struct {
	controller  string
	fingerprint string
	trust       bool
	asJSON      bool
}

func (cc *cliCommon) register(fs *flag.FlagSet) {
	fs.StringVar(&cc.controller, "controller", os.Getenv("OUTPOST_CONTROLLER"), "the controller's `address`, e.g. https://192.0.2.10:8443 (or OUTPOST_CONTROLLER)")
	fs.StringVar(&cc.fingerprint, "fingerprint", os.Getenv("OUTPOST_FINGERPRINT"), "the `SHA256` fingerprint of the controller's certificate (or OUTPOST_FINGERPRINT)")
	fs.BoolVar(&cc.trust, "trust", false, "remember the fingerprint the controller shows (trust on first use)")
	fs.BoolVar(&cc.asJSON, "json", false, "print the raw JSON")
}

// knownControllersPath is where --trust remembers fingerprints, one "URL fingerprint" per line.
func knownControllersPath() string {
	if d, err := os.UserConfigDir(); err == nil {
		return filepath.Join(d, "outpost", "known_controllers")
	}
	return ""
}

func readKnown(base string) string {
	b, err := os.ReadFile(knownControllersPath())
	if err != nil {
		return ""
	}
	for _, ln := range strings.Split(string(b), "\n") {
		f := strings.Fields(ln)
		if len(f) == 2 && f[0] == base {
			return strings.ToLower(f[1])
		}
	}
	return ""
}

func saveKnown(base, fp string) error {
	p := knownControllersPath()
	if p == "" {
		return errors.New("no config folder to save the fingerprint in")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	var keep []string
	b, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) {
		return err // a list that cannot be read is not written again with this one controller in it
	}
	for _, ln := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if f := strings.Fields(ln); len(f) == 2 && f[0] != base {
			keep = append(keep, ln)
		}
	}
	keep = append(keep, base+" "+fp)
	return os.WriteFile(p, []byte(strings.Join(keep, "\n")+"\n"), 0o600)
}

// newCLIClient builds the client. A fingerprint pins the certificate; with none, the system's roots decide (a
// certificate the owner installed), and when that fails the error shows the fingerprint to pin.
func newCLIClient(cc cliCommon, out, errOut io.Writer) (*cliClient, int) {
	return newCLIClientToken(cc, strings.TrimSpace(os.Getenv("OUTPOST_TOKEN")), "OUTPOST_TOKEN", out, errOut)
}

// newCLIClientToken is newCLIClient with a token the caller read (from) an environment variable it names.
func newCLIClientToken(cc cliCommon, token, from string, out, errOut io.Writer) (*cliClient, int) {
	base := strings.TrimRight(cc.controller, "/")
	if base == "" || token == "" {
		if base == "" {
			fmt.Fprintln(errOut, "error: which controller? Give its address with --controller, or once for all commands: export OUTPOST_CONTROLLER=https://192.0.2.10:8443")
		}
		if token == "" {
			fmt.Fprintf(errOut, "error: no API token: make one in the web UI (Settings → Security and tokens), then: export %s=...\n", from)
		}
		return nil, cliConnError
	}
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	// The API token goes out with every request, so it is only ever sent over TLS. Plain http is taken for this
	// machine alone (a controller behind a local proxy, and the tests).
	if u, err := url.Parse(base); err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname()))) {
		fmt.Fprintln(errOut, "error: the controller URL must start with https:// (the API token is never sent over plain http, except to this machine)")
		return nil, cliConnError
	}
	fp := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(cc.fingerprint), ":", ""))
	if fp == "" {
		fp = readKnown(base)
	}
	tr := &http.Transport{Proxy: nil}
	if fp != "" {
		tr.TLSClientConfig = pinnedTLS(fp)
	} else if cc.trust {
		got, err := fetchFingerprint(base)
		if err != nil {
			fmt.Fprintln(errOut, "error:", explainErr(err))
			return nil, cliConnError
		}
		if err := saveKnown(base, got); err != nil {
			fmt.Fprintln(errOut, "error:", explainErr(err))
			return nil, cliConnError
		}
		fmt.Fprintf(errOut, "trusting the server at %s with fingerprint %s (saved). Compare it with Settings → Security and tokens → Advanced in the web UI\n", base, got)
		tr.TLSClientConfig = pinnedTLS(got)
	}
	// Asked of the Transport later, the answer is wrong: it makes a TLS config of its own at its first request.
	pinned := tr.TLSClientConfig != nil
	return &cliClient{base: base, token: token, http: &http.Client{Transport: tr, Timeout: 60 * time.Second}, out: out, errOut: errOut, pinned: pinned}, 0
}

// isLoopbackHost reports whether host names this machine: localhost or a loopback address.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// fetchFingerprint connects without verification and returns the server certificate's fingerprint.
func fetchFingerprint(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", errors.New("bad controller address: it should look like https://192.0.2.10:8443 (--controller or OUTPOST_CONTROLLER)")
	}
	host := u.Host
	if u.Port() == "" {
		host += ":443"
	}
	conn, err := tls.Dial("tcp", host, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12})
	if err != nil {
		return "", err
	}
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", errors.New("the server showed no certificate: check that the address is an Outpost controller")
	}
	return certFingerprint(certs[0].Raw), nil
}

// explain turns a TLS error into advice, including the fingerprint the controller showed.
func (c *cliClient) explain(err error) error {
	if strings.Contains(err.Error(), "fingerprint mismatch") {
		// pinnedTLS's own advice (outpost repin) is for a node; this client was given its fingerprint, or remembers one.
		if fp, ferr := fetchFingerprint(c.base); ferr == nil {
			return fmt.Errorf("the server at %s shows another certificate than the one you trust: fingerprint mismatch (it shows %s). "+
				"If the controller's certificate was replaced, compare this with Settings → Security and tokens → Advanced in the web UI, then pass --fingerprint %s, "+
				"or delete the controller's line from %s and use --trust again. If nobody replaced it, do not go on: another machine may be answering", c.base, fp, fp, knownControllersPath())
		}
	}
	var uae x509.UnknownAuthorityError
	var hv x509.HostnameError
	if errors.As(err, &uae) || errors.As(err, &hv) || strings.Contains(err.Error(), "certificate") {
		if fp, ferr := fetchFingerprint(c.base); ferr == nil {
			why := ""
			if !errors.As(err, &uae) { // its name or its dates
				var ue *url.Error
				if errors.As(err, &ue) {
					err = ue.Err
				}
				why = fmt.Sprintf("\n(%v)", err)
			}
			return fmt.Errorf("this machine does not trust the certificate of %s yet. That is normal the first time: a controller makes its own.\n"+
				"It shows fingerprint %s\n"+
				"Compare that with Settings → Security and tokens → Advanced in the web UI. If it is the same, run the command once more with --trust (or pass --fingerprint %s)%s", c.base, fp, fp, why)
		}
	}
	var ue *url.Error
	if errors.As(err, &ue) { // without it the message starts with: Get "https://192.0.2.10:8443/api/state":
		return fmt.Errorf("no answer from the controller at %s: %w", c.base, ue.Err)
	}
	return err
}

func (c *cliClient) do(method, path string, body io.Reader, ctype string) ([]byte, int, error) {
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, cliNetErr{c.explain(err)}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
	return b, resp.StatusCode, err
}

// getJSON decodes a JSON reply; a non-2xx status becomes the controller's error message.
func (c *cliClient) getJSON(path string, v any) ([]byte, error) {
	b, code, err := c.do("GET", path, nil, "")
	if err != nil {
		return nil, err
	}
	if code/100 != 2 {
		return nil, apiError(code, b)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return nil, cliNetErr{fmt.Errorf("the answer from %s is not Outpost's (%v): check that --controller is the controller's address", c.base, err)}
	}
	return b, nil
}

// cliNetErr is a request that got no answer, and cliAPIErr one that the controller answered with an error.
type cliNetErr struct{ error }

func (e cliNetErr) Unwrap() error { return e.error }

type cliAPIErr struct {
	error
	code int
}

// cliErrCode is the exit code for a request that failed.
func cliErrCode(err error) int {
	var api cliAPIErr
	if errors.As(err, new(cliNetErr)) || errors.As(err, &api) && (api.code == 401 || api.code == 403 || api.code >= 502 && api.code <= 504) {
		return cliConnError
	}
	return cliFailed
}

func apiError(code int, b []byte) error { return cliAPIErr{apiErrorText(code, b), code} }

func apiErrorText(code int, b []byte) error {
	var e struct{ Error json.RawMessage }
	if json.Unmarshal(b, &e) == nil && len(e.Error) > 0 {
		var msg string
		var oai struct{ Message string } // the OpenAI-style routes answer {"error":{"message":...}}
		if json.Unmarshal(e.Error, &msg) != nil && json.Unmarshal(e.Error, &oai) == nil {
			msg = oai.Message
		}
		if msg != "" && !(code == 401 && (strings.HasPrefix(msg, "login required") || strings.HasPrefix(msg, "missing or unknown API token"))) {
			return fmt.Errorf("controller says (%d): %s", code, msg)
		}
	}
	switch {
	case code == 401:
		return errors.New("the controller refused the token (401): an unknown API token, or a limited one (Chat only, Run saved tasks, ...) where this command needs Full access. Check OUTPOST_TOKEN, or make a new one under Settings → Security and tokens")
	case code == 403:
		return errors.New("this token may not do that (403): use one with full access, from an admin account if it changes the cluster")
	case code == 404:
		return errors.New("the controller does not know this request (404): it may be older than this command, so update it, and check that --controller has no path at the end")
	case code >= 502 && code <= 504:
		return fmt.Errorf("the controller is not answering behind its proxy (%d): it may be restarting, so try again in a minute", code)
	case code >= 500:
		return fmt.Errorf("the controller had a problem with this request (%d): its log has the reason (journalctl -u outpost-controller)", code)
	}
	return fmt.Errorf("the controller gave an answer this command does not understand (HTTP %d): check that --controller is an Outpost controller", code)
}

// runCLI runs one client command (status, task, saved, nodes, models, projects, ask, exec, ssh, spending, updates, completion) and returns the process exit code.
func runCLI(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		cliHelp(errOut, "")
		return 2
	}
	if len(args) > 1 && len(cliCommands[args[0]]) > 0 && isHelpWord(args[1]) {
		cliHelp(out, args[0]) // the group; `outpost task run --help` is for one command
		return cliOK
	}
	switch args[0] {
	case "status":
		return cliStatus(args[1:], out, errOut)
	case "task":
		if len(args) < 2 {
			cliHelp(errOut, "task")
			return 2
		}
		switch args[1] {
		case "list":
			return cliTaskList(args[2:], out, errOut)
		case "get":
			return cliTaskGet(args[2:], out, errOut)
		case "run":
			return cliTaskRun(args[2:], out, errOut)
		case "cancel", "approve":
			return cliTaskAct(args[1], args[2:], out, errOut)
		case "wait":
			return cliTaskWait(args[2:], out, errOut)
		case "answer":
			return cliTaskAnswer(args[2:], out, errOut)
		case "logs":
			return cliTaskLogs(args[2:], out, errOut)
		}
		return cliUnknown("task", args[1], errOut)
	case "nodes":
		return cliNodes(args[1:], out, errOut)
	case "models":
		return cliModels(args[1:], out, errOut)
	case "saved":
		return cliSavedCmd(args[1:], out, errOut)
	case "ask":
		return cliAsk(args[1:], out, errOut)
	case "exec":
		return cliExec(args[1:], out, errOut)
	case "ssh":
		return cliSSH(args[1:], out, errOut)
	case "spending":
		return cliSpending(args[1:], out, errOut)
	case "updates":
		return cliUpdates(args[1:], out, errOut)
	case "completion":
		return cliCompletion(args[1:], out, errOut)
	case "projects":
		return cliProjects(args[1:], out, errOut)
	case "launch":
		return cliLaunch(args[1:], out, errOut)
	}
	fmt.Fprintf(errOut, "error: %q is not an outpost command: outpost help lists them\n", args[0])
	return 2
}

func cliStatus(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	_, c, code := cliStart("status", "[--json]", fs, &cc, args, 0, 0, out, errOut)
	if c == nil {
		return code
	}
	st, raw, err := c.state()
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	var tasks []taskSummary
	if _, err := c.getJSON("/api/tasks", &tasks); err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if cc.asJSON {
		b, _ := json.Marshal(map[string]json.RawMessage{"state": raw, "tasks": cliJSON(tasks)})
		fmt.Fprintln(out, string(b))
		return cliOK
	}
	sortNodes(st.Nodes)
	rows := [][]string{{"NODE", "STATE", "MODEL", "BUSY"}}
	for i := range st.Nodes {
		n := &st.Nodes[i]
		state, model, busy := n.state(), "-", "-"
		if state == "idle" || state == "busy" || state == "loading" {
			state = "online"
		}
		if n.Online && n.Heartbeat != nil {
			model = firstNonEmpty(n.Heartbeat.LoadedModel, "-")
			busy = "no"
			if n.Heartbeat.InferenceBusy+n.RunningJobs > 0 {
				busy = "yes"
			}
		}
		rows = append(rows, []string{n.label(), state, model, busy})
	}
	cliTable(out, rows)
	active, waiting := 0, 0
	for _, t := range tasks {
		switch t.Status {
		case "done", "failed", "cancelled":
		default:
			active++
			if t.NeedsYou {
				waiting++
			}
		}
	}
	you := ""
	if waiting > 0 {
		you = fmt.Sprintf(" (%d waiting for you)", waiting)
	}
	fmt.Fprintf(out, "\ntasks: %d active%s, %d total\n", active, you, len(tasks))
	st.nodeTroubles(errOut)
	return cliOK
}

func cliJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

// cliClip shortens s to n columns of a terminal.
func cliClip(s string, n int) string {
	if columns(s) <= n {
		return s
	}
	w, end := 0, 0
	for i, r := range s {
		if w += runeColumns(r); w > n-1 {
			break
		}
		end = i + utf8.RuneLen(r)
	}
	return s[:wholeLetter(s, end)] + "…"
}

// cliCol is s as a table cell of n columns. fmt's own padding counts characters, and a Chinese one takes two columns.
func cliCol(s string, n int) string {
	s = cliClip(s, n)
	return s + strings.Repeat(" ", max(0, n-columns(s)))
}

func columns(s string) int {
	n := 0
	for _, r := range s {
		n += runeColumns(r)
	}
	return n
}

// runeColumns is how many columns of a terminal a character takes.
func runeColumns(r rune) int {
	switch {
	case r < 0x300:
		return 1
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		return 0 // drawn on the letter before it
	case r >= 0x1100 && r <= 0x115F, r >= 0x2E80 && r <= 0x303E, r >= 0x3041 && r <= 0xA4CF, r >= 0xAC00 && r <= 0xD7A3,
		r >= 0xF900 && r <= 0xFAFF, r >= 0xFE30 && r <= 0xFE6F, r >= 0xFF00 && r <= 0xFF60, r >= 0xFFE0 && r <= 0xFFE6,
		r >= 0x1F300 && r <= 0x1F64F, r >= 0x1F680 && r <= 0x1F6FF, r >= 0x1F900 && r <= 0x1FAFF, r >= 0x20000 && r <= 0x3FFFD:
		return 2
	}
	return 1
}

func cliTaskList(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("task list", flag.ContinueOnError)
	all := fs.Bool("all", false, "show every task, not just the newest 20")
	_, c, code := cliStart("task list", "[--all] [--json]", fs, &cc, args, 0, 0, out, errOut)
	if c == nil {
		return code
	}
	var tasks []taskSummary
	if _, err := c.getJSON("/api/tasks", &tasks); err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	total := len(tasks)
	if !*all && total > 20 {
		tasks = tasks[:20]
	}
	if cc.asJSON {
		fmt.Fprintln(out, string(cliJSON(tasks)))
		return cliOK
	}
	var rows [][]string // no heading: scripts read this list line by line
	for _, t := range tasks {
		rows = append(rows, []string{t.ID, t.Status, "tests:" + firstNonEmpty(t.TestStatus, "-"), t.Title})
	}
	cliTable(out, rows)
	switch {
	case total == 0:
		fmt.Fprintln(errOut, "no tasks yet: outpost task run \"PROMPT\" starts one")
	case total > len(tasks):
		fmt.Fprintf(errOut, "%d older tasks: --all shows them\n", total-len(tasks))
	}
	return cliOK
}

// cliTaskView is the part of a task the CLI reads.
type cliTaskView struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Prompt     string `json:"prompt"`
	Status     string `json:"status"`
	Error      string `json:"error"`
	TestStatus string `json:"test_status"`
	AutoResume bool   `json:"auto_resume"`
	HoldReason string `json:"hold_reason"`
	OpenAsk    string `json:"open_ask"`
	CapKind    string `json:"cap_kind"`
	Plan       *struct {
		Summary string `json:"summary"`
	} `json:"plan"`
	Events   []TaskEvent `json:"events"`
	Messages []struct {
		ID        string     `json:"id"`
		Kind      string     `json:"kind"`
		Text      string     `json:"text"`
		Pending   bool       `json:"pending"`
		Questions []Question `json:"questions"`
	} `json:"messages"`
}

// pendingAsk is the oldest question a working agent is waiting on (it waits until someone answers), or nil.
func (t *cliTaskView) pendingAsk() (id, question string, options []string, ok bool) {
	switch t.Status {
	case "done", "failed", "cancelled", "awaiting_answers", "awaiting_approval", "interrupted":
		return "", "", nil, false // no worker runs now; an older controller may still mark a question pending
	}
	for _, m := range t.Messages {
		if m.Kind == "agent_question" && m.Pending {
			q := m.Text
			if len(m.Questions) > 0 {
				q, options = firstNonEmpty(m.Questions[0].Question, m.Text), m.Questions[0].Options
			}
			return m.ID, q, options, true
		}
	}
	return "", "", nil, false
}

func cliTaskGet(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("task get", flag.ContinueOnError)
	files := fs.String("files", "", "unzip the task's files into this `folder`")
	pos, c, code := cliStart("task get", "ID [--files DIR] [--json]", fs, &cc, args, 1, 1, out, errOut)
	if c == nil {
		return code
	}
	id := pos[0]
	var t cliTaskView
	raw, err := c.getJSON("/api/tasks/"+url.PathEscape(id), &t)
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if cc.asJSON {
		fmt.Fprintln(out, string(raw))
	} else {
		title, _, _ := strings.Cut(strings.TrimSpace(firstNonEmpty(t.Title, t.Prompt)), "\n") // no title before there is a plan
		fmt.Fprintf(out, "%s\nstatus: %s\ntests:  %s\n", title, t.Status, firstNonEmpty(t.TestStatus, "-"))
		if t.Error != "" {
			fmt.Fprintf(out, "error:  %s\n", t.Error)
		}
		if t.Plan != nil && t.Plan.Summary != "" {
			fmt.Fprintf(out, "plan:   %s\n", t.Plan.Summary)
		}
		if next := t.next(id); next != "" {
			fmt.Fprintf(out, "next:   %s\n", next)
		}
	}
	if *files != "" {
		if err := c.downloadFiles(id, *files); err != nil {
			fmt.Fprintln(errOut, "error:", explainErr(err))
			return cliErrCode(err)
		}
		fmt.Fprintf(errOut, "files written to %s\n", *files)
	}
	return cliOK
}

// next is what a task needs from a person, or where to read why it ended; "" while it works or when it is fine.
func (t *cliTaskView) next(id string) string {
	if _, q, opts, ok := t.pendingAsk(); ok {
		return fmt.Sprintf("a worker asks: %s %s\n        outpost task answer %s \"ANSWER\"", q, strings.Join(opts, " / "), id)
	}
	switch t.Status {
	case "awaiting_approval":
		if firstNonEmpty(t.HoldReason, t.OpenAsk) != "" {
			return "the plan is held for a click: " + firstNonEmpty(t.HoldReason, t.OpenAsk) + "\n        read it and approve it in the web UI"
		}
		return "read the plan, then: outpost task approve " + id
	case "awaiting_answers":
		var b strings.Builder
		b.WriteString("the planner asks:\n")
		printQuestions(*t, &b)
		fmt.Fprintf(&b, "        outpost task answer %s \"ANSWER 1\" \"ANSWER 2\"...", id)
		return b.String()
	case "paused_cap":
		return "it is paused at " + capAdvice(t.CapKind)
	case "interrupted":
		if !t.AutoResume {
			return "resume it in the web UI"
		}
	case "failed":
		return "what happened before: outpost task logs " + id
	case "done":
		if t.TestStatus == "failing" {
			return "what the tests said: outpost task logs " + id
		}
	}
	return ""
}

// Limits for `task get --files`: the zip is streamed to a temporary file, never held in memory.
const cliMaxZip = 2 << 30

var cliMaxUnpacked uint64 = 8 << 30 // a variable so a test can lower it

// downloadFiles fetches the task's zip and unpacks it into dir, refusing names that escape it. It uses its
// own client without the 60 s limit (a big result on a slow link takes longer), with a 30 minute deadline.
func (c *cliClient) downloadFiles(id, dir string) error {
	return c.downloadZip("/api/tasks/"+url.PathEscape(id)+"/download", dir)
}

// downloadZip streams a zip from path to a temporary file and unpacks it into dir.
func (c *cliClient) downloadZip(path, dir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	long := *c.http
	long.Timeout = 0
	resp, err := long.Do(req)
	if err != nil {
		return cliNetErr{c.explain(err)}
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return apiError(resp.StatusCode, b)
	}
	tmp, err := os.CreateTemp("", "outpost-files-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	_ = os.Remove(tmp.Name()) // already now, where an open file can be: Ctrl+C then leaves nothing behind
	n, err := io.Copy(tmp, io.LimitReader(resp.Body, cliMaxZip+1))
	if err != nil {
		return err
	}
	if n > cliMaxZip {
		return errors.New("the download is larger than 2 GB; use the web UI instead")
	}
	return unzipFile(tmp, n, dir)
}

func unzipFile(f *os.File, size int64, dir string) error { return unzipReader(f, size, dir) }

func unzipReader(r io.ReaderAt, size int64, dir string) error {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return err
	}
	var total uint64
	for _, f := range zr.File {
		total += f.UncompressedSize64
	}
	if total > cliMaxUnpacked {
		return errors.New("the files unpack to more than 8 GB; refusing")
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	for _, f := range zr.File {
		name := filepath.FromSlash(f.Name)
		if filepath.IsAbs(name) || strings.HasPrefix(f.Name, "/") || strings.Contains(f.Name, "\\") {
			return fmt.Errorf("unsafe path in zip: %s", f.Name)
		}
		for _, part := range strings.Split(f.Name, "/") {
			if part == ".." {
				return fmt.Errorf("unsafe path in zip: %s", f.Name)
			}
		}
		dst := filepath.Join(root, name)
		if dst != root && !strings.HasPrefix(dst, root+string(filepath.Separator)) {
			return fmt.Errorf("unsafe path in zip: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
			continue
		}
		if !f.FileInfo().Mode().IsRegular() {
			continue // symlinks and the like are skipped
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		w, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(w, rc)
		rc.Close()
		if cerr := w.Close(); err == nil {
			err = cerr // a full disk or a dropped network drive can show up only here
		}
		if err == nil && f.Mode()&0o111 != 0 {
			err = setExec(dst)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func cliTaskRun(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("task run", flag.ContinueOnError)
	project := fs.String("project", "", "the `project`'s name or ID (default: the Inbox)")
	planner := fs.String("planner", "", "the `planner`: a node's name or ID, auto, claude or openrouter (default: your default)")
	var attach multiFlag
	fs.Var(&attach, "attach", "a `file` to attach (repeatable)")
	wait := fs.Bool("wait", false, "wait for the task to finish")
	approve := fs.Bool("approve", false, "with --wait: approve the plan when it is ready")
	timeout := fs.Duration("timeout", 2*time.Hour, "with --wait: stop waiting after this long")
	poll := fs.Duration("poll", 5*time.Second, "with --wait: how often to check")
	follow := fs.Bool("follow", false, "with --wait: also print the task's log lines as they come (to stderr)")
	const usage = `"PROMPT" [--project PROJECT] [--planner NODE|auto|claude|openrouter] [--attach FILE]... [--wait [--approve] [--follow] [--timeout 2h]] [--json]`
	pos, ok, code := cliParse("task run", usage, fs, &cc, args, 1, 1, out, errOut)
	if !ok {
		return code
	}
	prompt := pos[0]
	if strings.TrimSpace(prompt) == "" {
		fmt.Fprintln(errOut, "error: the prompt is empty. Nothing was sent.")
		return 2
	}
	if *approve && !*wait {
		fmt.Fprintln(errOut, "error: --approve needs --wait: the plan is approved when it is ready, and without --wait nothing is there to do it. Nothing was sent.")
		return 2
	}
	if *follow && !*wait {
		fmt.Fprintln(errOut, "note: --follow does nothing without --wait")
	}
	c, code := newCLIClient(cc, out, errOut)
	if c == nil {
		return code
	}
	plannerID, err := c.plannerNamed(*planner)
	if err == nil {
		*project, err = c.projectNamed(*project)
	}
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	payload, _ := json.Marshal(createReq{Prompt: prompt, Planner: plannerID, Project: *project})
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("payload", string(payload))
	for _, f := range attach {
		data, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(errOut, "error:", explainErr(err))
			return 2
		}
		fw, _ := mw.CreateFormFile("files", filepath.Base(f))
		fw.Write(data)
	}
	mw.Close()
	b, status, err := c.do("POST", "/api/tasks", &body, mw.FormDataContentType())
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliConnError
	}
	if status/100 != 2 {
		fmt.Fprintln(errOut, "error:", apiError(status, b))
		if status == 401 || status == 403 {
			return cliConnError
		}
		return cliFailed
	}
	var made struct{ ID string }
	_ = json.Unmarshal(b, &made)
	if cc.asJSON && !*wait {
		fmt.Fprintln(out, string(b))
		return cliOK
	}
	fmt.Fprintf(errOut, "task %s started\n", made.ID)
	if !*wait {
		fmt.Fprintln(out, made.ID)
		return cliOK
	}
	c.follow = *follow
	return c.waitTask(made.ID, *approve, *timeout, *poll, cc.asJSON, out, errOut)
}

// plannerNamed turns a node's name, or the start of it, into the "node:ID" the controller wants. Other words, and what
// already is one, pass as they are.
func (c *cliClient) plannerNamed(p string) (string, error) {
	switch p {
	case "", "auto", "auto_api", "claude", "openrouter":
		return p, nil
	}
	st, _, err := c.state()
	if err != nil {
		return "", err
	}
	n, err := findNode(st.Nodes, strings.TrimPrefix(p, "node:"))
	if err != nil {
		return "", fmt.Errorf("--planner takes auto, claude, openrouter or a node: %w", err)
	}
	return "node:" + n.ID, nil
}

// projectNamed turns a project's name into its ID. What is not a name goes on as it was typed, for the controller to judge.
func (c *cliClient) projectNamed(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	var list []struct{ ID, Name string }
	if _, err := c.getJSON("/api/projects", &list); err != nil {
		if errors.As(err, new(cliAPIErr)) {
			return p, nil // the list is only for names
		}
		return "", err
	}
	var hits []string
	for _, v := range list {
		if v.ID == p {
			return p, nil
		}
		if strings.EqualFold(v.Name, strings.TrimSpace(p)) {
			hits = append(hits, v.ID)
		}
	}
	switch len(hits) {
	case 0:
		return p, nil
	case 1:
		return hits[0], nil
	}
	return "", fmt.Errorf("%d projects are called %q: give the ID of one (%s)", len(hits), p, strings.Join(hits, ", "))
}

// waitMaxFailures is how many polls in a row may fail before --wait gives up.
const waitMaxFailures = 5

// cliPatience is how long a wait that already reached the controller goes on without it: long enough for an update, or
// for its machine to start again. A variable so a test can lower it.
var cliPatience = 3 * time.Minute

// cliLost counts the polls that failed in a row, and says when to give up.
type cliLost struct {
	failures int
	since    time.Time
	reached  bool // the controller answered before
}

func (l *cliLost) ok() { *l = cliLost{reached: true} }

// giveUp notes one more failure. first is true for the first in a row, the one to tell the person about.
func (l *cliLost) giveUp() (stop, first bool) {
	l.failures++
	if l.failures == 1 {
		l.since = time.Now()
	}
	return l.failures >= waitMaxFailures && (!l.reached || time.Since(l.since) >= cliPatience), l.failures == 1
}

// cliStopNote prints note when Ctrl+C (or a kill) ends the command while it waits, and then ends it the way it would
// have ended: a shell script stops too. The returned function takes it back.
func cliStopNote(errOut io.Writer, note string) func() {
	sig, done := make(chan os.Signal, 1), make(chan struct{})
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-done:
		case s := <-sig:
			fmt.Fprintln(errOut, "\n"+note)
			signal.Reset(s)
			if p, err := os.FindProcess(os.Getpid()); err == nil && p.Signal(s) == nil {
				time.Sleep(time.Second)
			}
			os.Exit(130)
		}
	}()
	return func() { signal.Stop(sig); close(done) }
}

// waitTask polls until the task ends or needs a person, and maps the outcome to an exit code.
func (c *cliClient) waitTask(id string, approve bool, timeout, poll time.Duration, asJSON bool, out, errOut io.Writer) int {
	deadline := time.Now().Add(timeout)
	last, approved, noted := "", false, false
	var lost cliLost
	defer cliStopNote(errOut, fmt.Sprintf("stopped waiting; the task goes on: outpost task wait %s (or outpost task cancel %s)", id, id))()
	var lastEv *TaskEvent
	for {
		var t cliTaskView
		raw, code, err := c.do("GET", "/api/tasks/"+url.PathEscape(id), nil, "")
		if err == nil && code/100 != 2 {
			err = apiError(code, raw)
		} else if err == nil {
			err = json.Unmarshal(raw, &t)
		}
		if err != nil {
			// A dropped connection or a controller restart should not abandon a long task: keep polling through
			// a few failures in a row. A refused token or a missing task will not get better, so it stops at once.
			stop, first := lost.giveUp()
			if stop || code == 401 || code == 403 || code == 404 || time.Now().Add(poll).After(deadline) {
				fmt.Fprintln(errOut, "error:", explainErr(err))
				return cliConnError // also when the controller answers, with an error: 1 would say that the task failed
			}
			if first {
				fmt.Fprintf(errOut, "%s: could not reach the controller (%v); retrying\n", time.Now().Format("15:04:05"), err)
			}
			time.Sleep(poll)
			continue
		}
		if lost.failures > 0 {
			fmt.Fprintf(errOut, "%s: the controller answers again\n", time.Now().Format("15:04:05"))
		}
		lost.ok()
		if c.follow {
			var evs []TaskEvent
			evs, lastEv = newEvents(t.Events, lastEv)
			for _, ev := range evs {
				printEvent(errOut, ev)
			}
		}
		if t.Status != last {
			fmt.Fprintf(errOut, "%s: %s\n", time.Now().Format("15:04:05"), t.Status)
			last = t.Status
		}
		if _, q, opts, ok := t.pendingAsk(); ok {
			// A worker stops until someone answers; the rest of the task goes on, but it cannot finish without it.
			fmt.Fprintf(errOut, "  ? %s %s\na worker is waiting for an answer: outpost task answer %s \"ANSWER\" (or answer in the web UI)\n", q, strings.Join(opts, " / "), id)
			return cliNeedsYou
		}
		if t.Status != "awaiting_approval" {
			approved = false // a plan that comes back later (after an answer or a new round) is approved again
		}
		switch t.Status {
		case "awaiting_approval":
			if firstNonEmpty(t.HoldReason, t.OpenAsk) != "" && !approve {
				fmt.Fprintf(errOut, "the plan is held for a click: %s\napprove it in the web UI (task %s)\n", firstNonEmpty(t.HoldReason, t.OpenAsk), id)
				return cliNeedsYou
			}
			if approve && !approved {
				approved = true
				if b, code, err := c.do("POST", "/api/tasks/"+url.PathEscape(id)+"/approve", strings.NewReader("{}"), "application/json"); err != nil {
					fmt.Fprintln(errOut, "error:", explainErr(err))
					return cliConnError
				} else if code == 403 && firstNonEmpty(t.HoldReason, t.OpenAsk) != "" {
					// The controller decides: only a token made with "May approve held plans" gets past a hold.
					if t.HoldReason == "" { // the refusal names the reason itself
						fmt.Fprintf(errOut, "%v (task %s)\n", apiError(code, b), id)
					} else {
						fmt.Fprintf(errOut, "the plan is held for a click: %s\n%v (task %s)\n", t.HoldReason, apiError(code, b), id)
					}
					return cliNeedsYou
				} else if code/100 != 2 {
					fmt.Fprintln(errOut, "error:", apiError(code, b))
					return cliFailed
				}
			} else if !approve {
				fmt.Fprintf(errOut, "the plan is ready (outpost task get %s shows it). To go on: outpost task wait %s --approve, or approve it in the web UI\n", id, id)
				return cliNeedsYou
			}
		case "paused_cap":
			fmt.Fprintf(errOut, "task %s is paused at %s\n", id, capAdvice(t.CapKind))
			return cliNeedsYou
		case "interrupted":
			if !t.AutoResume {
				fmt.Fprintf(errOut, "task %s was interrupted; resume it in the web UI\n", id)
				return cliNeedsYou
			}
			if !noted {
				noted = true
				fmt.Fprintln(errOut, "interrupted, will resume by itself")
			}
		case "awaiting_answers":
			printQuestions(t, errOut)
			fmt.Fprintf(errOut, "the planner asked questions; answer them with outpost task answer %s \"ANSWER 1\" \"ANSWER 2\"... or in the web UI\n", id)
			return cliNeedsYou
		case "done":
			if asJSON {
				fmt.Fprintln(out, string(raw))
			} else {
				fmt.Fprintf(out, "%s done, tests: %s\n", id, firstNonEmpty(t.TestStatus, "none"))
			}
			if t.TestStatus == "failing" {
				return cliFailed
			}
			return cliOK
		case "failed", "cancelled":
			if asJSON {
				fmt.Fprintln(out, string(raw))
			} else {
				fmt.Fprintf(out, "%s %s%s\n", id, t.Status, map[bool]string{true: ": " + t.Error, false: ""}[t.Error != ""])
			}
			return cliFailed
		}
		if time.Now().Add(poll).After(deadline) {
			fmt.Fprintf(errOut, "timeout: task %s is still %s\n", id, t.Status)
			return cliTimeout
		}
		time.Sleep(poll)
	}
}

// capAdvice names the spending cap a task is paused at, and what lets it go on.
func capAdvice(kind string) string {
	if kind == "credit" {
		return "an account without credit: add credit, then resume it in the web UI, or pick a planner on a node there"
	}
	if kind == "down" {
		return "a cloud service that is not answering: resume it in the web UI, or pick a planner on a node there"
	}
	if kind == "monthly" {
		return "the monthly spending cap: raise it in Settings, or pick a planner on a node for the task in the web UI"
	}
	if kind == "project" {
		return "the project's monthly spending cap: its owner can raise it in the project's settings, or pick a planner on a node for the task in the web UI"
	}
	return "its spending cap: open it in the web UI to raise the cap and resume, or to pick a planner on a node"
}

func printQuestions(t cliTaskView, w io.Writer) {
	for i := len(t.Messages) - 1; i >= 0; i-- {
		if m := t.Messages[i]; m.Kind == "questions" {
			for i, q := range m.Questions {
				fmt.Fprintf(w, "  %d. %s %s\n", i+1, q.Question, strings.Join(q.Options, " / "))
			}
			return
		}
	}
}

// cliTaskAct runs `task cancel ID` or `task approve ID`.
func cliTaskAct(verb string, args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("task "+verb, flag.ContinueOnError)
	pos, c, code := cliStart("task "+verb, "ID", fs, &cc, args, 1, 1, out, errOut)
	if c == nil {
		return code
	}
	id := pos[0]
	b, status, err := c.do("POST", "/api/tasks/"+url.PathEscape(id)+"/"+verb, strings.NewReader("{}"), "application/json")
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliConnError
	}
	if status == 403 && verb == "approve" {
		fmt.Fprintln(errOut, apiError(status, b)) // a held plan and a token without the right: a person is needed
		return cliNeedsYou
	}
	if status/100 != 2 {
		err := apiError(status, b)
		fmt.Fprintln(errOut, "error:", err)
		return cliErrCode(err)
	}
	fmt.Fprintf(out, "%s: %s sent\n", id, verb)
	return cliOK
}
