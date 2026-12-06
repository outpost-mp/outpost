---
title: Tune this model: a short settings grid per node, calls at once, saved as a load profile
status: Built (this PR); untested on the real cluster
size: M
manual: Needs a real llama.cpp build with llama-bench and llama-batched-bench and a real model; unit tests cover the grid, argument building, output parsing, the winner and slot rules, and the controller's refusals.
---
Survey rank 4. `Tune this model…` in the Load dialog posts `/api/nodes/{id}/tune`; `controller_tune.go` refuses unless the node is online, not paused, idle (no inference, no reservation, no pipeline), not pooled or lending, not benchmarking, has the `model.tune` feature and stores the model; it reserves the node exclusively and sets `Benching` like a benchmark, asks the node (`model.tune`, up to 18 minutes) and frees it in every case. `node_tune.go` unloads the node's model (stopIf with a ticket), runs `llama-bench` for the defaults and each single-factor candidate (flash attention, batch, 8-bit cache, expert layers), the best together, then `llama-batched-bench -npl 1,2,4,8`, and loads the old model back with its old settings (`beginLoad` + `loadAt`). The winner needs +3% reply speed; slots follow the 30% and per-call floor rule, capped by KV memory. The controller stores the result as the profile "Tuned: <model>" through the new `upsertProfile` (shared with the Save button) and keeps the run in memory for the dialog, which polls `GET /api/nodes/{id}/tune`. `POST .../tune/cancel` sends `tune.cancel`.

Guards: tickets and epochs untouched (the node's model is stopped with `begin` + `stopIf`, restored with `beginLoad` + `loadAt`); never runs with `busy > 0`; one run per node; 15-minute cap on the node, 18 on the controller; admin only (default scope rule for `/api/nodes/{id}/...`).

Untested: any real llama.cpp build (flag spellings such as `-fa on` and the JSONL fields of llama-batched-bench were taken from upstream docs), the restore of the old model on a real node, Windows and macOS, a node restart in the middle of a run (the controller's ask times out after 18 minutes and the node is freed then), no unit test drives the whole run against a fake `llama-bench`.
