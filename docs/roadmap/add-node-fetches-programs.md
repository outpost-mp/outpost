---
title: Add node fetches every system's program on a fresh controller
status: Built (this PR); checked against the real v1.4.6 release from a fresh controller; Windows and macOS installs themselves untested
size: S
release: 1.0
manual: Go test (addnode_fetch_test.go) plus a hand run of a fresh controller against GitHub
---
(2026-12-05 release-readiness check) A new controller only held its own system's program, and only after two minutes, so the one-paste Add node command failed for a first Windows, Mac or Arm node ("no release uploaded"). Opening Add node now makes the update check fetch all five programs from the signed release (when update checks are on and the update loop is running); the dialog lists which are still missing and updates by itself. Code: `fetchForAddNode` in `controller_ghupdate.go`, `handleNewToken` and `handleTokenStatus`, `web/dialogs.js`.
