//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"outpost/internal/platform"
	"outpost/internal/sandbox"
)

// Test builds only (go build -tags e2e): point Hugging Face at a local stand-in.
func init() {
	// Clone from a folder on this machine (testing/e2e/taskbranches.py): the rig reaches no git server.
	allowLocalGit = os.Getenv("OUTPOST_TEST_LOCAL_GIT") != ""
	if v := os.Getenv("OUTPOST_TEST_HF"); v != "" {
		setHFBase(v)
	}
	// Point DuckDuckGo at a local stand-in (research mode and chat web search tests).
	if v := os.Getenv("OUTPOST_TEST_DDG"); v != "" {
		ddgURL, searchAllowPrivate = v, true
	}
	// Trust a clock that was set after this long instead of ten minutes (testing/clock_drill.py).
	if v, err := time.ParseDuration(os.Getenv("OUTPOST_TEST_CLOCK_STEADY")); err == nil && v > 0 {
		clockSteadyFor = v
	}
	// Show API clients a sign of life this often instead of after 4 minutes and every 15 seconds (testing/e2e/clientlibs.py).
	if v, err := time.ParseDuration(os.Getenv("OUTPOST_TEST_API_SIGN")); err == nil && v > 0 {
		apiQuietMax, apiHoldAfter = v, v
	}
	// Look at the nodes on loan to tasks this often, and put a model back after the node was left alone for this long,
	// and try a failed put-back again after this long, instead of 30 seconds, ten minutes and five minutes
	// (testing/cluster_drill.py): "2s,6s,10s". The second one also stands for the 30 minutes of a model that only API
	// requests borrowed a node for (borrowQuiet).
	if f := strings.Split(os.Getenv("OUTPOST_TEST_LOAN"), ","); len(f) == 3 {
		for i, to := range []*time.Duration{&loanTick, &loanQuiet, &loanRetry} {
			if d, err := time.ParseDuration(f[i]); err == nil && d > 0 {
				*to = d
			}
		}
		borrowQuiet = loanQuiet
	}
	// A file with how long until the owner counts as away, and a question nobody saw is notified, instead of ten and two
	// minutes: "6s,3s" (testing/e2e/catchup.py writes it and removes it again).
	if path := os.Getenv("OUTPOST_TEST_AWAY"); path != "" {
		awayTimes = func() (time.Duration, time.Duration) {
			b, err := os.ReadFile(path)
			if err != nil {
				return awayAfter, noticeAfter
			}
			a, n, _ := strings.Cut(strings.TrimSpace(string(b)), ",")
			away, err := time.ParseDuration(a)
			notice, err2 := time.ParseDuration(n)
			if err != nil || err2 != nil {
				return awayAfter, noticeAfter
			}
			return away, notice
		}
	}
	// Report this memory bandwidth (GB/s) instead of measuring, to see slow and fast nodes in the UI.
	if v, err := strconv.ParseFloat(os.Getenv("OUTPOST_TEST_MEMBW"), 64); err == nil && v > 0 {
		memBWFixed = v
	}
}

// OUTPOST_TEST_MCP is a folder that stands in for npm and PyPI (testing/e2e/mcpprogram.py makes it): urls.json
// maps registry addresses to answers, and look/ and install/ hold what npm or uv would leave. The programs
// themselves run in a real sealed space, only without a control group and next to the controller.
func (n *Node) mcpTestBuild() {
	dir := os.Getenv("OUTPOST_TEST_MCP")
	if dir == "" {
		return
	}
	n.mcp.start = sandbox.StartUnlimited
	n.mcp.fetch = func(q MCPInstall, out string) error {
		from := "look"
		if q.Lock != nil {
			from = "install"
		}
		time.Sleep(300 * time.Millisecond)
		return os.CopyFS(out, os.DirFS(filepath.Join(dir, from)))
	}
}

// OUTPOST_TEST_POWER is a file that stands in for this machine's battery and heat (testing/e2e/laptop.py writes it):
// platform.Power as JSON. Without the file the machine is no laptop.
func (n *Node) powerTestBuild() {
	path := os.Getenv("OUTPOST_TEST_POWER")
	if path == "" {
		return
	}
	n.rest.read = func() (p platform.Power) {
		b, err := os.ReadFile(path)
		if err != nil {
			return p
		}
		p.Unknown = json.Unmarshal(b, &p) != nil // half written
		return p
	}
}

func (c *Controller) mcpTestBuild() {
	dir := os.Getenv("OUTPOST_TEST_MCP")
	if dir == "" {
		return
	}
	c.mcp.fetch = func(_ context.Context, url string, _ int64) ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(dir, "urls.json"))
		if err != nil {
			return nil, err
		}
		var all map[string]json.RawMessage
		if err := json.Unmarshal(b, &all); err != nil {
			return nil, err
		}
		if all[url] == nil {
			return nil, errors.New("the stand-in has no " + url)
		}
		return all[url], nil
	}
}
