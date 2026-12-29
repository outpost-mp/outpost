---
title: Long notes stay clear of subtask names
status: Built (this PR); not tried in real Safari or on a real phone
size: S
e2e: subtaskrows.py
---
In a task's subtask list, a long note on the right (a best-of judge's reason, a long error) no longer covers the subtask's name: name and note each wrap inside their own column. A best-of row with a Compare button says only which node won; Compare shows the judge's reason. Code: `web/style.css` (`.p-list`), `web/thread.js` (`progressCard`).
