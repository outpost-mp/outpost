---
title: Automatic expert offload for big mixture-of-experts models
status: Built (this PR); untested on the real cluster
size: M
manual: Needs a GPU node with a big mixture-of-experts model and a llama.cpp build; the e2e rig's fake llama-server has no experts, so only unit tests cover it
---
Per-node automatic placement of the experts of big mixture-of-experts GGUF models. `autoMoEFree` (`cmd/outpost/node_llama_fit.go`) now uses the GPU memory that is free at load time (`llama-server --list-devices`), the real per-block expert sizes from the GGUF (`gguf.Shape.ExpertLayerBytes`, so dense first layers count) and refuses a split whose experts would not fit the machine's RAM. The first time a model loads on a node, `node_moecheck.go` times Outpost's `--n-cpu-moe` split against llama.cpp's own placement (no MoE arguments) and, on builds that list `--moe-cache-mib`, `--cpu-moe` plus a GPU expert cache, using the same two-prompt generation timing as the drafting check, and keeps the placement that is at least 5% faster on average with neither prompt slower than 95%. The verdict is stored per node, GPUs, build variant and model in `moecheck.json`, shown on the node card, and cleared by "Check the GPU again". A candidate that will not start is skipped; a failing automatic load falls back to the plain load as before. The Load dialog's *Experts in system RAM* choice is now Automatic (default), Off, All or First N layers; anything chosen by hand is never overridden, and pooled, tensor-split, CPU, explicit `-ngl`, `-ot` and vision loads are never checked.

Untested on real hardware and real llama.cpp builds. The check compares generation speed only (prompt speed is not timed), and the first load of a big model takes up to three loads.
