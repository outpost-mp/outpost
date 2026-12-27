package main

// Big job files and build outputs. Inputs over maxRepoFileSize are not pasted
// into the job message: the node downloads them from the controller (route
// /v1/jobs/{id}/inputs). Collected outputs over inlineMax stay on the node,
// and the controller pulls them from the node's peer server in hash-checked
// chunks with package transfer, the same code that copies models between
// nodes. After the tests pass, runBuild runs the plan's build_command on an
// exec node and stores what the artifact patterns match under the task.

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"outpost/internal/store"
	"outpost/transfer"
)

const buildTimeout = 30 * time.Minute

// Artifact is one file a task's build produced, kept under the task.
type Artifact struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

func (t *Task) artifactsDir() string { return filepath.Join(t.dir, "artifacts") }

// repoJobInputs lists the project's files as job inputs: small ones inline while they fit in the message (jobInlineMax),
// the others as blobs the node downloads (job_pack.go). srcs maps each blob's path to the
// file on disk. Files beyond maxJobFiles in total are skipped.
func repoJobInputs(repo string) (inputs []FileEntry, srcs map[string]string, skipped []string) {
	srcs = map[string]string{}
	var blobs, inline int64
	for _, f := range listRepo(repo) {
		abs := filepath.Join(repo, filepath.FromSlash(f.Path))
		if f.Bytes > maxRepoFileSize || inline+f.Bytes > jobInlineMax {
			if blobs+f.Bytes > maxJobFiles {
				skipped = append(skipped, f.Path)
				continue
			}
			sum, err := hashFile(abs)
			if err != nil {
				continue
			}
			blobs += f.Bytes
			srcs[f.Path] = abs
			inputs = append(inputs, FileEntry{Path: f.Path, SHA256: sum, Bytes: f.Bytes, Mode: jobMode(abs), Blob: true})
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		inline += f.Bytes
		in := inlineFile(f.Path, data)
		in.Mode = jobMode(abs)
		inputs = append(inputs, in)
	}
	return inputs, srcs, skipped
}

// execMode is the Mode of a job's file that the node makes executable; any other changes nothing (older nodes
// read none). Without it "./gradlew test" ended in "Permission denied", which counted as failed tests.
const execMode = "0755"

func jobMode(p string) string {
	if isExec(p) {
		return execMode
	}
	return "0644"
}

// handleServeJobInput gives a node a blob input of the job dispatched to it.
func (c *Controller) handleServeJobInput(w http.ResponseWriter, r *http.Request) {
	n := c.nodeFromBearer(r)
	if n == nil {
		writeJSON(w, 401, ErrInfo{Code: "bad_key", Message: "unknown node key"})
		return
	}
	id := r.PathValue("id")
	c.mu.Lock()
	j := c.jobs[id]
	p, ok := "", false
	if j != nil && j.NodeID == n.ID {
		p, ok = j.srcs[r.URL.Query().Get("path")]
	}
	c.mu.Unlock()
	if !ok {
		writeJSON(w, 404, ErrInfo{Code: "no_file", Message: "no such input for this job"})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, p)
}

// runExecJobFiles is runExecJob with blob inputs, collected output files and
// the job's result files returned. A command that ran past its time limit gives its output beside the error.
func (c *Controller) runExecJobFiles(ctx context.Context, nodeID string, argv []string, inputs []FileEntry, srcs map[string]string, collect []string, label string, timeout time.Duration) (*ExecOutput, *JobResult, error) {
	if c.execStub != nil {
		out, err := c.execStub(ctx, nodeID, argv, inputs)
		return out, &JobResult{}, err
	}
	return c.runExecSpecFiles(ctx, nodeID, ExecSpec{Argv: argv, Stream: true, Network: execNetwork(argv)}, inputs, srcs, collect, label, timeout)
}

// runExecJobFilesNoNet is runExecJobFiles for a program written by a model (chat run_code): the network is
// closed in every sandbox mode that can close it, so the chat's documents cannot be sent out.
func (c *Controller) runExecJobFilesNoNet(ctx context.Context, nodeID string, argv []string, inputs []FileEntry, srcs map[string]string, collect []string, label string, timeout time.Duration) (*ExecOutput, *JobResult, error) {
	return c.runExecSpecFiles(ctx, nodeID, ExecSpec{Argv: argv, Stream: true, Network: "deny"}, inputs, srcs, collect, label, timeout)
}

// runExecJobFilesNet is runExecJobFilesNoNet for a chat whose owner opened the network for code the model runs there.
func (c *Controller) runExecJobFilesNet(ctx context.Context, nodeID string, argv []string, inputs []FileEntry, srcs map[string]string, collect []string, label string, timeout time.Duration) (*ExecOutput, *JobResult, error) {
	return c.runExecSpecFiles(ctx, nodeID, ExecSpec{Argv: argv, Stream: true, Network: "allow"}, inputs, srcs, collect, label, timeout)
}

// runExecSpecFiles is runExecJobFiles for a spec the caller built (a built-in helper sets Self).
func (c *Controller) runExecSpecFiles(ctx context.Context, nodeID string, es ExecSpec, inputs []FileEntry, srcs map[string]string, collect []string, label string, timeout time.Duration) (*ExecOutput, *JobResult, error) {
	inputs, srcs, dropPack := c.packInputs(ctx, nodeID, inputs, srcs)
	defer dropPack()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	spec, _ := json.Marshal(es)
	job := &JobDispatch{JobID: newID("job"), Kind: "exec", TimeoutS: int(timeout.Seconds()), Inputs: inputs, Collect: collect, Spec: spec, CacheScope: cacheScopeOf(ctx)}
	ch, err := c.dispatchJobFiles(nodeID, job, srcs, label, itemOf(ctx))
	if err != nil {
		return nil, nil, err
	}
	select {
	case res := <-ch:
		if res.Status != "succeeded" {
			if res.Error != nil {
				return nil, res, res.Error
			}
			if res.Status == "timed_out" { // with what it printed until then
				var out ExecOutput
				_ = json.Unmarshal(res.Output, &out)
				return &out, res, jobEndedErr(res.Status)
			}
			return nil, res, jobEndedErr(res.Status)
		}
		var out ExecOutput
		_ = json.Unmarshal(res.Output, &out)
		return &out, res, nil
	case <-ctx.Done():
		c.cancelJob(job.JobID)
		return nil, nil, ctx.Err()
	}
}

// printedBefore is the end of what a command printed before its time ran out, for the model that has to find out why.
func printedBefore(out *ExecOutput, max int) string {
	if out == nil {
		return ""
	}
	text := strings.TrimSpace(out.StdoutTail + "\n" + out.StderrTail)
	if text == "" {
		return "\nIt printed nothing until then."
	}
	return "\nWhat it printed until then:\n" + clipTail(text, max)
}

// jobEndedErr is the reason for a job that did not succeed and that the node gave no reason for.
func jobEndedErr(status string) error {
	if status == "timed_out" {
		return errors.New("it ran past its time limit and was stopped (timed out)")
	}
	return errors.New("job " + status)
}

// releaseJobFiles tells the node to delete a job's workspace when the job
// left big files there that the controller is not going to fetch, so no job
// data waits on the node for the 30-minute janitor.
func (c *Controller) releaseJobFiles(nodeID string, res *JobResult) {
	if res == nil {
		return
	}
	for _, f := range res.Files {
		if f.Blob {
			if nc := c.connOf(nodeID); nc != nil {
				_ = nc.send("ws.close", WSClose{WorkspaceID: "ws_" + res.JobID})
			}
			return
		}
	}
}

// peerFor returns where to fetch files from a node: its address and pinned certificate.
func (c *Controller) peerFor(nodeID string) (transfer.Peer, *nodeConn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, nc := c.nodes[nodeID], c.peekLiveLocked(nodeID).conn
	if n == nil || nc == nil || n.Hello == nil || n.Hello.Peer == nil || n.Hello.Peer.Fingerprint == "" {
		return transfer.Peer{}, nil, errors.New("the node is offline or is not sharing files: check it on the Nodes page, and that its port 8444 is open to the controller")
	}
	return transfer.Peer{Name: nodeID, Addr: net.JoinHostPort(hostOf(nc.addr), fmt.Sprint(n.Hello.Peer.Port)), Fingerprint: n.Hello.Peer.Fingerprint}, nc, nil
}

// fetchJobFiles stores the files a job collected under dst: inline ones are
// decoded, blobs are fetched from the node in hash-checked chunks. The node's
// workspace is closed afterwards. progress, if set, gets the bytes done so far.
func (c *Controller) fetchJobFiles(ctx context.Context, nodeID, jobID string, files []FileEntry, dst string, progress func(done int64)) ([]Artifact, error) {
	return c.copyJobFiles(ctx, nodeID, jobID, files, dst, false, progress)
}

// copyJobFiles is fetchJobFiles that, with stay, leaves the node's workspace open: more of its files may be asked for.
func (c *Controller) copyJobFiles(ctx context.Context, nodeID, jobID string, files []FileEntry, dst string, stay bool, progress func(done int64)) ([]Artifact, error) {
	var blobs bool
	var total int64
	for _, f := range files {
		if f.Bytes < 0 { // sizes come from the node; a negative one would hide the others from the limit
			return nil, fmt.Errorf("%s: the node reported a wrong size, so it was not kept: run the build again", f.Path)
		}
		blobs = blobs || f.Blob
		if total += f.Bytes; total > maxJobFiles || total < 0 { // checked as it grows, so huge sizes cannot wrap it
			break
		}
	}
	if total > maxJobFiles || total < 0 {
		return nil, fmt.Errorf("the files total %s, over the %s limit", humanBytes(total), humanBytes(maxJobFiles))
	}
	var peer transfer.Peer
	var token string
	if blobs {
		defer func() { // on the connection the node has then: it may have a new one
			if p := recover(); p != nil { // running after a fault (crash.go)
				defer crashAfterCleanup("fetchJobFiles", p)()
			}
			if nc := c.connOf(nodeID); nc != nil {
				if token != "" {
					_ = nc.send("peer.grant", PeerGrant{Token: token})
				}
				if !stay {
					_ = nc.send("ws.close", WSClose{WorkspaceID: "ws_" + jobID})
				}
			}
		}()
	}
	if blobs {
		p, nc, err := c.peerFor(nodeID)
		if err != nil {
			return nil, err
		}
		peer = p
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		token = hex.EncodeToString(b)
		if err := nc.send("peer.grant", PeerGrant{Token: token, TTLSeconds: int(time.Hour / time.Second)}); err != nil {
			return nil, err
		}
	}
	var out []Artifact
	var done int64
	for _, f := range files {
		p, err := safeJoin(dst, f.Path)
		if err != nil {
			return out, fmt.Errorf("%s: %v", f.Path, err)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return out, err
		}
		if f.Blob && f.Bytes > 0 { // a node with more files than fit in a message leaves empty ones to be fetched too
			base := done
			_, err := transfer.Fetch(ctx, transfer.Request{
				ID: "art/" + jobID + "/" + f.Path, Dest: p, Size: f.Bytes, SHA256: f.SHA256,
				Peers: []transfer.Peer{peer}, Token: token,
				Progress: func(d int64) {
					if progress != nil {
						progress(base + d)
					}
				},
			})
			if err != nil {
				return out, fmt.Errorf("%s: %w", f.Path, err)
			}
		} else {
			data, err := base64.StdEncoding.DecodeString(f.InlineB64)
			if err != nil {
				return out, fmt.Errorf("%s arrived damaged from the node: run the build again", f.Path)
			}
			sum := sha256.Sum256(data)
			if f.SHA256 != "" && !strings.EqualFold(hex.EncodeToString(sum[:]), f.SHA256) {
				return out, fmt.Errorf("%s failed its SHA-256 check, so it was thrown away: try again", f.Path)
			}
			if err := writeFileAtomic(p, data, 0o600); err != nil {
				return out, err
			}
		}
		done += f.Bytes
		out = append(out, Artifact{Path: f.Path, Bytes: f.Bytes, SHA256: f.SHA256})
	}
	return out, nil
}

func (c *Controller) connOf(nodeID string) *nodeConn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peekLiveLocked(nodeID).conn
}

