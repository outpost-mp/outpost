---
title: Home Assistant uses the cluster's models, and chats control the home
status: Built (this PR); untested on Home Assistant OS, real devices and the real cluster
size: S
manual: Needs a real Home Assistant (outside code) and a real model; tried by hand in the cloud, steps in docs/integrations.md
---
A real Home Assistant (2026.12.3) was connected both ways with a real llama.cpp and a small model. Its llama.cpp integration switched lights through `/v1/chat/completions`, and an Outpost chat switched and read them through Home Assistant's MCP server. Two things were fixed in the OpenAI-compatible chat API (`cmd/outpost/openai_api.go`): a reply that was only thinking, with no answer and no tool call, is now asked for again without thinking, as chats already did; and `:no-think` after a model's name turns thinking off, for programs that can set nothing else. How to set both directions up: `docs/integrations.md`.

Ideas, not built:

- Outpost could make a small certificate authority instead of one self-signed certificate, so Home Assistant (through Additional CA) accepts it without OpenSSL commands. It changes what every node pins and how some browsers treat the certificate, so it needs its own look.
- The other outside APIs (Responses, Anthropic, Ollama) can still return a reply that is only thinking.
