---
title: Settled llama.cpp build and MoE check: fixes from the merge review
status: Built (this PR); unit tests only
size: S
manual: A trial of a real llama.cpp release on a real node takes days (a week between moves, a day of soak); the unit tests drive the same decisions with shortened clocks
---
Three fixes found by the cross-PR review of 2026-12-09 (ids MR-3, MR-4 and MR-5 in the review file), to `settled-llama-build` and `moe-expert-offload`.

- **A build is only failed for something it did** (`cmd/outpost/controller_models_pool.go`, `buildRefused`; `llama_settled.go`, `decide`): a trial used to end as failed, for good and with an "was not adopted" notification, when the controller could not fetch the archive, when the transfer to the node failed, and when the trial node had not proven the build within 48 hours (a node that was off, asleep or moved into a pool). Now only a build the node had and could not install or start, a model that did not load on it, or a failed check call fails it. A trial that runs out of time is dropped without a mark, and the next node that loads a model starts a fresh one.
- **The expert-cache verdict needs the flag** (`node_moecheck.go`, `applyMoeVerdict`): a verdict is kept per llama.cpp variant, not per build. A node that timed the GPU expert cache on a newer build and was later held to a build without `--moe-cache-mib` passed the flag anyway, and every load paid one failed start before the retry. The cache is now applied only when the installed build lists the flag; otherwise the split Outpost chose stays.
- **The settled lock is a leaf lock again** (`llama_settled.go`): `settledTarget` and `proveTrial` looked a node's name up (which takes the controller lock) while holding the settled lock. No path took them in the other order, so nothing could freeze, but the lock's own comment said otherwise. The name is now read first.
- **Untested**: on a real cluster. Tests: `TestSettledDecide`, `TestSettledTrialSurvivesFetchFailure`, `TestMoeCacheVerdictNeedsFlag`.
