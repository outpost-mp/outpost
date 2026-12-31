package main

// Memory pooling (llama.cpp RPC) orchestration. Split out of controller_models.go.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"outpost/internal/netguard"
)

// ---------- pooling (llama.cpp RPC) ----------

// installRuntimeOn makes sure node id runs llama.cpp (a given build, or the newest). A node
// is never left worse than before: when a new build cannot be installed or does not run
// here and the node already has a working llama.cpp, that one stays and the load goes on.
func (c *Controller) installRuntimeOn(ctx context.Context, id, build string) error {
	err := c.installRuntimeTry(ctx, id, build)
	if err == nil || build != "" || ctx.Err() != nil {
		return err // pool members must share one build, so they cannot fall back
	}
	c.mu.Lock()
	offline := c.peekLiveLocked(id).conn == nil
	c.mu.Unlock()
	var refused *buildRefused
	if !offline && errors.As(err, &refused) {
		// When this node was trying a newer build, the trial is over. Only when the node had the build
		// and it did not run there: a download that failed says nothing about the build.
		c.settledFailNode(id, refused.variant, refused.build, err.Error())
	}
	c.mu.Lock()
	var have *RuntimeInfo
	if n := c.nodes[id]; n != nil && n.Hello != nil && n.Hello.Runtime != nil {
		r := *n.Hello.Runtime
		have = &r
	}
	c.mu.Unlock()
	if have == nil {
		return err
	}
	msg := fmt.Sprintf("%v. Outpost kept the llama.cpp %s that was already working on %s and carried on with it.", err, have.Build, c.nodeLabel(id))
	log.Printf("%s", msg)
	c.setNodeOp(id, OpStatus{Op: "runtime", Target: have.Variant, State: "failed", Error: msg})
	return nil
}

// buildRefused marks an install error that says something about the build: the node had it and it did
// not install or start there. A fetch or transfer that failed is not one.
type buildRefused struct {
	error
	variant, build string
}

func (b *buildRefused) Unwrap() error { return b.error }

// nodeRefusedBuild says whether an error from waiting for a runtime install is the node's own verdict
// on the build. The controller's side of the wait (the node went offline, the wait ran out) and the
// node's trouble getting or unpacking the file (a transfer that broke, a full disk) are not.
func nodeRefusedBuild(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, errNodeAway) { // by what it is, not by its text: the reasons it gives differ (goneLocked)
		return false
	}
	m := err.Error()
	return !strings.HasPrefix(m, "timed out waiting") &&
		!strings.Contains(m, "download:") && !strings.Contains(m, "extract:")
}

