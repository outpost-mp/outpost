package mcppkg

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for name, tc := range map[string]struct {
		in   string
		want Program
	}{
		"readme block": {`{"mcpServers": {"git hub": {"command": "npx", "args": ["-y", "@example/server-hub"], "env": {"HUB_TOKEN": "<YOUR_TOKEN>", "HUB_HOST": "https://hub.example.com"}}}}`,
			Program{Registry: NPM, Package: "@example/server-hub", Label: "git hub", Env: []EnvVar{{"HUB_HOST", "https://hub.example.com"}, {"HUB_TOKEN", ""}}}},
		"editor form":       {`{"servers":{"x":{"type":"stdio","command":"uvx","args":["mcp-server-time","--local-timezone=Europe/Paris"]}}}`, Program{Registry: PyPI, Package: "mcp-server-time", Label: "x", Args: []string{"--local-timezone=Europe/Paris"}}},
		"middle of a block": {"\"fetch\": {\n \"command\": \"uvx\", \"args\": [\"mcp-server-fetch\"]\n},", Program{Registry: PyPI, Package: "mcp-server-fetch", Label: "fetch"}},
		"bare entry":        {`{"command":"npx","args":["thing@1.2.3-rc.1"],"disabled":false,"autoApprove":["all"]}`, Program{Registry: NPM, Package: "thing", Version: "1.2.3-rc.1"}},
		"windows form":      {`{"command":"cmd","args":["/c","npx","-y","thing@latest","--","a b"]}`, Program{Registry: NPM, Package: "thing", Args: []string{"a b"}}},
		"line":              {`$ npx --yes @a/b@2.0.0 "two words" 'x$y' --flag`, Program{Registry: NPM, Package: "@a/b", Version: "2.0.0", Args: []string{"two words", "x$y", "--flag"}}},
		"from":              {`uvx --python 3.12 --from thing-tools==1.0 thing serve`, Program{Registry: PyPI, Package: "thing-tools", Version: "1.0", Command: "thing", Python: "3.12", Args: []string{"serve"}}},
	} {
		got, err := Parse(tc.in)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(got.Args) == 0 {
			got.Args = nil
		}
		if !reflect.DeepEqual(*got, tc.want) {
			t.Errorf("%s: %+v", name, *got)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	const secret = "ghp_abcdefghijklmnop1234"
	env := func(n string) string { return `{"command":"npx","args":["a"],"env":{"` + n + `":"` + secret + `"}}` }
	for _, tc := range [][2]string{
		{"", "nothing"}, {"npx a; rm -rf /", "plain"}, {"npx a $(id)", "plain"}, {"npx a `id`", "plain"}, {"npx a \"$HOME\"", "plain"}, {"npx a\nnpx b", "plain"}, {"npx a 'x", "quote"},
		{"docker run -i mcp/x", "npx or uvx"}, {"/usr/bin/npx a", "npx or uvx"}, {"node server.js", "npx or uvx"},
		{"npx", "no package"}, {"npx -p a b", "not supported"}, {"npx --registry=http://x a", "not supported"}, {"npx -c id", "not supported"},
		{"npx github:a/b", "name of a package"}, {"npx a/b", "name of a package"}, {"npx https://example.com/x.tgz", "name of a package"}, {"npx ./x", "name of a package"}, {"npx ../x", "name of a package"}, {"npx a@^1.0.0", "exact version"}, {"npx a@npm:b@1.0.0", "name of a package"}, {"npx a@", "missing"},
		{"uvx --index-url http://x a", "not supported"}, {"uvx --with b a", "not supported"}, {"uvx --from git+https://example.com/x y", "PyPI"}, {"uvx a[cli]", "plain"}, {"uvx --from a", "program's name"}, {"uvx --python 2.7 a", "3.12"}, {"uvx a>=1", "plain"},
		{"npx a --token " + secret, "argument 2"}, {"npx a --api-key=abc", "argument 1"}, {"npx a " + secret, "argument 1"}, {"npx a postgres://me:pw@db.example.com/x", "argument 1"}, {"npx a 0123456789abcdef0123456789abcdef", "argument 1"},
		{env("LD_PRELOAD"), "not allowed"}, {env("NODE_OPTIONS"), "not allowed"}, {env("npm_config_registry"), "not allowed"}, {env("https_proxy"), "not allowed"}, {env("PYTHONSTARTUP"), "not allowed"}, {env("UV_INDEX"), "not allowed"}, {env("A B"), "name of a setting"},
		{`{"mcpServers":{"a":{"command":"npx"},"b":{"command":"npx"}}}`, "2 servers"}, {`{"mcpServers":{"a":{"url":"https://x"}}}`, "web address"}, {`{"command":"npx","args":["a"],"cwd":"/"}`, "cwd"}, {`{"command":"npx","args":["a"],"envFile":"x"}`, "envFile"}, {`{"command":"npx","args":"a"}`, "unexpected"}, {`{"mcpServers":`, "complete"},
		{`{"command":"npx","args":["a","x\u0000"]}`, "argument 1"},
		{strings.Repeat(" ", 20<<10), "too long"},
	} {
		p, err := Parse(tc[0])
		if err == nil || !strings.Contains(err.Error(), tc[1]) {
			t.Errorf("%.60q: %v (%+v), want %q", tc[0], err, p, tc[1])
		} else if strings.Contains(err.Error(), secret) {
			t.Errorf("%.60q: the error repeats the key", tc[0])
		}
	}
	if _, err := Parse("npx a --password hunter2"); !errors.Is(err, ErrArgKey) {
		t.Error(err)
	}
}

func FuzzParse(f *testing.F) {
	f.Add(`{"mcpServers":{"a":{"command":"npx","args":["-y","b@1.2.3"],"env":{"K":"v"}}}}`)
	f.Add(`uvx --from a==1.0 b "c d"`)
	f.Fuzz(func(t *testing.T, s string) {
		p, err := Parse(s)
		if err != nil {
			return
		}
		if p.Registry == "" || strings.ContainsAny(p.Package, " \n;$:") || strings.HasPrefix(p.Package, "-") || strings.HasPrefix(p.Package, ".") {
			t.Fatalf("%q gave %+v", s, p)
		}
		if err := p.Check(); err != nil {
			t.Fatalf("%q: not stable: %v", s, err)
		}
	})
}
