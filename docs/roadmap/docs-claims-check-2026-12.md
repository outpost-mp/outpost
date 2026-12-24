---
title: Every claim in the docs checked against the app
status: Built (this PR); documentation and wording
size: M
manual: The doc drift tests check links, named files, routes and settings names, not whether a sentence is true.
---
The README and every user page were read claim by claim and checked on the local test rig (commands and flags, API
examples, tokens, limits, button and menu names) or, where that was not possible, in the code.

- **Docs that had fallen behind the app** were corrected, mostly names and places: settings that moved into a node's
  **All settings…**, *Model control* in place of the old "change my model" switches, updates on the Nodes page, the project
  menu, the Threads pane, the settled llama.cpp build, and installs that Outpost does itself (OpenSCAD).
- **Texts in the app that named old places** were corrected too: hints in chat, tasks, the Load dialog, the project's files
  and the llama.cpp settings.
- **Not checked by doing:** Windows, macOS, a real cluster, graphics cards, the Claude and OpenRouter services, picture and
  video models, vLLM, Tailscale, and the other programs in the integration recipes.
