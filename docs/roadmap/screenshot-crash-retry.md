---
title: Screenshots work again where the sandbox hides the graphics cards
status: Built (this PR); reproduced and fixed on a build machine, not yet run on the cluster
size: S
release: 1.0
manual: The crash needs a real browser under Landlock without a private file tree; Go tests cover the flag, the retry and the log with a stand-in browser
---
Page screenshots failed on an Ubuntu node with Chromium's "GPU process isn't usable". Chromium looks for graphics cards
through libpci even with `--disable-gpu`, and libpci ends the process when it may not list `/sys/bus/pci/devices`, which
the sandbox refuses on a node where it cannot build a private file tree. There the screenshot commands and the agent's
browse tool now start Chromium with `--use-gl=disabled` (WebGL pages stay blank; the sandbox is unchanged). A crashed
screenshot is also tried once more, on another node when there is one, and the log names the node. Code:
`cmd/outpost/visual.go`.
