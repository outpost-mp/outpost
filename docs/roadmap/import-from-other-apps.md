---
title: Import from other AI apps
status: Built (this PR); tested with made-up files only, not with real exports
size: L
e2e: importapps.py
---
**Settings → Import** brings chats, memory, instructions, projects and skills over from Claude, ChatGPT, Gemini, Microsoft Copilot, Grok, DeepSeek, Mistral, Perplexity, Open WebUI, LM Studio and the settings folders of Claude Code, Codex, Gemini CLI and Cursor. Usage: [docs/import.md](../import.md).

- `internal/importer` reads the files and saves nothing: a JSON reader with a budget that goes through large files one chat at a time, limits on counts and sizes, a fuzz test. `cmd/outpost/import_apps.go` keeps what was found for two hours under `<data>/imports` (never in a backup, dropped at a start) and saves what the person picked. `web/importapps.js` is the page.
- Everything in a file is outside content: shown before it is saved, chats marked as outside text, skills switched off, connectors only listed, with their keys removed while reading. Only a signed-in browser may import, not a token.
- A chat or project keeps its key from the other app (`Imported`), so importing again adds only what is new.

Left out on purpose: Meta AI (its export format is not published), ChatGPT projects and GPTs and Gemini Gems (not in the exports, or only as a stub), hooks, plugins, agents and commands of coding tools, pictures and files of chats, model files of Ollama or LM Studio.

Untested: real exports of every app (the formats come from documentation and other readers), Windows, macOS, the real cluster, Firefox and Safari.
