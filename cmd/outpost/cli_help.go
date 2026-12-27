package main

// Help for the command line client: `outpost help task`, `outpost task` alone, `outpost task run --help`, and what a
// mistyped command gets. Help that was asked for goes to stdout with exit code 0, so it can be piped into a pager;
// a mistake is said in one or two lines on stderr, with exit code 2.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"
)

// cliHelpText has one line per command; a line that is indented further belongs to the one above it.
const cliHelpText = `  outpost status [--json]
  outpost task list [--all] [--json]
  outpost task get ID [--files DIR] [--json]
  outpost task cancel ID
  outpost task approve ID   (a plan held for a click needs a token made with "May approve held plans")
  outpost task run "PROMPT" [--project PROJECT] [--planner NODE|auto|claude|openrouter] [--attach FILE]... [--wait [--approve] [--follow] [--timeout 2h]] [--json]
  outpost task wait ID [--approve] [--follow] [--timeout 2h]   (attach to a task that is already running; --follow also prints its log)
  outpost task logs ID [--follow]
  outpost task answer ID "ANSWER"...  [--note TEXT]   (the planner's questions in order, "-" for no preference; or a worker's question)
  outpost saved list
  outpost saved run NAME|ID [--wait] [--follow] [--approve] [--timeout 2h]   (works with a "Run saved tasks" token, by ID)
  outpost nodes [--wide]
  outpost nodes logs NODE [--source node|llama|tray] [--lines 200]
  outpost nodes bench NODE [--wait]
  outpost nodes pause NODE [--now] [--for 2h]
  outpost nodes resume|restart|wake NODE
  outpost models
  outpost models load MODEL [--node NODE] [--ctx N] [--wait]
  outpost models unload NODE
  outpost models catalog [--coding]
  outpost models add CATALOG_ID | https://.../model.gguf | OWNER/REPO --file F.gguf [--mmproj F.gguf] | OWNER/REPO --vllm  [--name N] [--sha256 HEX] [--allow-local] [--store] [--wait]
  outpost projects
  outpost projects get PROJECT --files DIR
  outpost ask "PROMPT" [--model M] [--system TEXT] [--think] [--timeout 10m]   (piped input is added below the prompt; a "Chat only" token is enough)
  outpost exec NODE [--timeout 10m] -- COMMAND [ARGS...]   (admins; exits with the command's exit code, Ctrl+C cancels it)
  outpost ssh                                     (admins; the saved SSH servers)
  outpost ssh SERVER [--timeout 60s] -- COMMAND [ARGS...]   (admins; the controller runs it on that server and this exits with its exit code)
  outpost spending [--month 2026-11]
  outpost updates                 (versions of the controller and each node; changes nothing)
  outpost completion bash|zsh|powershell
  outpost launch claude|codex|opencode|hermes|openclaw [--local] [--model M] [--dry-run] [-- TOOL ARGS...]
                                  (the tool with the cluster attached: its MCP tools, or with --local a cluster model;
                                   token from OUTPOST_MCP_TOKEN, or OUTPOST_CHAT_TOKEN with --local, else OUTPOST_TOKEN)
`

const cliHelpEnd = `flags for all of them: --controller URL (OUTPOST_CONTROLLER), --fingerprint SHA256 (OUTPOST_FINGERPRINT), --trust (the first time, for a controller with its own certificate)
the API token is read from OUTPOST_TOKEN only; loading models and node actions need an admin's Full access token
NODE is a node's name, ID, or the start of either; MODEL is a library model's name or a part of it; PROJECT is a project's name or ID
exit codes: 0 done, 1 failed, 2 needs a person (questions or plan approval) or the command was typed wrong, 3 connection or token error, 4 timeout, 130 stopped with Ctrl+C
`

// cliHelpLines are the lines of cliHelpText for a command ("task", "task run"), all of them for "".
func cliHelpLines(name string) string { return helpLines(cliHelpText, name) }

func helpLines(text, name string) string {
	var b strings.Builder
	keep := false
	for _, ln := range strings.SplitAfter(text, "\n") {
		if strings.TrimSpace(ln) == "" || ln[0] != ' ' {
			keep = false
		}
		if rest, ok := strings.CutPrefix(ln, "  outpost "); ok {
			keep = name == "" || cliHelpNames(rest, name)
		}
		if keep {
			b.WriteString(ln)
		}
	}
	return b.String()
}

// cliHelpNames reports whether a help line is about a command: "nodes resume|restart|wake NODE" is about "nodes wake".
func cliHelpNames(line, name string) bool {
	have, want := strings.Fields(line), strings.Fields(name)
	if len(have) < len(want) {
		return false
	}
	for i, w := range want {
		found := false
		for _, h := range strings.Split(have[i], "|") {
			found = found || h == w
		}
		if !found {
			return false
		}
	}
	return true
}

// cliHelp prints the help of one command or group, or of the whole client.
func cliHelp(w io.Writer, name string) {
	fmt.Fprintf(w, "usage:\n%s\n%s", cliHelpLines(name), cliHelpEnd)
	if name != "" {
		fmt.Fprintf(w, "every flag of a command: outpost %s --help\n", cliExample(name))
	}
}

// cliExample is a command that has flags of its own to show.
func cliExample(name string) string {
	if subs := cliCommands[name]; len(subs) > 0 && name != "completion" && name != "launch" {
		return name + " " + subs[1]
	}
	return name
}

