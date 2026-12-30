package main

// `outpost exec NODE -- COMMAND`, `outpost spending`, `outpost updates` and `outpost completion SHELL`.
// exec uses the same route as the Nodes page's Run command (admins only, nodes with commands turned on): the output
// streams back as it comes and the CLI exits with the command's own exit code.

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Exit code of `outpost exec` when the job ended without an exit code of its own (lost, timed out, cancelled).
const cliExecNoCode = 125

// cliNoReader is the exit code when the program that read the output went away: what a shell reports for SIGPIPE.
const cliNoReader = 141

func cliExec(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	timeout := fs.Duration("timeout", 10*time.Minute, "stop the command after this long (at most 24h)")
	poll := fs.Duration("poll", time.Second, "how often to fetch new output")
	pos, c, code := cliStart("exec", "NODE [--timeout 10m] -- COMMAND [ARGS...]", fs, &cc, args, 2, -1, out, errOut)
	if c == nil {
		return code
	}
	if *timeout <= 0 || *timeout > 24*time.Hour {
		fmt.Fprintln(errOut, "error: --timeout must be between 1s and 24h")
		return 2
	}
	st, _, err := c.state()
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	n, err := findNode(st.Nodes, pos[0])
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliFailed
	}
	// The node runs the line through its own shell (sh -c, or PowerShell on Windows), as the Nodes page does. One
	// argument is that line as typed; several are quoted for that shell so "a b" stays one argument.
	shell := shellSh
	if h := n.Hello; h != nil {
		switch {
		case h.Shell != "":
			shell = h.Shell
		case h.OS == "windows":
			shell = shellCmd
		}
	}
	command := pos[1]
	if len(pos) > 2 {
		command = shellJoin(shell, pos[1:])
	}
	body, _ := json.Marshal(map[string]any{"command": command, "timeout_s": int((*timeout + time.Second - 1) / time.Second)})
	b, status, err := c.do("POST", "/api/nodes/"+url.PathEscape(n.ID)+"/jobs", strings.NewReader(string(body)), "application/json")
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if status/100 != 2 {
		fmt.Fprintln(errOut, "error:", apiError(status, b))
		if status == 401 || status == 403 {
			return cliConnError
		}
		return cliFailed
	}
	var made struct {
		JobID string `json:"job_id"`
	}
	_ = json.Unmarshal(b, &made)
	// Ctrl+C cancels the job on the node rather than leaving it running there. So do a kill, a closed terminal, and a
	// reader that goes away (`outpost exec box -- tail -f log | head`): asked for, SIGPIPE does not end this program.
	intr := make(chan os.Signal, 1)
	signal.Notify(intr, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(intr)
	pipe := make(chan os.Signal, 1)
	signal.Notify(pipe, syscall.SIGPIPE)
	defer signal.Stop(pipe)
	return c.followJob(made.JobID, *timeout, *poll, intr, out, errOut)
}

