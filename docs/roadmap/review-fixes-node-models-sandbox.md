---
title: Review fixes: node protocol, llama.cpp builds, models and the command sandbox
status: Built (this PR); untested on the real cluster, Windows and macOS
size: M
manual: Unit tests cover each fix (named below); none needs a real node. The compatible-build paths (an Intel Mac without AVX2, Ubuntu arm64 older than 24.04) and pooling have not been run on real machines.
---
Fixes from the line-by-line review (2026-12-21) in the node, model and sandbox code.

- **PL-2** A node that needs one of Outpost's own compatible llama.cpp builds gets the newest compatible build at or below the settled tag (or the newest there is), instead of a settled tag that has no such build and can never install (`settledTarget`, `buildAtOrBelow` in `llama_settled.go`). A pool with such a member no longer takes an unlisted settled tag: it uses the newest release with a build for every member, or says there is none (`poolBuild`). A build pinned in Settings is still used as given. Tests: `TestSettledTargetForCompatibleBuildNode`, `TestPoolBuildWithCompatibleBuildMember`.
- **NC-3** *Also delete interrupted downloads* keeps a finished model that was copied in by hand, which the node offers to adopt (`node_cleanup.go`). Test: `TestCleanupIncompleteKeepsStrayModels`.
- **NC-7** The welcome is written before anything else can send on a node's new connection (`handleNodeWS` holds the connection's write lock across the hand-over). Test: `TestWelcomeIsTheFirstMessageToANode`.
- **PL-3** An idle unload, and Unload now in the tray, reload the load that was asked for (the saved autoload) instead of the load with the node's own additions, so a measured expert cache, an automatic draft model and their fallbacks apply again (`goCold` in `node_llama_idle.go`). Test: `TestIdleUnloadKeepsTheAskedLoad`.
- **PL-4** A node that reports it is lending memory while no pool names it is told to stop (`controller_nodehub.go`). Test: `TestHeartbeatStopsLendingNodeNoPoolNames`.
- **MD-7** A `catalog.json` kept by an older release no longer overrides the built-in catalog after an update (`loadSavedCatalog`). Test: `TestSavedCatalogFromOlderReleaseIgnored`.
- **TS-2** Load and unload from chat check again, after the card is answered, that the node is free and still holds the model the card named (`cluster_tools.go`). Tests: `TestUnloadChecksTheNodeAgainAfterTheCard`, `TestLoadChecksTheNodeAgainAfterTheCard`.
- **TS-3** The routing model is skipped for 10 minutes after three picks in a row that came too late (`decide.go`). Test: `TestDecideBacksOffAfterSlowPicksInARow`.
- **SB-5** A task's build cache is moved to a name of its own before it is retired, so a run of the same task that starts meanwhile is not deleted under (`retireName` in `node_pkgcache.go`). Test: `TestCacheReacquiredWhileRetiring`.
- **SB-9** A node started with a relative `--data` uses the absolute folder, so the sandbox rules name the real workspace (`absDataDir` in `node.go`). Test: `TestAbsDataDir`.

Not built: **SB-1** (a sandboxed command can connect to unix sockets outside its folders) has no small fix that is safe on every supported kernel; `docs/known-limits.md` now says so. SB-4, SB-6, SB-7, SB-8, SB-10 and D2-3 are left as they are.

Untested: Windows and macOS (the code compiles for both), the real cluster, a real compatible-build node, a real pool.
