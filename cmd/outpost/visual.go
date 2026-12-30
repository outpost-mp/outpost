package main

// UI mockups and visual checks (roadmap row 20).
//
// An exec node with Chromium renders the pages a task wrote, at desktop
// (1280 px) and phone (390 px) widths, and the screenshots appear in the
// thread. When the planner can read images it then looks at them against the
// request and may fix what it sees. A mockup task writes two or three
// variants (mockups/*.html) and stops at a pick card; picking one starts a
// follow-up round that builds the real code from it.
//
// Nodes get the repo files inside the job and keep nothing: the private
// workspace is removed when the job ends.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	shotDesktopW    = 1280
	shotDesktopH    = 900
	shotPhoneW      = 390
	shotPhoneH      = 844
	maxVisualRounds = 2
	maxShotPages    = 3
	shotTimeout     = 2 * time.Minute
)

// Shot is one rendered page: file names in the task's shots folder.
type Shot struct {
	Label   string `json:"label"` // "a" for mockups/a.html, the page name otherwise
	Page    string `json:"page"`  // path in the project, or the preview URL
	Desktop string `json:"desktop"`
	Phone   string `json:"phone"`
}

// shotTarget is one thing to render.
type shotTarget struct {
	Label string
	Page  string // repo-relative HTML file; empty for an app
	Cmd   string // app: command that starts it
	URL   string // app: where it listens
}

// localURL accepts only addresses on the node itself, which is where the
// previewed app runs.
func localURL(u string) bool {
	p, err := url.Parse(u)
	if err != nil || p.Scheme != "http" || p.User != nil {
		return false
	}
	h := strings.ToLower(p.Hostname())
	return h == "127.0.0.1" || h == "localhost" // the whole name: 127.0.0.1.example.com is somebody's server
}

func (t *Task) shotsDir() string { return filepath.Join(t.dir, "shots") }

const noChromiumNote = "No node that runs commands has Chromium or Chrome, so no screenshots were taken. Use Install Chromium on the Nodes page (one click on a Linux or Windows node), or install Chromium or Chrome yourself on a node that allows commands."

// chromiumNodeFor picks an exec node that reports Chromium or Chrome and may
// run commands for t's owner (execNodesFor: plain users only get file-sandboxed nodes).
func (c *Controller) chromiumNodeFor(t *Task) (string, ToolInfo, bool) {
	return c.leastBusyWith(c.execNodesFor(t), "chromium")
}

// shotAllowHosts are the public hosts a photographed page may still load things from: the usual script,
// style and font CDNs that model-written mockups use. Everything else is refused (see shotProxyArg).
var shotAllowHosts = []string{
	"cdn.jsdelivr.net", "cdnjs.cloudflare.com", "unpkg.com", "fonts.googleapis.com", "fonts.gstatic.com",
	"ajax.googleapis.com", "code.jquery.com", "cdn.tailwindcss.com", "stackpath.bootstrapcdn.com", "maxcdn.bootstrapcdn.com",
}

// shotProxyArg is the browser flag that keeps a photographed page from sending anything to an address
// the person did not expect: a page written by a model that has read outside text could otherwise put the
// project's content into a request while it is photographed. A proxy script lets the node's own loopback
// (where a previewed app listens; Chrome always connects to loopback directly) and the CDN hosts above
// through, and sends every other address, names and numbers alike, to a proxy that is not there.
// OUTPOST_SHOT_ALLOW_HOSTS (comma separated host names) adds hosts. A file: page needs no network at all.
func shotProxyArg() string {
	hosts := append([]string(nil), shotAllowHosts...)
	for _, h := range strings.Split(os.Getenv("OUTPOST_SHOT_ALLOW_HOSTS"), ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" && !strings.ContainsAny(h, `"'\ /:`) {
			hosts = append(hosts, h)
		}
	}
	list, _ := json.Marshal(hosts)
	pac := `function FindProxyForURL(url, host) { var ok = ` + string(list) + `; host = host.toLowerCase();` +
		` if (host == "localhost" || host == "127.0.0.1") return "DIRECT";` +
		` for (var i = 0; i < ok.length; i++) { if (host == ok[i]) return "DIRECT"; }` +
		` return "PROXY 127.0.0.1:9"; }`
	return "--proxy-pac-url=data:application/x-ns-proxy-autoconfig;base64," + base64.StdEncoding.EncodeToString([]byte(pac))
}

