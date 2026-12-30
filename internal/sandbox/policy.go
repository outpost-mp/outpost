package sandbox

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
)

// Sandbox for exec jobs on nodes. See docs/ARCHITECTURE.md ("Sandbox") and
// README.md. Modes:
//
//	off    exactly the old behaviour: the command runs with the node's own rights and environment
//	basic  scrubbed environment, filesystem confined to the job workspace plus read-only system and
//	       toolchain folders, capabilities dropped, file size and core limits; network allowed
//	strict basic + network off unless the job asks for it, plus a syscall deny list
//
// The Linux implementation is in sandbox_linux.go. Other systems run jobs unsandboxed
// and say so in the node's Hello (sandbox_other.go).
const (
	Off    = "off"
	Basic  = "basic"
	Strict = "strict"
)

// Norm returns a valid mode or "" (meaning: use the default).
func Norm(s string) string {
	switch s = strings.ToLower(strings.TrimSpace(s)); s {
	case Off, Basic, Strict:
		return s
	}
	return ""
}

// Effective is the node's own choice, else the global one, else basic.
func Effective(global, node string) string {
	if m := Norm(node); m != "" {
		return m
	}
	if m := Norm(global); m != "" {
		return m
	}
	return Basic
}

// Policy is what the sandbox-child process applies to itself before it
// execs the job's command. How it gets there: policy_linux.go.
type Policy struct {
	Mode     string   `json:"mode"`
	Dir      string   `json:"dir"`      // job workspace, read/write
	Tmp      string   `json:"tmp"`      // private TMPDIR and HOME, read/write
	RO       []string `json:"ro"`       // read-only (and executable) folders or files; missing ones are skipped
	RW       []string `json:"rw"`       // read/write folders
	Net      bool     `json:"net"`      // network allowed
	FSize    int64    `json:"fsize"`    // largest file a job may write, bytes
	Own      []string `json:"own"`      // those of RW that Outpost makes when they are missing; what the node's owner listed is not made
	Argv     []string `json:"argv"`     // command, resolved against PATH inside the child
	Env      []string `json:"env"`      // the whole environment of the command
	Landlock bool     `json:"landlock"` // parent found Landlock; the child must apply it
	NetNS    bool     `json:"netns"`    // child runs in an empty network namespace (set up by the parent)
	Root     bool     `json:"root"`     // child builds a private file tree (user and mount namespace set up by the parent)
	LLNet    bool     `json:"llnet"`    // deny TCP bind/connect with Landlock (fallback when no network namespace)
	Seccomp  bool     `json:"seccomp"`
	// OuterMounts names the node's own mount namespace. The child builds a private tree only in another one.
	OuterMounts string `json:"outer_mounts,omitempty"`
	// NoSockets is for the node, not the child: unix sockets made outside the sandbox are all out of reach (Wrap).
	NoSockets bool   `json:"-"`
	TmpLink   string `json:"tmp_link,omitempty"` // the short name of Tmp on the machine, removed when the command has ended (shorttmp_linux.go)
}

func (p *Policy) Encode() ([]byte, error) { return json.Marshal(p) }

// DecodePolicy refuses a policy that is cut short: what is left is no JSON then.
func DecodePolicy(b []byte) (*Policy, error) {
	var p Policy
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	if len(p.Argv) == 0 {
		return nil, errBadPolicy
	}
	return &p, nil
}

type policyError string

func (e policyError) Error() string { return string(e) }

const errBadPolicy = policyError("empty sandbox policy")

const defaultFSize = 20 << 30

// System folders a job may read and run programs from. /etc is listed file by
// file: it holds /etc/shadow and other secrets.
var sandboxSystemRO = []string{
	"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/opt", "/snap", "/proc",
	"/etc/alternatives", "/etc/ssl", "/etc/ca-certificates", "/etc/pki", "/etc/ld.so.cache", "/etc/ld.so.conf",
	"/etc/ld.so.conf.d", "/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf", "/etc/host.conf", "/etc/gai.conf",
	"/etc/passwd", "/etc/group", "/etc/localtime", "/etc/timezone", "/etc/os-release", "/etc/mime.types",
	"/etc/gitconfig", "/etc/terminfo", "/etc/protocols", "/etc/services", "/etc/inputrc", "/etc/shells",
	"/etc/environment", "/etc/lsb-release", "/etc/debian_version", "/etc/redhat-release", "/etc/java",
	"/etc/fonts", "/etc/magic", "/usr/local",
	"/etc/php.ini", "/etc/php.d", // Fedora and its like; Debian's are in sandboxSystemROGlobs
	"/etc/R/Renviron", "/etc/R/ldpaths", "/etc/R/Makeconf", "/etc/R/repositories", "/etc/R/javaconf",
	"/etc/maven/m2.conf", "/etc/maven/logging",
}

