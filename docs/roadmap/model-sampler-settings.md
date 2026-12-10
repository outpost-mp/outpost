---
title: Per-model sampler settings
status: Built (this PR); untested on real nodes
size: S
release: 1.5
e2e: modelsampling.py
---
Library row, Sampler settings…: temperature, top-p, top-k, min-p stored on the model (`ModelRec.Sampling`, `model_sampler.go`). `runInferenceJobLive` fills what a request left out from the model the node has loaded; the node passes `top_k` and `min_p` to llama-server, then its family defaults fill what is still missing. `/v1` accepts `top_k` and `min_p`.