// chromeArgs is the browser command line for one screenshot. Relative paths
// resolve in the job's workspace, which is the working directory.
func chromeArgs(bin, out string, w, h int, target string, extra ...string) []string {
	args := []string{bin, "--headless", "--no-sandbox", "--disable-gpu", "--hide-scrollbars", "--no-first-run",
		"--disable-background-networking", "--force-device-scale-factor=1", "--user-data-dir=.chrome-profile",
		shotProxyArg(), "--virtual-time-budget=4000", "--window-size=" + fmt.Sprintf("%d,%d", w, h), "--screenshot=" + out}
	return append(append(args, extra...), target)
}

// noGLFlag starts the browser without OpenGL, so it never looks for a graphics card. It does that look even with
// --disable-gpu, through libpci, which ends the process when it may not read /sys/bus/pci: the browser then gives up with
// "GPU process isn't usable". The exec sandbox refuses /sys where it cannot give a command a file tree of its own (Ubuntu
// 24.04 and later). Pages that draw with WebGL stay blank with this flag, so it is only used where the browser would not
// start, and for the second try after a crash.
const noGLFlag = "--use-gl=disabled"

// pciList is what libpci reads. pciHidden: it is there and this process may not list it.
var pciList = "/sys/bus/pci/devices"

func pciHidden() bool {
	f, err := os.Open(pciList)
	if err == nil {
		f.Close()
	}
	return errors.Is(err, os.ErrPermission)
}

// browserCrashed says whether the browser was ended by a signal (128 and up), which is seldom the page's doing.
func browserCrashed(out *ExecOutput) bool { return out.ExitCode > 128 }

// shortTmpSh gives the browser a temp folder with a short path, as shortTempDir does for the browse tool: Chromium puts a unix
// socket there, and inside the exec sandbox TMPDIR is under the job folder, often past the limit ("Socket path too long").
// It also sets $gl to noGLFlag where the graphics cards are hidden from the command (pciHidden in shell).
const shortTmpSh = `gl=
if [ -e /sys/bus/pci/devices ] && ! ls /sys/bus/pci/devices >/dev/null 2>&1; then gl=--use-gl=disabled; fi
if [ "${#TMPDIR}" -ge 60 ] && short=$(mktemp -d /dev/shm/obXXXXXX 2>/dev/null); then
  TMPDIR=$short; export TMPDIR
  trap 'rm -rf "$short"' EXIT
fi
`

// shotArgv is the command for one screenshot of a page file. A Windows node (its browser path has no leading slash) has no sh.
func shotArgv(args []string) []string {
	if !strings.HasPrefix(args[0], "/") {
		return args
	}
	return append([]string{"sh", "-c", shortTmpSh + `"$@" $gl`, "sh"}, args...)
}

// appShotScript starts the app, waits for its URL, takes both screenshots and
// stops the app. Arguments: $1 browser, $2 start command, $3 URL, $4 the proxy flag (shotProxyArg), $5 one more browser
// flag or nothing (noGLFlag).
const appShotScript = shortTmpSh + `chrome="$1"; url="$3"
( exec sh -c "$2" ) >preview.log 2>&1 &
pid=$!
i=0
if command -v curl >/dev/null 2>&1; then
  while [ $i -lt 40 ] && ! curl -sf -m 5 --noproxy '*' -o /dev/null "$url"; do i=$((i+1)); sleep 1; done
else
  sleep 8
fi
tree() { echo "$1"; for c in $(pgrep -P "$1" 2>/dev/null); do tree "$c"; done; }
stop() { # with everything it started, however deep: "cd web && go run ." holds the port in a grandchild
  pids=$(tree $pid)
  kill $pids 2>/dev/null
  sleep 1
  kill -9 $pids 2>/dev/null
}
if command -v curl >/dev/null 2>&1 && ! curl -sk -m 5 --noproxy '*' -o /dev/null "$url"; then # any answer counts here, an error page too
  stop
  echo "nothing answers at $url" >&2
  tail -n 20 preview.log >&2
  exit 97
fi
rc=0
common="--headless --no-sandbox --disable-gpu --hide-scrollbars --no-first-run --disable-background-networking --force-device-scale-factor=1 --user-data-dir=.chrome-profile --virtual-time-budget=4000"
"$chrome" $common $gl $5 "$4" --window-size=1280,900 --screenshot=shot-desktop.png "$url" || rc=$?
"$chrome" $common $gl $5 "$4" --window-size=390,844 --screenshot=shot-phone.png "$url" || rc=$?
stop
tail -n 20 preview.log >&2
exit $rc`

