---
title: A pool without one of its helpers is not ready, and a known pool is tested in seconds
status: Built (this PR); untested on the real cluster
size: M
stages: pool
e2e: bigpool.py
---
Two faults that the first runs of the pool test on a real cluster showed (2026-12-25).

- **A helper that was never reached.** llama-server writes a line to its log when it cannot reach a helper at its start, and loads the whole model on the main node. The test questions were answered, so the pool counted as ready, the helper as lending, and the llama.cpp build as proven for pools. Now the main node connects to every helper before it starts llama-server (two tries of 10 seconds), and after the load every helper must have said more than its greeting (`reachHelpers`, `absentHelper` in `cmd/outpost/node_rpc_forward.go`). Otherwise the load fails and names the helper. The same holds when a crashed server is started again. A helper that cannot be reached is no reason to leave a llama.cpp build; one that is reached and does not take part may be, as a lost one.
- **The test took 115 of 145 seconds.** A 7B model on two machines without a graphics card read the long text of 6,000 tokens at 54 tokens a second. The text is about half as long now (still more than one batch), and it is asked only once for the same model, settings, llama.cpp build and helpers (`poolProof` in `cmd/outpost/node_poolcheck.go`): later loads ask the short question alone. It is asked again after a failed test, a crash, a hang or a lost helper, after a week, and after the main node's Outpost was restarted.

**Found and left:** a pool that starts to give wrong answers to long questions only, without a change on Outpost's side, is not found by a repeated load; the check for answers that collapse into repeats (`pool-reload-on-repeats.md`) covers a part of that. A model that fit the main node alone used to answer although its helper was cut off by a firewall; it does not load as a pool any more until that is solved or the helper is taken out.

Untested: Windows and macOS, a real firewall in between, the new times on the real cluster.
