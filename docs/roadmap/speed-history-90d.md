---
title: Longer speed history (first token, prompt speed, 90 days)
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
manual: Needs real llama-server timings on a node over days; unit tests cover the stream parsing, averaging, 90-day ring and save/load (nodehist_test.go)
---
Survey 2026-12b idea 11, approved by Mark 2026-12-21. Node history gains two series measured from real model calls: the wait for the first token (`first_token_ms` in `InferenceOutput`, measured on the node in `readChatStream`) and the prompt reading speed llama-server reports (`timings.prompt_per_second`, only when 64 or more new prompt tokens were read). The controller adds them to the node's history after every finished call (`recordCallSpeed` in `nodehist.go`), each field averaged with its own sample count so heartbeats do not dilute them. A third ring keeps one point a day (UTC) for 90 days, saved to `nodehist.json` with its counts so a restart mid-day keeps averaging. `GET /api/node-history?range=90d` and a 90d button in the node details. Older nodes report neither value (gaps). Attached engines (vLLM) report the first-token wait but no prompt speed.