// browserNoiseRe matches lines Chromium prints on every machine without a desktop session.
var browserNoiseRe = regexp.MustCompile(`ERROR:dbus/|Failed to connect to the bus`)

// browserFailed says on which node and why the browser gave no picture: a FATAL line when there is one, else the first line
// that is not noise.
func browserFailed(node string, out *ExecOutput) error {
	why := ""
	for _, l := range strings.Split(out.StderrTail, "\n") {
		if l = strings.TrimSpace(l); l == "" || browserNoiseRe.MatchString(l) {
			continue
		}
		if strings.Contains(l, ":FATAL:") {
			why = l
			break
		}
		why = firstNonEmpty(why, l)
	}
	return fmt.Errorf("the browser failed on %s (exit %d): %s", node, out.ExitCode, firstLine(firstNonEmpty(why, "it did not say why"), 400))
}

// appNoStart is the preview's error when nothing answers at the app's address, with the end of what the app printed.
type appNoStart struct{ tail string }

// javaNote is what every Java program prints in the sandbox (policy.go). An app that printed nothing else is still compiling.
var javaNote = regexp.MustCompile(`(?m)^Picked up JAVA_TOOL_OPTIONS: .*\n?`)

func (e appNoStart) Error() string {
	return "the app did not start, so there is no screenshot: " + firstLine(strings.ReplaceAll(e.tail, "\n", " "), 400)
}

// notItsFault finds why an app did not start that no change of the code would mend: something missing on that node, or a port in use.
var notItsFault = regexp.MustCompile(`(?i)No module named|ModuleNotFoundError|cannot find (module|package)|not found|No such file|unable to access jarfile|Permission denied|Operation not permitted|address already in use|EADDRINUSE`)

// compiles finds commands that may still be compiling when the wait for the app ends.
var compiles = regexp.MustCompile(`\b(go run|cargo run|mvn|gradlew?|dotnet run)\b`)

// appFault is what the app printed when it did not start because of its own code, "" for any other outcome of a preview.
func appFault(err error, cmd string) string {
	var e appNoStart
	if !errors.As(err, &e) || notItsFault.MatchString(e.tail) || compiles.MatchString(cmd) && !strings.Contains(e.tail, "\n") {
		return ""
	}
	return e.tail
}

// appBroken says why the project's own app does not start, "" when it does or when that cannot be told. Tests written with
// the code can all pass beside a server that never answers.
func (c *Controller) appBroken(ctx context.Context, t *Task, plan *Plan) string {
	targets := previewTargets(t, plan)
	if len(targets) == 0 || targets[0].URL == "" {
		return ""
	}
	_, err := c.renderShots(ctx, t, targets)
	tail := appFault(err, targets[0].Cmd)
	if tail == "" {
		return ""
	}
	if len(tail) > 3000 {
		tail = "…" + strings.ToValidUTF8(tail[len(tail)-3000:], "")
	}
	return fmt.Sprintf("The tests pass, but the program does not work: started with `%s`, it does not answer at %s. What it printed:\n%s\n\nFind out why by running it, fix the code, and add a test that starts it.", targets[0].Cmd, targets[0].URL, tail)
}

// runCollectJob runs an exec job and returns the files it collected (small
// enough to come back inline, which a screenshot is).
func (c *Controller) runCollectJob(ctx context.Context, node string, argv []string, inputs []FileEntry, srcs map[string]string, collect []string, label string) (*ExecOutput, map[string][]byte, error) {
	out, res, err := c.runExecJobFiles(ctx, node, argv, inputs, srcs, collect, label, shotTimeout)
	if err != nil {
		return nil, nil, err
	}
	c.releaseJobFiles(node, res) // only inline files are used here
	files := map[string][]byte{}
	for _, f := range res.Files {
		if data, err := base64.StdEncoding.DecodeString(f.InlineB64); err == nil && len(data) > 0 {
			files[f.Path] = data
		}
	}
	return out, files, nil
}

// shotName makes the stored file name for one screenshot.
func (t *Task) shotName(idx int, label, kind string) string {
	t.mu.Lock()
	round := t.Round
	t.mu.Unlock()
	return fmt.Sprintf("r%d-%d-%d-%s-%s.png", round, time.Now().UnixMilli(), idx, slug(label), kind)
}

