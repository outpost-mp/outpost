package main

// Updates from this project's releases on GitHub, GitLab or Gitea/Forgejo (update_source.go). The controller checks the repository's latest
// release, downloads the binaries it needs (its own platform and the platforms of known nodes),
// checks each one against the release's SHA256SUMS, and stores them as ordinary uploaded releases.
// From there the Updates tab, node update path and rollback work exactly as for a manual upload.
// With auto-install on, idle nodes are updated and then the controller itself.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"outpost/internal/netguard"
)

const (
	ghDefaultRepo   = "outpost-mp/outpost"
	ghCheckInterval = 6 * time.Hour // default; Settings > Updates can change it
	ghMinHours      = 1             // shortest allowed, to stay clear of API rate limits
	ghMaxHours      = 24 * 30
	ghFirstCheck    = 2 * time.Minute
	maxSumsBytes    = 1 << 20
)

// ghUpdateState is what the Updates tab shows about the GitHub check.
type ghUpdateState struct {
	Checked time.Time `json:"checked,omitempty"`
	Latest  string    `json:"latest,omitempty"` // newest published version
	Error   string    `json:"error,omitempty"`
	Busy    string    `json:"busy,omitempty"` // "checking", "downloading <platform>"
	Fetched []string  `json:"fetched,omitempty"`
	Catalog string    `json:"catalog,omitempty"` // release whose model catalog is in use (catalog_remote.go); "" = built in
	// AddNodeTried is when the controller's own version was last fetched for Add node (controller_addnode.go).
	AddNodeTried time.Time `json:"-"`
	// run is the check these values are from (Controller.ghRuns). Choosing another repository or branch clears the state,
	// and with it run: a check that is still under way then changes nothing any more.
	run int
}

var errSourceChanged = errors.New("the update source was changed during the check, so its result was dropped")

type ghAsset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	APIURL string `json:"url"` // authenticated download endpoint; the only one that works for private repos
	Size   int64  `json:"size"`
}

// downloadURL picks the asset address: the API endpoint when a token is in use (private repos),
// the public download link otherwise.
func (a ghAsset) downloadURL(authed bool) string {
	if authed && a.APIURL != "" {
		return a.APIURL
	}
	return a.URL
}

// ghLegacyRepos are the repository's former addresses. GitHub redirects a
// renamed repository only for as long as nobody else takes the old account
// name, so nothing may keep fetching updates through them: a saved setting
// that names one is read as the default.
var ghLegacyRepos = []string{"markpruden/outpost", "64fedoras/outpost"}

func isLegacyRepo(path string) bool {
	for _, l := range ghLegacyRepos {
		if strings.EqualFold(path, l) {
			return true
		}
	}
	return false
}

var ghOwnerRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`)

// updConfig returns the configured source (its server type may still be unknown) and the
// decrypted token (may be empty). An unreadable setting falls back to the default repository.
func (c *Controller) updConfig() (updSource, string) {
	c.mu.Lock()
	src := c.updSourceLocked()
	enc := c.settings.GitHubTokenEnc
	c.mu.Unlock()
	token, _ := c.decrypt(enc)
	return src, token
}

func (c *Controller) updSourceLocked() updSource {
	if src, err := parseUpdateSource(c.settings.GitHubRepo, c.settings.UpdateHostKind); err == nil {
		return src
	}
	return defaultSource()
}

// updShownLocked is the source as the owner sees it: with the server type filled in (and the
// path trimmed) once a self-hosted server has said what it is.
func (c *Controller) updShownLocked() updSource {
	src := c.updSourceLocked()
	if k, ok := detectedKinds.Load(src.origin()); ok && src.Kind == "" {
		if r, err := src.withKind(k.(string)); err == nil {
			return r
		}
	}
	return src
}

// updResolved is updConfig with the server type known (asking the server if needed).
func (c *Controller) updResolved(ctx context.Context) (updSource, string, error) {
	src, token := c.updConfig()
	src, err := resolveSource(ctx, src)
	return src, token, err
}

type ghLatest struct {
	Tag    string    `json:"tag_name"`
	Assets []ghAsset `json:"assets"`
}

func ghAPIBase() string {
	if u := os.Getenv("OUTPOST_GITHUB_API"); u != "" { // for testing against a stub
		return strings.TrimRight(u, "/")
	}
	return "https://api.github.com"
}

// parseSums reads a sha256sum-style file into name -> lowercase hex digest.
func parseSums(b []byte) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || len(f[0]) != 64 {
			continue
		}
		m[strings.TrimPrefix(f[1], "*")] = strings.ToLower(f[0])
	}
	return m
}

func releaseFileName(platform string) string {
	goos, _, _ := strings.Cut(platform, "-")
	return "outpost-" + platform + exeSuffix(goos)
}

// allPlatforms are the five programs a release carries; Add node needs each one on the controller
// because the one-paste command downloads the node's program from the controller.
var allPlatforms = []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "windows-amd64"}

func otherPlatforms(all []string, skip string) []string {
	var out []string
	for _, p := range all {
		if p != skip {
			out = append(out, p)
		}
	}
	return out
}

// fetchForAddNode runs when the Add node dialog asks for a code: a fresh controller only holds its own
// platform's program (the update check fetches the platforms in use), so the one-paste command would fail
// for a first Windows, Mac or Arm node. It makes the update check fetch all five from the signed release.
// It does nothing when update checks are off, when everything is here, or when a check is already running.
func (c *Controller) fetchForAddNode() {
	if netguard.On() { // local-only mode: the check would refuse
		return
	}
	stale := len(c.addNodeNeeds()) > 0 // reads files, so before taking the lock
	c.mu.Lock()
	missing := false
	for _, p := range allPlatforms {
		if c.releases[p] == nil {
			missing = true
		}
	}
	off := c.settings.GitHubUpdatesOff
	// A check that failed a moment ago is not repeated by every click: a platform that cannot be fetched
	// (a branch build without it, a bad checksum) would otherwise be downloaded again each time.
	failedLately := c.ghState.Error != "" && time.Since(c.ghState.Checked) < 10*time.Minute
	// Everything is stored, but not all of it is this controller's version: the controller's own version is still to fetch
	// (controller_addnode.go). Not repeated by every click after a failed try.
	staleOnly := !missing && stale && time.Since(c.ghState.AddNodeTried) > 10*time.Minute
	if (!missing && !staleOnly) || off || !c.ghRunning || failedLately {
		c.mu.Unlock()
		return
	}
	c.ghWantAll = true
	busy := c.ghState.Busy != ""
	if c.ghAllQueued {
		c.mu.Unlock()
		return
	}
	c.ghAllQueued = true
	c.mu.Unlock()
	go func() {
		defer func() {
			if p := recover(); p != nil { // running after a fault (crash.go)
				defer crashAfterCleanup("fetchForAddNode", p)()
			}
			c.mu.Lock()
			c.ghAllQueued = false
			c.mu.Unlock()
		}()
		// A check that is already running only fetches the platforms in use: wait for it, then run ours.
		for i := 0; busy && i < 600; i++ {
			time.Sleep(ghBusyPoll)
			c.mu.Lock()
			busy = c.ghState.Busy != ""
			c.mu.Unlock()
		}
		_, _ = c.checkGitHub(context.Background())
	}()
}

// ghBusyPoll is how often fetchForAddNode looks whether the running check has ended. Tests shorten it.
var ghBusyPoll = time.Second

// neededPlatformsLocked lists the platforms worth downloading: this controller's and every known node's.
func (c *Controller) neededPlatformsLocked() []string {
	if c.ghWantAll {
		return append([]string{thisPlatform()}, otherPlatforms(allPlatforms, thisPlatform())...)
	}
	seen := map[string]bool{thisPlatform(): true}
	out := []string{thisPlatform()}
	for _, n := range c.nodes {
		if n.Hello == nil {
			continue
		}
		if p := platformKey(n.Hello.OS, n.Hello.Arch); !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// setGH changes the state for the check run and says whether that check still counts.
func (c *Controller) setGH(run int, f func(s *ghUpdateState)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ghState.run != run {
		return false
	}
	f(&c.ghState)
	return true
}

// checkGitHub looks up the latest release and stores any newer binaries. It returns the version
// found. Only one check runs at a time.
func (c *Controller) checkGitHub(ctx context.Context) (string, error) {
	if netguard.On() {
		return "", errors.New("local-only mode is on: the update check is off (upload a release by hand under Updates)")
	}
	c.mu.Lock()
	if c.ghState.Busy != "" {
		c.mu.Unlock()
		return "", errCheckRunning
	}
	c.ghRuns++
	run := c.ghRuns
	c.ghState.Busy, c.ghState.run = "checking", run
	c.mu.Unlock()
	latest, fetched, err := c.checkGitHubRun(ctx, run)
	if !netguard.Unreachable(err) && !errors.Is(err, errSourceChanged) {
		c.fetchAddNodeCopies(ctx, run)
	}
	counts := c.setGH(run, func(s *ghUpdateState) {
		s.Busy, s.Checked, s.Latest = "", time.Now(), latest
		s.Fetched = fetched
		s.Error = ""
		if err != nil {
			s.Error = explainErr(err)
		}
	})
	if !counts {
		log.Printf("the check for a new release: %v", errSourceChanged)
		return "", errSourceChanged
	}
	if err != nil {
		when := "at the next interval"
		if netguard.Unreachable(err) {
			when = fmt.Sprintf("in %d minutes", int(ghUnreachedWait.Minutes()))
		}
		log.Printf("the check for a new release failed; it runs again %s: %v", when, explainErr(err))
	}
	return latest, err
}

var errCheckRunning = errors.New("a check is already running: wait for it to finish")

// fetchFailed is what went wrong with the downloads of one check; down is one that lost the connection, or nil.
type fetchFailed struct {
	msg  string
	down error
}

func (e *fetchFailed) Error() string { return e.msg }
func (e *fetchFailed) Unwrap() error { return e.down }

func (c *Controller) checkGitHubRun(ctx context.Context, run int) (latest string, fetched []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	src, token, err := c.updResolved(ctx)
	if err != nil {
		return "", nil, err
	}
	branch := c.ghBranch()
	var rel ghLatest
	if branch == "" {
		if rel, err = src.latestRelease(ctx, token); err != nil {
			return "", nil, err
		}
	} else {
		builds, err := c.ghBranchBuilds(ctx, src, token)
		if err != nil {
			return "", nil, err
		}
		b, ok := builds[branch]
		if !ok {
			return "", nil, fmt.Errorf("branch %q has no build on %s (builds are published when the branch is pushed)", branch, src.label())
		}
		rel = b
	}
	latest = strings.TrimPrefix(rel.Tag, "v")
	if !usableVersion(latest) {
		return "", nil, fmt.Errorf("unexpected release tag %q", rel.Tag)
	}
	c.mu.Lock()
	plats := c.neededPlatformsLocked()
	have := map[string]string{}
	for p, r := range c.releases {
		have[p] = r.Version
	}
	c.mu.Unlock()
	var want []string
	for _, p := range plats {
		if v, ok := have[p]; ghWantFetch(branch, v, ok, latest) {
			want = append(want, p)
		}
	}
	assets := map[string]ghAsset{}
	for _, a := range rel.Assets {
		assets[a.Name] = a
	}
	sumAsset, ok := assets["SHA256SUMS"]
	if !ok {
		return latest, nil, errors.New("release " + rel.Tag + " has no SHA256SUMS file; not installing")
	}
	sr, err := src.get(ctx, sumAsset.downloadURL(token != ""), "application/octet-stream", token)
	if err != nil {
		return latest, nil, err
	}
	sumBytes, err := io.ReadAll(io.LimitReader(sr.Body, maxSumsBytes))
	sr.Body.Close()
	if err != nil {
		return latest, nil, err
	}
	if sumsSigRequired(src, branch) {
		if err := checkSumsSig(ctx, src, rel.Tag, assets, sumBytes, token); err != nil {
			return latest, nil, err
		}
	}
	sums := parseSums(sumBytes)
	if branch == "" { // a branch build never changes the suggested-models list
		if err := c.updateCatalog(ctx, run, src, rel, latest, sums, token); err != nil {
			log.Printf("the model catalog was not updated; the current one stays: %v", explainErr(err))
		}
	}
	if len(want) == 0 {
		return latest, nil, nil
	}
	var errs []string
	var down error // a download that lost the connection, so the next check comes soon
	for _, p := range want {
		name := releaseFileName(p)
		a, ok := assets[name]
		wantSum := sums[name]
		if !ok || wantSum == "" {
			errs = append(errs, name+" is not in release "+rel.Tag)
			continue
		}
		if !c.setGH(run, func(s *ghUpdateState) { s.Busy = "downloading " + p }) {
			return "", nil, errSourceChanged
		}
		if err := c.fetchReleaseAsset(ctx, run, src, a, wantSum, latest, token); err != nil {
			if errors.Is(err, errSourceChanged) {
				return "", nil, err
			}
			if netguard.Unreachable(err) && ctx.Err() == nil { // not: a slow line that used up this check's time
				down = err
			}
			errs = append(errs, name+": "+err.Error())
			continue
		}
		fetched = append(fetched, p)
	}
	if len(errs) > 0 {
		err = &fetchFailed{strings.Join(errs, "; "), down}
	}
	return latest, fetched, err
}

// downloadReleaseAsset downloads one binary into a temporary file next to the stored releases and
// verifies its SHA-256 and that it is an Outpost binary of the announced version. The caller owns the
// returned file (installs or removes it).
func (c *Controller) downloadReleaseAsset(ctx context.Context, src updSource, a ghAsset, wantSum, wantVersion, token string) (string, error) {
	if err := os.MkdirAll(c.releasesDir(), 0o700); err != nil {
		return "", err
	}
	resp, err := src.get(ctx, a.downloadURL(token != ""), "application/octet-stream", token)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if err := roomForUpdate(c.releasesDir(), resp.ContentLength); err != nil {
		return "", fmt.Errorf("the controller: %w", err)
	}
	tmp, err := os.CreateTemp(c.releasesDir(), ".github-*")
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			os.Remove(tmp.Name())
		}
	}()
	_, err = io.Copy(tmp, io.LimitReader(resp.Body, maxUploadBytes+1))
	tmp.Close()
	if err != nil {
		return "", err
	}
	sum, size, err := fileSHA256(tmp.Name())
	if err != nil {
		return "", err
	}
	if size > maxUploadBytes {
		return "", errors.New("the file is larger than a release should be, so it was not kept: check the update source in Settings")
	}
	if sum != wantSum {
		return "", errors.New("the download does not match SHA256SUMS and was discarded: try again")
	}
	_, ver, err := inspectBinary(tmp.Name())
	if err != nil {
		return "", err
	}
	if ver != wantVersion {
		return "", fmt.Errorf("the binary says it is version %s but the release is %s, so it was discarded: pick another release", ver, wantVersion)
	}
	ok = true
	return tmp.Name(), nil
}

// fetchReleaseAsset downloads one binary next to the stored releases, verifies its SHA-256 and
// that it is an Outpost binary of the announced version, then stores it like an upload.
func (c *Controller) fetchReleaseAsset(ctx context.Context, run int, src updSource, a ghAsset, wantSum, wantVersion, token string) error {
	tmp, err := c.downloadReleaseAsset(ctx, src, a, wantSum, wantVersion, token)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	_, err = c.installReleaseIf(tmp, a.Name, func() error { // the download took a while: this may no longer be the chosen source
		if c.ghState.run != run {
			return errSourceChanged
		}
		if c.rollout.running() { // the nodes still waiting would be left with a build that no first node tried
			return errors.New("the nodes are being updated to the release that is stored now: check again when that is done")
		}
		return nil
	})
	return err
}

// ghEnabled reports whether periodic checks are on (default on).
func (c *Controller) ghEnabled() (check, auto bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.settings.GitHubUpdatesOff, c.settings.GitHubAutoInstall
}

// ghInterval is the time between periodic checks: the saved setting, or the default.
func (c *Controller) ghInterval() time.Duration {
	c.mu.Lock()
	h := c.settings.GitHubCheckHours
	c.mu.Unlock()
	if h < ghMinHours {
		return ghCheckInterval
	}
	if h > ghMaxHours {
		h = ghMaxHours
	}
	return time.Duration(h) * time.Hour
}

// ghLoop wakes every minute so a changed interval applies at once, and checks when the
// interval has passed since the last attempt.
func (c *Controller) ghIntervalLocked() time.Duration {
	h := c.settings.GitHubCheckHours
	if h < ghMinHours {
		return ghCheckInterval
	}
	if h > ghMaxHours {
		h = ghMaxHours
	}
	return time.Duration(h) * time.Hour
}

// ghUnreachedWait is the time to the next periodic check after one that could not reach the server, so updates come
// back soon after the internet does and not hours later.
const ghUnreachedWait = 15 * time.Minute

func ghCheckDue(since, every time.Duration, unreached bool) bool {
	if unreached {
		every = min(every, ghUnreachedWait)
	}
	return since >= every
}

func (c *Controller) ghLoop() {
	time.Sleep(ghFirstCheck)
	var last time.Time
	unreached := false
	for {
		c.mu.Lock()
		rolling := c.rollout.running()
		c.mu.Unlock()
		// A rollout is not disturbed by a newer release (fetchReleaseAsset): the check comes right after it.
		if !rolling && ghCheckDue(time.Since(last), c.ghInterval(), unreached) {
			var checked bool
			if checked, unreached = c.ghPeriodic(); checked {
				last = time.Now()
			}
		}
		time.Sleep(time.Minute)
	}
}

// ghPeriodic is one periodic check. checked is false when it did not come to one, and is due again in a minute: somebody
// else's check was running, which installs nothing by itself, or the source was changed in the middle of it.
func (c *Controller) ghPeriodic() (checked, unreached bool) {
	check, auto := c.ghEnabled()
	if !check {
		return true, false
	}
	_, err := c.checkGitHub(context.Background())
	if errors.Is(err, errCheckRunning) || errors.Is(err, errSourceChanged) {
		return false, false
	}
	if err == nil && auto && c.ghBranch() == "" {
		c.autoInstall()
	}
	return true, netguard.Unreachable(err)
}

// tasksBusy is true while a task is working (activeStatus: planning, running,
// building, testing or fixing), and not only waiting for its project (workingLocked) or for a person's answer that
// outlives a restart (onlyAsksLocked). It takes c.mu and each task's lock in turn,
// never both at once, so the caller must not hold c.mu.
func (c *Controller) tasksBusy() bool {
	c.mu.Lock()
	list := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		list = append(list, t)
	}
	c.mu.Unlock()
	for _, t := range list {
		t.mu.Lock()
		busy := t.workingLocked() && !t.onlyAsksLocked() || (t.holdsProject || t.Pushing) && t.Status == "done" // done, but its commit and push go on, and the next task is about to start
		t.mu.Unlock()
		if busy {
			return true
		}
	}
	return false
}

// nodeUpdateWait caps how long autoInstall holds the controller update for node downloads.
var nodeUpdateWait = 10 * time.Minute

// nodeUpdatePoll is how often waitNodeUpdates looks at the node update states.
var nodeUpdatePoll = 250 * time.Millisecond

// waitNodeUpdates blocks until none of ids is still sent, downloading or installing, or until
// max has passed. It reports whether they all settled.
func (c *Controller) waitNodeUpdates(ids []string, max time.Duration) bool {
	deadline := time.Now().Add(max)
	for {
		c.mu.Lock()
		busy := false
		for _, id := range ids {
			if u := c.peekLiveLocked(id).update; u != nil && (u.State == "sent" || u.State == "downloading" || u.State == "installing") {
				busy = true
			}
		}
		c.mu.Unlock()
		if !busy {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(nodeUpdatePoll)
	}
}

// autoInstall updates idle nodes (one per system first, rollout.go), waits for that to end, then
// updates the controller once no node update is in flight and no task is working. When the first
// nodes fail, the controller is left alone. Anything skipped (busy node, running task) is retried
// by the next check.
// It never installs a version at or below the hold set by a rollback. The controller is never
// restarted while files are moving (restart_hold.go): this run skips it and the next check tries again.
func (c *Controller) autoInstall() {
	c.mu.Lock()
	hold := c.settings.GitHubHoldVersion
	wasOn := !c.settings.GitHubUpdatesOff && c.settings.GitHubAutoInstall
	var ids []string
	sameSystem := false // a node that runs the controller's own build is among them
	// proven: a connected node of the controller's system runs the new version already (an earlier check updated it and
	// put the controller off), so a node that still cannot update must not keep the controller back for good.
	proven, own := false, c.releases[thisPlatform()]
	for id, n := range c.nodes {
		same := n.Hello != nil && platformKey(n.Hello.OS, n.Hello.Arch) == thisPlatform()
		if rel := c.updateCandidateLocked(n); rel != nil && c.peekLiveLocked(id).conn != nil && (hold == "" || compareVersions(rel.Version, hold) > 0) {
			ids = append(ids, id)
			sameSystem = sameSystem || same
		}
		proven = proven || same && !n.Local && c.peekLiveLocked(id).conn != nil && own != nil && n.Hello.AgentVersion == own.Version
	}
	c.mu.Unlock()
	sort.Strings(ids)
	var ran *rolloutState     // the rollout of this run
	ours := map[string]bool{} // nodes whose update this run started and then waited for
	if len(ids) > 0 {
		// One node first (rollout.go). A rollout already running is left alone.
		if r, err := c.beginRollout(ids); err != nil {
			if !proven {
				// No node tried the new version (all busy, or refused before the start), so the controller does not take
				// it either: it used to go on and update itself to a build nothing had run. The next check tries again.
				log.Printf("the automatic update did not install, and the controller stays on %s; the next check tries again, or install it from the Nodes page: %v", Version, explainErr(err))
				return
			}
			log.Printf("the automatic update of the remaining nodes did not start; install it from the Nodes page: %v", explainErr(err))
		} else {
			ran = r
			// The rollout runs on for minutes after beginRollout returns. Wait for it here, as Update
			// everything does: without this the controller check below always saw a running rollout
			// and the controller stayed on the old version until the next check, hours later.
			if state, text := c.waitRolloutEnd(ran); state != "done" {
				log.Printf("auto-install: the node update did not finish (%s), so the controller is not updated: %s", state, text)
				return
			}
			// The controller serves the node downloads, so restarting it mid-download would cut them
			// off. Wait until each node has its binary installed ("restarting") or has failed.
			if !c.waitNodeUpdates(ids, nodeUpdateWait) {
				// Restarting now would cut those downloads off; the next check tries again.
				log.Printf("auto-install: node updates still running after %s; the controller update waits for the next check", nodeUpdateWait)
				return
			}
			for _, id := range ids {
				ours[id] = true
			}
		}
	}
	c.mu.Lock()
	// The wait above can take many minutes. A version put on hold meanwhile (someone rolled a node back, or a
	// node's trial of it failed) or automatic install switched off must stop the controller's own update too.
	hold = c.settings.GitHubHoldVersion
	if wasOn && (c.settings.GitHubUpdatesOff || !c.settings.GitHubAutoInstall) {
		c.mu.Unlock()
		log.Printf("auto-install: switched off while the nodes updated; the controller stays on %s", Version)
		return
	}
	rel := c.controllerReleaseLocked()
	ok := rel != nil && (hold == "" || compareVersions(rel.Version, hold) > 0) && !c.rollout.running() && !c.everything.running() && !c.restartHold.active() &&
		!ran.untestedLocked(rel) // a newer build arrived meanwhile: the next check tests it on one node first
	if ok && sameSystem && !proven && ran.skippedLocked(thisPlatform()) {
		// Nodes of other systems passed, but none that runs the controller's own build could start (all busy): that
		// build is still untried, and a node here could have tried it.
		ok = false
		log.Printf("auto-install: no node with the controller's system (%s) tried %s, so the controller stays on %s until one has", thisPlatform(), rel.Version, Version)
	}
	if ok {
		for id, lv := range c.lives {
			u := lv.update
			if u == nil {
				continue
			}
			if ours[id] && u.State == "restarting" {
				continue // waited for above: its binary is installed, so it needs nothing more from this controller
			}
			if time.Since(u.Updated) < 10*time.Minute && (u.State == "sent" || u.State == "downloading" || u.State == "installing" || u.State == "restarting") {
				ok = false
			}
		}
	}
	c.mu.Unlock()
	if !ok {
		return
	}
	if c.tasksBusy() {
		if len(ours) > 0 {
			log.Printf("auto-install: a task is running after the nodes updated; the controller update waits for the next check")
		}
		return
	}
	if list := c.transfers(); len(list) > 0 {
		log.Printf("auto-install: the controller update waits for the next check; still moving: %s", strings.Join(list, "; "))
		return
	}
	log.Printf("auto-install: updating the controller to %s", rel.Version)
	if err := c.restartIntoRelease(rel, "auto-install"); err != nil {
		log.Printf("the automatic update of the controller did not install; install it from the Nodes page: %v", explainErr(err))
	}
}

// waitRolloutEnd blocks until this node rollout has ended and returns its last state
// and text ("done" when no node failed). The rollout bounds itself (rolloutBackWait and the
// check waits, for each wave), so this does too.
func (c *Controller) waitRolloutEnd(r *rolloutState) (state, text string) {
	for {
		c.mu.Lock()
		ended := r.Ended != nil
		state, text = r.State, r.Text
		c.mu.Unlock()
		if ended {
			return state, text
		}
		time.Sleep(rolloutPoll)
	}
}

// holdAfterRollbackLocked stops auto-install from re-applying the version that was just left.
func (c *Controller) holdAfterRollbackLocked(from string) {
	c.holdNo++
	if from != "" && c.rollout.running() {
		c.rollout.wentBack = from // no further wave starts (putOnHold): the hold itself may be on this version already
	}
	if from != "" && compareVersions(from, c.settings.GitHubHoldVersion) > 0 {
		c.settings.GitHubHoldVersion = from
		c.saveSettingsKeptLocked()
	}
}

// holdOwnTrialFailed is the controller's own start after an update of it failed: that version could not start here and
// left a note when it went back to this one (update_trial.go). Without a hold the next check would install it again.
func (c *Controller) holdOwnTrialFailed() {
	if inContainer() {
		return
	}
	failed, msg, _ := strings.Cut(takeTrialFailed(c.agentDir()), "\n")
	// A note about this version or an older one is left over: that version runs after all, or a newer one was installed.
	if msg == "" || !holdVersionRe.MatchString(failed) || compareVersions(failed, Version) <= 0 {
		return
	}
	c.mu.Lock()
	c.holdAfterRollbackLocked(failed)
	c.mu.Unlock()
	msg = clipBytes(msg, 300)
	log.Printf("the update of the controller to %s failed, and automatic install skips it now: %s", failed, msg)
	go c.deliverNotification("update_failed", "Update rolled back", "Controller: "+msg+" Automatic install skips that version.", "")
}

func (c *Controller) ghView() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ghViewLocked()
}

func (c *Controller) ghViewLocked() map[string]any {
	s := c.ghState
	src := c.updShownLocked()
	return map[string]any{
		"check_hours": int(c.ghIntervalLocked() / time.Hour), "enabled": !c.settings.GitHubUpdatesOff, "auto_install": c.settings.GitHubAutoInstall,
		"hold": c.settings.GitHubHoldVersion, "signed": sumsSigRequired(src, c.settings.GitHubBranch), "repo": src.URL(), "host": src.label(), "branch": c.settings.GitHubBranch,
		"checked": s.Checked, "latest": s.Latest, "error": s.Error, "busy": s.Busy, "fetched": s.Fetched, "catalog": s.Catalog,
	}
}

// handleCheckGitHub runs a check now, whatever the periodic setting is.
func (c *Controller) handleCheckGitHub(w http.ResponseWriter, r *http.Request) {
	latest, err := c.checkGitHub(r.Context())
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	v := c.ghView()
	v["latest"] = latest
	writeJSON(w, 200, v)
}

// handleTestGitHub checks a repository and token without saving them. Empty fields fall back to
// the saved ones, so the owner can test the stored token without retyping it; the saved token is
// only used when the repository is on the same server as the saved one.
func (c *Controller) handleTestGitHub(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Repo  string  `json:"repo"`
		Kind  *string `json:"kind"`
		Token string  `json:"token"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)
	saved, savedTok := c.updConfig()
	src := saved
	if strings.TrimSpace(req.Repo) != "" || req.Kind != nil {
		c.mu.Lock()
		kind := c.settings.UpdateHostKind
		c.mu.Unlock()
		if req.Kind != nil {
			kind = *req.Kind
		}
		var err error
		if src, err = parseUpdateSource(req.Repo, kind); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	src, err := resolveSource(ctx, src)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	token := ""
	if t := strings.TrimSpace(req.Token); t != "" {
		token = t
	} else if savedR, err := resolveSource(ctx, saved); err == nil && savedR.tokenOrigin() == src.tokenOrigin() {
		token = savedTok
	}
	private, err := src.repoPrivate(ctx, token)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	rel, err := src.latestRelease(ctx, token)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": "repository found, but no usable release: " + err.Error()})
		return
	}
	hasSums := false
	for _, a := range rel.Assets {
		if a.Name == "SHA256SUMS" {
			hasSums = true
		}
	}
	msg := fmt.Sprintf("Connected to %s (%s, %s). Latest release %s", src.URL(), src.label(), map[bool]string{true: "private", false: "public"}[private], rel.Tag)
	if hasSums {
		msg += " has a SHA256SUMS file."
	} else {
		msg += " has no SHA256SUMS file, so its binaries would not be installed."
	}
	if src.Scheme == "http" {
		msg += " The address is plain http://, so the token and the downloads are not encrypted."
	}
	writeJSON(w, 200, map[string]any{"ok": true, "repo": src.URL(), "host": src.label(), "private": private, "latest": strings.TrimPrefix(rel.Tag, "v"), "sums": hasSums, "message": msg})
}

