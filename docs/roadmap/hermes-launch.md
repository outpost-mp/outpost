---
title: outpost launch hermes
status: Built (this PR); untested on the real cluster, Windows and macOS
size: S
manual: Needs Hermes Agent (outside code); tried by hand in the cloud with 0.19.0 and main on the test rig
---
`outpost launch hermes [--local]` starts Hermes Agent with the cluster attached, like the other tools of [launch-coding-tools](launch-coding-tools.md): its MCP tools, or with `--local` a cluster model. Hermes has no command-line or environment way to name a provider with a key, so launch writes a settings file in Outpost's config folder and points `HERMES_MANAGED_DIR` at it (`cmd/outpost/cli_launch_hermes.go`); the person's `~/.hermes` is not edited. It stops when the model's context is under 64,000, and when the machine already has administrator settings for Hermes. If a future Hermes drops the managed folder, `--local` fails with an unknown provider (it is also named as a flag), while the MCP mode would silently lack the tools.
