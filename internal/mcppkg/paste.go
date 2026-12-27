// Package mcppkg reads the setup text of an MCP server that runs as a program, and checks what it would
// install against npm's and PyPI's own records. It starts nothing.
package mcppkg

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// The registries a program may come from.
const (
	NPM  = "npm"
	PyPI = "pypi"
)

// Program is what a setup text asks for.
type Program struct {
	Registry string   `json:"registry"`
	Package  string   `json:"package"`
	Version  string   `json:"version,omitempty"` // "" is the newest one old enough
	Command  string   `json:"command,omitempty"` // which of the package's programs, "" for the obvious one
	Python   string   `json:"python,omitempty"`  // "3.12", "" for the node's
	Args     []string `json:"args,omitempty"`
	Env      []EnvVar `json:"env,omitempty"`
	Label    string   `json:"label,omitempty"` // its name in the text
}

// EnvVar is one setting for the program. Every value is treated as a secret.
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value,omitempty"` // "" when the text had only a placeholder
}

const (
	maxPaste = 16 << 10
	maxArgs  = 32
	maxArg   = 1 << 10
	maxEnv   = 32
	maxValue = 8 << 10
)

var (
	npmName  = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)
	pypiName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)
	npmVer   = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	pypiVer  = regexp.MustCompile(`^(\d+!)?\d+(\.\d+)*((a|b|rc)\d+)?(\.post\d+)?(\.dev\d+)?$`)
	pyMinor  = regexp.MustCompile(`^3\.\d{1,2}$`)
	envName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	cmdName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	labelRE  = regexp.MustCompile(`[^A-Za-z0-9 ._-]+`)

	// Shapes of well-known keys, and options whose value is one.
	keyShape  = regexp.MustCompile(`(?i)(^|[=:/ ])(sk-|sk_|pk_|rk_|gh[opsur]_|github_pat_|glpat-|xox[a-z]-|xapp-|akia|asia|ntn_|secret_|lin_|hf_|npm_|pypi-|eyj[a-z0-9])[a-z0-9_-]{8,}`)
	keyOption = regexp.MustCompile(`(?i)^--?[a-z0-9_-]*(token|secret|passw(or)?d|api-?_?key|access-?_?key|credentials?|auth)(=|$)`)
	longWord  = regexp.MustCompile(`^[A-Za-z0-9_-]{32,}$`)
	stand     = regexp.MustCompile(`(?i)^(<.*>|\$\{?[^}]*\}?|\{\{.*\}\}|\[.*\]|x{3,}|\.{3}|…|.*\b(your|my|insert|replace|enter|paste|change)[-_ ].*|.*[-_ ]here|(api[-_ ]?)?(key|token|secret))$`)
)

// ErrArgKey is wrapped by the refusal of a key on the command line.
var ErrArgKey = errors.New("a key on the command line")

// Parse reads the usual mcpServers text of a README, or a plain npx or uvx line. Its errors are written for
// the person who pasted, and never repeat a value.
func Parse(text string) (*Program, error) {
	if len(text) > maxPaste {
		return nil, errors.New("the text is too long; paste only the part about this server")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("nothing was pasted")
	}
	var (
		words []string
		env   map[string]string
		label string
		err   error
	)
	if i := strings.IndexByte(text, '{'); i == 0 || text[0] == '"' && i > 0 {
		if text[0] == '"' { // "name": { ... }, copied out of the middle
			text = "{" + strings.TrimSuffix(text, ",") + "}"
		}
		label, words, env, err = parseJSON(text)
	} else {
		words, err = splitLine(text)
	}
	if err != nil {
		return nil, err
	}
	p, err := parseCommand(words)
	if err != nil {
		return nil, err
	}
	p.Label = strings.TrimSpace(labelRE.ReplaceAllString(label, " "))
	if len(p.Label) > 40 {
		p.Label = p.Label[:40]
	}
	names := make([]string, 0, len(env))
	for n := range env {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		v := env[n]
		if stand.MatchString(strings.TrimSpace(v)) {
			v = ""
		}
		p.Env = append(p.Env, EnvVar{Name: n, Value: v})
	}
	return p, p.Check()
}

