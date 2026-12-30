package main

// A settled llama.cpp build. Without a pin in Settings, nodes used to install the newest llama.cpp release
// before every model load, and llama.cpp publishes several builds a day. Now the controller keeps one
// "settled" build for every node and moves it rarely: when the settled build is 7 days old (or an admin clicks
// Update llama.cpp), the next node that loads a model on its own tries the newest build first. When that node
// has loaded a model and answered a short call, the build waits a day more and then becomes the settled one,
// which the other nodes pick up at their next load. A build that failed its trial (the node refused it, a
// model did not load on it, the short call failed) is never tried again; a trial that simply never got its
// chance (the node was off or idle for 48 hours, the download failed) is dropped and may be tried later. A pin in Settings
// wins over all of this, a model marked as needing a special build still gets the newest release, and pools
// always use the settled build so every member speaks the same protocol.
//
// Nodes on Outpost's own compatible builds (variants ending in -compat or -compat-metal) are held to a settled
// build of their own, one per variant. Those builds exist only for the versions llama.cpp numbers v1.2.0, about
// one a week, and llama.cpp publishes no files of its own under those tags, so a tag that suits one group never
// has a file for the other.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// Timings, shortened by tests.
var (
	settledMinAge = 7 * 24 * time.Hour // a settled build is kept at least this long
	settledSoak   = 24 * time.Hour     // a proven trial build waits this long before the rest follow
	trialExpiry   = 48 * time.Hour     // a trial that never proves itself is dropped
)

type settledState struct {
	Build      string            `json:"build"` // the build every node is held to
	Since      time.Time         `json:"since"`
	Trial      string            `json:"trial,omitempty"` // a newer build being tried on one node
	TrialNode  string            `json:"trial_node,omitempty"`
	TrialStart time.Time         `json:"trial_start,omitempty"`
	Proven     time.Time         `json:"proven,omitempty"` // the trial node loaded a model and answered a call
	Force      bool              `json:"force,omitempty"`  // an admin asked to move now
	Failed     map[string]string `json:"failed,omitempty"` // build -> why it is not tried again

	PoolFailed map[string]poolFail `json:"pool_failed,omitempty"` // builds that failed in a pool while the one before worked; only in the shared state (pool_newbuild.go)

	Compat map[string]*settledState `json:"compat,omitempty"` // the compatible builds' own states, by variant
}

// isCompatVariant says whether variant is one of Outpost's own compatible builds.
func isCompatVariant(variant string) bool { return strings.Contains(variant, "-compat") }

// track is the state that holds nodes of variant: the shared one, or the variant's own for a compatible build.
func (st *settledState) track(variant string) *settledState {
	if !isCompatVariant(variant) {
		return st
	}
	if st.Compat == nil {
		st.Compat = map[string]*settledState{}
	}
	if st.Compat[variant] == nil {
		st.Compat[variant] = &settledState{}
	}
	return st.Compat[variant]
}

var versionTagRe = regexp.MustCompile(`^v[0-9]+(\.[0-9]+)+$`)

// compareBuilds orders two llama.cpp tags of the same kind (b6789 or v1.2.0). ok is false when they cannot be compared.
func compareBuilds(a, b string) (cmp int, ok bool) {
	if na, nb := buildNumber(a), buildNumber(b); na >= 0 && nb >= 0 {
		return na - nb, true
	}
	if versionTagRe.MatchString(a) && versionTagRe.MatchString(b) {
		return compareVersions(a, b), true
	}
	return 0, false
}

// buildNewer says whether a is a newer llama.cpp tag than b (tags that cannot be compared count as different = newer).
func buildNewer(a, b string) bool {
	if cmp, ok := compareBuilds(a, b); ok {
		return cmp > 0
	}
	return a != b
}

func highestBuild(have []string) string {
	best := ""
	for _, h := range have {
		if h != "" && (best == "" || buildNewer(h, best)) {
			best = h
		}
	}
	return best
}

