---
title: Faster model loads and first tokens
status: Built (PR 703 and this PR); -lm none and the f8 limits measured on node02, the rest untested on the real cluster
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

**Lab results (2026-12-21, node02: RTX 2080 Super 8 GB on Vulkan, 131 GB RAM, qwen3-coder-30b-a3b with 37 layers' experts in RAM, llama.cpp b13548), two runs each:**
- Default (memory map): load 7.8 to 8.9 s; a 2,600-token prompt read at 126 to 147 tok/s, 18 to 21 s before the first word.
- `-lm none`: load 13.5 to 17.8 s; the same prompt at 266 to 270 tok/s, about 10 s; answer speed unchanged; about 13.5 GB more RAM in use. Built as an automatic setting (`node_loadmode.go`): a Linux GPU load that keeps experts in RAM gets `-lm none` when those experts fit the free RAM with a fifth and 4 GB to spare; skipped when the extra arguments choose a load mode, for pools and with `--moe-cache-fit`; retried with the file mapped (everything else kept) if llama-server will not start; not used with explicit GPU layers or placement in the extra arguments.
- `--cpu-moe --moe-cache-fit`: llama.cpp chose a 4,084 MiB expert cache; long prompt 209 tok/s (12.6 s), answers 14 tok/s against 17 to 19 for the split. Stays a timed candidate in the first-load check.
- `f8_e4m3` cache: llama-server aborts at load on Vulkan ("cannot run the operation (SET_ROWS)"). Nodes on a Vulkan build now use `q8_0` instead and Tune does not offer it there.
- Pooled load: not timed (no pool was configured on the lab at the time).

Untested: `-lm none` on Windows and macOS (no free-RAM reading there yet, so they keep the map), prompts over 2,600 tokens, the f8 cache on CUDA, Metal or CPU builds, pools with two or more helpers.