// ---- branch builds ----
//
// CI publishes every build of a listed branch as a GitHub prerelease tagged v<X.Y.Z>-<slug>.<run>
// (see .github/workflows/build-branch.yml), with the same SHA256SUMS as a normal release. The
// "latest release" endpoint never returns a prerelease, so the Stable channel is unaffected.
// A controller set to a branch follows that branch's newest prerelease; everything after the
// download (preflight, canary rollout, trial and rollback) is the same as for any release.

var (
	ghBranchRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,11}$`)
	ghBuildTag  = regexp.MustCompile(`^v([0-9]+\.[0-9]+\.[0-9]+)-([a-z0-9][a-z0-9-]{0,11})\.([0-9]+)$`)
	ghListLimit = 4 << 20
)

// ghBranch returns the selected branch channel; "" is Stable.
func (c *Controller) ghBranch() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !ghBranchRe.MatchString(c.settings.GitHubBranch) {
		return ""
	}
	return c.settings.GitHubBranch
}

// ghWantFetch decides whether the binary for a platform must be downloaded. Stable only takes
// something newer, except that it replaces a stored branch build. A branch takes whatever its
// newest build is (an older one is stored but never offered as an update).
func ghWantFetch(branch, have string, haveOK bool, latest string) bool {
	if !haveOK || have == latest {
		return !haveOK
	}
	if branch != "" {
		return true
	}
	return compareVersions(latest, have) > 0 || isPrerelease(have)
}

// ghBranchBuilds lists the repository's branch builds (prereleases), newest per branch.
func (c *Controller) ghBranchBuilds(ctx context.Context, src updSource, token string) (map[string]ghLatest, error) {
	list, err := src.listReleases(ctx, token)
	if err != nil {
		return nil, err
	}
	out := map[string]ghLatest{}
	for _, r := range list {
		m := ghBuildTag.FindStringSubmatch(r.Tag)
		if m == nil || !r.Prerelease || r.Draft {
			continue
		}
		if cur, ok := out[m[2]]; !ok || compareVersions(r.Tag, cur.Tag) > 0 {
			out[m[2]] = r.ghLatest
		}
	}
	return out, nil
}

// handleGitHubBranches answers the Updates tab's dropdown with the branches that have a build
// on GitHub right now (fetched live on every call).
func (c *Controller) handleGitHubBranches(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	src, token, err := c.updResolved(ctx)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	builds, err := c.ghBranchBuilds(ctx, src, token)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	type row struct {
		Branch  string `json:"branch"`
		Version string `json:"version"`
	}
	rows := []row{}
	for b, rel := range builds {
		rows = append(rows, row{b, strings.TrimPrefix(rel.Tag, "v")})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Branch < rows[j].Branch })
	writeJSON(w, 200, map[string]any{"branches": rows, "selected": c.ghBranch()})
}

// handleGitHubHold sets the rollback hold (auto-install skips that version and older) to
// the given value, or clears it with "". A rollback sets it; the lab update check
// (testing/lab_features.py) puts back the value it found, so a test rollback does not
// leave auto-install held.
func (c *Controller) handleGitHubHold(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	v := strings.TrimPrefix(strings.TrimSpace(req.Version), "v")
	if v != "" && !holdVersionRe.MatchString(v) {
		writeJSON(w, 400, map[string]string{"error": "that is not a version number: write it like 1.4.2"})
		return
	}
	if err := c.saveSettings(func(s *Settings) error { s.GitHubHoldVersion = v; return nil }, nil); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	log.Printf("update hold set to %q", v)
	writeJSON(w, 200, c.ghView())
}

// holdVersionRe accepts a release ("1.5.2") or a branch build ("1.5.2-dev.93", "1.5.2-my-branch.7"), which a rollback on the
// dev channel sets and the lab check must be able to put back.
var holdVersionRe = regexp.MustCompile(`^\d+(\.\d+){1,3}(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+){0,3})?$`)

// handleGitHubChannel switches between Stable ("") and a branch, then checks at once.
func (c *Controller) handleGitHubChannel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Branch string `json:"branch"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	b := strings.TrimSpace(req.Branch)
	if b != "" && !ghBranchRe.MatchString(b) {
		writeJSON(w, 400, map[string]string{"error": "that is not a branch name Outpost builds"})
		return
	}
	changed := false
	if err := c.saveSettings(func(s *Settings) error {
		if changed = s.GitHubBranch != b; changed { // versions of another channel are unrelated to the rollback hold
			s.GitHubBranch, s.GitHubHoldVersion = b, ""
		}
		return nil
	}, func() {
		if changed {
			c.ghState = ghUpdateState{}
		}
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	log.Printf("update channel set to %q", b)
	if changed {
		go c.checkGitHub(context.Background())
	}
	writeJSON(w, 200, c.ghView())
}
