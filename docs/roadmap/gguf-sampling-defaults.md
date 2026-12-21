---
title: Use the sampler settings a GGUF file carries
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a real model on a node to see the values reach llama-server; unit tests cover the header parse and the order of precedence.
---
Survey 3 idea 10. The controller already reads each model's GGUF header for the context estimate; it now also keeps `general.sampling.temp`, `.top_p` and `.top_k` (key names and types checked on 2026-12-21 against Unsloth's Qwen4-35B-A3B and Gemma 4 12B files: top_k is a 32-bit integer, the other two 32-bit floats). Values outside what llama-server accepts are ignored. Order for a call: what the request sends, then the admin's per-model Sampler settings, then the file's values, then the node's built-in family defaults (`node_sampling.go`). A call that asks a thinking model not to think skips the file's values, because a file stores one set and the family table has separate non-thinking ones. Saved model shapes are read once more (a `sampler_read` marker) so existing library models pick the values up. min-p and the repeat penalty are not read: their key names were not seen in a real file. Code: `internal/gguf/gguf.go`, `model_sampler.go`.
