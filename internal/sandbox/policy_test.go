package sandbox

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestEffectiveSandbox(t *testing.T) {
	cases := []struct{ g, n, want string }{
		{"", "", "basic"}, {"strict", "", "strict"}, {"strict", "off", "off"}, {"bogus", "", "basic"}, {"off", "strict", "strict"}, {" STRICT ", "", "strict"},
	}
	for _, c := range cases {
		if got := Effective(c.g, c.n); got != c.want {
			t.Errorf("Effective(%q,%q)=%q want %q", c.g, c.n, got, c.want)
		}
	}
}

func TestBuildSandboxPolicy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux policy with Unix paths; on Windows only the job object applies")
	}
	in := Input{Mode: Strict, Dir: "/data/work/ws1", ToolDir: "/data/toolchains", CacheDir: "/data/sandbox-cache",
		GoBin:   "/data/toolchains/go/bin",
		HostEnv: []string{"PATH=/x", "ANTHROPIC_API_KEY=secret", "HTTPS_PROXY=http://p:3128", "HOME=/root", "GOFLAGS=-v"},
		Argv:    []string{"go", "test"}, Env: map[string]string{"FOO": "1", "GOFLAGS": "-race"}}
	p := Build(in)
	env := strings.Join(p.Env, "\n")
	if strings.Contains(env, "secret") || strings.Contains(env, "/root") {
		t.Fatalf("host secrets leaked into the job env:\n%s", env)
	}
	for _, want := range []string{"HTTPS_PROXY=http://p:3128", "FOO=1", "GOFLAGS=-race", "HOME=/data/work/ws1.tmp", "GOPROXY=off", "PATH=/data/toolchains/go/bin:"} {
		if !strings.Contains(env, want) {
			t.Errorf("env missing %q:\n%s", want, env)
		}
	}
	if strings.Count(env, "GOFLAGS=") != 1 {
		t.Errorf("GOFLAGS duplicated:\n%s", env)
	}
	if p.Net || !p.Seccomp {
		t.Errorf("strict without network opt-in: net=%v seccomp=%v", p.Net, p.Seccomp)
	}
	for _, rw := range p.RW {
		if rw == "/etc" || rw == "/" || rw == "/data" {
			t.Errorf("too broad a writable path: %s", rw)
		}
	}
	for _, ro := range p.RO {
		if ro == "/etc" || ro == "/" || ro == "/home" || ro == "/root" || ro == "/var" {
			t.Errorf("too broad a readable path: %s", ro)
		}
	}
	in.Network = "allow"
	if p2 := Build(in); !p2.Net || strings.Contains(strings.Join(p2.Env, " "), "GOPROXY=off") {
		t.Errorf("network allow not honoured: %+v", p2.Env)
	}
	in.Mode, in.Network = Basic, ""
	if p3 := Build(in); !p3.Net || p3.Seccomp {
		t.Errorf("basic should keep the network and skip seccomp")
	}
	// "deny" closes the network in every mode, even where a command asked for it
	for _, m := range []string{Basic, Strict} {
		in.Mode, in.Network = m, "deny"
		if pd := Build(in); pd.Net || !strings.Contains(strings.Join(pd.Env, " "), "GOPROXY=off") {
			t.Errorf("deny in %s mode kept the network: net=%v", m, pd.Net)
		}
	}
}

func TestSandboxPolicyRoundTrip(t *testing.T) {
	p := &Policy{Mode: "basic", Dir: "/w", Argv: []string{"ls"}, Env: []string{"A=1"}, RO: []string{"/usr"}}
	b, err := p.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for cut := range b {
		if _, err := DecodePolicy(b[:cut]); err == nil {
			t.Fatalf("a policy cut to %q was accepted", b[:cut])
		}
	}
	q, err := DecodePolicy(b)
	if err != nil || q.Dir != "/w" || q.Argv[0] != "ls" || q.RO[0] != "/usr" {
		t.Fatalf("round trip: %+v %v", q, err)
	}
	if _, err := DecodePolicy([]byte("!!")); err == nil {
		t.Error("garbage accepted")
	}
}

func TestNeedsNetwork(t *testing.T) {
	yes := []string{"go mod download", "cd x && npm ci", "pip install -r requirements.txt", "python3 -m venv .venv && .venv/bin/pip install -r requirements.txt", "uv pip install pytest", "uv venv && uv pip install -r requirements.txt", "git clone https://x/y", "sh -c go get example.com/x",
		"curl https://x/y", "curl -fsSL https://x/y -o y", "npx vite build", "npx --yes create-thing", "mvn test", "mvn -q test", "gradle build", "wget https://x/y", "wget -q https://x/y", "apt install -y jq", "sudo apt -y install jq", "apt-get -qq update", "./mvnw", "./mvnw -q test",
		"./gradlew", "cd app && ./gradlew test",
		"npm --prefix web ci", "npm --silent install", "git -C sub fetch", `git -C "my dir" pull`, "git -c a.b=c clone x", "git submodule update --init", "go -C sub mod download", "pip --no-cache-dir install x", "cargo +nightly build", "pnpm -C web install"}
	no := []string{"go test ./...", "go build ./...", "pytest -q", "ls", "make test", "./curl-test.sh", "python3 curl.py", "cat gradlew.txt", "ls gradlew-files", "cat docs/npx.md", "cat mvnw.cmd", "./wget-test.sh", "ls apt-cache.txt", "python3 adapt.py x",
		"npm --prefix web test", "git -C sub status", "git -C sub log --grep fetch", "npm test -- install", "git -C sub status; ls pull"}
	for _, c := range yes {
		if !NeedsNetwork([]string{c}) {
			t.Errorf("%q should need network", c)
		}
	}
	for _, c := range no {
		if NeedsNetwork([]string{c}) {
			t.Errorf("%q should not need network", c)
		}
	}
	if ExecNetwork([]string{"go test"}) != "" || ExecNetwork([]string{"npm install"}) != "allow" {
		t.Error("ExecNetwork")
	}
}

