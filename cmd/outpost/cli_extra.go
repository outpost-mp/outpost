package main

// `outpost models catalog`, `models add SOURCE [--wait]`, `nodes bench NODE [--wait]` and `outpost projects
// [list | get ID --files DIR]`.

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"
)

func cliModelCatalog(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("models catalog", flag.ContinueOnError)
	coding := fs.Bool("coding", false, "only good local coding models")
	_, c, code := cliStart("models catalog", "[--coding] [--json]", fs, &cc, args, 0, 0, out, errOut)
	if c == nil {
		return code
	}
	var v struct {
		Catalog []CatalogEntry       `json:"catalog"`
		Fits    map[string][]NodeFit `json:"catalog_fits"`
		Models  []cliModel           `json:"models"`
	}
	if _, err := c.getJSON("/api/models", &v); err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	have := map[string]bool{}
	for _, m := range v.Models {
		have[m.Name] = true
	}
	var list []CatalogEntry
	for _, e := range v.Catalog {
		if !*coding || e.Coding {
			list = append(list, e)
		}
	}
	if cc.asJSON {
		fmt.Fprintln(out, string(cliJSON(list)))
		return cliOK
	}
	rows := [][]string{{"ID", "SIZE", "MIN RAM", "IN LIBRARY", "FITS ON"}}
	for _, e := range list {
		var fits []string
		for _, f := range v.Fits[e.ID] {
			if f.Fit != "" && f.Fit != fitNo {
				fits = append(fits, f.Name+" ("+f.Fit+")")
			}
		}
		sort.Strings(fits)
		where := "-"
		if len(fits) > 0 {
			where = strings.Join(fits, ", ")
		}
		lib := "no"
		if have[e.ID] {
			lib = "yes"
		}
		rows = append(rows, []string{e.ID, cliSize(uint64(max(e.Bytes, 0))), fmt.Sprintf("%d GB", e.MinRAMGB), lib, where})
	}
	cliTable(out, rows)
	return cliOK
}

// cliModelAdd adds a model to the library: a catalog ID, a direct https link to a .gguf file, or a Hugging Face
// repo with --file (llama.cpp) or --vllm (a folder model for nodes with vLLM).
func cliModelAdd(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("models add", flag.ContinueOnError)
	var files multiFlag
	fs.Var(&files, "file", "with a Hugging Face repo: a .gguf file in it (repeat for split files)")
	mmproj := fs.String("mmproj", "", "with a Hugging Face repo: its vision projector .gguf file")
	vllm := fs.Bool("vllm", false, "the repo is a folder model for vLLM")
	name := fs.String("name", "", "the name in the library (default: from the file or repo)")
	sha := fs.String("sha256", "", "with a link to one file: its expected SHA-256")
	store := fs.Bool("store", false, "keep a copy on the controller and copy it to nodes (default: nodes download it themselves; links are always stored)")
	local := fs.Bool("allow-local", false, "with a link: the address may be on your local network")
	wait := fs.Bool("wait", false, "wait until it is ready")
	timeout := fs.Duration("timeout", 2*time.Hour, "with --wait: stop waiting after this long")
	pos, c, code := cliStart("models add", "CATALOG_ID | https://.../model.gguf | OWNER/REPO --file F.gguf | OWNER/REPO --vllm  [--name N] [--wait]", fs, &cc, args, 1, 1, out, errOut)
	if c == nil {
		return code
	}
	src := strings.TrimSpace(pos[0])
	req := map[string]any{"name": *name}
	if *store {
		req["storage"] = "controller"
	}
	switch {
	case strings.HasPrefix(src, "https://huggingface.co/") && (*vllm || len(files) > 0):
		src = strings.Trim(strings.TrimPrefix(src, "https://huggingface.co/"), "/")
		fallthrough
	case hfRepoRe.MatchString(src) && (*vllm || len(files) > 0):
		req["repo"] = src
		if *vllm {
			req["format"] = modelFormatHF
		} else {
			req["files"], req["mmproj"] = []string(files), *mmproj
		}
	case strings.HasPrefix(src, "https://") || strings.HasPrefix(src, "http://"):
		req["url"], req["sha256"], req["allow_local"] = src, *sha, *local
	case hfRepoRe.MatchString(src):
		fmt.Fprintln(errOut, "error: for a Hugging Face repo, name the .gguf file(s) with --file, or pass --vllm for a vLLM folder model")
		return 2
	default:
		req["catalog_id"] = src
	}
	if *sha != "" && req["url"] == nil {
		fmt.Fprintln(errOut, "error: --sha256 is checked only for a https link to one file, so nothing was sent. Leave it out, or give the file's link")
		return 2
	}
	body, _ := json.Marshal(req)
	b, status, err := c.do("POST", "/api/models", strings.NewReader(string(body)), "application/json")
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if status/100 != 2 {
		fmt.Fprintln(errOut, "error:", apiError(status, b))
		if status == 401 || status == 403 {
			return cliConnError
		}
		if status == 400 && req["catalog_id"] != nil {
			fmt.Fprintln(errOut, "see outpost models catalog for the IDs")
		}
		if req["url"] != nil && !*local && strings.Contains(string(b), "local network") {
			fmt.Fprintln(errOut, "here that is --allow-local")
		}
		return cliFailed
	}
	var m cliModel
	_ = json.Unmarshal(b, &m)
	fmt.Fprintf(errOut, "adding %s\n", m.Name)
	if !*wait {
		fmt.Fprintln(out, m.Name)
		return cliOK
	}
	return c.waitModel(m.Name, *timeout, 3*time.Second, out, errOut)
}

