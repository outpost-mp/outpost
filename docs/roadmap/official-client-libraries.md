---
title: Official client libraries work with the outside APIs
status: Built (this PR); untested on the real cluster
size: M
e2e: clientlibs.py
---
The official OpenAI, Anthropic and Ollama libraries (Python and JavaScript) were run against every outside API, and what would break an app was fixed (`cmd/outpost/api_client.go`, `api_core.go` and the file of each API).

- **Errors**: each API's own shape, 401 included. A request the model refuses (too long, a picture for a model that cannot see) is 400 instead of 502, so libraries stop repeating it, with the codes apps act on (`context_length_exceeded`, `model_not_found`, "prompt is too long").
- **OpenAI**: token counts at the end of a stream when asked for, `content: null` next to tool calls, "length" when a tool call was cut off, every listed model can be looked up, `dimensions` for models trained for it.
- **Anthropic**: the libraries' tool runners ask for a message thread by default. Outpost ignored that and answered the second request without the conversation; it now refuses in the way the runner expects. Structured output, system messages inside the conversation, the model list at the root address.
- **Ollama**: durations (apps divide by them), `think` and the thinking text, `/api/embed`, `/api/embeddings`, `/ollama/v1`, `pull` of a model that is already here.
- **Long waits**: an answer opens early and sends signs of life, because Node.js gives up after 5 silent minutes. HTTP's own 102 note was tried and does not help: current Node.js keeps counting.
- **Slow readers**: a client that reads slower than the model writes got a shortened answer without an error; it now gets the rest.

Left out: token arrays for embeddings (they need OpenAI's tokenizer), which stop sequence ended an answer (llama-server does not say), pictures by web address and pictures inside Anthropic tool results. Untested: the real cluster, Claude Code, Codex, the libraries for other languages.