func (c *Controller) installRuntimeTry(ctx context.Context, id, build string) (err error) {
	refused, variant, tried := false, "", ""
	defer func() {
		if err != nil && refused {
			err = &buildRefused{err, variant, tried}
		}
	}()
	c.mu.Lock()
	var hello Hello
	if n := c.nodes[id]; n != nil && n.Hello != nil {
		hello = *n.Hello
	}
	nc := c.peekLiveLocked(id).conn
	c.mu.Unlock()
	if nc == nil {
		return fmt.Errorf("%s is offline: check that its machine is on, awake and connected, then try again", c.nodeLabel(id))
	}
	hello.CUDABlocked = c.cudaBlocked(id)
	variant, _ = nodeVariant(&hello)
	if variant == "" {
		return fmt.Errorf("there is no llama.cpp build for %s/%s, so this machine cannot run models: attach a model server of your own with `outpost engine attach`", hello.OS, hello.Arch)
	}
	// Nodes with an older glibc cannot run the newest llama.cpp builds. When the
	// node says so, try older releases (newest first) until one runs, and remember
	// the one that worked so later loads do not retry the newer ones.
	explicit := build != ""
	pick := func() string { return "" }
	if !explicit {
		// Settings can hold every node to one build; a node that cannot run that
		// one is kept to the newer-than-it-can-run ceiling below it, as before.
		pick = func() string {
			b := c.runtimeCeiling(id, variant)
			pin := c.llamaPin()
			if pin != "" && isCompatVariant(variant) {
				pin = c.compatPin(ctx, pin, variant, hello.Runtime.buildOn(variant))
			}
			if pin == "" {
				// No pin: the settled build (llama_settled.go), or the newest for a model that needs it.
				pin = c.settledTarget(ctx, id, variant, hello.Runtime.buildOn(variant))
			}
			if pin != "" {
				b = olderOf(pin, b)
				if b == "" {
					b = pin
				}
			}
			return b
		}
		build = pick()
	}
	older := false // build is an older one, tried because a newer build of this variant does not run here
	for attempt := 0; ; attempt++ {
		refused = false
		if on := hello.Runtime.buildOn(variant); on != "" && on == build && c.runtimeBlocked(id, variant, build) == "" {
			return nil // it runs this build already: nothing to look up or fetch
		}
		c.setNodeOp(id, OpStatus{Op: "runtime", Target: variant, State: "preparing"})
		rt, err := c.ensureRuntimeBuild(ctx, variant, build)
		out := err != nil && netguard.Unreachable(err) && ctx.Err() == nil // no internet: that says nothing about the build
		if r := hello.Runtime; r != nil && r.Build != "" {
			if explicit && out && r.Build == build {
				return nil // on another variant, such as Vulkan while CUDA was wanted
			}
			if !explicit && (out || err == nil && c.onlyHeld(ctx, rt.Build, build, r.Build)) {
				log.Printf("%s: llama.cpp could not be looked up or downloaded; staying on %s (%s)", c.nodeLabel(id), r.Build, r.Variant)
				return nil
			}
		}
		if explicit && out {
			return fmt.Errorf("llama.cpp %s: %w", build, err)
		}
		if err == nil && explicit && rt.Build != build {
			// The controller had only another build to offer; the nodes of a pool must run the same one.
			return fmt.Errorf("llama.cpp %s could not be downloaded for %s, and the controller keeps only %s: check the controller's internet connection, then try again", build, c.nodeLabel(id), rt.Build)
		}
		if err != nil && variant == "macos-x64-compat-metal" {
			// No Metal build published for this llama.cpp release yet: use the CPU one.
			log.Printf("%s: no Metal build of llama.cpp available (%v); using the CPU compatible build", c.nodeLabel(id), err)
			variant, older = "macos-x64-compat", false
			if !explicit {
				build = pick()
			}
			continue
		}
		var none *noBuildError
		if errors.As(err, &none) && isCompatVariant(variant) && !explicit && build != "" && hello.Runtime == nil {
			// The settled compatible build is no longer published and this node has nothing to run: take the newest.
			log.Printf("%s: %v; using the newest compatible build", c.nodeLabel(id), err)
			build = ""
			continue
		}
		if err != nil && variant == "win-x64-cuda" {
			// The CUDA build is only an optimisation: stay on Vulkan and do not retry for a day.
			log.Printf("%s: the CUDA build of llama.cpp is not available (%v); staying on Vulkan", c.nodeLabel(id), err)
			if !out {
				c.markCUDABad(id)
			}
			hello.CUDABlocked = true
			variant, _ = nodeVariant(&hello)
			older = false
			if !explicit { // a build that was asked for (a pool's one build, a rollback) stays the build
				build = pick()
			}
			continue
		}
		if err != nil {
			if strings.HasSuffix(variant, "-compat") {
				return fmt.Errorf("llama.cpp: %w. %s needs Outpost's compatible llama.cpp build (upstream's does not run on this machine: %s). It is made by the \"llama.cpp compatible builds\" workflow in Outpost's GitHub repository, which has not published one yet", err, c.nodeLabel(id), compatReason(&hello))
			}
			return fmt.Errorf("llama.cpp: %w", err)
		}
		if msg := c.runtimeBlocked(id, variant, rt.Build); msg != "" {
			return errors.New(msg)
		}
		if hello.Runtime != nil && hello.Runtime.Build == rt.Build && hello.Runtime.Variant == variant {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// Mark the install as started before asking for it: the wait below would otherwise read the
		// result of an earlier install of this variant (another build) as this one's.
		// The connection is looked up only now: fetching the build above can take minutes, and the node may have
		// connected again since. One that is just back sends what it kept first (nodeConnSoon), so that a report of an
		// earlier install is not wiped by the mark and then taken for this one's.
		if nc, err = c.nodeConnSoon(ctx, id); err != nil {
			return fmt.Errorf("installing llama.cpp on %s: %w", c.nodeLabel(id), err)
		}
		c.setNodeOp(id, OpStatus{Op: "runtime", Target: variant, State: "downloading", BytesTotal: rt.Bytes})
		c.setServe(id, rt)
		if err := nc.send("runtime.install", RuntimeInstall{Build: rt.Build, Variant: variant, Archive: rt.Archive, SHA256: rt.SHA256, Bytes: rt.Bytes}); err != nil {
			return err
		}
		err = c.waitNodeOp(ctx, id, "runtime", variant, 30*time.Minute)
		if err == nil {
			if older {
				c.setRuntimeCeiling(id, variant, rt.Build)
			}
			if hello.Runtime != nil && hello.Runtime.Variant == variant && hello.Runtime.Build != rt.Build {
				c.setFreshBuild(id, &freshBuild{variant: variant, prev: hello.Runtime.Build, build: rt.Build})
			}
			return nil
		}
		if errors.Is(err, errNodeAway) {
			// The node or the link went away: that says nothing about the build, so nothing is held against it.
			return fmt.Errorf("installing llama.cpp on %s: %w", c.nodeLabel(id), err)
		}
		if variant == "win-x64-cuda" && !explicit {
			log.Printf("%s: the CUDA build of llama.cpp did not install (%v); staying on Vulkan", c.nodeLabel(id), err)
			c.markCUDABad(id)
			hello.CUDABlocked = true
			variant, _ = nodeVariant(&hello)
			older = false
			build = pick()
			continue
		}
		if !explicit && !strings.Contains(err.Error(), "download:") {
			// The build was fetched but did not install or start on this node (its own
			// self-check refused it, which leaves the node on the build it had). Do not
			// fetch and try the same build again before every load for the next hour.
			c.setRuntimeBlocked(id, variant, rt.Build, fmt.Sprintf("llama.cpp %s did not run on %s: %v", rt.Build, c.nodeLabel(id), err))
			refused, tried = ctx.Err() == nil && nodeRefusedBuild(err), rt.Build
		}
		if explicit || attempt >= 8 || !strings.HasPrefix(err.Error(), glibcTooOldMarker) {
			return fmt.Errorf("installing llama.cpp on %s: %w", c.nodeLabel(id), err)
		}
		if cv := compatOf(variant); cv != "" {
			// The node did not say which glibc it has (an older Outpost); the failure did.
			log.Printf("%s: llama.cpp %s needs a newer glibc (%v); switching to Outpost's compatible build %s", c.nodeLabel(id), rt.Build, err, cv)
			variant, older = cv, false
			build = pick()
			continue
		}
		if strings.HasSuffix(variant, "-compat") {
			return fmt.Errorf("installing llama.cpp on %s: %w. This is already Outpost's compatible build, so this machine needs a newer OS", c.nodeLabel(id), err)
		}
		rels, relErr := c.latestReleases(ctx, false)
		next := ""
		if relErr == nil {
			next = olderBuild(rels, variant, rt.Build)
		}
		if next == "" {
			return fmt.Errorf("installing llama.cpp on %s: %w. No older llama.cpp release in the recent list runs here; this machine needs a newer OS or a llama.cpp built from source", c.nodeLabel(id), err)
		}
		log.Printf("%s: llama.cpp %s does not run (%v); trying %s", c.nodeLabel(id), rt.Build, err, next)
		build, older = next, true
	}
}

// onlyHeld says whether got is only what the controller happened to have, given out because the build a node should
// run (want, or "" for the newest) could not be looked up or downloaded. A node that runs on stays there then: got may
// be older, or one that failed its trial.
func (c *Controller) onlyHeld(ctx context.Context, got, want, on string) bool {
	if want != "" {
		return got != want
	}
	if got == on || olderOf(on, got) != got {
		return false
	}
	_, err := c.latestReleases(ctx, false)
	return err != nil
}

// compatReason says in plain words why a node needs the compatible llama.cpp build.
func compatReason(h *Hello) string {
	if h.OS == "darwin" {
		return "this Intel CPU has no AVX2"
	}
	return "glibc " + h.Glibc + " is older than the 2.38 it needs"
}

// compatPin is what a build held in Settings means for a node on a compatible build. A tag such as b6789 has no
// compatible build, so the node stays on the build it has, or, when it has none ("" here), takes the settled one.
// A tag that does have a compatible build is used as it is.
func (c *Controller) compatPin(ctx context.Context, pin, variant, cur string) string {
	if versionTagRe.MatchString(pin) {
		return pin
	}
	if rels, err := c.latestReleases(ctx, false); err == nil {
		if name, _, _ := assetFor(rels, variant, pin); name != "" {
			return pin
		}
	}
	return cur
}

// sharedBuildLocked is the llama.cpp build that all these nodes run now, or "". c.mu must be held.
func (c *Controller) sharedBuildLocked(members []string) string {
	shared := ""
	for i, id := range members {
		n := c.nodes[id]
		if n == nil || n.Hello == nil || n.Hello.Runtime == nil || (i > 0 && n.Hello.Runtime.Build != shared) {
			return ""
		}
		shared = n.Hello.Runtime.Build
	}
	return shared
}

// poolBuildHere is build, or the one that all members run now when build cannot be downloaded for want of a connection.
func (c *Controller) poolBuildHere(ctx context.Context, members []string, build string) string {
	c.mu.Lock()
	shared := c.sharedBuildLocked(members)
	hellos := map[string]Hello{}
	for _, id := range members {
		if n := c.nodes[id]; n != nil && n.Hello != nil {
			hellos[id] = *n.Hello
		}
	}
	c.mu.Unlock()
	if shared == "" || shared == build {
		return build
	}
	variants := map[string]bool{}
	for id, h := range hellos {
		h.CUDABlocked = c.cudaBlocked(id)
		v, _ := nodeVariant(&h)
		variants[v] = true
	}
	for v := range variants {
		rt, err := c.ensureRuntimeBuild(ctx, v, build)
		if ctx.Err() == nil && (netguard.Unreachable(err) || err == nil && rt.Build != build) {
			log.Printf("llama.cpp %s could not be downloaded for the pool; it stays on %s, which all its nodes run", build, shared)
			return shared
		}
	}
	return build
}

// poolBuild picks one llama.cpp build that all pool members can run.
func (c *Controller) poolBuild(ctx context.Context, members []string) (string, error) {
	pin := c.llamaPin()
	var variants []string
	seen := map[string]bool{}
	noCUDA := map[string]bool{}
	for _, m := range members {
		noCUDA[m] = c.cudaBlocked(m)
	}
	c.mu.Lock()
	for _, m := range members {
		n := c.nodes[m]
		if n == nil || n.Hello == nil {
			c.mu.Unlock()
			return "", fmt.Errorf("pool member %s is unknown or never connected: start it once, or leave it out of the pool", m)
		}
		h := *n.Hello
		h.CUDABlocked = noCUDA[m]
		v, _ := nodeVariant(&h)
		if v != "" && !seen[v] {
			seen[v] = true
			variants = append(variants, v)
		}
	}
	c.mu.Unlock()
	if len(variants) == 0 {
		return "", errors.New("no llama.cpp build exists for the machines in this pool: load the model on one node instead")
	}
	compat := 0
	for _, v := range variants {
		if isCompatVariant(v) {
			compat++
		}
	}
	if pin != "" && (compat == 0 || versionTagRe.MatchString(pin)) {
		return pin, nil // Settings hold every node to one build
	}
	rels, err := c.latestReleases(ctx, false)
	if err != nil {
		// No internet: the build every member runs already, else the one the controller has, if all variants share it.
		c.mu.Lock()
		defer c.mu.Unlock()
		if b := c.sharedBuildLocked(members); b != "" {
			return b, nil
		}
		b := ""
		for _, v := range variants {
			rt := c.runtimes[v]
			if rt == nil || (b != "" && rt.Build != b) {
				return "", fmt.Errorf("the llama.cpp releases could not be looked up (%v) and the controller keeps no build that fits the whole pool: check its internet connection, then try again", err)
			}
			b = rt.Build
		}
		return b, nil
	}
	if compat > 0 {
		if pin != "" && c.releaseHasAll(ctx, rels, variants, pin, false) {
			return pin, nil
		}
		mixed := compat < len(variants)
		if pin != "" && mixed {
			return "", fmt.Errorf("the llama.cpp build held in Settings (%s) has no file for all of: %s, so these nodes cannot share a model: clear it under Settings → Updates, or pool other nodes", pin, strings.Join(variants, ", "))
		}
		return c.compatPoolBuild(ctx, rels, variants, mixed)
	}
	b := commonBuild(rels, variants)
	// The pool shares the settled build (a week old, so usually past the recent list: it is then looked up by
	// name) unless one of the variants has no binary in it.
	if sb := c.settledPoolBuild(variants[0], rels, b); sb != "" && c.releaseHasAll(ctx, rels, variants, sb, true) {
		return sb, nil
	}
	if b == "" {
		return "", fmt.Errorf("no recent llama.cpp release has builds for all of: %s. Pool nodes of the same kind, or try again after the next release", strings.Join(variants, ", "))
	}
	return b, nil
}

// compatPoolBuild picks the build for a pool with nodes on Outpost's compatible builds. mixed says that other
// nodes are in it too: they share a build only when one llama.cpp tag has files for both, which is rare.
func (c *Controller) compatPoolBuild(ctx context.Context, rels []ghRelease, variants []string, mixed bool) (string, error) {
	var usable []ghRelease // without the builds that already failed a trial on one of these variants
	for _, r := range rels {
		if !slices.ContainsFunc(variants, func(v string) bool { return c.settledFailed(v, r.TagName) }) {
			usable = append(usable, r)
		}
	}
	b := commonBuild(usable, variants)
	if mixed {
		if b == "" {
			return "", fmt.Errorf("these nodes cannot share a model: every node in a pool must run the same llama.cpp build, and no build has files for all of: %s. A node that needs Outpost's compatible build (an Intel Mac, or Linux arm64 with a glibc below %s) can only pool with others that need it", strings.Join(variants, ", "), upstreamGlibcArm64)
		}
		return b, nil
	}
	// Variants can be settled on different builds: the newest of them that suits all.
	var settled []string
	for _, v := range variants {
		if sb := c.settledPoolBuild(v, rels, ""); sb != "" && !slices.Contains(settled, sb) {
			settled = append(settled, sb)
		}
	}
	for len(settled) > 0 {
		sb := highestBuild(settled)
		if !slices.ContainsFunc(variants, func(v string) bool { return c.settledFailed(v, sb) }) && c.releaseHasAll(ctx, rels, variants, sb, b == "") {
			return sb, nil
		}
		settled = slices.DeleteFunc(settled, func(s string) bool { return s == sb })
	}
	if b == "" {
		return "", fmt.Errorf("no compatible llama.cpp build is published for all of: %s. Pool nodes of the same kind instead", strings.Join(variants, ", "))
	}
	return b, nil
}

// releaseHasAll says whether the llama.cpp release build has a file for every one of variants. A release past
// the recent list is looked up by name; when that fails the answer is unknown.
func (c *Controller) releaseHasAll(ctx context.Context, rels []ghRelease, variants []string, build string, unknown bool) bool {
	repo := c.llamaRepo()
	if !slices.ContainsFunc(variants, func(v string) bool { return c.keptRec(v, build, repo) == nil }) {
		return true // all of them are on the controller already
	}
	if !slices.ContainsFunc(rels, func(r ghRelease) bool { return r.TagName == build }) {
		tag := build
		if isCompatVariant(variants[0]) {
			repo, tag = compatRepo(), compatTagPrefix+build
		}
		r, err := c.releaseByTag(ctx, repo, tag)
		if err != nil {
			return unknown
		}
		rels = []ghRelease{{TagName: build, Assets: r.Assets}}
	}
	return !slices.ContainsFunc(variants, func(v string) bool { name, _, _ := assetFor(rels, v, build); return name == "" })
}

func hostOf(addr string) string {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return h
}

// poolTLSOK says whether a helper can lend its memory over pinned TLS through its peer server:
// both the main node (which reaches it through a forwarder) and the helper must be on a version
// whose peer server carries streams. Otherwise the pool is refused (poolTLSBlockerLocked).
func poolTLSOK(main, helper *Hello) bool {
	ok := func(h *Hello) bool {
		return h != nil && h.Peer != nil && h.Peer.Stream && h.Peer.Fingerprint != "" && h.Peer.Port > 0
	}
	return ok(main) && ok(helper)
}

// poolTLSBlockerLocked names the first node of a pool (main first) that cannot pool over TLS, or "".
// Pooling is TLS-only (T2-4): such a node must be updated first.
func (c *Controller) poolTLSBlockerLocked(main string, pool []string) string {
	for _, id := range append([]string{main}, pool...) {
		if n := c.nodes[id]; n != nil && !poolTLSOK(n.Hello, n.Hello) {
			return displayName(n)
		}
	}
	return ""
}

// startHelpers asks each helper to lend its memory to main and returns how main reaches them
// (peers). Pools are TLS only, so the list of plain endpoints stays empty.
func (c *Controller) startHelpers(ctx context.Context, main string, helpers []string, build string) ([]string, []RPCPeer, error) {
	c.mu.Lock()
	mainConn := c.peekLiveLocked(main).conn
	var mainHello *Hello
	if n := c.nodes[main]; n != nil {
		mainHello = n.Hello
	}
	old := c.poolTLSBlockerLocked(main, helpers)
	c.mu.Unlock()
	if mainConn == nil {
		return nil, nil, errors.New("the main node is offline: check that its machine is on, awake and connected, then try again")
	}
	if old != "" {
		return nil, nil, fmt.Errorf("%s runs an older Outpost that cannot pool memory: update it on the Nodes page first", old)
	}
	// Each helper gets its build and starts lending on its own, side by side: one after another, a pool waited
	// for every helper's install and start in turn. All are waited for before anything is returned, so a failed
	// load's clean-up (releaseAfterFailedLoad) never races a helper that is still starting.
	type helperUp struct {
		endpoint string
		peer     *RPCPeer
		err      error
	}
	ups := make([]helperUp, len(helpers))
	hctx, cancel := context.WithCancel(ctx) // one helper failing stops the others: the load cannot go ahead
	defer cancel()
	var wg sync.WaitGroup
	for i, h := range helpers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ups[i].endpoint, ups[i].peer, ups[i].err = c.startHelper(hctx, h, mainHello, build)
			if ups[i].err != nil {
				cancel()
			}
		}()
	}
	wg.Wait()
	var endpoints []string
	var peers []RPCPeer
	var firstErr error
	for _, u := range ups { // the first real error in pool order; a helper stopped only because another failed is not one
		if u.err != nil && (firstErr == nil || (errors.Is(firstErr, context.Canceled) && !errors.Is(u.err, context.Canceled))) {
			firstErr = u.err
		}
	}
	if firstErr != nil {
		if errors.Is(firstErr, context.Canceled) && ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, firstErr
	}
	for _, u := range ups {
		if u.peer != nil {
			peers = append(peers, *u.peer)
		}
		if u.endpoint != "" {
			endpoints = append(endpoints, u.endpoint)
		}
	}
	return endpoints, peers, nil
}