func (st *settledState) fail(build, why string) {
	if st.Failed == nil {
		st.Failed = map[string]string{}
	}
	if len(st.Failed) >= 20 {
		st.Failed = map[string]string{}
	}
	st.Failed[build] = why
	if st.Trial == build {
		st.Trial, st.TrialNode, st.TrialStart, st.Proven = "", "", time.Time{}, time.Time{}
	}
}

func (st *settledState) settle(now time.Time) {
	st.Build, st.Since = st.Trial, now
	st.Trial, st.TrialNode, st.TrialStart, st.Proven = "", "", time.Time{}, time.Time{}
}

// latest is the newest time noted in the state.
func (st *settledState) latest() time.Time {
	last := st.Since
	for _, t := range []time.Time{st.TrialStart, st.Proven} {
		if t.After(last) {
			last = t
		}
	}
	return last
}

// decide returns the build node should run (empty when nothing is known and the caller should use the
// newest) and says whether the state changed. have lists the builds the nodes run now; newest is the newest
// release that has a binary for the node's variant.
func (st *settledState) decide(now time.Time, node, newest string, have []string) (string, bool) {
	changed := false
	for _, t := range []*time.Time{&st.Since, &st.TrialStart, &st.Proven} {
		if t.After(now.Add(clockFuture)) { // noted while the clock was ahead: the wait starts again instead of lasting for years
			*t, changed = now, true
		}
	}
	if st.Build == "" {
		if st.Build = highestBuild(have); st.Build == "" {
			st.Build = newest
		}
		if st.Build == "" {
			return "", false
		}
		st.Since, changed = now, true
	}
	if st.Trial != "" && st.Proven.IsZero() && now.Sub(st.TrialStart) > trialExpiry {
		// Nothing is known against the build: its node was off, asleep, pooled or never finished a load.
		// The trial is dropped, not failed, so the build (or a newer one) is tried again at the next load.
		st.Trial, st.TrialNode, st.TrialStart = "", "", time.Time{}
		changed = true
	}
	if st.Trial != "" && !st.Proven.IsZero() && now.Sub(st.Proven) >= settledSoak {
		st.settle(now)
		changed = true
	}
	if st.Trial == "" && newest != "" && st.Failed[newest] == "" && buildNewer(newest, st.Build) && (st.Force || now.Sub(st.Since) >= settledMinAge) {
		st.Trial, st.TrialNode, st.TrialStart, st.Proven, st.Force = newest, node, now, time.Time{}, false
		changed = true
	}
	if st.Trial != "" && node == st.TrialNode {
		return st.Trial, changed
	}
	return st.Build, changed
}

// ---- controller side ----

func (c *Controller) settledPath() string { return filepath.Join(c.runtimeDir(), "settled.json") }

// settledLockedLoad reads the saved state once. The caller holds rtCache.stMu.
func (c *Controller) settledLockedLoad() *settledState {
	rc := c.rtCache
	if !rc.stLoaded {
		rc.stLoaded = true
		if c.dataDir != "" {
			if b, err := os.ReadFile(c.settledPath()); err == nil {
				_ = json.Unmarshal(b, &rc.st)
			}
		}
	}
	return &rc.st
}

func (c *Controller) settledSaveLocked() {
	if c.dataDir == "" {
		return
	}
	b, _ := json.MarshalIndent(&c.rtCache.st, "", "  ")
	_ = os.MkdirAll(c.runtimeDir(), 0o755)
	if err := writeFileAtomic(c.settledPath(), b, 0o644); err != nil {
		log.Printf("settled llama.cpp build: not saved: %v", explainErr(err))
	}
}

