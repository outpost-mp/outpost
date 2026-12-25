---
title: Drill for a release that crashes
status: Built (this PR); runs nightly at the end of the upgrade drill (Linux only)
size: S
e2e: upgrade_drill.py
---
`testing/bad_release.py` publishes a release that crashes while automatic install is on, from a stand-in GitHub, to three clusters: one whose controller crashes at once, one whose controller crashes after 30 seconds, and one whose node crashes. Something that restarts programs as systemd does runs them. The machine must go back to the version before by itself, that release must be held and not installed again (also not after a restart of the controller), the controller must not stay in safe mode, chats must be as they were, and the next good release must install by itself on both. `testing/e2e/upgrade_drill.py` runs it at its end; by hand it takes about 4 minutes.

It was written for the first rerun of all drills after the fixes of 2026-12-25 (#1007 to #1031), because no drill covered a release that crashes on the controller ([controller-read-updates-and-placement](controller-read-updates-and-placement.md)). Holding works in all three cases. It found one fault: after a release that ran for a while before it crashed, the controller went back but started in **safe mode**, with scheduled tasks and automatic resume off until somebody restarted it, because the starts of the failed release counted against the version it went back to. That is fixed in #1033, and all three pass.

Not covered: Windows, where a launcher does the restarts, macOS, a release that hangs instead of ending, and going back to a release from before this fix.