// runBuild runs the plan's build_command after the tests passed (or when
// there are no tests) and stores the artifacts. It returns false only when
// the task was cancelled; a failed build is recorded and the task still
// finishes, with the source available.
func (c *Controller) runBuild(ctx context.Context, t *Task) bool {
	t.mu.Lock()
	plan := t.Plan
	t.mu.Unlock()
	build := strings.TrimSpace(plan.BuildCommand)
	if build == "" {
		return ctx.Err() == nil
	}
	skip := func(format string, a ...any) bool {
		t.mu.Lock()
		t.BuildStatus = "skipped"
		t.mu.Unlock()
		t.logf("warn", format, a...)
		return ctx.Err() == nil
	}
	chain := build
	if setup := strings.TrimSpace(plan.SetupCommand); setup != "" {
		chain = setup + " && " + build
	}
	execs := c.execNodesFor(t)
	if len(execs) == 0 {
		return skip("%s", c.noExecNote(t, "the build was not run"))
	}
	if need := toolsInCommand(chain); len(need) > 0 {
		capable := c.execNodesWithAuto(ctx, t, execs, need)
		if len(capable) == 0 {
			return skip("No node that runs commands has %s, so the build was not run.", c.missingToolsNote(execs, need))
		}
		execs = capable
	}
	node := c.leastBusy(execs)
	t.setStatus("building")
	t.logf("info", "Building on %s: %s", c.nodeLabel(node), build)
	inputs, srcs, skipped := repoJobInputs(t.repoDir())
	if len(skipped) > 0 {
		t.logf("warn", "Not sent to the build node (over the 2 GiB limit): %s", strings.Join(skipped, ", "))
	}
	var patterns []string
	for _, p := range plan.Artifacts {
		if p = strings.TrimSpace(p); p != "" {
			patterns = append(patterns, p)
		}
	}
	out, res, err := c.runExecJobFiles(ctx, node, c.execArgv(node, plan.SetupCommand, plan.BuildCommand), inputs, srcs, patterns, t.Title+" · build", buildTimeout)
	if ctx.Err() != nil || errors.Is(err, errCancelled) {
		return false
	}
	fail := func(output string) bool {
		if len(output) > 12000 {
			output = "…" + strings.ToValidUTF8(output[len(output)-12000:], "")
		}
		t.mu.Lock()
		t.BuildStatus, t.BuildOutput = "failed", output
		t.mu.Unlock()
		return true
	}
	switch {
	case err != nil && res != nil && res.Status == "timed_out":
		t.logf("warn", "The build timed out after %s. The source is still available.", buildTimeout)
		return fail("The build command timed out." + printedBefore(out, 11000))
	case err != nil:
		t.logf("warn", "Could not run the build: %v", err)
		return skip("The build was skipped.")
	}
	output := strings.TrimSpace(out.StdoutTail + "\n" + out.StderrTail)
	if out.ExitCode != 0 {
		c.releaseJobFiles(node, res)
		t.logf("warn", "The build failed (exit %d). The source is still available, with the build output.", out.ExitCode)
		return fail(withSandboxNote(output, out))
	}
	// Replace the artifacts of an earlier round only once the new ones arrived.
	tmp := t.artifactsDir() + ".new"
	os.RemoveAll(tmp)
	arts, err := c.fetchJobFiles(ctx, node, res.JobID, res.Files, tmp, nil)
	if ctx.Err() != nil {
		os.RemoveAll(tmp)
		return false
	}
	if err != nil {
		os.RemoveAll(tmp)
		t.logf("warn", "The build ran but its files could not be collected: %v", err)
		return fail(output + "\n\nCollecting the artifacts failed: " + err.Error())
	}
	if len(arts) == 0 {
		os.RemoveAll(t.artifactsDir())
	} else if err := store.SwapDir(tmp, t.artifactsDir()); err != nil {
		t.logf("warn", "Could not store the artifacts: %v", err)
		return fail(output + "\n\nStoring the artifacts failed: " + err.Error())
	}
	os.RemoveAll(tmp)
	sort.Slice(arts, func(i, j int) bool { return arts[i].Path < arts[j].Path })
	t.mu.Lock()
	t.BuildStatus, t.BuildOutput, t.Artifacts = "passed", "", arts
	t.mu.Unlock()
	if len(patterns) > 0 && len(arts) == 0 {
		t.logf("warn", "The build passed but nothing matched %s.", strings.Join(patterns, ", "))
	} else {
		var size int64
		for _, a := range arts {
			size += a.Bytes
		}
		t.logf("info", "Build passed: %d file%s, %s.", len(arts), plural(len(arts)), humanBytes(size))
	}
	return true
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// countOf writes a count with its noun in the right number: "1 subtask", "3 subtasks", "2 searches".
// Text a person reads uses this, never "subtask(s)".
func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	if strings.HasSuffix(noun, "ch") || strings.HasSuffix(noun, "s") {
		return strconv.Itoa(n) + " " + noun + "es"
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// ---------- downloads ----------

func (c *Controller) handleTaskArtifact(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	p, err := safeJoin(t.artifactsDir(), r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "that path cannot be used: give one inside the folder, without .. parts"})
		return
	}
	f, err := os.Open(p)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": gone("artifact")})
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		writeJSON(w, 404, map[string]string{"error": gone("artifact")})
		return
	}
	if q := r.URL.Query(); q.Get("view") != "" || q.Get("text") != "" { // shown in the file browser
		if q.Get("text") != "" {
			serveDocText(w, p, f, st.Size())
		} else {
			serveViewable(w, r, p, f, st)
		}
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	setDownload(w, filepath.Base(p))
	http.ServeContent(w, r, "", st.ModTime(), f)
}

