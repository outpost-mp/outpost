---
title: Premium feel review: layout changes (task pane, sidebar, new chat, Settings)
status: In progress on the premium-feel branch; not merged; untested on the real cluster, Firefox, Safari and real phones
size: L
e2e: projpane.py, panelresize.py, chattask.py, chatsidebar.py, groups.py
---
The layout proposals from the 2026-12-17 review (review page: build-shots/premium-feel-review/index.html in the project files), built on one branch so the owner can try them on the cluster before anything reaches dev. Follows [premium-feel-review](premium-feel-review.md).

Built so far:

- Item 3, task and thread pane: a task or thread beside a chat or project chat takes 60% of the page until the person drags the divider (`frac` in `sideResizer`, app.js; `PJ_W_TASK` in project.js). A dragged width is still remembered; double-click returns to 60%.
- Item 3, sidebar: a plain chat that holds nothing but the task it started is listed once, as the task (`soloTaskChat`, groups.js). A search or filter lists the chat again.
