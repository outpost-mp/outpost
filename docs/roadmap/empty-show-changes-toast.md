---
title: Toast when Show changes has nothing to compare
status: Built (this PR); untested on the real cluster
size: S
release: 1.4
manual: Small web UI wording change; no lab check or e2e script covers the task result card's More menu.
---
On a task's first run every file is new, so "Show changes" had no earlier version to compare with and opened an empty dialog. It now shows a short toast at the bottom ("No changes to show yet: this run created the files.") that fades on its own, and leaves the dialog closed. Code: `showChanges` in `web/thread.js`, using the existing `toast` helper. The `.patch` links are unchanged: a first run's patch lists the files as new and downloads normally.