// handleJobFile downloads one file that a command brought back (Run command). Small ones came with the job's result; a
// big one is fetched from its node now, where it waits until the node clears the job's folder (workspaceTTL).
func (c *Controller) handleJobFile(w http.ResponseWriter, r *http.Request) {
	want := r.URL.Query().Get("path")
	var f FileEntry
	var node string
	var cleaned bool
	c.mu.Lock()
	j := c.jobs[r.PathValue("id")]
	if j != nil && j.Result != nil {
		for _, e := range j.Result.Files {
			if e.Path == want {
				f, node, cleaned = e, j.NodeID, j.Cleaned != nil
				break
			}
		}
	}
	c.mu.Unlock()
	if j == nil {
		writeJSON(w, 404, map[string]string{"error": gone("job")})
		return
	}
	if node == "" {
		writeJSON(w, 404, map[string]string{"error": gone("file")})
		return
	}
	if f.Blob {
		if cleaned {
			writeJSON(w, 410, map[string]string{"error": "the node has deleted this file: a file over 1 MB waits there for 30 minutes after the command. Run the command again"})
			return
		}
		peer, _, err := c.peerFor(node)
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		conn, err := net.DialTimeout("tcp", peer.Addr, runFetchDial) // a fetch tries a closed port for a minute and a half
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": "the controller cannot reach the node's file port, so the file stays there: open port 8444 on the node to the controller"})
			return
		}
		conn.Close()
		if err := roomFor(c.dataDir, f.Bytes); err != nil {
			writeJSON(w, 507, map[string]string{"error": err.Error()})
			return
		}
	}
	if r.URL.Query().Get("check") != "" { // the page asks first: a browser shows no reason for a download that fails
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	tmp, err := os.MkdirTemp(c.dataDir, ".inputs-file-") // dropOldPacks removes it after a crash
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": explainErr(err)})
		return
	}
	defer os.RemoveAll(tmp)
	if _, err := c.copyJobFiles(r.Context(), node, r.PathValue("id"), []FileEntry{f}, tmp, true, nil); err != nil {
		writeJSON(w, 502, map[string]string{"error": "the file could not be fetched from the node, which keeps it for 30 minutes after the command: " + explainErr(err)})
		return
	}
	p, err := safeJoin(tmp, f.Path)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": gone("file")})
		return
	}
	file, err := os.Open(p)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": explainErr(err)})
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	setDownload(w, path.Base(f.Path))
	http.ServeContent(w, r, "", time.Time{}, file)
}