func parseJSON(text string) (label string, words []string, env map[string]string, err error) {
	bad := errors.New("this is not complete JSON; copy the whole block from the README, brackets included")
	var top map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &top) != nil {
		return "", nil, nil, bad
	}
	for _, k := range []string{"mcpServers", "servers", "mcp"} {
		if in, ok := top[k]; ok {
			top = nil
			if json.Unmarshal(in, &top) != nil {
				return "", nil, nil, bad
			}
			if in, ok := top["servers"]; ok && k == "mcp" {
				top = nil
				if json.Unmarshal(in, &top) != nil {
					return "", nil, nil, bad
				}
			}
			break
		}
	}
	entry := top
	if _, bare := top["command"]; !bare {
		if _, web := top["url"]; !web {
			if len(top) != 1 {
				return "", nil, nil, fmt.Errorf("the text holds %d servers; paste one at a time", len(top))
			}
			for k, v := range top {
				label, entry = k, nil
				if json.Unmarshal(v, &entry) != nil {
					return "", nil, nil, bad
				}
			}
		}
	}
	var command string
	var args []string
	for k, v := range entry {
		switch k {
		case "command":
			err = json.Unmarshal(v, &command)
		case "args":
			err = json.Unmarshal(v, &args)
		case "env":
			err = json.Unmarshal(v, &env)
		case "type":
			var t string
			if err = json.Unmarshal(v, &t); err == nil && t != "stdio" && t != "local" {
				return "", nil, nil, errors.New("this server is at a web address; add it as a web address")
			}
		case "url", "serverUrl", "httpUrl":
			return "", nil, nil, errors.New("this server is at a web address; add it as a web address")
		case "disabled", "autoApprove", "alwaysAllow", "description", "name", "timeout":
			// about the other app; what may run without asking is set here
		default:
			return "", nil, nil, fmt.Errorf("the setting %q is not supported", clip(k))
		}
		if err != nil {
			return "", nil, nil, fmt.Errorf("the setting %q has an unexpected form", k)
		}
	}
	if command == "" {
		return "", nil, nil, errors.New(`the text has no "command"`)
	}
	return label, append([]string{command}, args...), env, nil
}

// optionName leaves out the value of --name=value, which may be a secret.
func optionName(s string) string {
	n, _, _ := strings.Cut(s, "=")
	return n
}

func clip(s string) string {
	if len(s) > 40 {
		return s[:40] + "…"
	}
	return s
}

// splitLine splits a command line with quotes and nothing else a shell knows.
func splitLine(s string) ([]string, error) {
	s = strings.TrimSpace(strings.TrimPrefix(s, "$ "))
	var words []string
	var cur strings.Builder
	in, quote := false, rune(0)
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote == '\'' || quote == '"' && !strings.ContainsRune("$`\\", r):
			cur.WriteRune(r)
		case quote == 0 && (r == '\'' || r == '"'):
			quote, in = r, true
		case quote == 0 && (r == ' ' || r == '\t'):
			if in {
				words = append(words, cur.String())
				cur.Reset()
				in = false
			}
		case strings.ContainsRune("$`\\|&;<>(){}*?[]!#~\n\r", r):
			return nil, errors.New("paste one plain npx or uvx line, without anything a shell would act on")
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if quote != 0 {
		return nil, errors.New("a quote is not closed")
	}
	if in {
		words = append(words, cur.String())
	}
	return words, nil
}

func parseCommand(w []string) (*Program, error) {
	if len(w) > 2 && strings.TrimSuffix(strings.ToLower(w[0]), ".exe") == "cmd" && strings.EqualFold(w[1], "/c") {
		w = w[2:] // the Windows form of the same line
	}
	if len(w) == 0 {
		return nil, errors.New("the text has no command")
	}
	cmd, w := w[0], w[1:]
	p := &Program{}
	var spec string
	take := func() string {
		if len(w) == 0 {
			return ""
		}
		v := w[0]
		w = w[1:]
		return v
	}
	switch cmd {
	case "npx":
		p.Registry = NPM
		for len(w) > 0 && (w[0] == "-y" || w[0] == "--yes") {
			take()
		}
		spec = take()
	case "uvx":
		p.Registry = PyPI
		for len(w) > 0 && (w[0] == "--from" || w[0] == "--python") {
			if opt := take(); opt == "--from" {
				spec = take()
			} else {
				p.Python = take()
			}
		}
		if spec != "" {
			p.Command = take()
			if p.Command == "" {
				return nil, errors.New("after --from comes the package and then the program's name")
			}
		} else {
			spec = take()
		}
	default:
		return nil, fmt.Errorf("it starts %q; Outpost can only run servers started with npx or uvx. Use a bridge for others", clip(cmd))
	}
	if strings.HasPrefix(spec, "-") {
		return nil, fmt.Errorf("the option %q of %s is not supported", clip(optionName(spec)), cmd)
	}
	if spec == "" {
		return nil, fmt.Errorf("%s has no package name", cmd)
	}
	var err error
	if p.Package, p.Version, err = splitSpec(p.Registry, spec); err != nil {
		return nil, err
	}
	if len(w) > 0 && w[0] == "--" {
		take()
	}
	p.Args = w
	return p, nil
}

