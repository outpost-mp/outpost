---
title: Faster model loads and first tokens
status: Built (this PR); untested on the real cluster until the speed thread's lab turn
size: M
release: 1.5
stages: pool
manual: The speed-ups are timing changes; unit tests check the wake-ups, the parallel helper start and the new speed-check candidates, and the lab turn measures them on node02 (MoE with experts in RAM) and one pooled load.
---
From a read of the lab's node logs on 2026-12-21: loads are already quick on most nodes (node01 about 1 s, node02's 18.6 GB MoE model 5 s), so the time to win is in the waits around a load and the first answer after it.

- **Wake-ups instead of polls** (`wakeup.go`): the controller's wait for a node's report (runtime install, model files, model load, helper lending) checked once a second, and a chat or task looking for a free node every 0.25 to 0.5 s. They now wake the moment a node reports, a heartbeat arrives or a slot is released; the old timers stay as a backstop. About 1 to 2 s less on every load a chat triggers.
- **Pool helpers start side by side** (`startHelpers` in `controller_models_pool.go`): each helper's llama.cpp install and lending start ran one after another; now they run together, and the pool still waits for all of them before it loads or cleans up.
- **`--moe-cache-fit` in the expert placement check** (survey 3 idea 1a, `node_moecheck.go`): on llama.cpp builds whose help lists it, `--cpu-moe --moe-cache-fit` (llama.cpp sizes the GPU expert cache, threads, batch and load mode itself) is one more candidate in the first-load check, kept only if it is at least 5% faster. Verdicts made before the build had it are timed once more.
- **8-bit floating point cache** (survey 3 idea 1b): `f8_e4m3` in the Load dialog's Context cache choice and as a Tune this model candidate on builds that have it; a node whose build lacks it loads with `q8_0` and logs why.

Still to measure on the lab: whether `-lm none` (no memory map) fixes node02's slow first answer after a load (llama.cpp warns about memory-mapped experts in RAM), whether `--moe-cache-fit` and `f8_e4m3` win on the 8 GB RTX 2080 Super, and pooled load timings. Untested: Windows and macOS nodes, two or more pool helpers (the lab pools one).
