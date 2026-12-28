---
title: Hermes installed by Outpost, one per account, opened from the sidebar
status: Built (this PR); tried on one Debian 13 virtual machine, installed and used on the real cluster
size: L
release: 1.0
e2e: sealedapps.py
---
The owner asked for it on 2026-12-27: an on and off switch, a button in the sidebar, work sent to Outpost by itself, one for every account, and an Install button so that Hermes updates without a new Outpost. He chose "the controller, sealed off" for where it runs, and a general **Integrations** tab where the settings of other apps go too.

- **Install and update:** the makers' container image from Docker Hub, unpacked without Docker; tried before it is used, back to the version before when most do not start; nightly unless switched off.
- **Work for Outpost:** model calls go to the controller, which picks a node with room for 64,000 tokens; tasks go through the MCP server, as the account.
- **The seal:** one systemd unit per account with no network, no rights, a root folder of its own and sockets that belong to the account. See `docs/security.md`.
- **The page:** a port of its own (8446), opened by Outpost's sign-in.
- **Made at the first click:** installing puts only the program on the controller; an account's copy and token come when that person first opens it, and the card lists only those (the owner asked, 2026-12-27).
- **After the first try on the real cluster (2026-12-27):** both apps ran on UTC, now on the person's time zone (`sealed_zone.go`); some parts of Hermes took a model for 256,000 tokens, now 64,000 everywhere.
- **Code:** `sealed*.go`, `internal/ociimage`, `web/apps.js` (shared with [OpenClaw](openclaw-in-the-web-ui.md)). No new library, nothing added to the binary but code.
- **Later:** backups of what Hermes remembers; the makers' signature on the image.
- **Untested:** arm64, other Linux versions, a night's update with the real registry.