// startHelper installs the pool's build on one helper and has it start lending its memory over TLS. Pools are TLS
// only, so the plain address it returns is always empty: the main node reaches the helper through its peer entry.
func (c *Controller) startHelper(ctx context.Context, h string, mainHello *Hello, build string) (string, *RPCPeer, error) {
	if err := c.installRuntimeOn(ctx, h, build); err != nil {
		return "", nil, err
	}
	// A helper that is just back sends what it kept first: an old "failed" or "ready" must not answer this start.
	hc, err := c.nodeConnSoon(ctx, h)
	if err := ctx.Err(); err != nil {
		return "", nil, err // cancelled by an unload: send nothing more
	}
	if err != nil {
		return "", nil, fmt.Errorf("%s is offline: check that its machine is on, awake and connected, then try again", c.nodeLabel(h))
	}
	c.mu.Lock()
	threads := 0
	var helperHello *Hello
	if n := c.nodes[h]; n != nil && n.Hello != nil {
		threads = n.Hello.CPU.Threads
		helperHello = n.Hello
	}
	c.mu.Unlock()
	c.setNodeOp(h, OpStatus{Op: "rpc", Target: "serve", State: "starting"})
	if !poolTLSOK(mainHello, helperHello) {
		return "", nil, fmt.Errorf("%s runs an older Outpost that cannot pool memory: update it on the Nodes page first", c.nodeLabel(h))
	}
	rs := RPCStart{Host: hostOf(hc.addr), Threads: threads, TLS: true, Token: randHex(24)}
	peer := &RPCPeer{Addr: net.JoinHostPort(hostOf(hc.addr), strconv.Itoa(helperHello.Peer.Port)),
		Fingerprint: helperHello.Peer.Fingerprint, Token: rs.Token, Name: c.nodeLabel(h)}
	if err := hc.send("rpc.start", rs); err != nil {
		return "", nil, err
	}
	// Only "ready" counts: "done" is what a helper reports after rpc.stop, which may still be the newest status.
	if err := c.waitNodeOpState(ctx, h, "rpc", "serve", 2*time.Minute, "ready"); err != nil {
		return "", nil, fmt.Errorf("%s could not lend its memory: %w", c.nodeLabel(h), err)
	}
	c.mu.Lock()
	ep := ""
	if hb := c.peekLiveLocked(h).hb; hb != nil {
		ep = hb.RPCEndpoint
	}
	c.mu.Unlock()
	if ep == "" {
		return "", nil, fmt.Errorf("%s started lending memory but gave no address to reach it: load the model again, and see its logs if it repeats", c.nodeLabel(h))
	}
	return "", peer, nil // a TLS helper is reached through its peer entry, not by this address
}

