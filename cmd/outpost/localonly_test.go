package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"outpost/internal/netguard"
)

// outboundReviewed lists every file that opens its own network connection or starts a network
// program, outside http.DefaultTransport (which internal/netguard guards for local-only mode).
// A new match fails the test until someone decides whether local-only mode must cover it and adds it here.
var outboundReviewed = map[string]string{
	"cmd/outpost/chat_run.go":          "dials a node's peer port from the controller (own network)",
	"cmd/outpost/cli.go":               "talks to the controller the user names (own network)",
	"cmd/outpost/cli_launch.go":        "reads the certificate of the controller the user names (own network); the coding tool it starts runs on the user's own machine, outside Outpost",
	"cmd/outpost/clustercheck.go":      "dials a node's peer port from the controller (own network)",
	"cmd/outpost/job_files.go":         "dials a node's peer port from the controller (own network)",
	"cmd/outpost/connectors_oauth.go":  "OAuth sign-in for connectors: its dialer is wrapped with netguard.DialContext, so local-only mode refuses outside sign-in services",
	"cmd/outpost/doctor.go":            "checks the controller the user names (own network)",
	"cmd/outpost/sealed_box.go":        "inside a sealed Hermes or OpenClaw, which has no network: only its own loopback and the controller's sockets",
	"cmd/outpost/sealed_run.go":        "a sealed app's way to the internet: gate.Public refuses every address in local-only mode, and serveNet ends open connections",
	"cmd/outpost/messaging_discord.go": "Discord's gateway: dialled with msgHTTP, which uses http.DefaultTransport",
	"cmd/outpost/node_move.go":         "repin --controller: one pinned TLS handshake with the controller the user names (own network)",
	"cmd/outpost/node.go":              "node to controller link, pinned to the controller; strict sandbox network off via localOnlyNet",
	"cmd/outpost/node_engine.go":       "a model server the node's owner attached, this machine unless --allow-remote: dialer wrapped with netguard.DialContext",
	"cmd/outpost/node_llama.go":        "talks to the node's own llama-server (127.0.0.1)",
	"cmd/outpost/node_mcp.go":          "package downloads for connector programs run in a sealed space whose only way out is internal/gate, refused in local-only mode",
	"cmd/outpost/node_pylibs.go":       "uv download of the Excel and Word packages: refused in local-only mode (netguard.On)",
	"cmd/outpost/node_vllm.go":         "uv install of vLLM: refused in local-only mode (netguard.On); vllm serve runs with the quiet environment",
	"cmd/outpost/diagnostics.go":       "asks git and ssh for their version only",
	"cmd/outpost/toolchain.go":         "asks the installed tools for their version only",
	"cmd/outpost/share_mount.go":       "`outpost share mount`, run by hand with sudo: installs the mount helper and mounts a server the person names (own network)",
	"cmd/outpost/node_rpc.go":          "memory pooling between nodes on the local network",
	"cmd/outpost/node_toolinstall.go":  "apt-get download: refused in local-only mode",
	"cmd/outpost/projects_git.go":      "git remote: host checked with netguard.CheckHost",
	"cmd/outpost/ssh_servers.go":       "SSH to servers an admin saved: dialer wrapped with netguard.DialContext",
	"cmd/outpost/http_apis.go":         "web APIs an admin saved: every dial goes through netguard.DialContext (apiDial)",
	"cmd/outpost/weblookup.go":         "web look-ups: dialer wrapped with netguard.DialContext",
	"cmd/outpost/wol.go":               "Wake-on-LAN broadcast on the local network",
	"internal/gate/gate.go":            "sites of a program in a sealed space: public names and addresses refused in local-only mode, checked on the address dialled",
	"transfer/link.go":                 "link test between cluster nodes, pinned peers on the local network",
	"transfer/stream.go":               "peer-to-peer model transfer, pinned peers on the local network",
	"transfer/transfer.go":             "peer-to-peer model transfer, pinned peers on the local network",

	// after a blank line, so that its long name does not realign the table
	"cmd/outpost/cli_launch_openclaw.go": "the person's own command line: looks whether OpenClaw's gateway answers on 127.0.0.1",
}

