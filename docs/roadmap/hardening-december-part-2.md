---
title: Hardening fixes from the December security read, part 2
status: Built; tested on one Linux machine and in Chromium, Firefox and WebKit, untested on the real cluster
size: L
e2e: preview.py
manual: Mostly covered by unit tests in cmd/outpost, internal/sandbox, internal/store and transfer; no lab check yet
---
The rest of the fixes from the December 2026 security read (the first two are in [sandbox-read-only-in-every-way](sandbox-read-only-in-every-way.md)).

- **Command sandbox, network off.** Where a command cannot get a network of its own (no namespaces: many containers, Ubuntu 24.04 and later as a normal user), the socket filter is installed as well as the Landlock rules, so every kind of connection is closed, not only plain TCP (`internal/sandbox/netlock_linux.go`). 32-bit programs get no sockets there. Where neither a namespace nor a filter is possible, strict mode refuses to run the command.
- **Settings import** (`cmd/outpost/config_export.go`). Only the listed settings are taken, by their exact names; secrets are left out whatever their spelling; the update source, automatic installs and the llama.cpp source stay as they are on this controller; the sandbox mode is never made weaker by an import.
- **Restore** (`internal/store/backup.go`). The folders a backup never holds are skipped when one is restored.
- **Plans steered over MCP.** A plan that was shaped by an answer sent over the MCP server waits for an approval in the web UI, also for scheduled tasks and tasks a project conversation started, unless "Let MCP approve plans" is on.
- **Text from outside.** The same rules now hold on five more paths: the links of a task request a model wrote, research lanes, the project's paid planner, a quoted earlier answer, and chats that have no cluster tools (`cmd/outpost/chat_tools.go`, `tasks_chat.go`, `research.go`, `projects_chat.go`).
- **Live preview.** Peer connections and nested frames are closed in the preview frame (`preview/boot.js`); `testing/e2e/preview.py` tries them.
- **Smaller ones.** Node-to-node file fetches follow no redirects (`transfer/`); a model name a node reports is kept to the characters of a name; the model log names a task only to its owner and admins; a research report is saved to a project's Artifacts only for people who may add files to it.

The preview rules were tried in Chromium, Firefox 155 and WebKit 26.6 (Playwright builds): 20 ways of reaching a server from a previewed page, none gets out, and HTML, Mermaid and Markdown previews still show.

Untested: arm64 and 32-bit filter tables on real machines, real Safari, Windows, macOS, the real cluster.