// nodeBuilds lists the builds that the nodes sharing variant's settled build run now, read under c.mu (and
// released before the settled lock is taken).
func (c *Controller) nodeBuilds(variant string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var have []string
	for _, n := range c.nodes {
		if n == nil || n.Hello == nil || n.Hello.Runtime == nil {
			continue
		}
		on := n.Hello.Runtime.Variant
		if isCompatVariant(variant) && on == variant || !isCompatVariant(variant) && !isCompatVariant(on) {
			have = append(have, n.Hello.Runtime.Build)
		}
	}
	return have
}

// dropCompatTag repairs a shared state that an older Outpost set from a node on a compatible build: a version
// tag such as v1.1.1, which has no file for any other node. A tag that a node sharing the state runs, or that
// has a file for one, is real and stays. have are the shared nodes' builds. Says whether anything changed.
func (st *settledState) dropCompatTag(rels []ghRelease, have []string) bool {
	bad := func(tag string) bool {
		if !versionTagRe.MatchString(tag) || slices.Contains(have, tag) {
			return false
		}
		for v := range runtimeAssets {
			if name, _, _ := assetFor(rels, v, tag); name != "" && !isCompatVariant(v) {
				return false
			}
		}
		return true
	}
	changed := false
	if bad(st.Trial) {
		st.Trial, st.TrialNode, st.TrialStart, st.Proven = "", "", time.Time{}, time.Time{}
		changed = true
	}
	if bad(st.Build) {
		st.Build, st.Since = "", time.Time{}
		changed = true
	}
	return changed
}

// buildOn is the build a node's hello reports for variant ("" when it runs another variant or none).
func (r *RuntimeInfo) buildOn(variant string) string {
	if r == nil || r.Variant != variant {
		return ""
	}
	return r.Build
}

type ctxNewestKey struct{}

// wantNewestBuild marks a load (a model that needs a special build) that takes the newest release.
func wantNewestBuild(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxNewestKey{}, true)
}

type ctxMinBuildKey struct{}

// wantAtLeastBuild marks a load of a model that needs llama.cpp build n or newer (model_needs.go).
func wantAtLeastBuild(ctx context.Context, n int) context.Context {
	return context.WithValue(ctx, ctxMinBuildKey{}, n)
}

// settledTarget is the build node id should run for a normal load, or "" when it is unknown.
// A node already on a newer build than the settled one stays there (a trial that has not failed, or a
// special-build model's build): nothing moves a node backwards except a failed trial.
func (c *Controller) settledTarget(ctx context.Context, id, variant, cur string) string {
	if v, _ := ctx.Value(ctxNewestKey{}).(bool); v {
		return ""
	}
	newest := ""
	rels, relErr := c.latestReleases(ctx, false)
	if relErr == nil {
		newest, _, _, _ = newestAsset(rels, variant)
	}
	repair := relErr == nil && !isCompatVariant(variant) && c.llamaRepo() == llamaDefaultRepo
	have := c.nodeBuilds(variant)
	label := c.nodeLabel(id) // before the settled lock: it takes c.mu, and nothing is taken while stMu is held
	rc := c.rtCache
	rc.stMu.Lock()
	defer rc.stMu.Unlock()
	st := c.settledLockedLoad().track(variant)
	repaired := repair && st.dropCompatTag(rels, have)
	if isCompatVariant(variant) && st.Failed[newest] != "" {
		// Compatible builds are few: take the newest one that has not failed, when there is one.
		ok := slices.DeleteFunc(slices.Clone(rels), func(r ghRelease) bool { return st.Failed[r.TagName] != "" })
		if b, _, _, _ := newestAsset(ok, variant); b != "" {
			newest = b
		}
	}
	was := st.Trial
	now := time.Now()
	if last := st.latest(); !last.IsZero() && !c.clk.settled(now) {
		now = last // the clock may be ahead: no waiting time is over yet
	}
	target, changed := st.decide(now, id, newest, have)
	if st.Trial != "" && st.Trial != was {
		st.TrialStart = time.Now() // now may have been held back above
	}
	if changed || repaired {
		c.settledSaveLocked()
		if st.Trial != "" && st.Trial != was {
			log.Printf("llama.cpp %s is on trial on %s; the other nodes stay on %s", st.Trial, label, st.Build)
		}
	}
	// A model that needs more than the settled build has takes the newest, unless that one has failed here.
	onIt, onKnown := llamaNumber(cur)
	if need, _ := ctx.Value(ctxMinBuildKey{}).(int); need > 0 && newest != "" && st.Failed[newest] == "" && !(onKnown && onIt >= need && st.Failed[cur] == "") {
		have, known := llamaNumber(target)
		if can, ok := llamaNumber(newest); known && have < need && (!ok || can >= need) {
			target = newest
		}
	}
	if cur != "" && target != "" && st.Failed[cur] == "" {
		if cmp, ok := compareBuilds(cur, target); ok && cmp > 0 {
			return cur
		}
	}
	return target
}

