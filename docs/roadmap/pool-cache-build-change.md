---
title: A helper's pooling cache is emptied when llama.cpp changes, and has its own storage figure
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a real pool kept across a llama.cpp update; unit tests cover the folder and the figures (`node_rpc_cache_test.go`)
---
Idea 12 of the 2026-12-24 look at similar projects (llama.cpp issue 26143: a helper's cache of model pieces reached 2 TB). Outpost already removed the cache (`llama/rpc-cache`) when a pool ended, so the fault was not reproduced here. What was left: llama.cpp never removes a piece, so a pool kept for months collects pieces of models it no longer runs, and the Nodes page counted them under "Toolchains, llama.cpp".

- **Emptied on a build change.** The cache holds a note of the build and variant that filled it (`.outpost-build`). When a node starts lending (`rpcMgr.start`, also the resume after a restart) on another build, or the cache has no note (left by an older Outpost), it is emptied first (`rpcCacheFor` in `cmd/outpost/node_rpc.go`). The same build keeps its cache. The pieces are named by their content, so another build could still use them: the price of this clean-up is that the first pooled load after a llama.cpp change sends each helper its share again. It runs after the old RPC server has ended, under the lending supervisor's own turn.
- **Its own figure.** `StorageUse.PoolCache` (`pool_cache`); the storage bar shows *Pooling cache* when there is one. It still counts toward the node's storage limit. A node older than this change reports it under runtimes as before.

**Found and left:** the cache has no size limit of its own while one build runs: a helper that serves many different big models in one long pool keeps a piece of each until the pool ends. The storage limit does not remove it to make room (only models and chat caches are).

Untested: a real `ggml-rpc-server` (that it writes below `LLAMA_CACHE` only, and starts with a note file there), Windows and macOS helpers, the real cluster.
