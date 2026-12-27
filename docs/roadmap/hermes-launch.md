---
title: outpost launch hermes
status: Built (this PR); untested on the real cluster, Windows and macOS
size: S
manual: Needs Hermes Agent (outside code); tried by hand in the cloud with 0.19.0 and main on the test rig
---
`outpost launch hermes --local` starts Hermes Agent on a cluster model, like the other tools of [launch-coding-tools](launch-coding-tools.md). Hermes has no command-line or environment way to name a provider with a key, and it answers through a background gateway per Hermes home that outlives the run. So launch gives it a home of its own in Outpost's config folder and writes a settings file that `HERMES_MANAGED_DIR` points at (`cmd/outpost/cli_launch_hermes.go`); the person's `~/.hermes` is not touched. It stops when the model's context is under 64,000, and when the machine already has administrator settings for Hermes.

Not built: Hermes on its own model with the cluster's MCP tools for one run (the person's running gateway would not see them), and sharing the person's memory and skills with the launched Hermes.
