---
title: Review fixes: node protocol, llama.cpp builds, models and the command sandbox
status: Built (this PR); untested on the real cluster, Windows and macOS
size: M
manual: Unit tests cover each fix (named below); none needs a real node. Pooling has not been run on real machines.
---
Fixes from the line-by-line review (2026-12-21) in the node, model and sandbox code.

- **NC-7** The welcome is written before anything else can send on a node's new connection (`handleNodeWS` holds the connection's write lock across the hand-over). Test: `TestWelcomeIsTheFirstMessageToANode`.
- **PL-4** A node that reports it is lending memory while no pool names it is told to stop (`controller_nodehub.go`). Test: `TestHeartbeatStopsLendingNodeNoPoolNames`.
- **MD-7** A `catalog.json` kept by an older release no longer overrides the built-in catalog after an update (`loadSavedCatalog`). Test: `TestSavedCatalogFromOlderReleaseIgnored`.
- **TS-2** Load and unload from chat check again, after the card is answered, that the node is free and still holds the model the card named (`cluster_tools.go`). Tests: `TestUnloadChecksTheNodeAgainAfterTheCard`, `TestLoadChecksTheNodeAgainAfterTheCard`.
- **TS-3** The routing model is skipped for 10 minutes after three picks in a row that came too late (`decide.go`). Test: `TestDecideBacksOffAfterSlowPicksInARow`.
- **SB-5** A task's build cache is moved to a name of its own before it is retired, so a run of the same task that starts meanwhile is not deleted under (`retireName` in `node_pkgcache.go`). Test: `TestCacheReacquiredWhileRetiring`.
- **SB-9** A node started with a relative `--data` uses the absolute folder, so the sandbox rules name the real workspace (`absDataDir` in `node.go`). Test: `TestAbsDataDir`.

Not built: **PL-2** (llama.cpp build choice for compatible-build nodes), **PL-3** (reload after an idle unload) and **NC-3** (interrupted-download cleanup deletes hand-copied models) were built and taken out again after the diff review found each fix incomplete (a pool could still find no build, a failed build could be tried again each hour, a wake could run speed checks before answering, and a half-finished split download would no longer be cleaned up); they stay open in the review file with those notes (PL-2 has since been built another way: [compatible-llama-builds](compatible-llama-builds.md)). **SB-1** (a sandboxed command can connect to unix sockets outside its folders) has no small fix that is safe on every supported kernel; `docs/known-limits.md` now says so. PL-3, NC-3 and D2-3 have since been fixed ([review-fixes-model-reload-cleanup](review-fixes-model-reload-cleanup.md)), and so have SB-4, SB-6, SB-7, SB-8 and SB-10 ([review-fixes-sandbox-leftovers](review-fixes-sandbox-leftovers.md)).

Untested: Windows and macOS (the code compiles for both), the real cluster, a real pool.
