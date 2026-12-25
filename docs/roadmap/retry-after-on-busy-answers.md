---
title: Busy API answers say when to try again
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
manual: Unit tests ask every outside API while the node is busy, switching, restarting or resting (api_retry_test.go); the libraries' waiting was checked by hand against a stub server
---
Idea 7 of the December 24 look at similar projects. A busy or still-loading answer (503, or 529 on the Anthropic API) carries `Retry-After`, 5 to 60 seconds by reason, on the OpenAI, Responses, Anthropic, Ollama and embeddings routes (`cmd/outpost/api_retry.go`; the table is in `docs/chat-and-api.md`). The official libraries then wait that long instead of asking again within a second.

- The wait travels with the error (`askAgainErr`, `loadErr.again`), so a new "not now" error states its own time and the routes need no change.
- At most 60 seconds: the Anthropic library sleeps for whatever it is told, and OpenAI's gives up above two minutes.
- No header when waiting does not help (unknown model, no node online, failed load), so the reason shows at once.
- A model that was expected back on a restarting node and did not come in time was answered with 404, "will never work"; it is now 503.
- Web pages on an allowed origin may read the header (`Access-Control-Expose-Headers`).

Not covered: a streamed answer that already started, and the pictures route, whose queue has no limit. Untested: the real cluster, Claude Code and Codex.
