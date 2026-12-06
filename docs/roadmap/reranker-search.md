---
title: Reranker for search
status: Built (this PR); untested with a real reranker model, Windows and Macs
size: M
release: 1.0
manual: needs a real reranker model on a node; the rig has no model that can score passages
---
Survey rank 6. A small reranker model (catalog `qwen3-reranker-0.6b-q8`, flag `rerank`, kept out of chat and placement lists like embedding and speech models) runs in an on-demand `llama-server --reranking` on a node's CPU (`node_rerank.go`, an `embedMgr` with the `rerank` flag, job kind `rerank`, node feature `job.rerank` so older nodes are skipped). `stashSearch` (`stash_http.go`, the single choke point for Artifacts, chat search and project search) asks each folder for up to 3x candidates (at most 30) when a reranker is ready, scores them (`rerank.go`: passages clipped to 1500 characters, one job per node at a time, 25 s wait) and keeps the best k. Any failure leaves the search's own order, and the search never waits for a model copy: the first search copies the model to a node in the background. No setting. Left out: reranking in Research mode and in the code index (separate pipelines). Untested: a real reranker (catalog repo and file names are inferred from a search result; Hugging Face was unreachable from the build box), real score quality, and Windows/macOS. Unit tests cover answer parsing, server arguments, the fallback order and name handling.
