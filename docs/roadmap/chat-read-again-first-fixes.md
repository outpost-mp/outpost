---
title: Second read of the chat, Artifacts and outside API code, first fixes
status: Built (this PR); untested on the real cluster
size: M
release: 1.0
manual: Each fix has a unit test that failed before it (stash_wait_test.go, chat_pictures_kept_test.go, api_docs_test.go, read_again_small_test.go, chat_switch_test.go).
---
A second, fresh read of code that was already read on 2026-12-25, for what that read missed.

- **Artifacts files gave up at once** (`stash.go`, `embed.go`): while the node that makes the search index was offline, restarting, paused or resting, every waiting file was marked failed within a second and stayed so. Files now wait up to 15 minutes, say why, and carry on. The error also names the paused or busy nodes instead of claiming that no node has llama.cpp.
- **Documents in API requests were dropped without a word** (`api_docs.go`): Anthropic `document` and `search_result` blocks, `file` parts of chat completions and `input_file` of the Responses API. They are now read as text, or replaced by a note that says why not. Sound is refused.
- **A picture that could not be saved** (full disk) was left out, the message went out without it, and a message of only a picture vanished. The message is now refused and stays in the box.
- **A picture was refused while its vision node restarted, rested or slept**; a message without one waited. Both wait now.
- **Everyday words loaded a coding model** (`chat_switch.go`): "let", "class", "return", "package", "import" and "exception", also in an attached document or a quote. Only what was typed counts now, those words only where they look like code, and an attached program still counts.
- **An old note was remembered**: after changing or clearing the note under a 👎, *Remember* still saved the first one.
- **Embeddings** take 2,048 texts a call as OpenAI does (LangChain sends 1,000; it was 512).
- **"7:30 PM" ran at 07:30** when sent through the API or the command line. A time with anything behind it is now refused.
- `/v1/images/generations` takes `size: "auto"`, a file trigger's name pattern ignores capitals, and a `tool_choice` naming a server tool that Outpost leaves out is dropped instead of failing the request.

**Left:** a restart of the controller still marks files that wait for indexing as failed (Re-index tries them again). A document in an API conversation is read again each turn, because clients send it each turn.

**Untested:** the real cluster, real Claude Code and Codex sessions with documents, Windows, macOS.
