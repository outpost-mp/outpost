---
title: The chat model's state is asked for and changed in one place
status: Built; untested on the real cluster, real Windows and real Macs
size: M
manual: Nothing to see in the web UI; no behaviour changes. A chat model unloads after its idle time and loads again on the next request; Unload in the tray frees it, and is refused while an answer is being written; a model that was loaded unlocked is locked in memory after the setting changes; with "give the GPU back to games" on, a game takes the model away and it comes back afterwards; attaching a model server waits for an answer that is being written
---
Stage C of the node's design review of 2026-12-24 (`docs/roadmap/node-design-guards.md`). What the chat model is doing
follows from several fields of `llamaMgr`, and a dozen places each combined them their own way. Taking the model
away was a look and a step after it, with a check between them that nothing had changed.

- **One question: may the model be taken away now?** `inUseLocked` answers it (nothing loaded, pooled, still loading,
  answering) for the idle unload, the tray, making room for a game and the reload that changes the memory lock.
- **One step.** `goCold` asks that question, the caller's own (`first`), and unloads the model in the same locked
  step. `stopUnlessBusy` does the same for a program that takes the model's place for good.
- **One word for the state** (`stateLocked`, `cmd/outpost/node_llama_state.go`): none, cold, ended, no room,
  starting, testing, ready. No field went away; the word is worked out from them each time, so it cannot go stale.
- **One look** (`look`). The heartbeat, the tray's status and the clean-up of old models asked "what runs?" and then
  "what is asleep?" in two steps, and a model that was loaded again in between was in neither answer.

## Fault found

- **A clean-up could delete a chat model while it was being loaded.** Between the stop of the old llama-server and the
  start of the new one, the model was neither running nor asleep, and nothing else marked its files as in use. A load
  now marks them for as long as it runs, as vLLM and the small model servers did already.

Untested: the real cluster, real Windows and real Macs.
