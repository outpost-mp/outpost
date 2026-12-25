---
title: The chat model's state is asked for and changed in one place
status: Built; untested on the real cluster, real Windows and real Macs
size: M
manual: Nothing to see in the web UI; no behaviour changes. A chat model unloads after its idle time and loads again on the next request; Unload in the tray frees it, and is refused while an answer is being written; a loaded model starts again when "Phoning home" is changed in the settings, after the answer that is being written; with "give the GPU back to games" on, a game takes the model away and it comes back afterwards; attaching a model server waits for an answer that is being written
---
Stage C of the node's design review of 2026-12-24 (`docs/roadmap/node-design-guards.md`). What the chat model is doing
follows from several fields of `llamaMgr`, and a dozen places each combined them their own way. Taking the model
away was a look and a step after it, with a check between them that nothing had changed.

- **One question: may the model be taken away now?** `inUseLocked` answers it (nothing loaded, pooled, still loading,
  answering) for the idle unload, the tray, making room for a game and the restart that puts a changed "Phoning home" setting to work.
- **One step.** `goCold` asks that question, the caller's own (`first`), and unloads the model in the same locked
  step. `stopUnlessBusy` does the same for a program that takes the model's place for good.
- **One word for the state** (`stateLocked`, `cmd/outpost/node_llama_state.go`): none, cold, ended, no room,
  starting, testing, ready. No field went away; the word is worked out from them each time, so it cannot go stale.
- **One look** (`look`). The heartbeat, the tray's status and the clean-up of old models asked "what runs?" and then
  "what is asleep?" in two steps, and a model that was loaded again in between was in neither answer.

## Fault found

- **A clean-up could delete a chat model while it was being loaded.** Between the stop of the old llama-server and the
  start of the new one, the model was neither running nor asleep, and nothing else marked its files as in use. A load
  now marks them for as long as it runs, and those of its draft model, as vLLM and the small model servers did
  already. A model that is unloaded while it is still loading can therefore not be removed until that load has noticed,
  normally within a second.

Untested: the real cluster, real Windows and real Macs.
