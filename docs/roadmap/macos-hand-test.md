---
title: macOS hand test for the M1 Mac mini
status: Written, updated 2026-12-11 for the Mac mini as a lab node; not yet run
size: S
release: 1.0
manual: The test itself is the manual step (testing/README.md, "macOS hand test")
---
(2026-12-05) A ten-step numbered hand test for a real Mac: one-paste install from Add node, Gatekeeper, Local Network, keep-awake, Metal GPU and tok/s, menu bar item, update and rollback, uninstall. Each step says what to expect and what to send back. Docs only; no code changed.

(2026-12-11) Reordered for a Mac that is already a node: steps marked RC run from a Remote Control session on the Mac, the rest (Local Network list, GPU meter, menu bar, reboot at the login window, Gatekeeper dialog) need Mark. Uninstall and re-install only with Mark's OK. Add node step follows PR 516 (serves the controller's own version).
