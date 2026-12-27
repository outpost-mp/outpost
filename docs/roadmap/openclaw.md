---
title: OpenClaw runs on the cluster's models
status: Built (this PR); untested on the real cluster, Windows and macOS
size: S
manual: Needs OpenClaw (outside code) and a real model; tried by hand in the cloud, steps in docs/integrations.md
---
`outpost launch openclaw --local` starts OpenClaw on a cluster model, like the other tools of [launch-coding-tools](launch-coding-tools.md). It gets a folder of its own in Outpost's config folder (`cmd/outpost/cli_launch_openclaw.go`), because an OpenClaw folder belongs to one running copy; the person's `~/.openclaw` is not touched. Launch owns the provider, the model and the gateway's mode in that settings file and leaves the rest to the person. A new folder asks before it runs a command, where OpenClaw's own default does not. The outside APIs needed no change.

OpenClaw in the web UI is its own item: [openclaw-in-the-web-ui](openclaw-in-the-web-ui.md).