// runHelp is `outpost help [COMMAND [SUBCOMMAND]]`.
func runHelp(args []string, out, errOut io.Writer) int {
	name := strings.Join(args, " ")
	if cliHelpLines(name) == "" {
		var all strings.Builder
		usageTo(&all) // install, node, doctor and the others that are not for a controller elsewhere
		if own := helpLines(all.String(), name); own != "" {
			fmt.Fprintf(out, "usage:\n%s", own)
			return cliOK
		}
		if len(args) > 1 {
			if _, ok := cliCommands[args[0]]; ok {
				return cliUnknown(args[0], args[1], errOut)
			}
		}
		fmt.Fprintf(errOut, "error: no help for %q here: outpost help lists the commands\n", name)
		return 2
	}
	cliHelp(out, name)
	return cliOK
}

// cliUnknown says which subcommands a command has.
func cliUnknown(cmd, got string, errOut io.Writer) int {
	fmt.Fprintf(errOut, "error: outpost %s has no %q: it has %s (outpost help %s)\n", cmd, got, strings.Join(cliCommands[cmd], ", "), cmd)
	return 2
}

func isHelpWord(s string) bool { return s == "help" || s == "-h" || s == "-help" || s == "--help" }

// cliNoJSON are the commands that take --json, as every command does, and have nothing to print that way.
var cliNoJSON = map[string]bool{"exec": true, "nodes bench": true, "nodes pause": true, "nodes resume": true, "nodes restart": true, "nodes wake": true,
	"models load": true, "models unload": true, "models add": true, "projects get": true, "task answer": true, "task cancel": true, "task approve": true, "launch": true}

// cliFlagHelp prints a command's own help: its usage line and all its flags.
func cliFlagHelp(w io.Writer, name, usage string, fs *flag.FlagSet) {
	fmt.Fprintf(w, "usage: outpost %s %s\n\nflags:\n", name, usage)
	common := map[string]bool{"controller": true, "fingerprint": true, "trust": true, "json": true}
	line := func(f *flag.Flag) {
		val, text := flag.UnquoteUsage(f)
		if val != "" {
			val = " " + strings.ToUpper(val)
		}
		if f.DefValue != "" && f.DefValue != "false" && f.DefValue != "0" && f.DefValue != "0s" && !common[f.Name] && !strings.Contains(text, "default") {
			text += " (default " + strings.TrimSuffix(strings.TrimSuffix(f.DefValue, "0s"), "0m") + ")"
		}
		dash := "--"
		if len(f.Name) == 1 {
			dash = "-"
		}
		fmt.Fprintf(w, "  %-24s %s\n", dash+f.Name+val, text)
	}
	fs.VisitAll(func(f *flag.Flag) {
		if !common[f.Name] {
			line(f)
		}
	})
	fs.VisitAll(func(f *flag.Flag) {
		if common[f.Name] && !(f.Name == "json" && cliNoJSON[name]) {
			line(f)
		}
	})
}

// cliParse reads a command's flags and words. ok is false when the caller must return code: the help was shown, or the
// mistake was said.
func cliParse(name, usage string, fs *flag.FlagSet, cc *cliCommon, args []string, minPos, maxPos int, out, errOut io.Writer) (pos []string, ok bool, code int) {
	fs.SetOutput(io.Discard)
	cc.register(fs)
	fs.Usage = func() {}
	short := func() int {
		fmt.Fprintf(errOut, "usage: outpost %s %s\n(outpost %s --help explains the flags)\n", name, usage, name)
		return 2
	}
	pos, err := parseArgs(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		cliFlagHelp(out, name, usage, fs)
		return nil, false, cliOK
	}
	if err != nil {
		text := err.Error()
		if m := flagNameRe.FindStringSubmatch(text); m != nil && strings.HasSuffix(text, ": parse error") {
			if g, ok := fs.Lookup(m[1]).Value.(flag.Getter); ok {
				if _, ok := g.Get().(time.Duration); ok {
					text = strings.TrimSuffix(text, "parse error") + "write a time like 90s, 30m or 2h"
				}
			}
		}
		fmt.Fprintf(errOut, "error: %s\n", text)
		return nil, false, short()
	}
	if len(pos) < minPos {
		return nil, false, short()
	}
	if maxPos >= 0 && strings.TrimSpace(strings.Join(pos[min(maxPos, len(pos)):], "")) != "" {
		if maxPos == 0 {
			fmt.Fprintf(errOut, "error: %q is not expected here. Nothing was sent.\n", pos[0])
			return nil, false, short()
		}
		advice := cliOneWord[name]
		if advice == "" {
			advice = "put a name with spaces in quotes, and give one at a time"
		}
		// Quoting was forgotten: "task run fix the bug" once started a task called "fix".
		fmt.Fprintf(errOut, "error: %q after %q is not expected: %s. Nothing was sent.\n", pos[maxPos], pos[maxPos-1], advice)
		return nil, false, 2
	}
	if cc.asJSON && cliNoJSON[name] {
		fmt.Fprintf(errOut, "note: --json changes nothing for outpost %s\n", name)
	}
	return pos, true, cliOK
}

// flagNameRe finds the flag in the flag package's message about a bad value.
var flagNameRe = regexp.MustCompile(`for flag -([a-z0-9-]+): `)

// cliOneWord is the advice for words left over behind the one a command takes.
var cliOneWord = map[string]string{"task run": "put the whole prompt in quotes", "task get": cliOneID, "task cancel": cliOneID, "task approve": cliOneID,
	"task wait": cliOneID, "task logs": cliOneID}

const cliOneID = "give one task ID at a time"

// cliGroupNames is every command, sorted.
func cliGroupNames() []string {
	var top []string
	for k := range cliCommands {
		top = append(top, k)
	}
	sort.Strings(top)
	return top
}