// settledPoolBuild is the build pooled nodes share: the settled one, set from the nodes' builds on first use.
// The pool's nodes all share variant's settled build.
func (c *Controller) settledPoolBuild(variant string, rels []ghRelease, fallback string) string {
	have := c.nodeBuilds(variant)
	repair := !isCompatVariant(variant) && c.llamaRepo() == llamaDefaultRepo
	rc := c.rtCache
	rc.stMu.Lock()
	defer rc.stMu.Unlock()
	st := c.settledLockedLoad().track(variant)
	if repair && st.dropCompatTag(rels, have) {
		c.settledSaveLocked()
	}
	if st.Build == "" {
		b := highestBuild(have)
		if b == "" {
			b = fallback
		}
		if b == "" {
			return ""
		}
		st.Build, st.Since = b, time.Now()
		c.settledSaveLocked()
	}
	return st.Build
}

// settledTrialOf returns the build of variant on trial on node id, or "".
func (c *Controller) settledTrialOf(id, variant string) string {
	rc := c.rtCache
	rc.stMu.Lock()
	defer rc.stMu.Unlock()
	st := c.settledLockedLoad().track(variant)
	if st.Trial != "" && st.TrialNode == id {
		return st.Trial
	}
	return ""
}

// settledFailed says whether build already failed a trial on a node of variant.
func (c *Controller) settledFailed(variant, build string) bool {
	rc := c.rtCache
	rc.stMu.Lock()
	defer rc.stMu.Unlock()
	return c.settledLockedLoad().track(variant).Failed[build] != ""
}

// settledFailNode drops variant's trial when the node it runs on could not install or load it. A compatible build
// that was settled without a trial, because no node had one yet, is given up too when it (tried) does not run.
func (c *Controller) settledFailNode(id, variant, tried, why string) {
	have := c.nodeBuilds(variant)
	rc := c.rtCache
	rc.stMu.Lock()
	st := c.settledLockedLoad().track(variant)
	build := st.Trial
	if build == "" && isCompatVariant(variant) && tried != "" && tried == st.Build && !slices.Contains(have, tried) {
		st.fail(tried, why)
		st.Build, st.Since = "", time.Time{}
		c.settledSaveLocked()
		rc.stMu.Unlock()
		log.Printf("llama.cpp %s does not run on a node that needs %s: %s; it is not used there again while another build exists", tried, variant, why)
		return
	}
	if build == "" || st.TrialNode != id {
		rc.stMu.Unlock()
		return
	}
	st.fail(build, why)
	c.settledSaveLocked()
	rc.stMu.Unlock()
	c.settledNotify(build, why)
}

func (c *Controller) settledNotify(build, why string) {
	log.Printf("llama.cpp %s failed its trial: %s; nodes stay on the settled build", build, why)
	go c.deliverNotification("update_failed", "llama.cpp "+build+" was not adopted", fmt.Sprintf("The trial of llama.cpp %s failed: %s. Nodes stay on the settled build and %s is not tried again.", build, why, build), "")
}

