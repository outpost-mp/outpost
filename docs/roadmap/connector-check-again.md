---
title: A node tries its sealed space for connector programs again
status: Built (this PR); untested on the real cluster
size: S
manual: Unit tests replay a node whose first tries fail (`TestMCPNodeTriesAgain`, `TestMCPNodeTriesOnlyWhileOn` in `node_mcp_gaps_test.go`). A start busy enough to fail the check cannot be made on purpose in the lab
---
A node checks that it can seal off a program before it runs MCP servers as programs. It checked once, when the switch was turned on or the node started. A check that failed because the machine was busy, or because the controller's name could not be looked up yet, kept these programs off on that node until somebody used the switch or restarted the node.

The node now checks again after 30 seconds, 1, 2, 5 and 15 minutes, and then every hour until a check works or the switch is turned off (`mcpTryUntil` in `cmd/outpost/node_mcp.go`). It tells the controller only when the answer changes. Until a check has worked no program starts, as before: there is no unsealed way to run one. A check that hangs is ended within about a minute. A node that is not Linux, or is the controller's own, does not check again.

**Found and left:** a check that worked is not repeated, so a node whose system stops allowing sealed spaces later finds out when a program does not start.
