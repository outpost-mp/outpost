---
title: macOS hand test for the M1 Mac mini
status: Written, updated 2026-12-11 for the Mac mini as a lab node; not yet run
size: S
release: 1.0
manual: The test itself is the manual step (testing/README.md, "macOS hand test")
---
(2026-12-05) A ten-step numbered hand test for a real Mac: one-paste install from Add node, Gatekeeper, Local Network, keep-awake, Metal GPU and tok/s, menu bar item, update and rollback, uninstall. Each step says what to expect and what to send back. Docs only; no code changed.

(2026-12-11) Reordered for a Mac that is already a node: steps marked RC run from a Remote Control session on the Mac, the rest (Local Network list, GPU meter, menu bar, reboot at the login window, Gatekeeper dialog) need Mark. Uninstall and re-install only with Mark's OK. Add node step follows PR 516 (serves the controller's own version).

(2026-12-11, first run) Steps 1-6 passed from a Remote Control session on the Mac mini (macOS 26.7, 1.5.2-dev): service, Check cluster, Metal at 25.5 tok/s, update and rollback in seconds. Found and fixed: one extra `caffeinate` per update or rollback (the node re-executes with the same pid; `caffeinateFor` in `node_awake.go` now reuses the running one). Test text fixed for the agent-folder version, newer llama.cpp logs, `/v1` node choice, the dev channel in Add node, and the update hold after rollback. Open: the menu bar item may not read the root-owned node folder; the update-hold field rejects dev versions; steps 7-10 and the overnight check.

(2026-12-11, follow-up) Fixed both open bugs: the menu bar item now finds node.json by name in the 0711 node folder (`dirHasFile` stats before listing), and the update-hold endpoint accepts branch builds such as `1.5.2-dev.93`. Untested on a real Mac.