func splitSpec(registry, spec string) (name, version string, err error) {
	name = spec
	if registry == NPM {
		if i := strings.LastIndexByte(spec, '@'); i > 0 {
			name, version = spec[:i], spec[i+1:]
		}
	} else if n, v, ok := strings.Cut(spec, "=="); ok {
		name, version = n, v
	} else if n, v, ok := strings.Cut(spec, "@"); ok {
		name, version = n, v
	}
	if version == "latest" {
		version = ""
	} else if version == "" && name != spec {
		return "", "", errors.New("the version is missing")
	}
	return name, version, nil
}

// Check refuses anything outside the narrow form Outpost runs. The controller calls it again on what the
// page sends back.
func (p *Program) Check() error {
	switch p.Registry {
	case NPM:
		if !npmName.MatchString(p.Package) || len(p.Package) > 214 {
			return errors.New("that is not the name of a package on npm; addresses, files and git are not supported")
		}
		if p.Version != "" && !npmVer.MatchString(p.Version) {
			return errors.New("give an exact version such as 1.2.3, or none")
		}
		if p.Python != "" {
			return errors.New("an npm package has no Python version")
		}
	case PyPI:
		if !pypiName.MatchString(p.Package) || len(p.Package) > 214 {
			return errors.New("that is not the name of a package on PyPI; addresses, files, git and extras are not supported")
		}
		if p.Version != "" && !pypiVer.MatchString(p.Version) {
			return errors.New("give an exact version such as 1.2.3, or none")
		}
		if p.Python != "" && !pyMinor.MatchString(p.Python) {
			return errors.New("give the Python version as 3.12")
		}
	default:
		return errors.New("only packages from npm and PyPI can run")
	}
	if len(p.Version) > 64 || p.Command != "" && !cmdName.MatchString(p.Command) {
		return errors.New("that is not the name of a program")
	}
	if len(p.Args) > maxArgs {
		return errors.New("it has too many arguments")
	}
	for i, a := range p.Args {
		if len(a) > maxArg || strings.ContainsFunc(a, func(r rune) bool { return r < ' ' || r == 0x7f || r == 0xfffd }) {
			return fmt.Errorf("argument %d is too long or has characters that cannot be used", i+1)
		}
		// Every account on the machine can read command lines.
		_, val, _ := strings.Cut(a, "=")
		next := i > 0 && keyOption.MatchString(p.Args[i-1]) && !strings.Contains(p.Args[i-1], "=") && !strings.HasPrefix(a, "-")
		if next || keyOption.MatchString(a) && val != "" || looksLikeKey(a) || looksLikeKey(val) {
			return fmt.Errorf("argument %d looks like %w, where other programs could read it. Most servers also take it as a setting (env): see the server's README", i+1, ErrArgKey)
		}
	}
	if len(p.Env) > maxEnv {
		return errors.New("it has too many settings")
	}
	seen := map[string]bool{}
	for _, e := range p.Env {
		if !envName.MatchString(e.Name) || seen[e.Name] {
			return fmt.Errorf("%q cannot be the name of a setting", clip(e.Name))
		}
		seen[e.Name] = true
		if refusedEnv(e.Name) {
			return fmt.Errorf("the setting %s changes how programs load code or reach the network; it is not allowed", e.Name)
		}
		if len(e.Value) > maxValue || strings.ContainsRune(e.Value, 0) {
			return fmt.Errorf("the value of %s is too long or cannot be used", e.Name)
		}
	}
	return nil
}

func looksLikeKey(s string) bool {
	if keyShape.MatchString(s) {
		return true
	}
	if u, err := url.Parse(s); err == nil && u.User != nil {
		if _, has := u.User.Password(); has {
			return true
		}
	}
	return longWord.MatchString(s) && strings.ContainsAny(s, "0123456789") && strings.ContainsFunc(s, func(r rune) bool { return r >= 'A' && r <= 'z' && r != '_' })
}

var refusedNames = []string{
	"NODE_OPTIONS", "NODE_PATH", "NODE_EXTRA_CA_CERTS", "NODE_TLS_REJECT_UNAUTHORIZED", "NODE_REPL_EXTERNAL_MODULE",
	"PATH", "HOME", "TMPDIR", "TMP", "TEMP", "SHELL", "USER", "BASH_ENV", "ENV", "IFS", "GLIBC_TUNABLES", "GCONV_PATH", "LOCPATH", "HOSTALIASES",
	"REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "OPENSSL_CONF", "OPENSSL_MODULES", "OPENSSL_ENGINES",
}

// refusedEnv reports settings that load other code into the program, or weaken its checks on the sites it
// talks to.
func refusedEnv(name string) bool {
	n := strings.ToUpper(name)
	for _, p := range []string{"LD_", "PYTHON", "NPM_", "UV_", "PIP_", "SSL_CERT_", "OUTPOST_"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return slices.Contains(refusedNames, n) || strings.HasSuffix(n, "_PROXY")
}