// trialRetryWait is the time between two short calls when one ran out of time, and trialReportWait how long the node's
// next status report is waited for after a failed one.
var (
	trialRetryWait  = 5 * time.Minute
	trialReportWait = 30 * time.Second
	trialReadyWait  = 3 * time.Minute // for the model to be loaded
)

// proveTrial runs after a model loaded on node id: when the node runs the trial build, one short call must
// answer before the build counts as proven. A call that ran out of time is made again, twice: the node may be busy or
// slow. A build that never answers a node with nothing else to do is rejected then: it hangs. After calls that waited
// behind other work the trial stays open, which keeps the build from the other nodes without holding it back for good.
func (c *Controller) proveTrial(id string) {
	silent := 0
	for try := 1; !c.proveTrialOnce(id, &silent); try++ {
		if try == trialTries {
			log.Printf("%s: the llama.cpp build on trial there got no turn for a short call; its trial stays open", c.nodeLabel(id))
			return
		}
		time.Sleep(trialRetryWait)
	}
}

const (
	trialTries      = 3
	trialCheckLabel = "llama.cpp trial check"
)

// proveTrialOnce is one try of proveTrial. It returns false when the call ran out of time and may be made again; silent
// counts the ones that did so on a node with nothing else to do.
func (c *Controller) proveTrialOnce(id string, silent *int) (done bool) {
	variant := ""
	c.mu.Lock()
	if n := c.nodes[id]; n != nil && n.Hello != nil && n.Hello.Runtime != nil {
		variant = n.Hello.Runtime.Variant
	}
	c.mu.Unlock()
	trial := c.settledTrialOf(id, variant)
	if trial == "" {
		return true
	}
	deadline := time.Now().Add(trialReadyWait)
	model, crashes := "", 0
	for {
		c.mu.Lock()
		hb := c.peekLiveLocked(id).hb
		on := ""
		if n := c.nodes[id]; n != nil && n.Hello != nil && n.Hello.Runtime != nil {
			on = n.Hello.Runtime.Build
		}
		c.mu.Unlock()
		if on != trial {
			return true // the node is not on the trial build (an older load): nothing to prove
		}
		if hb != nil && hb.Engine != "" {
			return true // an attached server answers there, not this llama.cpp build: nothing to prove
		}
		if hb != nil && hb.NoPictures {
			return true // a build that cannot read a projector is not proven by an answer to words
		}
		if hb != nil && hb.InferenceRdy && hb.LoadedModel != "" {
			model, crashes = hb.LoadedModel, hb.ServerCrashes
			break
		}
		if time.Now().After(deadline) {
			return true
		}
		time.Sleep(time.Second)
	}
	ctx, cancel := context.WithTimeout(context.Background(), rolloutCallWait)
	defer cancel()
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "Reply with the single word OK."}}, Params: InferenceParams{MaxTokens: 16}}
	if _, err := c.runInferenceJob(ctx, id, spec, trialCheckLabel, rolloutCallWait); err != nil {
		if timedOut(err) {
			if !c.busyWithOthers(id) && !c.trialBlameless(id, model, crashes, err) {
				*silent++
			}
			if *silent < trialTries {
				return false
			}
		} else if c.trialBlameless(id, model, crashes, err) {
			return true // the trial stays open: the node's next load tries again
		}
		c.settledFailNode(id, variant, trial, "a short model call failed: "+err.Error())
		return true
	}
	label := c.nodeLabel(id) // before the settled lock, as in settledTarget
	rc := c.rtCache
	rc.stMu.Lock()
	defer rc.stMu.Unlock()
	if st := c.settledLockedLoad().track(variant); st.Trial == trial && st.TrialNode == id && st.Proven.IsZero() {
		st.Proven = time.Now()
		c.settledSaveLocked()
		log.Printf("llama.cpp %s loaded a model and answered on %s; the other nodes follow in about a day", trial, label)
	}
	return true
}

