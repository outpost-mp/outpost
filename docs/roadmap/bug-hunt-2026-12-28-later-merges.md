---
title: Bug hunt of the later merges of December 28 (#1125 to #1134)
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
manual: One fix with its own Go test; needs two nodes where only one can run the app
---
One fault fixed. A crashed screenshot of a running app moves to another node (#1130). When the app could not start
there, for example on an older Python, the task was told the app does not start and could send a fix round after code
that runs. The browser crash is now reported instead. Code: `cmd/outpost/visual.go`.

Found and left: a task deleted during its first paid OpenRouter call can keep its title on the Usage page when the cost
lookup takes more than 5 seconds. **Fixed since:** [leftovers-dec-29](leftovers-dec-29.md). Everything else read (#1125, #1127, #1129, #1131 to #1134) showed no fault.