// checkPool validates a requested pool for main.
func (c *Controller) checkPool(main string, pool []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.checkPoolLocked(main, pool)
}

// checkPoolLocked is checkPool with c.mu held.
func (c *Controller) checkPoolLocked(main string, pool []string) error {
	if lender := c.lendingToLocked(main); lender != "" {
		return fmt.Errorf("this node lends its memory to %s; unload that model first", displayName(c.nodes[lender]))
	}
	seen := map[string]bool{}
	for _, h := range pool {
		n := c.nodes[h]
		switch {
		case h == main || seen[h]:
			return errors.New("each helper can be listed once and cannot be the main node")
		case n == nil:
			return fmt.Errorf("unknown node %s: it may have been removed, so pick the helpers again", h)
		case c.peekLiveLocked(h).conn == nil:
			return fmt.Errorf("%s is offline: check that its machine is on, awake and connected, then try again", displayName(n))
		case c.attachedLocked(h):
			return fmt.Errorf("%s uses a model server its owner attached and cannot lend memory: pick another helper, or detach that server first", displayName(n))
		case c.engineLocked(h):
			return fmt.Errorf("%s is serving a vLLM model, which takes its whole graphics card; unload it first", displayName(n))
		case len(n.Pool) > 0:
			return fmt.Errorf("%s runs its own pool; unload it first", displayName(n))
		case c.pipelines[h] != nil && !c.pipelines[h].release || c.stillLoadingLocked(h) || n.Benching: // its memory is about to be used, or being measured
			return fmt.Errorf("%s is setting up or measuring a model; try again when it has finished", displayName(n))
		}
		if other := c.lendingToLocked(h); other != "" && other != main {
			return fmt.Errorf("%s already lends its memory to %s: unload that model first, or pick another helper", displayName(n), displayName(c.nodes[other]))
		}
		seen[h] = true
	}
	if len(pool) > 0 {
		if old := c.poolTLSBlockerLocked(main, pool); old != "" {
			return fmt.Errorf("%s runs an older Outpost that cannot pool memory: update it on the Nodes page first", old)
		}
		if msg := c.poolTooBigLocked(main, pool); msg != "" {
			return errors.New(msg)
		}
	}
	return nil
}

