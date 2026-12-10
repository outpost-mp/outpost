---
title: Keep memory free on a node
status: Built (this PR); untested on the real cluster
size: M
manual: Needs a GPU machine with another program using its memory (the gaming PC); the lab VMs have no such program. Unit tests cover the fit, placement and load arguments.
---
Survey idea 1: a per-node *Kept free for other programs* setting (GB of GPU memory and of RAM, default 0, one line in node details). The controller treats the node as that much smaller when it ranks models, fits them and places them (`keepfree.go`, used by `model_fit.go`, `load_options.go`, `best_fit.go`, `advisor.go`, `controller_images.go`); the reserve covers memory other programs already hold rather than adding to it. The node passes `--fit-target` (reserve plus 1 GB, per card) when the llama.cpp build lists it, sizes its KV cache and experts split for what is left, and loads on the CPU when the reserve is the whole card (`node_keepfree.go`). Applies at load time only: a loaded model is never unloaded or re-checked. Untested: a real game sharing the GPU, `--fit-target` behaviour on the owner's llama.cpp builds, Windows and macOS.