func TestSandboxNotes(t *testing.T) {
	if Note(Off, true, true, true) != "" {
		t.Error("off has no note")
	}
	if runtime.GOOS == "linux" && !strings.Contains(Note(Strict, false, true, true), "network was OFF") { // only Linux confines the network
		t.Error("strict note should say the network was off")
	}
	const files = "only change files in its job folder"
	for _, net := range []bool{true, false} {
		if n := Note(Basic, net, false, true); runtime.GOOS == "linux" && (strings.Contains(n, files) || strings.Contains(n, "Docker") || !strings.Contains(Note(Basic, net, true, false), files)) {
			t.Errorf("the note promises what nothing enforces, or no longer says it where it holds: %s", n)
		}
		if runtime.GOOS == "linux" && (strings.Contains(Note(Basic, net, true, false), "Docker") || !strings.Contains(Note(Basic, net, true, true), "Docker")) {
			t.Error("the note says that local services are out of reach when they are not, or the other way round")
		}
	}
	if !LooksDenied(1, "", "dial tcp: lookup proxy.golang.org: no such host") || LooksDenied(0, "permission denied", "") || LooksDenied(1, "FAIL TestX", "") {
		t.Error("LooksDenied")
	}
}

func TestGoProxyFromStore(t *testing.T) {
	store := filepath.Join(t.TempDir(), "package-store")
	in := Input{Mode: Basic, Dir: t.TempDir(), CacheDir: t.TempDir(), StoreDir: store, HostEnv: []string{"GOPROXY=https://proxy.example"}}
	p := Build(in)
	want := "GOPROXY=" + FileURL(filepath.Join(store, "go")) + ",https://proxy.example"
	if v := lastEnv(p.Env, "GOPROXY"); "GOPROXY="+v != want {
		t.Errorf("basic: GOPROXY=%s, want %s", v, want)
	}
	if !slices.Contains(p.RO, store) {
		t.Error("the store must be readable (and only readable) in the sandbox")
	}
	in.Mode = Strict
	if v := lastEnv(Build(in).Env, "GOPROXY"); v != FileURL(filepath.Join(store, "go"))+","+FileURL(filepath.Join(store, GoLists)) {
		t.Errorf("strict without network: GOPROXY=%s, want the store only", v)
	}
	in.StoreDir = ""
	if v := lastEnv(Build(in).Env, "GOPROXY"); v != "off" {
		t.Errorf("strict without a store: GOPROXY=%s", v)
	}
	if u := FileURL(`C:\data\go`); runtime.GOOS == "windows" && u != "file:///C:/data/go" {
		t.Errorf("FileURL = %s", u)
	}
}

// A helper binary (the node's own executable) passed in ExtraRO lands in the read list as a file.
func TestExtraROTakesAFile(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "outpost")
	p := Build(Input{Mode: Strict, Dir: "/data/work/ws1", ExtraRO: []string{exe}, Argv: []string{exe, "browse-driver"}})
	if !slices.Contains(p.RO, exe) {
		t.Fatalf("RO %v does not hold %s", p.RO, exe)
	}
}

func TestPolicyDevIsNarrow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux policy with Unix paths; on Windows only the job object applies")
	}
	p := Build(Input{Mode: Basic, Dir: "/w", CacheDir: "/c", ExtraRW: []string{"/dev/dri", "/", "/dev/", "dev", ""}})
	has := map[string]bool{}
	for _, rw := range p.RW {
		has[rw] = true
	}
	if has["/dev"] || has["/dev/"] || has["/"] || has["dev"] || has["."] {
		t.Fatal("the whole of /dev is writable")
	}
	for _, want := range []string{"/dev/null", "/dev/urandom", "/dev/shm", "/dev/dri"} {
		if !has[want] {
			t.Errorf("missing %s in %v", want, p.RW)
		}
	}
	if has["/dev/pts"] {
		t.Error("the account's open terminals are shared with commands")
	}
}

func TestToolBinsAndUVCacheInTaskCache(t *testing.T) {
	cache := t.TempDir()
	p := Build(Input{Mode: Basic, Dir: t.TempDir(), CacheDir: cache, ToolBins: []string{"/data/toolchains/uv/bin"}})
	env := strings.Join(p.Env, "\n")
	for _, want := range []string{"PATH=/data/toolchains/uv/bin:", "UV_CACHE_DIR=" + filepath.Join(cache, "uv"), "UV_PYTHON_INSTALL_DIR=" + filepath.Join(cache, "uv-python")} {
		if !strings.Contains(env, want) {
			t.Errorf("env lacks %q", want)
		}
	}
}

// A tool the node found through its own PATH is found by a sandboxed command too, after the usual folders, but only
// when the sandbox lets it be read anyway.
func TestHostToolFoldersOnPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix paths; Windows does not use this PATH")
	}
	p := Build(Input{Mode: Basic, Dir: "/w", GoBin: "/t/go/bin", HostBins: []string{"/usr/local/go/bin", "/usr/bin", "/home/me/bin", "/usr/../home/me", "/opt/x:/home/me", "/opt/node/bin"}})
	want := "PATH=/t/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/go/bin:/opt/node/bin"
	if p.Env[0] != want {
		t.Errorf("got  %s\nwant %s", p.Env[0], want)
	}
}