// lendingToLocked returns the main node that helper lends memory to, if any. A pool whose main node is just being told
// to unload counts until it was told: if it cannot be, the pool stands.
func (c *Controller) lendingToLocked(helper string) string {
	for id, n := range c.nodes {
		if slices.Contains(n.Pool, helper) || slices.Contains(c.peekLiveLocked(id).unloading.helpers(), helper) {
			return id
		}
	}
	return ""
}

// lendersLocked is lendingToLocked for every node at once: helper -> the main node it lends to. Code that asks about
// each node in turn uses this: lendingToLocked looks through all nodes, so asking it per node made the state and the
// Models page take seconds, with c.mu held, on a cluster of a thousand nodes.
func (c *Controller) lendersLocked() map[string]string {
	out := map[string]string{}
	for id, n := range c.nodes {
		for _, h := range n.Pool {
			out[h] = id
		}
		for _, h := range c.peekLiveLocked(id).unloading.helpers() {
			out[h] = id
		}
	}
	return out
}

// poolLoaded ends the need to set the pool up, once its model was loaded with every helper still there.
func (c *Controller) poolLoaded(main string, pool []string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes[main]
	if err != nil || n == nil || !slices.Equal(n.Pool, pool) || !c.peekLiveLocked(main).poolStale.IsZero() {
		return
	}
	for _, h := range pool {
		if c.peekLiveLocked(h).conn == nil {
			return
		}
	}
	n.PoolDue = false
	c.saveNodesSoonLocked()
}

