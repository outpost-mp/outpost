---
title: New-project welcome and empty Threads pane
status: Built (this PR); e2e only, untested on the real cluster
size: S
e2e: pjwelcome.py
---
Mark's ask (2026-12-17), from a screenshot of a Claude project page. An empty project conversation shows one quiet line ("What should <project> do next?") and three starter buttons that fill the message box and pick Ask, Task or Research (they never send). The empty Threads pane shows four small status icons and one line saying what will appear there. Code: `pjEmptyHead` and `pjConvSection` in `web/project.js`, styles in `web/style.css`. The update notice and the model/status line under the composer from the same screenshot were not built.
