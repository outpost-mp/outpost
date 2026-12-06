---
title: Local-only mode
status: Built (this PR); untested on the real cluster
size: M
manual: Needs a real network with an internet path to prove nothing leaves; unit tests cover the address rules, the guarded transport, settings push, and a scan that lists every outbound client.
---
Survey rank 7, named "Local-only" because "offline" already means a disconnected node. `internal/netguard` guards `http.DefaultTransport` (installed first in `main`) and offers a guarded dialer for web look-ups and a host check for `git` and `apt-get`. `Settings.LocalOnly` is pushed to nodes in `NodeSettings.LocalOnly`; `OUTPOST_LOCAL_ONLY=1` forces it on. The update check refuses while on (uploads and rollback unchanged), and a strict sandbox keeps the network off for commands that asked for it. `TestOutboundClientsReviewed` lists every file that dials on its own. UI: one card under Settings → Security, and "· Local only" in the sidebar account line. Documented in `docs/operations.md`.