// viewTypes are the formats the file browser shows as themselves: pictures,
// sound, video and PDF (in a new tab). SVG is left out on purpose: it is a
// document that can carry script, so it is shown as text (and through the
// sandboxed preview panel). Anything else is served as plain text.
var viewTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp", ".avif": "image/avif", ".ico": "image/x-icon",
	".mp3": "audio/mpeg", ".wav": "audio/wav", ".ogg": "audio/ogg", ".oga": "audio/ogg", ".m4a": "audio/mp4", ".flac": "audio/flac", ".opus": "audio/ogg",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm", ".mov": "video/quicktime", ".ogv": "video/ogg",
	".pdf": "application/pdf",
}

// serveViewable writes a file for the in-app viewer: a known media format with its
// own type (ranges work, so video can seek), anything else as plain text cut at
// maxRepoFileSize. Never HTML, so nothing in it runs on the controller's origin.
func serveViewable(w http.ResponseWriter, r *http.Request, name string, f *os.File, st os.FileInfo) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if ct, ok := viewTypes[strings.ToLower(filepath.Ext(name))]; ok {
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Disposition", "inline")
		http.ServeContent(w, r, "", st.ModTime(), f)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	b, _ := io.ReadAll(io.LimitReader(f, maxRepoFileSize))
	if text, enc, ok := decodeText(b, ""); ok && enc != "" {
		b = []byte(text)
	}
	_, _ = w.Write(b)
}