// releaseHelpers tells helpers that left a pool to stop lending.
func (c *Controller) releaseHelpers(old, keep []string) {
	keepSet := map[string]bool{}
	for _, k := range keep {
		keepSet[k] = true
	}
	for _, h := range old {
		if keepSet[h] {
			continue
		}
		c.mu.Lock()
		hc := c.peekLiveLocked(h).conn
		c.mu.Unlock()
		if hc != nil {
			_ = hc.send("rpc.stop", struct{}{})
		}
	}
}

// poolKeeper re-forms pools after a main node or a helper restarts: when all
// members are online and the main node's model is not running, it loads it again. A model that answers in the place of a
// pool that failed is left alone (poolRestsLocked).
func (c *Controller) poolKeeper() {
	last := map[string]time.Time{}
	tlsWarned := map[string]bool{}
	for range time.Tick(15 * time.Second) {
		c.poolKeeperPass(last, tlsWarned)
	}
}

// poolKeeperPass is one look of poolKeeper at every pool. last holds when each main node was last started again,
// tlsWarned the ones that were told why their pool cannot be tried (a member is too old, the node has another file).
func (c *Controller) poolKeeperPass(last map[string]time.Time, tlsWarned map[string]bool) {
	var warn [][3]string
	type job struct {
		id  string
		ml  ModelLoad
		ctx context.Context
		p   *pipeline
		was *poolGave
	}
	var todo []job
	settled := c.settledBuilds()
	c.mu.Lock()
	if !c.poolingOnLocked() {
		c.mu.Unlock()
		return
	}
	for id, n := range c.nodes {
		if len(n.Pool) == 0 || n.LoadPrefs == nil || c.pipelines[id] != nil || c.peekLiveLocked(id).conn == nil {
			continue
		}
		look := c.poolLookLocked(id, last[id], settled)
		step := look.step() // the rules are there (pool_rules.go); what follows only does what it says
		if key := id + "/" + look.warning; look.warning == "" || !tlsWarned[key] {
			maps.DeleteFunc(tlsWarned, func(k string, _ bool) bool { return strings.HasPrefix(k, id+"/") }) // what was said before is solved, or another thing is in the way now
		}
		if hb := c.peekLiveLocked(id).hb; n.PoolDue && look.runs && look.all && !look.back && hb != nil && hb.InferenceRdy {
			// Whole after all: a load that ended while a helper's connection was away left the note standing, and the
			// next restart of the controller would have loaded a working pool again for it.
			n.PoolDue = false
			c.saveNodesSoonLocked()
		}
		switch step {
		case poolStepLeave:
			continue
		case poolStepForget: // noted for when that model is gone: then the pool is tried at once
			c.poolFreshLocked(id)
			c.peekLiveLocked(id).poolStale = time.Time{}
			continue
		case poolStepWarn:
			if key := id + "/" + look.warning; !tlsWarned[key] {
				tlsWarned[key] = true
				warn = append(warn, [3]string{id, n.LoadPrefs.Name, look.warning})
			}
			continue
		}
		was := c.poolGaveLocked(id, settled, look.rests && look.changed)
		if look.rests && look.changed {
			n.PoolGave = was // before the try: this reason is used up, whatever becomes of it
			c.saveNodesSoonLocked()
		}
		if look.back {
			c.poolFreshLocked(id) // a member is back: what failed before may work now
		}
		c.peekLiveLocked(id).poolStale = time.Time{}
		last[id] = poolNow()
		ctx, cancel := context.WithCancel(context.Background())
		p := newPipeline(cancel)
		p.auto = true
		c.pipelines[id] = p
		todo = append(todo, job{id, *n.LoadPrefs, ctx, p, was})
	}
	c.mu.Unlock()
	for _, w := range warn {
		log.Printf("pool keeper: %s: %s", c.nodeLabel(w[0]), w[2])
		c.setNodeOp(w[0], OpStatus{Op: "model.load", Target: w[1], State: "failed", Error: w[2]})
	}
	for _, j := range todo {
		go func(j job) {
			defer c.endPipeline(j.id, j.p)
			log.Printf("pool keeper: starting the pooled model on %s again", c.nodeLabel(j.id))
			err := c.loadPipeline(j.ctx, j.id, j.ml)
			if j.ctx.Err() != nil {
				return
			}
			again := c.poolTried(j.id, j.was, err)
			if err != nil {
				log.Printf("the pooled model on %s did not start again: %v%s", c.nodeLabel(j.id), explainErr(err), again)
				c.setNodeOp(j.id, OpStatus{Op: "model.load", Target: j.ml.Name, State: "failed", Error: explainErr(err) + again})
				c.loadBackAfterTry(j.ctx, j.id)
			}
		}(j)
	}
}

