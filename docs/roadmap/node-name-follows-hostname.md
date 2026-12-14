---
title: Node name follows a host rename
status: Built (this PR); untested on real Windows and the real cluster
size: S
release: 1.0
manual: Needs a real machine renamed and restarted; covered by the unit test TestFollowHostname only
---
A node was named after its host name once, at join, so renaming the machine (Mark renamed a Windows node) left the old name in Outpost. Every connect already reports the host name in `Hello`; the controller (`followHostname` in `cmd/outpost/controller_nodehub.go`) now renames the node when its name still equals the host name it reported last time (case-insensitive; for the built-in node, "host (controller)"), and records a "renamed" event in the node's history. A name the owner typed, or passed with `--name` at join, differs from the host name and is never changed. Untested on real Windows and the real cluster. Since the node can now change its own name at any connect, the controller tidies the reported host name first (`cleanHostname`: line breaks, other control and formatting characters dropped, at most 253 characters), at join and on every connect (security scan 2026-12-14, `TestCleanHostname`).
