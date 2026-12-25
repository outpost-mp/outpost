---
title: The page shows what the controller says about cut-off lists
status: Built (this PR); untested on the real cluster
size: S
e2e: read_totals.py
---
The page side of faults found while reading the web UI and the controller on 2026-12-25:

- The sidebar search says how many older matches were left out; **Chats by size** and a project's artifacts say how many there are when only some are listed.
- A node's details list that node's own newest jobs, also when the rest of the cluster ran many more since.
- Times on Scheduled keep their hour across a summer time change.
- **Regenerate** and **Try on** are no longer offered on a research report, which the controller refuses.
- An answer that failed halfway shows what it had written as well as the error.
- Settings says that a paid default planner writes the plan only, and that the logs in a diagnostics zip can name addresses.
