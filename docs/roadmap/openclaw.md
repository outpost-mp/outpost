---
title: OpenClaw runs on the cluster's models
status: Built (this PR); untested on the real cluster, Windows and macOS
size: S
manual: Needs OpenClaw (outside code) and a real model; tried by hand in the cloud, steps in docs/integrations.md
---
`outpost launch openclaw --local` starts OpenClaw on a cluster model, like the other tools of [launch-coding-tools](launch-coding-tools.md). It gets a folder of its own in Outpost's config folder (`cmd/outpost/cli_launch_openclaw.go`), because an OpenClaw folder belongs to one running copy; the person's `~/.openclaw` is not touched. Launch owns the provider, the model and the gateway's mode in that settings file and leaves the rest to the person. A new folder asks before it runs a command, where OpenClaw's own default does not. The outside APIs needed no change.

Not built yet: OpenClaw in Outpost's web UI (an on/off setting, an Install button that keeps it up to date, a sidebar button, one copy per account, sealed off on the controller), on the parts built for Hermes. What was found out for it:

- It is an npm package of about 630 MB installed, and needs Node.js 24.16 or newer in the 24 line, or 26.1 or newer.
- It has a web page, served by its gateway together with its WebSocket on one port. `gateway.controlUi.basePath` puts it under a path, and `gateway.auth.mode: "trusted-proxy"` lets a proxy in front name the signed-in person.
- One gateway is one trust boundary: people who do not trust each other need a gateway each. Whoever is signed in as its owner can run commands as its OS account.
