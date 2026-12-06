---
title: One Settings item in the project menu, no Attach button in Task mode
status: Built (this PR); untested on the real cluster
size: S
release: 1.4
e2e: projmenu.py, projpane.py
---
The project menu had both Edit… (F2) and Settings…, which overlapped. They are now one **Settings…** item (F2): the dialog holds the name, the project instructions (with Draft from the files and suggested rules) and the task defaults, and one Save writes all of it. Code: `openPjSettings` and `project-save` in `web/project.js`; the separate Edit dialog is gone. In the composer's Task mode the extra Attach button is gone too: **Attach** in the ＋ menu attaches starting files to the task, and a small chip shows how many are attached. Code: `web/chatskills.js`, `web/new-task.js`.
