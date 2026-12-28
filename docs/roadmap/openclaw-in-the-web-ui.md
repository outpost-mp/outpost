---
title: OpenClaw installed by Outpost, one per account, opened from the sidebar
status: Built (this PR); tried on one Debian 13 virtual machine, installed and used on the real cluster
size: M
release: 1.0
e2e: sealedapps.py
---
The owner asked for OpenClaw the way Hermes was built ([hermes-in-the-web-ui](hermes-in-the-web-ui.md)): an on and off switch, an Install button that keeps it up to date, a sidebar button, one for every account, sealed off on the controller, work sent to the controller only.

- **One piece of code for both:** `sealed*.go` and `web/apps.js`; what differs is in `sealed_hermes.go` and `sealed_openclaw.go`. A third app needs a file like those and its words in `APPS`.
- **The program:** the makers' container image on GitHub's registry, tag `latest` (their stable releases), 0.7 GB.
- **The page:** port 8447. OpenClaw's "trusted proxy" sign-in: Outpost says who is there, and new browsers are let in without a pairing step.
- **Settings:** it has none that win over a person's, so Outpost's helper writes Outpost's into the settings file before each start, inside the seal, and leaves the rest alone.
- **Commands run without asking,** OpenClaw's own default, because of the seal; `outpost launch openclaw` on a person's own computer asks.
- **Also changed for Hermes:** what an app's page kept in a browser is cleared at the first visit after each sign-in, and a page left open from an earlier sign-in is refused until the app is opened from Outpost again.
- **Later:** stop accepting the sign-in cookie's old name, which a page on another port can set; backups; the makers' signature on the image; a browser (their larger image has one).
- **Tried** with the real program and a 2B model on that machine: install, open, an answer, a command, the cluster tools, a second account, off and on, delete, remove.
- **Later:** memory search by meaning, through Outpost's embedding models.
- **Untested:** arm64, its messaging apps, an update between two real versions.