// trialBlameless says whether a failed trial call says nothing about the build: the node went away, takes no work now,
// or its model was unloaded or replaced meanwhile. model and crashes are from the node's report before the call.
func (c *Controller) trialBlameless(id, model string, crashes int, err error) bool {
	var e *ErrInfo
	coded := errors.As(err, &e)
	if coded && slices.Contains([]string{"lost", "send_failed", "busy", "model_missing"}, e.Code) || c.wentAway(id) != nil || c.isYielding(id) {
		return true
	}
	look := func() *Heartbeat {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.peekLiveLocked(id).hb
	}
	hb := look()
	if coded && e.Code == "inference_unavailable" { // no model, or its server ended: only the node's next report tells which
		for failed := time.Now(); (hb == nil || !hb.recv.After(failed)) && time.Since(failed) < trialReportWait; hb = look() {
			time.Sleep(100 * time.Millisecond)
		}
		if hb != nil && hb.ServerCrashes > crashes {
			return crashOfNoRoom(hb.LastCrash)
		}
	}
	return hb == nil || hb.Paused || hb.GPUYielding || !hb.InferenceRdy || hb.LoadedModel != model
}

// settledView is what the web UI shows about the settled build.
type settledView struct {
	Build     string    `json:"build"`
	Since     time.Time `json:"since,omitempty"`
	MovesAt   time.Time `json:"moves_at,omitempty"` // when the settled build may next be replaced (no trial yet)
	Trial     string    `json:"trial,omitempty"`
	TrialNode string    `json:"trial_node,omitempty"`
	Proven    bool      `json:"proven,omitempty"`
	FollowsAt time.Time `json:"follows_at,omitempty"` // when the rest follow a proven trial
	Failed    []string  `json:"failed,omitempty"`
	Pin       string    `json:"pin,omitempty"`
	Force     bool      `json:"force,omitempty"`
}

func (c *Controller) settledStatus() settledView {
	pin := c.llamaPin()
	rc := c.rtCache
	rc.stMu.Lock()
	st := *c.settledLockedLoad()
	failed := slices.Sorted(maps.Keys(st.Failed)) // before the unlock: st has the same map as the original
	rc.stMu.Unlock()
	if len(failed) == 0 {
		failed = nil
	}
	v := settledView{Failed: failed, Build: st.Build, Since: st.Since, Trial: st.Trial, Proven: !st.Proven.IsZero(), Pin: pin, Force: st.Force}
	if st.Build != "" && st.Trial == "" {
		v.MovesAt = st.Since.Add(settledMinAge)
	}
	if v.Proven {
		v.FollowsAt = st.Proven.Add(settledSoak)
	}
	if st.Trial != "" {
		v.TrialNode = c.nodeLabel(st.TrialNode)
	}
	return v
}

// settledAction handles "update" (try the newest build at the next load) and "promote" (let the rest follow a proven trial now).
func (c *Controller) settledAction(action string) error {
	if c.llamaPin() != "" {
		return fmt.Errorf("a llama.cpp build is pinned in Settings; clear the pin first")
	}
	rc := c.rtCache
	rc.stMu.Lock()
	defer rc.stMu.Unlock()
	st := c.settledLockedLoad()
	// The compatible builds move by the same buttons, also when the shared build has nothing to do.
	moved := false
	for _, own := range st.Compat {
		switch {
		case action == "update" && own.Trial == "":
			own.Force, moved = true, true
		case action == "promote" && own.Trial != "" && !own.Proven.IsZero():
			own.settle(time.Now())
			moved = true
		}
	}
	switch action {
	case "update":
		if st.Trial != "" && moved {
			break
		}
		if st.Trial != "" {
			return fmt.Errorf("llama.cpp %s is already on trial", st.Trial)
		}
		st.Force = true
	case "promote":
		if moved && (st.Trial == "" || st.Proven.IsZero()) {
			break
		}
		if st.Trial == "" || st.Proven.IsZero() {
			return fmt.Errorf("no trial build has proven itself yet")
		}
		st.settle(time.Now())
	default:
		return fmt.Errorf("unknown action: reload the page, or check the API call against the docs")
	}
	c.settledSaveLocked()
	return nil
}