// endPipeline clears a finished model setup (if it is still the current one).
type pipeline struct {
	cancel  context.CancelFunc
	release bool // Release to a node: a copy to it, not a model being set up on it
	byHand  bool // a person's load, which a restart of the controller cuts off (load_due.go)
	auto    bool // the pool keeper started it by itself: it gives way to a person's load
	gives   bool // a load for a chat, a request, a task or a put-back (loadWithPrefs): it gives way to a person's load too
	told    bool // the node was sent a model.load (loanSent); guarded by c.mu
	// before is what a loadWithPrefs saved over, so that a person's load that takes its place can give it back (giveBackLoan).
	before *ModelLoad
	// A person's pooled load that questions kept from starting (refusedForAnswersLocked). Guarded by c.mu.
	alone bool          // the node gets no new questions until the setup ends
	again bool          // the node's last refusal was only a pause: it is to be told again
	until time.Time     // when that ends
	done  chan struct{} // closed when the setup goroutine is finished (nil in tests)
	once  sync.Once
}

func (c *Controller) endPipeline(id string, p *pipeline) {
	if p := recover(); p != nil { // running after a fault (crash.go)
		defer crashAfterCleanup("endPipeline", p)()
	}

	p.cancel()
	c.mu.Lock()
	if c.pipelines[id] == p {
		delete(c.pipelines, id)
		if !p.release {
			c.liveLocked(id).setupEnd = time.Now()
		}
		if p.byHand && !controllerClosing.Load() { // while it closes, a load fails because of that
			c.dropLoadDueLocked(id)
		}
	}
	c.mu.Unlock()
	p.finish()
}