// sandboxSystemROGlobs are more such places, with a version in the name. The programs in /usr reach them through links,
// and without them a Java compiler or PHP's extensions fail with errors that say nothing about the sandbox. What a
// machine's owner may have written a password or token into is left out: Maven's settings.xml, R's
// Renviron.site and Rprofile.site, and PHP's settings for web servers (fpm, apache2), which hold environments of sites.
// PHP's settings for the command line are shown, although a password can stand there too: without them PHP has no modules.
var sandboxSystemROGlobs = []string{
	"/etc/java-*-openjdk", "/etc/php/*/cli", "/etc/php/*/mods-available",
}

// systemROFound lists what sandboxSystemROGlobs matches here.
func systemROFound() []string {
	var out []string
	for _, g := range sandboxSystemROGlobs {
		m, _ := filepath.Glob(g)
		out = append(out, m...)
	}
	return out
}

// sandboxDevRW are the device files and folders a command may use. The rest of /dev (disks, GPUs,
// /dev/mem, input devices) stays out of reach; a node owner can add GPU devices with
// OUTPOST_SANDBOX_EXTRA_RW. The terminals in /dev/pts are added where a command has its own (Wrap): the
// machine's include the ones this account has open, such as an admin's SSH session.
var sandboxDevRW = []string{
	"/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom", "/dev/tty", "/dev/ptmx",
	"/dev/shm",
}

// Variables from the node's environment that a job may inherit: proxies,
// certificate and locale settings, and Go's module settings.
var sandboxPassEnv = []string{
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "GOPROXY", "GONOSUMDB", "GONOSUMCHECK", "GOSUMDB", "GOPRIVATE", "GOFLAGS", "GOINSECURE",
	"LANG", "LC_ALL", "TZ",
}

type Input struct {
	Mode     string
	Dir      string            // workspace
	GoDir    string            // Outpost-installed Go (bin folder's parent); may not exist
	ToolDir  string            // toolchains folder, read-only
	CacheDir string            // this task's build cache, read/write (deleted when the task ends)
	StoreDir string            // the node's clean package store, read-only; "" = none
	HostEnv  []string          // the node's environment
	ExtraRO  []string          // OUTPOST_SANDBOX_EXTRA_RO
	ExtraRW  []string          // OUTPOST_SANDBOX_EXTRA_RW (e.g. GPU device files such as /dev/dri)
	Argv     []string          // the command
	Env      map[string]string // extra variables the job asked for
	Network  string            // "allow" opens the network for this command in a strict sandbox; "deny" closes it in every mode that has a sandbox
	GoBin    string
	HostBins []string // folders of the machine's own tools outside the usual PATH (/usr/local/go/bin); used last, and only when inSystemRO
	ToolBins []string // folders of tools Outpost installed (uv, ...), put on PATH; inside ToolDir, so read-only
}

// inSystemRO says whether folder d is one a sandboxed command can read anyway, so naming it on PATH opens nothing.
func inSystemRO(d string) bool {
	if !filepath.IsAbs(d) || strings.Contains(d, ":") || filepath.Clean(d) != d {
		return false
	}
	return strings.HasPrefix(d, "/usr/") || strings.HasPrefix(d, "/opt/") || strings.HasPrefix(d, "/snap/")
}

// TmpDir is the temporary and home folder of the commands that run in a job's folder. It is beside that folder, not in
// it: a project's tests and tools often go through all files of the project, and would find files there that come and
// go while they look. Whoever deletes the job's folder deletes this one too.
func TmpDir(dir string) string { return filepath.Clean(dir) + TmpSuffix }

// TmpSuffix is what the name of a temporary folder has behind that of its job's folder.
const TmpSuffix = ".tmp"

