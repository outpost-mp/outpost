---
title: Sign-in sessions stored hashed
status: Built (this PR); unit tested, and the upgrade drill covers carry-over on update
size: S
release: 1.5
checks: core.sessions-audit
e2e: upgrade_drill.py
---
Item SB-6 of the 2026-12-21 security audit. The controller keeps the SHA-256 of each session token instead of the token, in memory and in `sessions.json` (`cmd/outpost/sessions.go`), so reading a file in the data folder no longer gives a working sign-in. Who and where moved into the same file (`sessions.json.meta` is gone), so a crash between two saves can no longer leave a session without its owner. The first start after the update converts existing sessions, so nobody is signed out, and removes the old tokens from the data folder and from the `state-before-*` and `.before-restore-*` copies. A rollback to a version from before this signs everyone out: the file has a shape those versions cannot read, on purpose, because they would accept a stored hash as a cookie. Encrypted backups made before the update still hold tokens, which expire 7 days after sign-in.