// cliPauseWait is how long waitModel gives a paused download to go on by itself; a variable so a test can lower it.
var cliPauseWait = time.Minute

// waitModel polls the library until the model is ready or failed, showing download progress now and then.
func (c *cliClient) waitModel(name string, timeout, poll time.Duration, out, errOut io.Writer) int {
	deadline := time.Now().Add(timeout)
	lastPct, lastStatus := -1, ""
	var lost cliLost
	defer cliStopNote(errOut, fmt.Sprintf("stopped waiting; the download of %s goes on: outpost models shows it", name))()
	var paused time.Time // since when
	for {
		models, _, err := c.models()
		if err != nil {
			if stop, _ := lost.giveUp(); stop || time.Now().Add(poll).After(deadline) {
				fmt.Fprintln(errOut, "error:", explainErr(err))
				return cliConnError
			}
		} else {
			lost.ok()
			var m *cliModel
			for i := range models {
				if models[i].Name == name {
					m = &models[i]
				}
			}
			if m == nil {
				fmt.Fprintf(errOut, "error: %s is no longer in the library\n", name)
				return cliFailed
			}
			switch m.Status {
			case "ready":
				fmt.Fprintf(out, "%s is ready\n", name)
				return cliOK
			case "failed":
				fmt.Fprintf(errOut, "error: %s failed: %s\n", name, firstNonEmpty(m.Error, "no reason given"))
				return cliFailed
			case "paused":
				if paused.IsZero() {
					paused = time.Now()
				}
				// Without a reason it may be a controller that restarts for an update, which goes on by itself.
				if m.Error != "" || time.Since(paused) > cliPauseWait {
					fmt.Fprintf(errOut, "the download of %s is paused (%s); press Resume on the Models page\n", name, firstNonEmpty(m.Error, "somebody pressed Pause"))
					return cliNeedsYou
				}
			default:
				paused = time.Time{}
			}
			if m.Status != lastStatus {
				fmt.Fprintf(errOut, "%s: %s\n", time.Now().Format("15:04:05"), m.Status)
				lastStatus = m.Status
			}
			if m.BytesTotal > 0 {
				if pct := int(m.BytesDone * 100 / m.BytesTotal); pct/10 != lastPct/10 {
					lastPct = pct
					fmt.Fprintf(errOut, "%s: %d%% of %s\n", time.Now().Format("15:04:05"), pct, cliSize(uint64(m.BytesTotal)))
				}
			}
		}
		if time.Now().Add(poll).After(deadline) {
			fmt.Fprintf(errOut, "timeout: %s is not ready yet (the download continues)\n", name)
			return cliTimeout
		}
		time.Sleep(poll)
	}
}