// Build turns the job into the rules the child applies. It does not
// touch the system, so it is the same on every OS and easy to test.
func Build(in Input) *Policy {
	tmp := TmpDir(in.Dir)
	p := &Policy{Mode: in.Mode, Dir: in.Dir, Tmp: tmp, FSize: defaultFSize, Argv: in.Argv}
	p.RO = append(append([]string{}, sandboxSystemRO...), in.ToolDir)
	p.RO = append(p.RO, in.ExtraRO...)
	if in.StoreDir != "" {
		p.RO = append(p.RO, in.StoreDir)
	}
	p.Own = []string{in.Dir, tmp, in.CacheDir}
	p.RW = slices.Concat(p.Own, sandboxDevRW)
	for _, d := range in.ExtraRW {
		// Absolute device files or folders only; "/" or "/dev" would undo the narrowing.
		if d = filepath.Clean(d); filepath.IsAbs(d) && d != "/" && d != "/dev" {
			p.RW = append(p.RW, d)
		}
	}
	p.Net = (in.Mode != Strict || in.Network == "allow") && in.Network != "deny"
	p.Seccomp = in.Mode == Strict

	path := "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	if in.GoBin != "" {
		path = in.GoBin + ":" + path
	}
	if len(in.ToolBins) > 0 {
		path = strings.Join(in.ToolBins, ":") + ":" + path
	}
	for _, d := range in.HostBins {
		if inSystemRO(d) && !slices.Contains(strings.Split(path, ":"), d) {
			path += ":" + d
		}
	}
	env := []string{
		"PATH=" + path, "HOME=" + tmp, "TMPDIR=" + tmp, "LANG=C.UTF-8",
		"GOCACHE=" + filepath.Join(in.CacheDir, "go-build"), "GOPATH=" + filepath.Join(in.CacheDir, "gopath"),
		"GOMODCACHE=" + filepath.Join(in.CacheDir, "gomod"),
		"npm_config_cache=" + filepath.Join(in.CacheDir, "npm"), "PIP_CACHE_DIR=" + filepath.Join(in.CacheDir, "pip"),
		"XDG_CACHE_HOME=" + filepath.Join(in.CacheDir, "xdg"), "CARGO_HOME=" + filepath.Join(in.CacheDir, "cargo"),
		// uv: its package cache and any Python it downloads live in the task cache and go with it
		"UV_CACHE_DIR=" + filepath.Join(in.CacheDir, "uv"), "UV_PYTHON_INSTALL_DIR=" + filepath.Join(in.CacheDir, "uv-python"),
		"UV_LINK_MODE=copy", "UV_PYTHON_PREFERENCE=system", "UV_NO_CONFIG=1",
		// Java asks neither HOME nor TMPDIR: it takes the account's home folder and /tmp, which are closed here.
		"JAVA_TOOL_OPTIONS=" + javaProperty("user.home", tmp) + " " + javaProperty("java.io.tmpdir", tmp) + " " +
			javaProperty("maven.repo.local", filepath.Join(in.CacheDir, "m2")),
		"GRADLE_USER_HOME=" + filepath.Join(in.CacheDir, "gradle"),
	}
	env = append(env, QuietEnv...) // no usage reporting or update checks from the tools a command starts
	for _, k := range sandboxPassEnv {
		for _, kv := range in.HostEnv {
			if strings.HasPrefix(kv, k+"=") {
				env = append(env, kv)
			}
		}
	}
	if !p.Net { // fail fast instead of waiting on a network that is not there
		env = append(env, "GOTOOLCHAIN=local", "GOPROXY=off")
	}
	if px := GoProxy(in.StoreDir, lastEnv(in.HostEnv, "GOPROXY"), p.Net); px != "" {
		env = append(env, "GOPROXY="+px)
	}
	keys := make([]string, 0, len(in.Env))
	for k := range in.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+in.Env[k])
	}
	p.Env = dedupeEnv(env)
	return p
}

func javaProperty(name, path string) string {
	if strings.ContainsAny(path, " \t'") {
		return `"-D` + name + "=" + path + `"`
	}
	return "-D" + name + "=" + path
}

// dedupeEnv keeps the last value of each variable, in first-seen order.
func dedupeEnv(env []string) []string {
	idx := map[string]int{}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if i, ok := idx[k]; ok {
			out[i] = kv
			continue
		}
		idx[k] = len(out)
		out = append(out, kv)
	}
	return out
}

// Note is the one line the fixer gets so it does not "fix" correct code
// that the sandbox blocked.
// confined is false on a kernel without Landlock where no private file tree can be built either. sockets is
// Policy.NoSockets: without it the command may well reach a service on the machine, so nothing is said about them.
func Note(mode string, net, confined, sockets bool) string {
	limits := "it can only change files in its job folder"
	if !confined {
		limits = "this node's system cannot limit which files it opens"
	} else if sockets {
		limits += " and cannot use services on the machine such as Docker"
	}
	switch {
	case mode == Off || mode == "" || runtime.GOOS != "linux": // only Linux confines files and network
		return ""
	case net:
		return "this command ran in the Outpost sandbox (" + mode + "): " + limits + "; the network was open"
	}
	return "this command ran in the Outpost sandbox (" + mode + "): " + limits + "; the network was OFF (no downloads, no outside connections)"
}

