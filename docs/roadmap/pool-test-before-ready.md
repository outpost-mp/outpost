---
title: A pooled model answers two test questions before it counts as ready
status: Built (this PR); untested on the real cluster
size: M
stages: pool
e2e: bigpool.py
---
Idea 2 of the 2026-12-24 look at similar projects (Mesh LLM issue 951, exo issue 2219, llama.cpp issue 28487). llama-server says "ready" when the model is loaded, which does not show that a pool works: pools elsewhere hung on the first real question.

- **The test** (`cmd/outpost/node_poolcheck.go`): after a pooled load the main node asks one short question and one with a text of about 4,000 tokens (less in a small context, and about 1,000 when the short question took over 30 seconds). The model counts as ready after both; meanwhile the node shows it as loading, with *testing the pool*, and no other request gets in. An unload ends the test at once.
- **What fails it:** no answer (the watchdog of a chat request decides that), a server that ends or loses a helper, an error of the server, and answers that are one piece repeated: signs alone once, or real letters in both answers (a weak model may write "OK OK OK" to the end, and would do so at every load). Then the server is stopped and the load fails with "the pooled model loaded but did not pass its test" and the reason. The helpers are released and the pool keeper tries again, as after any failed load.
- **What passes:** a slow pool. The long question is ended after 4 minutes, at a moment when the model has just read another part of it, and not the first. A question that the server refuses, and an odd or empty answer, say nothing against the pool.
- Models on one node are not tested.
- Since the first runs on a real cluster (2026-12-25) the long text is half as long and asked only once for a model, its settings, the build and the helpers: see `pool-helper-must-take-part.md`.

**Found and left:** below about two tokens a second one batch takes longer than the watchdog waits, so such a pool fails the test. a pooled server that crashes and is started again by the node itself is not tested again. Faults that need a longer prompt (one report needed 18,000 tokens) are not found.

**Checked with real llama.cpp programs** (built from the source in llama-cpp-python 0.3.38, a 135M model, all nodes on one machine): pools of one and of three helpers passed the test in 20 and 28 seconds and then answered a chat. `bigpool.py` takes `POOL_CTX` now, because the long question is cut short in its context of 512.

Untested: a real pool over a network, helpers that really hang, Windows and macOS.