func isPNG(b []byte) bool { return len(b) > 8 && string(b[1:4]) == "PNG" }

// shotNode is where the screenshots of one renderShots call are taken. After a crash it moves, once, to another node when
// there is one, and adds noGLFlag; the rest of the call stays there.
type shotNode struct {
	id, bin string
	extra   []string
	left    error // why the call moved off its first node
}

func toolBin(t ToolInfo) string { return firstNonEmpty(t.Path, t.Cmd) }

// retryShot sets up the second try after a crashed browser. sh: the job needs a node with a Unix shell (an app preview).
func (c *Controller) retryShot(t *Task, at *shotNode, out *ExecOutput, sh bool) {
	why := browserFailed(c.nodeLabel(at.id), out)
	var others []string
	for _, id := range c.execNodesFor(t) {
		if id != at.id && (!sh || c.nodeShell(id) == shellSh) {
			others = append(others, id)
		}
	}
	if id, tool, ok := c.leastBusyWith(others, "chromium"); ok {
		at.id, at.bin, at.left = id, toolBin(tool), why
	}
	at.extra = []string{noGLFlag}
	t.logf("warn", "%v. Trying the screenshot once more, on %s.", why, c.nodeLabel(at.id))
}

// renderShots renders every target at both widths on a Chromium node.
func (c *Controller) renderShots(ctx context.Context, t *Task, targets []shotTarget) ([]Shot, error) {
	node, tool, ok := c.chromiumNodeFor(t)
	if !ok {
		if _, _, any := c.chromiumNodeFor(nil); any {
			return nil, errors.New("No node can run a browser safely for this account, so no screenshots were taken. An admin can allow it per node on the Nodes page.")
		}
		return nil, errors.New(noChromiumNote)
	}
	at := &shotNode{id: node, bin: toolBin(tool)}
	t.logf("info", "Screenshots are taken on %s.", c.nodeLabel(node))
	inputs, srcs, _ := repoJobInputs(t.repoDir())
	if err := os.MkdirAll(t.shotsDir(), 0o755); err != nil {
		return nil, err
	}
	var shots []Shot
	for i, tg := range targets {
		sh := Shot{Label: tg.Label, Page: tg.Page}
		if tg.URL != "" {
			sh.Page = tg.URL
		}
		var files map[string][]byte
		var out *ExecOutput
		var err error
		if tg.URL != "" {
			if n := c.nodeShell(at.id); n != shellSh {
				return nil, errors.New("previewing a running app needs a Linux or macOS node that runs commands, with Chromium (this one uses " + n + ")")
			}
			for {
				argv := []string{"sh", "-c", appShotScript, "sh", at.bin, tg.Cmd, tg.URL, shotProxyArg()}
				out, files, err = c.runCollectJob(ctx, at.id, append(argv, at.extra...), inputs, srcs, []string{"shot-desktop.png", "shot-phone.png"}, t.Title+" · screenshots")
				if err != nil || at.extra != nil || !browserCrashed(out) {
					break
				}
				c.retryShot(t, at, out, true)
			}
			if err == nil && out.ExitCode == 97 && at.left != nil {
				// It started on the node where the browser crashed, so this is the other node (an older Python, say):
				// an appNoStart would send a fix round after code that runs.
				err = at.left
			} else if err == nil && out.ExitCode == 97 {
				err = appNoStart{strings.TrimSpace(javaNote.ReplaceAllString(out.StderrTail, ""))}
			} else if err == nil && out.ExitCode != 0 {
				err = browserFailed(c.nodeLabel(at.id), out)
			}
			if err != nil {
				return nil, err
			}
			sh.Desktop, sh.Phone = t.shotName(i, tg.Label, "desktop"), t.shotName(i, tg.Label, "phone")
			if err := t.saveShot(sh.Desktop, files["shot-desktop.png"]); err != nil {
				return nil, err
			}
			if err := t.saveShot(sh.Phone, files["shot-phone.png"]); err != nil {
				return nil, err
			}
			shots = append(shots, sh)
			continue
		}
		for _, v := range []struct {
			kind string
			w, h int
		}{{"desktop", shotDesktopW, shotDesktopH}, {"phone", shotPhoneW, shotPhoneH}} {
			outName := "shot-" + v.kind + ".png"
			for {
				out, files, err = c.runCollectJob(ctx, at.id, shotArgv(chromeArgs(at.bin, outName, v.w, v.h, tg.Page, at.extra...)), inputs, srcs, []string{outName}, t.Title+" · screenshots")
				if err != nil || at.extra != nil || !browserCrashed(out) || len(files[outName]) > 0 {
					break
				}
				c.retryShot(t, at, out, false)
			}
			if err != nil {
				return nil, err
			}
			if out.ExitCode != 0 && len(files[outName]) == 0 {
				return nil, browserFailed(c.nodeLabel(at.id), out)
			}
			name := t.shotName(i, tg.Label, v.kind)
			if err := t.saveShot(name, files[outName]); err != nil {
				return nil, err
			}
			if v.kind == "desktop" {
				sh.Desktop = name
			} else {
				sh.Phone = name
			}
		}
		shots = append(shots, sh)
	}
	return shots, nil
}