type cliJob struct {
	Status string     `json:"status"`
	Chunks []outChunk `json:"chunks"`
	Trunc  bool       `json:"truncated"`
	Result *struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"result"`
	ExecOutput *ExecOutput `json:"exec_output"`
}

// followJob prints a job's output as it arrives and returns the command's exit code.
func (c *cliClient) followJob(id string, timeout, poll time.Duration, intr <-chan os.Signal, out, errOut io.Writer) int {
	next, cancelled, noted := 0, false, false
	var lost cliLost
	cancel := func() {
		if b, code, err := c.do("POST", "/api/jobs/"+url.PathEscape(id)+"/cancel", strings.NewReader("{}"), "application/json"); err != nil {
			fmt.Fprintln(errOut, "cancel failed:", err)
		} else if code/100 != 2 {
			fmt.Fprintln(errOut, "cancel failed:", apiError(code, b))
		}
	}
	for {
		var j cliJob
		if _, err := c.getJSON("/api/jobs/"+url.PathEscape(id), &j); err != nil {
			if stop, _ := lost.giveUp(); stop {
				fmt.Fprintln(errOut, "error:", explainErr(err))
				return cliConnError
			}
		} else {
			lost.ok()
			sort.Slice(j.Chunks, func(a, b int) bool { return j.Chunks[a].Seq < j.Chunks[b].Seq })
			for _, ch := range j.Chunks {
				if ch.Seq < next {
					continue
				}
				next = ch.Seq + 1
				if ch.Stream == "stderr" {
					fmt.Fprint(errOut, ch.Data)
				} else if _, err := fmt.Fprint(out, ch.Data); err != nil {
					if !cancelled {
						cancel() // nobody reads the output any more
					}
					return cliNoReader
				}
			}
			if j.Trunc && !noted {
				noted = true
				fmt.Fprintln(errOut, "\n(output is longer than the controller keeps; the rest is cut)")
			}
			switch j.Status {
			case "dispatched", "running":
			default:
				noCode := j.ExecOutput != nil && j.ExecOutput.ExitCode < 0 // ended by a signal, or never started
				if j.ExecOutput != nil && !noCode && j.Status != "lost" && j.Status != "timed_out" && j.Status != "cancelled" {
					return j.ExecOutput.ExitCode
				}
				msg := j.Status
				if noCode && j.Status == "succeeded" {
					fmt.Fprintln(errOut, "the command ended without an exit code: it crashed, or it was stopped from outside (for example because memory ran out)")
					return cliExecNoCode
				}
				if j.Result != nil && j.Result.Error != nil && j.Result.Error.Message != "" {
					msg += ": " + j.Result.Error.Message
				}
				if j.Status == "timed_out" {
					msg = fmt.Sprintf("stopped: the command did not finish in %s (--timeout gives it longer)", timeout)
				} else {
					msg = "job " + msg
				}
				fmt.Fprintln(errOut, msg)
				if j.Status == "succeeded" {
					return 0
				}
				return cliExecNoCode
			}
		}
		select {
		case <-intr:
			if cancelled {
				fmt.Fprintf(errOut, "stopped waiting; job %s may still be running on the node\n", id)
				return 130
			}
			cancelled = true
			fmt.Fprintln(errOut, "\ncancelling the command on the node (Ctrl+C again to stop waiting)...")
			cancel()
		case <-time.After(poll):
		}
	}
}

func cliSpending(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("spending", flag.ContinueOnError)
	month := fs.String("month", "", "a `month` like 2026-11 (default: this month)")
	_, c, code := cliStart("spending", "[--month 2026-11] [--json]", fs, &cc, args, 0, 0, out, errOut)
	if c == nil {
		return code
	}
	if _, err := time.Parse("2006-01", *month); *month != "" && err != nil {
		fmt.Fprintln(errOut, "error: --month must look like 2026-11") // the controller takes anything else for this month
		return 2
	}
	path := "/api/spending"
	if *month != "" {
		path += "?month=" + url.QueryEscape(*month)
	}
	var v struct {
		Month      string  `json:"month"`
		Total      float64 `json:"total"`
		Claude     float64 `json:"claude"`
		OpenRouter float64 `json:"openrouter"`
		Calls      int     `json:"calls"`
		Tasks      int     `json:"tasks"`
		CapUSD     float64 `json:"cap_usd"`
		Paused     int     `json:"paused"`
		Top        []struct {
			ID    string  `json:"id"`
			Title string  `json:"title"`
			USD   float64 `json:"usd"`
		} `json:"top"`
		Local  LocalMonth     `json:"local"`
		Tokens []tokenUseView `json:"tokens"`
	}
	raw, err := c.getJSON(path, &v)
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if cc.asJSON {
		fmt.Fprintln(out, string(raw))
		return cliOK
	}
	capText := "no monthly cap"
	if v.CapUSD > 0 {
		capText = fmt.Sprintf("cap $%.2f (%.0f%% used)", v.CapUSD, 100*v.Total/v.CapUSD)
	}
	fmt.Fprintf(out, "%s: $%.2f cloud (Claude $%.2f, OpenRouter $%.2f), %d calls over %d tasks, %s\n", v.Month, v.Total, v.Claude, v.OpenRouter, v.Calls, v.Tasks, capText)
	if v.Paused > 0 {
		fmt.Fprintf(out, "%d task(s) paused at the monthly cap\n", v.Paused)
	}
	fmt.Fprintf(out, "local models: %d calls, %d tokens in (%d from cache), %d out", v.Local.Calls, v.Local.In, v.Local.Cached, v.Local.Out)
	if v.Local.AvgTPS > 0 {
		fmt.Fprintf(out, ", %.1f tok/s on average", v.Local.AvgTPS)
	}
	fmt.Fprintln(out)
	for i, t := range v.Tokens {
		if i == 10 {
			fmt.Fprintf(out, "  and %d more tokens (--json lists them all)\n", len(v.Tokens)-i)
			break
		}
		fmt.Fprintf(out, "  %s\n", t.line())
	}
	for i, t := range v.Top {
		if i == 5 {
			break
		}
		fmt.Fprintf(out, "  $%7.2f  %s  %s\n", t.USD, t.ID, cliClip(t.Title, 60))
	}
	return cliOK
}

// cliUpdates shows versions: the controller's, each node's, the uploaded releases and the update source's latest. It
// changes nothing; updating stays a deliberate click in the web UI.
func cliUpdates(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("updates", flag.ContinueOnError)
	_, c, code := cliStart("updates", "[--json]", fs, &cc, args, 0, 0, out, errOut)
	if c == nil {
		return code
	}
	var st struct {
		Version    string `json:"version"`
		Platform   string `json:"platform"`
		UpdateTo   string `json:"controller_update_to"`
		RollbackTo string `json:"controller_rollback_to"`
		ImageTo    string `json:"controller_image_to"`
		Releases   []struct {
			Platform string `json:"platform"`
			Version  string `json:"version"`
		} `json:"releases"`
		GitHub *struct {
			Enabled bool   `json:"enabled"`
			Latest  string `json:"latest"`
			Branch  string `json:"branch"`
			Hold    string `json:"hold"`
			Error   string `json:"error"`
			Host    string `json:"host"`
		} `json:"github_updates"`
		Nodes []cliNode `json:"nodes"`
	}
	raw, err := c.getJSON("/api/state", &st)
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if cc.asJSON {
		fmt.Fprintln(out, string(raw))
		return cliOK
	}
	line := fmt.Sprintf("controller %s (%s)", st.Version, st.Platform)
	if st.UpdateTo != "" {
		line += ", update to " + st.UpdateTo + " ready"
	}
	if st.ImageTo != "" {
		line += ", runs in a container: " + st.ImageTo + " comes with the newer image"
	}
	if st.RollbackTo != "" {
		line += ", can roll back to " + st.RollbackTo
	}
	fmt.Fprintln(out, line)
	if g := st.GitHub; g != nil {
		switch {
		case !g.Enabled:
			fmt.Fprintln(out, "update checks: off")
		case g.Error != "":
			fmt.Fprintf(out, "update checks (%s): last check failed: %s\n", firstNonEmpty(g.Host, "GitHub"), g.Error)
		default:
			s := fmt.Sprintf("update checks (%s", firstNonEmpty(g.Host, "GitHub"))
			if g.Branch != "" {
				s += ", branch " + g.Branch
			}
			s += "): latest " + firstNonEmpty(g.Latest, "not checked yet")
			if g.Hold != "" {
				s += ", held at " + g.Hold
			}
			fmt.Fprintln(out, s)
		}
	}
	if len(st.Releases) > 0 {
		var parts []string
		for _, r := range st.Releases {
			parts = append(parts, r.Platform+" "+r.Version)
		}
		fmt.Fprintln(out, "uploaded: "+strings.Join(parts, ", "))
	}
	sortNodes(st.Nodes)
	behind := 0
	fmt.Fprintln(out)
	rows := [][]string{{"NODE", "STATE", "VERSION", "AVAILABLE"}}
	for i := range st.Nodes {
		n := &st.Nodes[i]
		ver, avail := "-", "-"
		if h := n.Hello; h != nil {
			ver = firstNonEmpty(h.AgentVersion, "-")
		}
		if n.UpdateTo != "" { // the controller's word: its built-in node, for one, has no update of its own
			avail = n.UpdateTo
			behind++
		} else if n.ImageTo != "" {
			avail = n.ImageTo + " (new image)"
		}
		rows = append(rows, []string{n.label(), n.state(), ver, avail})
	}
	cliTable(out, rows)
	if behind > 0 {
		fmt.Fprintf(out, "\n%d node(s) can be updated: Nodes page, update bar\n", behind)
	}
	return cliOK
}

// cliCommands is every command and subcommand, for completion.
var cliCommands = map[string][]string{
	"status":     nil,
	"task":       {"list", "get", "run", "wait", "logs", "answer", "cancel", "approve"},
	"saved":      {"list", "run"},
	"nodes":      {"list", "logs", "bench", "pause", "resume", "restart", "wake"},
	"models":     {"list", "catalog", "add", "load", "unload"},
	"projects":   {"list", "get"},
	"ask":        nil,
	"exec":       nil,
	"ssh":        nil,
	"spending":   nil,
	"updates":    nil,
	"completion": {"bash", "zsh", "powershell"},
	"launch":     {"claude", "codex", "opencode", "hermes", "openclaw"},
	"version":    nil,
	"help":       nil,
}

func cliCompletion(args []string, out, errOut io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(errOut, "usage: outpost completion bash|zsh|powershell")
		return 2
	}
	top := cliGroupNames()
	var cases strings.Builder
	for _, k := range top {
		if subs := cliCommands[k]; len(subs) > 0 {
			fmt.Fprintf(&cases, "    %s) subs=%q ;;\n", k, strings.Join(subs, " "))
		}
	}
	switch args[0] {
	case "bash", "zsh":
		pre := ""
		if args[0] == "zsh" {
			pre = "autoload -U +X bashcompinit && bashcompinit\n"
		}
		fmt.Fprintf(out, `%s# outpost completion: source this file, e.g. from ~/.bashrc: source <(outpost completion %s)
_outpost() {
  local cur=${COMP_WORDS[COMP_CWORD]} subs=""
  if [ "$COMP_CWORD" -eq 1 ]; then
    COMPREPLY=($(compgen -W %q -- "$cur")); return
  fi
  if [ "$COMP_CWORD" -eq 2 ]; then
    case "${COMP_WORDS[1]}" in
%s    esac
    [ -n "$subs" ] && COMPREPLY=($(compgen -W "$subs" -- "$cur"))
  fi
}
complete -F _outpost outpost
`, pre, args[0], strings.Join(top, " "), cases.String())
	case "powershell":
		var ps strings.Builder
		for _, k := range top {
			fmt.Fprintf(&ps, "    '%s' = @(%s)\n", k, psList(cliCommands[k]))
		}
		fmt.Fprintf(out, `# outpost completion: add to your profile: outpost completion powershell | Out-String | Invoke-Expression
Register-ArgumentCompleter -Native -CommandName outpost, outpost.exe -ScriptBlock {
  param($wordToComplete, $commandAst, $cursorPosition)
  $subs = @{
%s  }
  $words = @($commandAst.CommandElements | ForEach-Object { $_.ToString() })
  $n = $words.Count; if ($wordToComplete -ne '') { $n-- }
  $list = if ($n -le 1) { $subs.Keys } elseif ($n -eq 2 -and $subs.ContainsKey($words[1])) { $subs[$words[1]] } else { @() }
  $list | Where-Object { $_ -like "$wordToComplete*" } | Sort-Object | ForEach-Object {
    [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)
  }
}
`, ps.String())
	default:
		fmt.Fprintln(errOut, "usage: outpost completion bash|zsh|powershell")
		return 2
	}
	return cliOK
}

func psList(s []string) string {
	q := make([]string, len(s))
	for i, v := range s {
		q[i] = "'" + v + "'"
	}
	return strings.Join(q, ", ")
}

// shellSafe matches an argument that needs no quoting in any of the node shells.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:=@%+,-]+$`)

// psSafe is the narrower set for PowerShell, where a comma makes a list, @ starts a splat or a here-string, % is an
// alias at the start of a command, and -name.x and -name:x are split in two.
var psSafe = regexp.MustCompile(`^(-{0,2}[A-Za-z0-9_/=+-]+|[A-Za-z0-9_/.][A-Za-z0-9_./:=+-]*)$`)

// shellJoin quotes each argument that needs it for the node's shell and joins them into one command line.
func shellJoin(shell string, args []string) string {
	safe := shellSafe
	if shell == shellPowerShell {
		safe = psSafe
	}
	q := make([]string, len(args))
	for i, a := range args {
		switch {
		case safe.MatchString(a):
			q[i] = a
		case shell == shellPowerShell:
			q[i] = "'" + strings.ReplaceAll(a, "'", "''") + "'"
		case shell == shellCmd:
			q[i] = `"` + strings.ReplaceAll(a, `"`, `""`) + `"`
		default:
			q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	line := strings.Join(q, " ")
	if shell == shellPowerShell && !safe.MatchString(args[0]) {
		line = "& " + line // a quoted first word is a string to PowerShell unless it is called
	}
	return line
}
