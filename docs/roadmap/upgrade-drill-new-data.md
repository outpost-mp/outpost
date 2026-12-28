---
title: Upgrade drill covers the certificate authority and messaging links
status: Built (this PR); untested on the real cluster
size: S
e2e: upgrade_drill.py
---
`testing/e2e/upgrade_drill.py` now sets up, on the new version and before the rollback, what older releases do not have: a certificate issued by the controller's own authority (the node takes it on) and a Telegram bot with a linked account (stood in for in the drill). The older controller and node then run on the issued certificate, a program that trusts only `outpost-ca.crt` still connects, the authority's files and the link are left as they were, and after the next update the linked account gets a test message without old messages being handled twice.

Run on 2026-12-28 from 1.0.0, 1.0.19, 1.3.18, 1.5.0 and 1.6.7 to `dev`: all pass, with the mixed-version and crashing-release drills. No upgrade fault. One thing a released version cannot be taught: 1.6.7 and older do not leave the folders of Hermes and OpenClaw out of backups (noted in [operations](../operations.md#rolling-back)). Not covered: Discord (saved the same way as Telegram), Hermes and OpenClaw themselves (they need systemd and their makers' images), Windows, macOS, and service restarts.
