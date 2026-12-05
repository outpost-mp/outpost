---
title: Diagnostics name the controller's git and ssh
status: Built (this PR)
size: S
manual: Unit test TestToolVersionLine; the summary text itself is read by a person.
---
The diagnostics download's `summary.txt` now lists the versions of `git` and `ssh` on the controller (or says they are not installed) and which state copies from before updates are kept. Git problems are the most common report that depends on the machine. Code in `cmd/outpost/diagnostics.go` (`toolVersionLine`: three second limit, bare environment). From the polish list (B5 item 19); the freeze reports were already included.
