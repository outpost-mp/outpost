---
title: Start a second copy of a busy model
status: Built (this PR); untested on the real cluster and with real models
size: M
e2e: secondcopy.py
---
Gap 2 of [the comparison with other tools](../competitive-landscape.md). When every node with a model has been busy for 15 seconds and an API request is waiting, an idle node loads the same model (`cmd/outpost/api_copies.go`; user text in [chat-and-api.md](../chat-and-api.md#a-second-copy-of-a-busy-model)). It covers the OpenAI, Responses, Anthropic and Ollama routes and the MCP tool `ask_local_model`, by name and for `auto`.

A copy is a bonus, so it is stricter than loading a model nobody has: only a node that is empty, or whose own model was unloaded for idleness and is on another node too; no removals from disk; a download only within the limit and after a minute of waiting; at least the busy model's context size; enough free memory now and the node's target speed expected; one copy at a time in the whole cluster. A sleeping node that has the model is woken instead.

Changed for all model calls: of two nodes with the same model, the one measured clearly faster (twice or more) is asked first, so a slow copy does not take work from a fast original.

Not included: chats and tasks starting a copy (they use one that is there), and unloading a copy early when the rush is over (the idle unload does it).