var sandboxDeniedRe = regexp.MustCompile(`(?i)permission denied|operation not permitted|network is unreachable|temporary failure in name resolution|no such host|cannot connect to the docker daemon|failed to connect to (?:the )?(?:docker|bus)|could not resolve|dial tcp|connection refused|read-only file system|name or service not known|cannot (?:fetch|download)`)

// LooksDenied is a best-effort guess from the output of a failed run.
func LooksDenied(exit int, stdout, stderr string) bool {
	return exit != 0 && sandboxDeniedRe.MatchString(stdout+"\n"+stderr)
}

// SignalText says how a command ended that has no exit code, which is all the person would see otherwise.
func SignalText(signal string) string {
	if signal == "killed" {
		return "the command was killed from outside, most often because the machine ran out of memory"
	}
	return "the command crashed or was stopped by a signal: " + signal
}

// networkCommandRe finds commands that need to download something. Used by the
// controller to turn the network on for those steps only. The names at the end count with any option after them (curl -s).
var networkCommandRe = regexp.MustCompile(`(?i)\b(` +
	`go` + cmdOptions + `(get|mod\s+download|mod\s+tidy|install|work\s+sync)|npm` + cmdOptions + `(i|install|ci|add|update)|pnpm` + cmdOptions + `(i|install|add)|yarn|` +
	`pip3?` + cmdOptions + `(install|download)|uv` + cmdOptions + `(pip|sync|add|venv|run|python)|python3?\s+-m\s+pip|poetry` + cmdOptions + `install|` +
	`cargo(\s+\+\S+)?` + cmdOptions + `(fetch|build|install|add)|git` + cmdOptions + `(clone|fetch|pull|ls-remote|submodule\s+update)|` +
	`bundle\s+install|composer` + cmdOptions + `install|gradle|dotnet\s+restore)\b|` +
	`\b(npx|curl|wget|mvn|apt|apt-get)\s|\b(gradlew|mvnw)(\s|$)`)

// cmdOptions are options between a program and its subcommand, each with or without a value: npm --prefix web ci, git -C sub fetch.
const cmdOptions = `(?:\s+-[^\s;&|]+(?:\s+(?:"[^"]*"|'[^']*'|[^\s;&|"'-][^\s;&|]*))?)*\s+`

func NeedsNetwork(argv []string) bool {
	return networkCommandRe.MatchString(strings.Join(argv, " "))
}

// ExecNetwork is the ExecSpec.Network value (in package main) for a command the controller builds.
func ExecNetwork(argv []string) string {
	if NeedsNetwork(argv) {
		return "allow"
	}
	return ""
}

// Unavailable means the requested sandbox cannot be set up on this machine.
// The node reports it as the job's error instead of running unconfined.
type Unavailable struct{ Message string }

func (e *Unavailable) Error() string { return e.Message }

func unavailable(format string, a ...any) *Unavailable {
	return &Unavailable{Message: fmt.Sprintf(format, a...)}
}

// GoLists is the folder of the package store with the lists of the versions it holds.
const GoLists = "go-lists"

// GoProxy puts the node's clean package store in front of the Go module
// proxy list: modules it holds come from disk (the go command still checks
// each one against go.sum and the checksum database), the rest from host (or
// the default proxy). Without the network only the store is used. "" when
// there is no store.
//
// The go command takes the list of a module's versions from the first proxy that has one, so with the network the store
// shows none: "go get x@latest" would settle for whatever version the store happens to hold. Without the network
// that is the best there is, and the lists are shown.
func GoProxy(storeDir, host string, network bool) string {
	if storeDir == "" {
		return ""
	}
	u := FileURL(filepath.Join(storeDir, "go"))
	if !network || host == "off" {
		return u + "," + FileURL(filepath.Join(storeDir, GoLists))
	}
	if host == "" {
		host = "https://proxy.golang.org,direct"
	}
	return u + "," + host
}

// FileURL is the file:// form of an absolute path, as GOPROXY wants it.
func FileURL(p string) string {
	s := filepath.ToSlash(p)
	if !strings.HasPrefix(s, "/") {
		s = "/" + s // Windows: file:///C:/...
	}
	return "file://" + s
}

func lastEnv(env []string, k string) string {
	v := ""
	for _, kv := range env {
		if rest, ok := strings.CutPrefix(kv, k+"="); ok {
			v = rest
		}
	}
	return v
}
