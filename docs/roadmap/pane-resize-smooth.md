---
title: Smooth resizing of the project pane, at one width, and the task title on its own row
status: Built (this PR); tested in Chromium on the e2e rig; untested in Firefox, Safari and on the real cluster
size: S
e2e: panelresize.py
---
Dragging the edge of the project pane while the page updated made it jump back to the default width: a redraw re-applied the saved width over the one under the pointer. `sideResizer` (web/app.js) now leaves the width alone while the edge is held.

The project pane also has one width (480 px until dragged, 380 to 1,200 px) whether it lists the threads or shows a thread or a task. Before, the list and an open thread each had their own. The task pane beside a plain chat keeps its width.

A task in either pane has two heading rows: spending and the task's buttons on top, the title on a row of its own below, as a thread in the pane already had.