// netPrograms are programs that reach the network when they are started.
const netPrograms = `git|apt-get|apt|dnf|curl|wget|pip|pip3|uv|npm|npx|go|winget|brew|ssh|scp|rsync|docker`

func TestOutboundClientsReviewed(t *testing.T) {
	root := filepath.Join("..", "..")
	re := regexp.MustCompile(`http\.Transport\{|new\(http\.Transport\)|\*http\.Transport\)\.Clone\(\)|net\.Dialer\b|ssh\.(Dial|NewClientConn)\(|net\.Dial[A-Za-z]*\(|tls\.Dial[A-Za-z]*\(|websocket\.Dial\(|exec\.(Command\(|CommandContext\([^,]*,)\s*"(` + netPrograms + `)"`)
	// A program held in a variable, in a file that names one of the network programs. The second pattern alone would
	// match lists of tool names, the first one every program start.
	varStart := regexp.MustCompile(`exec\.(Command\(|CommandContext\([^,]*,)\s*[a-zA-Z]`)
	named := regexp.MustCompile(`"(` + netPrograms + `)"`)
	found := map[string]bool{}
	for _, dir := range []string{"cmd", "internal", "transfer"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, "internal/netguard/") {
				return nil
			}
			if b, _ := os.ReadFile(p); re.Match(b) || varStart.Match(b) && named.Match(b) {
				found[rel] = true
			}
			return nil
		})
	}
	for f := range found {
		if _, ok := outboundReviewed[f]; !ok {
			t.Errorf("%s opens its own network connection or runs a network program: decide how local-only mode covers it (internal/netguard) and list it in outboundReviewed", f)
		}
	}
	for f := range outboundReviewed {
		if !found[f] {
			t.Errorf("%s is listed in outboundReviewed but no longer matches; remove it", f)
		}
	}
}

func TestGitRemoteHost(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/a/b.git": "github.com", "ssh://git@example.local:2222/a.git": "example.local",
		"git@github.com:a/b.git": "github.com", "/srv/git/repo": "", "file:///srv/x": "",
	} {
		if got := gitRemoteHost(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestLocalOnlySettingsPush(t *testing.T) {
	defer netguard.SetOn(false)
	c := &Controller{settings: defaultSettings(), nodes: map[string]*NodeRec{"a": {ID: "a"}}}
	c.mu.Lock()
	if c.nodeSettingsLocked(c.nodes["a"]).LocalOnly {
		t.Error("on by default")
	}
	c.settings.LocalOnly = true
	if !c.nodeSettingsLocked(c.nodes["a"]).LocalOnly {
		t.Error("node not told")
	}
	c.mu.Unlock()
	b, _ := json.Marshal(NodeSettings{LocalOnly: true})
	n := storageNode(t)
	var s NodeSettings
	_ = json.Unmarshal(b, &s)
	n.applySettings(s)
	if !netguard.On() {
		t.Error("node guard not on")
	}
	n.applySettings(NodeSettings{})
	if netguard.On() {
		t.Error("node guard not off")
	}
}

func TestConfigImportCarriesLocalOnly(t *testing.T) {
	defer netguard.SetOn(false)
	c := &Controller{settings: defaultSettings(), dataDir: t.TempDir(), nodes: map[string]*NodeRec{}}
	if _, _, _, err := c.applyConfigImport(&configExport{Format: configExportFormat, Settings: map[string]any{"local_only": true}}, ""); err != nil {
		t.Fatal(err)
	}
	if !c.settings.LocalOnly || !netguard.On() {
		t.Errorf("import did not apply the switch: settings=%v guard=%v", c.settings.LocalOnly, netguard.On())
	}
}
