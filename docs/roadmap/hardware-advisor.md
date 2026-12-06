---
title: Hardware advisor (what would unlock more)
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
e2e: advisor.py
---
A collapsed card on the Models page, "What would unlock more", lists the next few catalog models that are bigger than anything the cluster already runs well (fully on a GPU, or from RAM when no node has a GPU), and for each says what is missing: about N GB more RAM in a named node would let it run (slowly), or about N GB of GPU memory would run it fully on a GPU. It reuses the fit rules of the Models page (`model_fit.go`), so it is an estimate from sizes, never a speed claim. Apple Silicon nodes get no GPU hint (memory is shared). Code: `cmd/outpost/advisor.go`, shipped as `advice` in `GET /api/models`; card in `web/models.js`. Untested: real hardware counts (Windows, Macs, the real cluster).