// ---- several builds on the controller ----
// A trial node and the settled nodes of one variant run different builds, so the controller keeps the
// newest few archives per variant (each with a rec-<build>.json beside it) instead of one.

const keptBuilds = 3

func (c *Controller) recFile(variant, build string) string {
	if !llamaBuildRe.MatchString(build) {
		return ""
	}
	return filepath.Join(c.runtimeDir(), variant, "rec-"+build+".json")
}

func (c *Controller) readRec(path string) *RuntimeRec {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var r RuntimeRec
	if json.Unmarshal(b, &r) != nil || r.Archive == "" || r.Archive != filepath.Base(r.Archive) {
		return nil
	}
	return &r
}

// keptRec returns the stored record for a build that is still on disk, or nil.
func (c *Controller) keptRec(variant, build, repo string) *RuntimeRec {
	p := c.recFile(variant, build)
	if p == "" {
		return nil
	}
	r := c.readRec(p)
	if r == nil || r.Build != build || r.Variant != variant || (r.Repo != repo && !(r.Repo == "" && repo == llamaDefaultRepo)) {
		return nil
	}
	if _, err := os.Stat(filepath.Join(c.runtimeDir(), variant, r.Archive)); err != nil {
		return nil
	}
	return r
}

// saveKeptRec stores rec beside its archive and removes the archives of older builds, keeping the newest
// keptBuilds and the settled and trial builds.
func (c *Controller) saveKeptRec(rec *RuntimeRec) {
	p := c.recFile(rec.Variant, rec.Build)
	if p == "" {
		// A tag with odd characters cannot be a file name: keep only this one, as before.
		dir := filepath.Join(c.runtimeDir(), rec.Variant)
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if e.Name() != rec.Archive && e.Name() != "runtime.json" {
				os.Remove(filepath.Join(dir, e.Name()))
			}
		}
		return
	}
	b, _ := json.MarshalIndent(rec, "", "  ")
	_ = writeFileAtomic(p, b, 0o644)
	dir := filepath.Dir(p)
	protect := map[string]bool{rec.Build: true}
	if c.dataDir != "" {
		c.rtCache.stMu.Lock()
		st := c.settledLockedLoad().track(rec.Variant)
		protect[st.Build], protect[st.Trial] = true, true
		c.rtCache.stMu.Unlock()
	}
	entries, _ := os.ReadDir(dir)
	var recs []*RuntimeRec
	for _, e := range entries {
		if n := e.Name(); len(n) > 9 && n[:4] == "rec-" {
			if r := c.readRec(filepath.Join(dir, n)); r != nil {
				recs = append(recs, r)
			}
		}
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].Downloaded.After(recs[j].Downloaded) })
	keep := map[string]bool{"runtime.json": true}
	for i, r := range recs {
		if i < keptBuilds || protect[r.Build] {
			keep[r.Archive], keep["rec-"+r.Build+".json"] = true, true
		}
	}
	for _, e := range entries {
		if !keep[e.Name()] {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// setServe remembers which archive node id fetches next for variant (the build it was told to install).
func (c *Controller) setServe(id string, rt *RuntimeRec) {
	rc := c.rtCache
	rc.mu.Lock()
	if rc.serve == nil {
		rc.serve = map[string]string{}
	}
	rc.serve[id+"|"+rt.Variant] = rt.Archive
	rc.mu.Unlock()
}

func (c *Controller) serveFor(id, variant string) string {
	rc := c.rtCache
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.serve[id+"|"+variant]
}
