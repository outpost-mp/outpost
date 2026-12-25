---
title: One pool tries a new llama.cpp build, and goes back when it fails
status: Built (this PR); untested on the real cluster
size: M
stages: pool
e2e: bigpool.py
---
Idea 3 of the 2026-12-24 look at similar projects. Pools take the settled build, which was tried on one node without a pool. A build that works there can still hang or crash in a pool; then every pool failed at its next load, and the pool keeper tried the same build again.

- **Remembered build** (`cmd/outpost/pool_newbuild.go`): the main node's record keeps the last build its pool passed the two test questions on (`pool_build`). A pool without one takes the build that all its nodes run now, or, when that is the one that failed, what another pool worked on.
- **One pool first:** while a pool loads on a build that no pool has passed on, other pools load on the build they know. Once it has passed, they follow at their next load.
- **Going back:** when the load fails on the newer build because llama-server ended or got stuck, or the pool test failed, all members get the remembered build and the model is loaded once more. If that works, the build is not used for pools for a week (`pool_failed` in `settled.json`) and a notification says so. A build that could not be installed on a member, whose helpers did not start, or that lost a helper, also sends the pool back, but is tried again at the next load.
- A pool that stays on the older build because the newer one failed elsewhere, and cannot load its model there, tries the newer one, for that load only. A build held in Settings is always used, and the pool does not leave it.
- If the older build fails too, the first error stands, nothing is held against the build, and the pool does not go back again for an hour. Memory that ran out, a member that went away and a cancelled load are no reason to go back.
- **Nightly:** `testing/e2e/realpool.sh` runs a pool of three nodes with the newest llama.cpp release and a 105 MB model, all on one runner. It runs once the workflow file is on main.

**Found and left:** when a try ends without a verdict (a helper went away), the next pool that loads may try the build. With several helpers, one whose install was still running when the pool goes back can finish it later; the next load repairs that.

Untested: a real llama.cpp release that breaks pooling, pools on several machines, Windows, macOS.
