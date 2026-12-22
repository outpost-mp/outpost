---
title: Pooling needs TLS on every node
status: Built (this PR); real cluster untested
size: S
release: 1.0
manual: Pool a node on an old version and see "<node> runs an older Outpost that cannot pool memory"; covered by TestPoolRefusesNodeWithoutTLS
---
Fable review T2-4, owner approved 2026-12-05 ("build 1-4"). The plain-TCP pooling path for nodes without TLS streams is gone: `checkPoolLocked` and `startHelpers` in `cmd/outpost/controller_models_pool.go` refuse a pool when the main node or a helper cannot do TLS, with "<node> runs an older Outpost that cannot pool memory". Docs: cluster.md pooling section.