// zipItem is one file for a streamed zip.
type zipItem struct{ name, path string }

// writeZip streams the items as a zip. Contents are stored, not compressed:
// build outputs are mostly compressed already and a 2 GB deflate would hold a
// CPU for minutes.
func writeZip(w io.Writer, items []zipItem) error {
	zw := zip.NewWriter(w)
	for _, it := range items {
		in, err := os.Open(it.path)
		if err != nil {
			continue
		}
		st, _ := in.Stat()
		hdr := &zip.FileHeader{Name: it.name, Method: zip.Store}
		if st != nil {
			hdr.Modified = st.ModTime()
			hdr.SetMode(0o644)
			if st.Mode()&0o111 != 0 {
				hdr.SetMode(0o755)
			}
		}
		fw, err := zw.CreateHeader(hdr)
		if err == nil {
			_, err = io.Copy(fw, in)
		}
		in.Close()
		if err != nil {
			return err
		}
	}
	return zw.Close()
}

func dirItems(root, prefix string) []zipItem {
	var items []zipItem
	for _, f := range listRepo(root) {
		items = append(items, zipItem{prefix + f.Path, filepath.Join(root, filepath.FromSlash(f.Path))})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].name < items[j].name })
	return items
}

func (c *Controller) handleTaskArtifactsZip(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	items := dirItems(t.artifactsDir(), "")
	if len(items) == 0 {
		writeJSON(w, 404, map[string]string{"error": "this task has no artifacts"})
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="artifacts.zip"`)
	_ = writeZip(w, items)
}

// handleTaskZip zips the project files the user ticked in the file browser.
// A listed folder includes everything under it.
func (c *Controller) handleTaskZip(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	_ = r.ParseForm()
	var want []string
	for _, v := range r.Form["paths"] {
		for _, p := range strings.Split(v, "\n") {
			if p = strings.Trim(strings.TrimSpace(p), "/"); p != "" {
				want = append(want, p)
			}
		}
	}
	var items []zipItem
	for _, f := range dirItems(t.repoDir(), "") {
		for _, p := range want {
			if f.name == p || strings.HasPrefix(f.name, p+"/") {
				items = append(items, f)
				break
			}
		}
	}
	if len(items) == 0 {
		writeJSON(w, 400, map[string]string{"error": "select at least one file"})
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="files.zip"`)
	_ = writeZip(w, items)
}

