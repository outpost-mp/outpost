---
title: CLI gaps: cancel, approve, held plans, interrupted tasks
status: Built (this PR); untested on a real controller
size: S
manual: CLI against a real controller over a slow link and on a Windows console; the Go tests use a fake controller.
---
From the Fable plan (plans/fable-build-plans-cli-browser-connectors.md, C-1 to C-6): `outpost task cancel ID` and `task approve ID`; `--wait` and `task approve` never approve a plan held for a click (`hold_reason`); an interrupted task is waited for only when it resumes by itself (`auto_resume`); file download streams to a temp file with its own 30 minute deadline and caps (2 GB zip, 8 GB unpacked); the fingerprint advice says to compare it with Settings, Security.
