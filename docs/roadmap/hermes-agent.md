---
title: Hermes Agent runs on the cluster's models
status: Built (this PR); untested on the real cluster
size: S
manual: Needs Hermes Agent (outside code) and a real model; tried by hand in the cloud, steps in docs/integrations.md
---
Hermes Agent was run against the outside APIs with a real llama.cpp and a small real model. Two things were fixed: an answer of the outside APIs was cut off after 15 minutes (now an hour, `apiAnswerTimeout` in `cmd/outpost/api_core.go`), which a slow node hits and an agent then repeats from the start; and `/v1/models` now gives `context_length` for models that are not loaded too, so a tool that needs a large context can say so before it starts. How to set it up: `docs/integrations.md`.

Ideas, not built:

- A load by name could use a context large enough for the request, or the library could let you set a model's context. Today such a load takes the library's size (8K to 32K).
- Refuse or explain early when an agent's model has under 64K context, as `outpost launch` warns.
- `outpost launch hermes`, writing the settings the way it does for the coding tools.
