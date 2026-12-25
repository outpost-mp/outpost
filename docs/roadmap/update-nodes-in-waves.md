---
title: Update nodes in waves
status: Built (this PR); tried on the test rig with 500 simulated nodes and one real one, run twice on the real cluster (2026-12-25), the second time with a loaded pool; untested on Windows and macOS
size: M
release: 1.5
manual: Unit tests play the nodes (rollout_waves_test.go, rollout_pools_test.go); a run with many nodes needs TestSimulatedCluster (tag perf) and a newer build to upload, which no nightly script does
---
Idea 6 of the look at similar projects (owner's go-ahead 2026-12-25). A rollout updated one node per system first and then all the others at once, so every copy of a model could be away together, and a build that fails only on some machines reached all of them. Now the others follow in waves (`cmd/outpost/rollout_waves.go`; the first nodes are still `rollout.go`). It applies to **Update everything**, **Update** on ticked nodes and automatic install. There is no setting. How it behaves for the user is in [operations.md](../operations.md#updating-in-waves).

- **Size** doubles from wave to wave, up to a third of the nodes and at least two: 3 nodes take 2 steps, 10 take 4, 500 take 10.
- **Each node gets the check of a first node.** A failed one is rolled back, the version is held, and the rest and the controller are left alone. Failures that say nothing about the build (busy, offline, a broken download, a model that is still loading) do not stop the others.
- **A model keeps a copy.** The last node that serves a model waits while the only other copies are on nodes this rollout restarted (`modelCopies`). After 10 minutes it is left on its version instead. This holds for first nodes of two systems too.
- **A pool updates together**, since any of its nodes stops the pooled model.
- **First run on the real cluster** (2 min 40 s, nothing went back, every model kept a copy). It showed that a pool could be split: its main node went first and its helper in the last wave, so the pooled model was stopped twice, and once more when the controller restarted while it was still loading. Now a pool node goes first only when it must, the rest of its pool follows at once, and the rollout waits for the pooled model before it ends (`cmd/outpost/rollout_pools.go`). The first step now lists all of its nodes in `wave`. A second run with a pool loaded (2 min 10 s) confirmed it: the pool's nodes restarted 2 s apart, its model loaded once, and the controller restarted 29 s after it was ready, with the pool running on. That a node outside the pool goes first could not be tried there.
- **The update check leaves the stored release alone** while a rollout runs, because a rollout now takes longer and a new dev build would have ended it halfway.
- The wait for a node counts from its last word, so a slow download is not taken for a dead node.

Left: the pool keeper may try once too early, while a node of the pool still restarts; it tries again seconds later. The text names only the nodes that are back and being checked, so for a moment that can be one of several (`wave` has them all). A rollout is still only in memory, so a controller restart in the middle ends it (the nodes that are left show as able to update). Nodes that serve one and the same purpose in another way, such as the only two that run commands, are not kept apart. The first node of a system still fails when its model needs more than 10 minutes to load.
