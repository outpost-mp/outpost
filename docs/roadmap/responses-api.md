---
title: OpenAI Responses API (/v1/responses)
status: Built (this PR); untested with real Codex and real models
size: M
checks: api.responses, api.responses-chain, live.responses-tools
manual: Go tests cover the input translation, plain and streamed answers, function and custom tool calls, previous_response_id and the token check against the fake node. Real Codex and real models are not on the build machine or the lab runner.
---
Feature survey 2026-12b, idea 6, approved by Mark on 2026-12-21 for other users (he does not use Codex himself). `POST /v1/responses` (`cmd/outpost/openai_responses.go`) serves OpenAI's Responses API on the cluster's local models, through the same inference call, tokens and model names as `/v1/chat/completions`. It handles input items (messages, function and custom tool calls and their outputs, base64 images), function and custom tools, `tool_choice`, `text.format`, `max_output_tokens`, `previous_response_id` and `store` (the in-memory store of `openai_state.go`), and streaming with the `response.*` events. Thinking text and hosted tools are left out, and stored responses cannot be fetched or deleted. With it, `outpost launch codex --local` ([launch-coding-tools](launch-coding-tools.md)) runs Codex on a cluster model.
