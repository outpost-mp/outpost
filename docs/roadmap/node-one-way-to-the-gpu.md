---
title: One ticket and one way to take a node's graphics card
status: Built; untested on the real cluster, real vLLM, real Windows and real Macs
size: M
manual: On a node with vLLM, load a llama.cpp model and at once a vLLM one, then the other way round; each time the one asked for last runs. Unload while a load is running leaves no model. Making a picture unloads the chat model for a while, and the next chat message loads it again. Loading a chat model from the Models page right after a picture was made uses the card as if no picture had been made. Lending a node's memory to a pool, attaching a model server and a tuning run each take the card as before
---
Stage D of the node's design review of 2026-12-24 (`docs/roadmap/node-design-guards.md`). Six things take a node's
graphics card for themselves, and each had its own copy of who has to go first. The two chat engines counted their
requests apart, and every vLLM load carried two tickets side by side.

- **One row of tickets** (`nextTicket`, `beginBoth`, `cmd/outpost/node_gpu.go`). A vLLM load and an unload hold one
  ticket at both engines, so "which of the two was asked for last?" has an answer.
- **One way to the card** (`takeGPU`, and `takeGPUForVLLM` for a load that holds vLLM's lock). Who goes, who may
  refuse and what the refused one hears is one table.
- **The look and the taking away are one locked step** at vLLM too (`makeWay`), and its idle unload.

## Faults found

- **An older llama.cpp load pushed aside a newer vLLM load.** While both were still checking their files, the older one
  got to the card first, stopped vLLM and with it the load that was asked for last.
- **An unload of a vLLM model did not end a llama.cpp load that was asked for before it.** The load went on after the
  unload was reported as done.
- **A request that vLLM began to answer just as a llama.cpp load took over was cut off.** The load is refused now
  ("the model is answering a request"), as between two llama.cpp loads.
- **A load or a model that woke while the user typed did not stop an idle picture server**, only a chat request did, so
  it was fitted into what memory the picture server had left. An idle one is stopped now, before a tuning run too.
- An attached server now lets an answer that vLLM is writing end first, as it did for llama-server.

## Found and left

- Removing vLLM from a node while a llama.cpp load is still checking its files makes that load say "replaced by a newer
  request". Asking again works.

Untested: the real cluster, a real vLLM, real Windows and real Macs.
