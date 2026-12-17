---
title: Background skills (hidden instructions that load when a message needs them)
status: Built; untested with real models and on the real cluster
size: M
release: 1.0
manual: Whether real local models follow the notes and how often the word triggers fire can only be judged with real models and real messages; unit tests cover the triggers, caps, admin edits and per-person Style notes.
---
Twelve background skills (files in and out, Run code environment, tools and permissions, cluster awareness, about Outpost, asking or assuming, big requests, model limits, working in a project, citing sources, safety on the cluster, house style) that Outpost adds to a chat by itself: message triggers put the text after the newest message (the system message stays the same, so the prompt cache holds), tool triggers after a tool's first result, at most once per answer and within an eighth of the model's context. About Outpost adds matching parts of the user guide, now embedded in the binary. House style is in every system message, with each person's memory notes that start with `Style:` after it. Admins view, edit, reset or turn off each one in Settings → Tasks → Background skills (`skills/background.json`). Code: `cmd/outpost/skills_background.go`, texts in `cmd/outpost/skills_background/`, UI in `web/settings.js`. Untested: real models, real messages, the real cluster, Firefox, Safari, phones. Lab run 229: a 0.5B model repeated a note to the person, so models under 2B get no notes.