// ---------- publish to Updates ----------

// buildArtifactPlatform returns the platform a build output is named for
// ("outpost-linux-amd64", "outpost-windows-amd64.exe"), or "" if it is not
// named like an Outpost binary.
func buildArtifactPlatform(path string) string {
	name := strings.TrimSuffix(filepath.Base(path), ".exe")
	plat, ok := strings.CutPrefix(name, "outpost-")
	if !ok {
		return ""
	}
	if goos, _, _ := strings.Cut(plat, "-"); strings.HasSuffix(filepath.Base(path), ".exe") != (goos == "windows") {
		return ""
	}
	switch plat {
	case "linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "windows-amd64", "windows-arm64":
		return plat
	}
	return ""
}

// publishArtifacts uploads the task's outpost-<platform> outputs as releases.
// Each file must still match its recorded hash, and its embedded platform must
// equal the platform in its name; anything else is refused. It only stores the
// releases: updating the controller or a node stays a click on the Updates tab.
func (c *Controller) publishArtifacts(t *Task) (published []*Release, refused map[string]string) {
	refused = map[string]string{}
	for _, a := range t.Artifacts {
		want := buildArtifactPlatform(a.Path)
		if want == "" {
			continue
		}
		src, err := safeJoin(t.artifactsDir(), a.Path)
		if err != nil {
			refused[a.Path] = "that path cannot be used: give one inside the folder, without .. parts"
			continue
		}
		tmp, err := copyToTemp(src, c.releasesDir())
		if err != nil {
			refused[a.Path] = err.Error()
			continue
		}
		sum, _, err := fileSHA256(tmp)
		if err == nil && a.SHA256 != "" && sum != a.SHA256 {
			err = errors.New("the file changed since the build recorded it: run the build again")
		}
		if err == nil {
			var plat string
			plat, _, err = inspectBinary(tmp)
			if err == nil && plat != want {
				err = fmt.Errorf("named for %s but the binary is for %s", want, plat)
			}
		}
		if err == nil {
			var rel *Release
			if rel, err = c.installRelease(tmp, filepath.Base(a.Path)); err == nil {
				published = append(published, rel)
			}
		}
		if err != nil {
			refused[a.Path] = err.Error()
		}
		os.Remove(tmp)
	}
	return published, refused
}

func copyToTemp(src, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(out.Name())
		return "", err
	}
	return out.Name(), nil
}

func (c *Controller) handlePublishArtifacts(w http.ResponseWriter, r *http.Request) {
	// A stored release is what every node and the controller update to, so only an admin publishes one, whoever
	// owns the task (scopeRule says the same; this holds if the route is ever reached another way).
	if !c.me(r).isAdmin() {
		writeJSON(w, 403, map[string]string{"error": msgAdminOnly})
		return
	}
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	pub, refused := c.publishArtifacts(t)
	if len(pub) == 0 && len(refused) == 0 {
		writeJSON(w, 400, map[string]string{"error": "this task has no outpost-<platform> build outputs"})
		return
	}
	writeJSON(w, 200, map[string]any{"published": pub, "refused": refused})
}
