---
title: Project empty page without Answer-with cards
status: Built (this PR); untested on the real cluster
size: S
release: 1.4
e2e: projresearch.py, chatpicker.py
---
On a project page with no chat yet, the "Answer with" cards (Project planner, Auto, Research) repeated what the composer already offers, and Research appeared twice. The cards are gone there: the line under the heading explains Ask, Task and Research, a small "N models ready" line stays, and the box under the text picks the mode and who answers. Research is listed in that model box only while the Research tab is on. Plain chats keep their cards. Code: `chatPickRender` in `web/chat.js`, `pjResearchOpt` in `web/project.js`. Mockup: `build-shots/project-empty-page/index.html`. Open question for Mark: whether Ask should default to Auto instead of the Project planner (left as the planner, which also starts tasks from Ask).