func (c *Controller) nodeShell(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.nodes[id]; n != nil && n.Hello != nil {
		return n.Hello.Shell
	}
	return ""
}

func (t *Task) saveShot(name string, data []byte) error {
	if !isPNG(data) {
		return errors.New("the browser produced no screenshot: the page may be too large (images over 1 MiB are not brought back), so try a smaller window")
	}
	return writeFileAtomic(filepath.Join(t.shotsDir(), name), data, 0o644)
}

// previewTargets decides what to render for the round. Mockup tasks render
// their variants; otherwise the plan's preview app or page, or the HTML pages
// this round wrote (index.html first).
func previewTargets(t *Task, plan *Plan) []shotTarget {
	repo := t.repoDir()
	exists := func(p string) bool {
		full, err := safeJoin(repo, p)
		if err != nil || strings.HasPrefix(p, "-") { // the path goes on the browser's command line on the node
			return false
		}
		st, err := os.Stat(full)
		return err == nil && st.Mode().IsRegular()
	}
	if plan.Mockup {
		var out []shotTarget
		for _, f := range listRepo(repo) {
			if strings.HasPrefix(f.Path, "mockups/") && strings.HasSuffix(strings.ToLower(f.Path), ".html") && strings.Count(f.Path, "/") == 1 {
				out = append(out, shotTarget{Label: strings.TrimSuffix(path.Base(f.Path), path.Ext(f.Path)), Page: f.Path})
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Page < out[j].Page })
		if len(out) > 3 {
			out = out[:3]
		}
		return out
	}
	if plan.PreviewCommand != "" && localURL(plan.PreviewURL) {
		return []shotTarget{{Label: "app", Cmd: plan.PreviewCommand, URL: plan.PreviewURL}}
	}
	if p := strings.TrimPrefix(strings.TrimSpace(plan.PreviewPage), "./"); p != "" && exists(p) {
		return []shotTarget{{Label: path.Base(p), Page: p}}
	}
	t.mu.Lock()
	touched := append([]string(nil), t.Touched...)
	t.mu.Unlock()
	var pages []string
	for _, f := range touched {
		if strings.HasSuffix(strings.ToLower(f), ".html") && !strings.HasPrefix(f, "mockups/") && exists(f) {
			pages = append(pages, f)
		}
	}
	sort.SliceStable(pages, func(i, j int) bool {
		bi, bj := path.Base(pages[i]) == "index.html", path.Base(pages[j]) == "index.html"
		if bi != bj {
			return bi
		}
		return pages[i] < pages[j]
	})
	if len(pages) == 0 && exists("index.html") {
		for _, f := range touched { // a stylesheet or script changed: show the main page
			if ext := strings.ToLower(path.Ext(f)); ext == ".css" || ext == ".js" {
				pages = append(pages, "index.html")
				break
			}
		}
	}
	if len(pages) > maxShotPages {
		pages = pages[:maxShotPages]
	}
	out := make([]shotTarget, len(pages))
	for i, p := range pages {
		out[i] = shotTarget{Label: strings.TrimSuffix(p, path.Ext(p)), Page: p}
	}
	return out
}

func (c *Controller) shotMessage(t *Task, kind, text string, shots []Shot) {
	t.addMsg(TaskMessage{Role: "assistant", Kind: kind, Text: text, Shots: shots})
}

