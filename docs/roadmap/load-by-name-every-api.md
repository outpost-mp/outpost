---
title: Load and list models by name on every API
status: Built (this PR); untested on the real cluster and with real Ollama and Anthropic clients
size: S
checks: api.v1-models, api.ollama-anthropic-lists
manual: Go tests cover loading by name on every route, refusals, sharing one load and the lists, against the fake node. The lab checks only read the lists; a load on demand changes a node's model, so it is left to a hand run.
---
Gap 1 of [the comparison with other tools](../competitive-landscape.md). The Anthropic (`/v1/messages`) and Ollama (`/api/chat`, `/api/generate`) routes and the MCP tool `ask_local_model` now load a library model that no node has loaded, as `/v1/chat/completions` and `/v1/responses` did, by the hands-off placement rules (`cmd/outpost/api_models.go`). `/v1/models`, `/anthropic/v1/models` and `/ollama/api/tags` also list the library models a request could load (`loaded` is false on `/v1/models`); `/ollama/api/ps` stays loaded only, and an Ollama request without a prompt really loads the model.

Changed for all routes on the way: requests for the same model share one load (two at once could load two copies); a load goes on when the client gives up, so a short timeout no longer restarts it forever; an offline or paused node whose last heartbeat names the model no longer blocks loading it elsewhere; an empty node is chosen before one whose model would be replaced; a refusal says why, with 503 when a later try can work and 404 when not; a load that failed is not repeated for 2 minutes; an automatic load holds its node from the plan on, so a chat and an API request no longer pick the same node; and only an admin's full access token may lead to other models being removed from a node's disk to make room (chats already had an admin rule).

Not included: a second copy of a busy model (gap 2 there), and waking a sleeping node to load a model it did not have loaded.
