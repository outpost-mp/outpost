---
title: MCP servers that run as a program
status: Step 1 of 3 built (this PR): the bridge recipe; steps 2 and 3 approved
size: L
manual: Step 1 is a docs page; it was tried by hand against Supergateway 4.5.0 with a test server
---
Gap 3 in `docs/competitive-landscape.md`; owner approved the plan 2026-12-22. Many MCP servers are started as a local program (stdio), which Outpost's connectors cannot use.

1. **Bridge recipe** (`docs/integrations.md`): run the server yourself behind a stdio-to-HTTP bridge and add its address. The program has all the rights of the account that starts it.
2. **A sealed space on a node** (not built): the program runs on one Linux node an admin picks, in its own namespaces and control group, with no files of the machine, scratch space in memory only, and no network except the sites an admin listed, which the node connects to itself. Never on the controller, and no weaker mode for nodes that cannot do it.
3. **Install and screens** (not built): paste the setup text, read what it will run, install exact versions with checked hashes, use it like any other connector. Off until an admin switches it on.
