---
title: MTP and n-gram speculative decoding, kept only where a speed check shows it is faster
status: Built (this PR); untested on the real cluster
size: M
manual: Needs a real llama.cpp build that lists draft-mtp and ngram-mod and real models; unit tests cover the choice, the keep rule, the verdict file and the flags only.
---
Survey rank 1 (docs/ideas feature-survey-2026-12). On a model's first load, `cmd/outpost/node_speccheck.go` picks `draft-mtp` (the GGUF has `<arch>.nextn_predict_layers` above 0, read into `gguf.Shape.NextN`) or `ngram-mod`, when this llama-server's `--help` lists it. After the plain load is ready the node times two fixed questions (a code rewrite and a story, temperature 0, 128 tokens, `timings.predicted_per_second`), restarts with `--spec-type` (and `--spec-draft-n-max 3` for MTP), times them again and keeps it only if the mean gain is at least 10% and neither question is below 95%. Otherwise it restarts plainly. The verdict is stored per variant, GPU set, CPU or GPU run, model and kind in `speccheck.json` in the llama folder (a failed start is tried again on a newer build; "Re-check" clears it) and sent in the node's Hello (`spec_checks`) for one line on the node details. Later loads, idle wake-ups and autoload use a kept verdict directly; a failed start falls back to the plain load like the other automatic settings. `ModelLoad.SpecType` is set by the node only and is cleared on arrival.

Guards: it never overrides a draft model, a `--spec-type` extra argument, a pooled, vision or embedding load, or a model over 24 GB (three loads would take too long); no request is taken while a check runs (it is told to try again in a few minutes, and the node reports the model as not ready yet), one that was being answered before is left alone and nothing is recorded then, nor when the load was replaced; every restart goes through `stopOwn` with the epoch.

Untested: any real llama.cpp build with MTP (no node was run with it), real speed-ups (the survey's reports are from other people's hardware), Windows and macOS, the first-load delay on a big model.
