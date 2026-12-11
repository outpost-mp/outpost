---
title: Update check waits for a fresh status report
status: Built (this PR); untested on the real cluster
size: S
release: 1.5
manual: Needs a real node that restarts and reloads a model during an update; the stub rig does not reload models on restart.
---
The one-node-first update check sends a short model call to a node that had a model loaded. It used to read the node's last status report, which the controller keeps across the node's restart, so it could fire while the node was still reloading its model and fail with `inference_unavailable` (the node was then rolled back for no reason). It now accepts only a report received after the node came back on the new version. Code: `checkCanaryModel` in `cmd/outpost/rollout.go`, `recv` on `Heartbeat`. Untested: a real Mac (Apple Silicon) reload and the real cluster.