// visualCheck renders what the round built, shows it in the thread and, when
// the planner can read images, reviews it. It never fails the task.
func (c *Controller) visualCheck(ctx context.Context, t *Task) {
	t.mu.Lock()
	t.appDown = false
	plan := t.Plan
	t.mu.Unlock()
	if plan == nil {
		return
	}
	targets := previewTargets(t, plan)
	if len(targets) == 0 {
		return
	}
	if !t.statusUnlessStopped(ctx, "testing") {
		return
	}
	t.logf("info", "Taking screenshots of %d page(s) at %d px and %d px wide.", len(targets), shotDesktopW, shotPhoneW)
	shots, err := c.renderShots(ctx, t, targets)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		t.logf("warn", "Screenshots skipped: %v", err)
		t.mu.Lock()
		t.appDown = appFault(err, targets[0].Cmd) != ""
		t.mu.Unlock()
		t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "Screenshots skipped: " + err.Error()})
		return
	}
	if plan.Mockup {
		c.shotMessage(t, "mockup", "Here are the variants. Pick one and I will build the real code from it, or reply below to ask for changes.", shots)
		return
	}
	c.shotMessage(t, "shots", "What it looks like at desktop (1280 px) and phone (390 px) width.", shots)
	t.mu.Lock()
	planner, orModel, looked := t.Planner, t.ORModel, t.Looked
	t.mu.Unlock()
	if looked {
		t.logf("info", "Visual review already done for these files.")
		return // a run that goes on after a pause or a restart: the review of these files is done and paid for
	}
	if err := c.checkPlannerVision(planner, orModel); err != nil {
		t.logf("info", "Visual review skipped: the planner cannot read images (%v)", err)
		return
	}
	for round := 1; round <= maxVisualRounds; round++ {
		changed, note, err := c.reviewShots(ctx, t, plan, shots, round)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			t.logf("warn", "Visual review stopped: %v", err)
			return
		}
		if len(changed) == 0 {
			t.setLooked()
			t.logf("info", "Visual review: %s", note)
			t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "Visual review: " + note})
			return
		}
		t.touch(changed...)
		t.logf("info", "Visual review round %d changed: %s", round, strings.Join(changed, ", "))
		t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: fmt.Sprintf("Visual review found problems (%s) and changed %s. Screenshots again:", note, strings.Join(changed, ", "))})
		shots, err = c.renderShots(ctx, t, targets)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			t.setLooked() // the review itself is paid for
			t.logf("warn", "Screenshots after the fix failed: %v", err)
			return
		}
		c.shotMessage(t, "shots", fmt.Sprintf("After visual fix %d.", round), shots)
	}
	t.setLooked()
}

func (t *Task) setLooked() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Looked = true
	t.saveLocked()
}

const visualSystem = `You are the lead engineer checking how a web page that your team just built actually looks. You are given screenshots of each page, a desktop one (1280 px wide) then a phone one (390 px wide), in that order, plus the request and the page source.

Check: does it match the request; is anything cut off, overlapping, unreadable (low contrast) or empty; does the phone layout scroll sideways or squeeze its content; are buttons and text a usable size on the phone. Ignore small taste differences.

If it looks right, answer with exactly:
<<<OK>>>

Otherwise start with one line "ISSUES: " followed by a short list of what is wrong, then output the corrected files, each one complete, and nothing else.
` + fileFormatHelp + `

` + editFormatHelp + `
Use edit blocks, not a complete file, to change a file of more than about 150 lines and every file that is not shown in full.`

