package main

// `outpost ssh` lists the saved SSH servers and `outpost ssh SERVER -- COMMAND` runs one command on a server
// (ssh_servers.go). The controller makes the connection with the login it holds; this machine needs no key.
// Admins only. The command line asks nothing: typing the command is the OK.

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
)

func cliSSH(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("ssh", flag.ContinueOnError)
	timeout := fs.Duration("timeout", sshDefaultTimeout, "stop the command after this long (at most 10m)")
	pos, c, code := cliStart("ssh", "[SERVER [--timeout 60s] -- COMMAND [ARGS...]]", fs, &cc, args, 0, -1, out, errOut)
	if c == nil {
		return code
	}
	if len(pos) == 0 {
		var list []sshView
		raw, err := c.getJSON("/api/ssh-servers", &list)
		if err != nil {
			fmt.Fprintln(errOut, "error:", explainErr(err))
			return cliErrCode(err)
		}
		if cc.asJSON {
			fmt.Fprintln(out, string(raw))
			return 0
		}
		if len(list) == 0 {
			fmt.Fprintln(out, "No SSH servers saved. An admin adds them in the web UI: Settings → Connections → SSH servers.")
			return 0
		}
		for _, s := range list {
			state := "ready"
			switch {
			case !s.Trusted:
				state = "host key not trusted yet"
			case s.Error != "":
				state = s.Error
			}
			fmt.Fprintf(out, "%-20s %s@%s:%d  %s\n", s.Name, s.User, s.Host, s.Port, state)
		}
		return 0
	}
	if len(pos) < 2 {
		fmt.Fprintf(errOut, "usage: outpost ssh %s -- COMMAND\n", shellJoin(shellSh, pos[:1]))
		return 2
	}
	if *timeout < time.Second || *timeout > sshMaxTimeout {
		fmt.Fprintln(errOut, "error: --timeout must be between 1s and 10m")
		return 2
	}
	// One argument is the command line as typed; several are quoted for the server's shell so "a b" stays one argument.
	command := pos[1]
	if len(pos) > 2 {
		command = shellJoin(shellSh, pos[1:])
	}
	body, _ := json.Marshal(map[string]any{"command": command, "timeout_s": int((*timeout + time.Second - 1) / time.Second)})
	long := *c.http
	long.Timeout = *timeout + 45*time.Second // the controller stops the command first
	lc := *c
	lc.http = &long
	b, status, err := lc.do("POST", "/api/ssh-servers/"+url.PathEscape(pos[0])+"/run", strings.NewReader(string(body)), "application/json")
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
	var res sshResult
	if err := json.Unmarshal(b, &res); err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliFailed
	}
	fmt.Fprint(out, res.Stdout)
	fmt.Fprint(errOut, res.Stderr)
	if res.Truncated {
		fmt.Fprintln(errOut, "\n(output is longer than the controller keeps; the rest is cut)")
	}
	if res.Background {
		fmt.Fprintln(errOut, "(the command ended, but something it started still holds its output open; what that prints now is not shown, and it may be ended when it prints. To keep a program running, send its output to a file: nohup PROGRAM >FILE 2>&1 &)")
	}
	switch {
	case res.TimedOut:
		fmt.Fprintln(errOut, "stopped: the command did not finish in", *timeout)
		return cliTimeout
	case res.ExitCode < 0:
		fmt.Fprintln(errOut, "the command ended without an exit code")
		return cliExecNoCode
	}
	return res.ExitCode
}