// newPipeline makes the record of a model setup that can be cancelled and waited for.
func newPipeline(cancel context.CancelFunc) *pipeline {
	return &pipeline{cancel: cancel, done: make(chan struct{})}
}

// finish says the setup's goroutine has stopped sending to nodes.
func (p *pipeline) finish() {
	if p != nil && p.done != nil {
		p.once.Do(func() { close(p.done) })
	}
}

// waitPipeline waits (at most d) until a cancelled setup has stopped sending, so an unload
// can send its own stop after it and not before a late "start lending" or "load" of the setup.
func waitPipeline(p *pipeline, d time.Duration) {
	if p == nil || p.done == nil {
		return
	}
	select {
	case <-p.done:
	case <-time.After(d):
	}
}

// validSplitMode normalises a GPU split choice: "" and "layer" mean the default; only "tensor" is
// another valid value.
func validSplitMode(v *string) bool {
	switch *v {
	case "", "layer":
		*v = ""
		return true
	case "tensor":
		return true
	}
	return false
}

// checkPoolModelCaseCollision checks if a model's files have case-colliding names.
func checkPoolModelCaseCollision(m *ModelRec) (bool, string) {
	var names []string
	for _, f := range m.Files {
		names = append(names, f.Path)
	}
	return hasCaseCollision(names)
}

// validCPUMoe accepts "" (automatic), "off", "all" or a layer count from 1 to 999.
func validCPUMoe(v string) bool {
	if v == "" || v == "all" || v == moeOff {
		return true
	}
	n, err := strconv.Atoi(v)
	return err == nil && n >= 1 && n <= 999
}