// reviewShots asks the planner to judge the screenshots. It returns the files
// it changed (none when the page looks right) and a one-line note.
func (c *Controller) reviewShots(ctx context.Context, t *Task, plan *Plan, shots []Shot, round int) ([]string, string, error) {
	var imgs []llmImage
	var named strings.Builder
	for _, s := range shots {
		for _, n := range []struct{ kind, file string }{{"desktop", s.Desktop}, {"phone", s.Phone}} {
			raw, err := os.ReadFile(filepath.Join(t.shotsDir(), n.file))
			if err != nil {
				continue
			}
			imgs = append(imgs, llmImage{Media: "image/png", B64: base64.StdEncoding.EncodeToString(raw)})
			fmt.Fprintf(&named, "Image %d: %s, %s\n", len(imgs), s.Page, n.kind)
		}
	}
	if len(imgs) == 0 {
		return nil, "", errors.New("no screenshots to review")
	}
	budget := c.plannerBudget(t)
	var hint strings.Builder
	for _, s := range shots {
		hint.WriteString(s.Page + " ")
	}
	files := repoSnapshotFirst(t.repoDir(), budget/2, hint.String())
	user := t.instructionsBlock() + fmt.Sprintf("Request:\n%s\n\nProject: %s\n%s\n\nScreenshots, in order:\n%s\nProject files:\n%s",
		roundRequestText(t)+quotedBlock(t, 6000), plan.Title, plan.Summary, named.String(), files) + t.steeringText()
	resp, err := c.plannerCall(ctx, t, llmRequest{System: visualSystem, User: user, MaxTokens: t.plannerOut(16000, cloudWriteOut), MinTokens: writeNeed, Temperature: 0.2, Label: fmt.Sprintf("Visual review %d", round), Images: imgs})
	if err != nil {
		return nil, "", err
	}
	if len(resp.FileBlocks())+len(resp.EditBlocks()) == 0 {
		switch {
		case resp.Cut:
			return nil, "", fmt.Errorf("the review's answer was cut off before it changed anything: %s", cutReason(resp))
		case t.cloudPlanner() && (refused(resp) || strings.TrimSpace(resp.Text) == ""):
			return nil, "", errors.New(paidEmptyReason(resp))
		}
		return nil, "the screenshots look right.", nil
	}
	note := "layout problems"
	if i := strings.Index(resp.Text, "ISSUES:"); i >= 0 {
		note = firstLine(strings.TrimSpace(resp.Text[i+len("ISSUES:"):]), 200)
	}
	changed := t.writeAnswer(resp, files, "a visual fix", t.askedPlan(), nil)
	if len(changed) == 0 {
		return nil, "the screenshots look right.", nil
	}
	return changed, note, nil
}

// ---------- mockup tasks ----------

const mockupHelp = `

MOCKUP MODE. The user wants to choose a design before any real code is written. Do not plan the real application. Plan exactly 2 or 3 design variants of the page or screen they described, and set "mockup": true in the JSON.
- Each variant is one subtask with one file: mockups/a.html, mockups/b.html (and mockups/c.html). No other files, no test_command, no setup_command.
- Each file is a complete, self-contained HTML page: inline CSS, no external fonts, scripts, images or network requests; use realistic sample text. It must look good at 1280 px and at 390 px wide.
- Make the variants clearly different (layout, density, colour or style), and say in each subtask's instructions what makes it different. Subtasks are independent: no depends_on.`

// validateMockupPlan checks a mockup plan has two or three variant pages.
func validateMockupPlan(p *Plan) error {
	n := 0
	for _, s := range p.Subtasks {
		for _, f := range s.Files {
			if strings.HasPrefix(f, "mockups/") && strings.HasSuffix(strings.ToLower(f), ".html") && strings.Count(f, "/") == 1 {
				n++
			} else {
				return fmt.Errorf("a mockup plan may only contain files named mockups/<name>.html, not %s", f)
			}
		}
	}
	if n < 2 || n > 3 {
		return fmt.Errorf("a mockup plan needs 2 or 3 variants, not %d", n)
	}
	return nil
}

// handlePickVariant starts the real build from the chosen mockup variant.
func (c *Controller) handlePickVariant(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	var req struct {
		Page string `json:"page"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "pick a variant"})
		return
	}
	t.mu.Lock()
	ok := false
	if t.Status == "done" && t.Mockup {
		for i := len(t.Messages) - 1; i >= 0 && !ok; i-- {
			if t.Messages[i].Kind == "mockup" {
				for _, s := range t.Messages[i].Shots {
					ok = ok || s.Page == req.Page
				}
				break
			}
		}
	}
	t.mu.Unlock()
	if !ok {
		writeJSON(w, 409, map[string]string{"error": "there is no mockup waiting for that pick"})
		return
	}
	t.mu.Lock()
	t.Mockup = false
	t.mu.Unlock()
	c.startFollowUp(t, fmt.Sprintf("Build the real implementation from the mockup %s. Keep its layout, colours, typography and sample copy, and make it work as described in the original request: %s\nThe other variants in mockups/ were not chosen; leave them as they are.", req.Page, firstLine(t.Prompt, 1500)), nil, true)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleTaskShot serves a screenshot to the web UI.
func (c *Controller) handleTaskShot(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	raw, err := os.ReadFile(filepath.Join(t.shotsDir(), filepath.Base(r.URL.Query().Get("name"))))
	if err != nil || !isPNG(raw) {
		writeJSON(w, 404, map[string]string{"error": gone("screenshot")})
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Write(raw)
}
