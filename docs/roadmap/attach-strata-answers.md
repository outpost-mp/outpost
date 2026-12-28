---
title: Attached servers that refuse a JSON answer or are busy
status: Built (this PR); tested only against a stand-in server, never the real Strata
size: S
manual: Needs a real Strata (or another server that validates answers) on a node; covered by unit tests in node_engine_test.go
---
An attached server such as Strata does not hold the model to a JSON form; it checks the answer afterwards
and answers 502 `structured_output_failed`. The node used to report that as itself being unavailable. It now
asks once more without the form, and a 429 (the server's queue timed out) counts as worth another try
(`cmd/outpost/node_engine.go`).