// cliNodeBench runs a node's speed benchmark on its loaded model; --wait prints the result.
func cliNodeBench(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("nodes bench", flag.ContinueOnError)
	wait := fs.Bool("wait", false, "wait for the result")
	timeout := fs.Duration("timeout", 15*time.Minute, "with --wait: stop waiting after this long")
	pos, c, code := cliStart("nodes bench", "NODE [--wait]", fs, &cc, args, 1, 1, out, errOut)
	if c == nil {
		return code
	}
	type benchState struct {
		ID        string     `json:"id"`
		Bench     *NodeBench `json:"bench"`
		BenchFail *BenchFail `json:"bench_fail"`
		Benching  bool       `json:"benching"`
	}
	read := func() (*cliNode, *benchState, error) {
		st, raw, err := c.state()
		if err != nil {
			return nil, nil, err
		}
		var v struct {
			Nodes []benchState `json:"nodes"`
		}
		_ = json.Unmarshal(raw, &v)
		n, err := findNode(st.Nodes, pos[0])
		if err != nil {
			return nil, nil, err
		}
		for i := range v.Nodes {
			if v.Nodes[i].ID == n.ID {
				return n, &v.Nodes[i], nil
			}
		}
		return n, &benchState{}, nil
	}
	n, before, err := read()
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	b, status, err := c.do("POST", "/api/nodes/"+url.PathEscape(n.ID)+"/benchmark", strings.NewReader("{}"), "application/json")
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
	fmt.Fprintf(errOut, "benchmark started on %s\n", n.label())
	if !*wait {
		return cliOK
	}
	var since time.Time
	if before.Bench != nil {
		since = before.Bench.At
	}
	var failedAt time.Time
	if before.BenchFail != nil {
		failedAt = before.BenchFail.At
	}
	deadline := time.Now().Add(*timeout)
	var lost cliLost
	defer cliStopNote(errOut, "stopped waiting; the benchmark goes on, and the Nodes page shows its result")()
	for time.Now().Before(deadline) {
		time.Sleep(3 * time.Second)
		_, s, err := read()
		if err != nil {
			if stop, _ := lost.giveUp(); stop {
				fmt.Fprintln(errOut, "error:", explainErr(err))
				return cliConnError
			}
			continue
		}
		lost.ok()
		if s.BenchFail != nil && s.BenchFail.At.After(failedAt) {
			fmt.Fprintf(errOut, "error: the benchmark failed: %s\n", s.BenchFail.Error)
			return cliFailed
		}
		if s.Bench != nil && s.Bench.At.After(since) && !s.Benching {
			fmt.Fprintf(out, "%s: %s generates %.1f tok/s", n.label(), s.Bench.Model, s.Bench.GenTPS)
			if s.Bench.PromptTPS > 0 {
				fmt.Fprintf(out, ", reads prompts at %.0f tok/s", s.Bench.PromptTPS)
			}
			fmt.Fprintln(out)
			return cliOK
		}
	}
	fmt.Fprintln(errOut, "timeout: no result yet")
	return cliTimeout
}

func cliProjects(args []string, out, errOut io.Writer) int {
	if len(args) > 0 && args[0] == "get" {
		return cliProjectGet(args[1:], out, errOut)
	}
	if len(args) > 0 && (args[0] == "list" || args[0] == "ls") {
		args = args[1:]
	} else if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return cliUnknown("projects", args[0], errOut)
	}
	var cc cliCommon
	fs := flag.NewFlagSet("projects", flag.ContinueOnError)
	_, c, code := cliStart("projects", "[--json]", fs, &cc, args, 0, 0, out, errOut)
	if c == nil {
		return code
	}
	var list []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Planner     string `json:"planner"`
		TestCommand string `json:"test_command"`
		GitURL      string `json:"git_url"`
	}
	raw, err := c.getJSON("/api/projects", &list)
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if cc.asJSON {
		fmt.Fprintln(out, string(raw))
		return cliOK
	}
	rows := [][]string{{"ID", "NAME", "PLANNER", "TESTS"}}
	for _, p := range list {
		rows = append(rows, []string{p.ID, p.Name, firstNonEmpty(p.Planner, "default"), firstNonEmpty(p.TestCommand, "-")})
	}
	cliTable(out, rows)
	return cliOK
}

// cliProjectGet unzips a project's current files (what the web UI's Download gives) into a folder.
func cliProjectGet(args []string, out, errOut io.Writer) int {
	var cc cliCommon
	fs := flag.NewFlagSet("projects get", flag.ContinueOnError)
	files := fs.String("files", "", "unzip the project's files into this `folder`")
	pos, c, code := cliStart("projects get", "PROJECT --files DIR", fs, &cc, args, 1, 1, out, errOut)
	if c == nil {
		return code
	}
	if *files == "" {
		fmt.Fprintf(errOut, "usage: outpost projects get %s --files DIR\n", shellJoin(shellSh, pos[:1]))
		return 2
	}
	id, err := c.projectNamed(pos[0])
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	if id == "inbox" {
		fmt.Fprintln(errOut, "error: the Inbox holds tasks and has no files of its own: outpost task get ID --files DIR gets a task's")
		return cliFailed
	}
	if err := c.downloadZip("/api/projects/"+url.PathEscape(id)+"/download", *files); err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliErrCode(err)
	}
	fmt.Fprintf(errOut, "files written to %s\n", *files)
	return cliOK
}
