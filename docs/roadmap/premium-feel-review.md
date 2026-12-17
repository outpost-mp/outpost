---
title: Premium feel review: motion, search palette, plain counts
status: Built (this PR); untested on the real cluster, Firefox, Safari and real phones
size: S
e2e: chatpage.py, taskmode.py, research.py, composer.py
---
First batch from the 2026-12-17 review of how Outpost feels next to Claude Desktop (review page: build-shots/premium-feel-review/index.html in the project files; its items 3 to 9 are layout proposals and are not built).

- Motion and depth: a "Feel" block at the end of `web/style.css`. Controls ease between states in 120 ms, a hovered or pressed button gets a tint over its own fill, text fields show a hover edge, and dialogs, the right-click and New menus, the account and ＋ menus and toasts arrive with a short lift. Dialogs get a shadow. Every rule is `:where()`, so older rules win, and all of it is off under `prefers-reduced-motion`. `docs/DESIGN.md` has the rule (Behavior, Motion).
- Search palette (Ctrl+K, `palSource` in `web/dialogs.js`): the "Updates" entry that opened Chat is gone; Artifacts, Skills, Scheduled and Users (admins) are listed; a project opens that project; chats are listed and found by title.
- Counts read "3 subtasks · 1 fix round", not "3 subtask(s) · 1 fix round(s)": `countOf` in `controller_files.go`, used by the task summary, web search notes, the research note and the planner-questions notification. Rarer messages still use "(s)".
