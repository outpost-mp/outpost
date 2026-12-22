---
title: MCP servers that run as a program
status: Built (all three steps), off by default; not yet run with a published server or on a real cluster
size: L
manual: Step 1 was tried by hand against Supergateway 4.5.0 with a test server; the attack tests of step 2 are internal/sandbox/sealed_linux_test.go and internal/gate/gate_test.go; of step 3, TestLiveMCPInstall installs three real packages without starting them; the screens are covered by testing/e2e/mcpprogram.py
---
Gap 3 in `docs/competitive-landscape.md`; owner approved the plan 2026-12-22. Many MCP servers are started as a local program (stdio), which Outpost's connectors cannot use.

1. **Bridge recipe** (`docs/integrations.md`): run the server yourself behind a stdio-to-HTTP bridge and add its address. The program has all the rights of the account that starts it.
2. **A sealed space on a node** (`internal/sandbox/sealed*.go`, `internal/gate`): the program runs on one Linux node an admin picks, in its own namespaces and control group, with no files of the machine, scratch space in memory only, and no network except the sites an admin listed, which the node connects to itself. Never on the controller, and no weaker mode for nodes that cannot do it.
3. **Install and screens** (`internal/mcppkg`, `internal/mcprun`, `cmd/outpost/node_mcp.go`, `cmd/outpost/controller_mcp.go`, `web/programs.js`): paste the setup text, read what it will run, install exact versions with checked hashes, use it like any other connector. Off until an admin switches it on.

Connectors also speak MCP 2026-07-28 now, which has no `initialize` and no session (`cmd/outpost/mcp_modern.go`). The older handshake is tried first, so servers that worked before are used as before.
