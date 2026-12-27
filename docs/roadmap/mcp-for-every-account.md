---
title: The MCP server works for every account
status: Built (this PR); untested on the real cluster
size: S
manual: Go tests call every tool as an admin and as an ordinary account (`TestMCPServerOrdinaryAccount` in `mcp_gaps_test.go`, and the access table)
---
Only admins could connect a tool to Outpost's MCP server (`/mcp`), because its task tools worked with every person's tasks. Now any account can, with an **MCP only** or **Full access** token of its own. An ordinary account lists, reads, answers and starts only its own tasks; somebody else's task answers "no such task", word for word as an id nobody has. An admin's tools still reach everybody's.

The calls behind the tools go through the same gate as the web UI (`gateRoute` in `userdata.go`, called by `mcpLocal`), so a task in a project the person has lost can be looked at but not continued, and its files are not served. Paid planners need both the MCP setting and the person's own permission.

This is the first half of Hermes in the web UI: each person's Hermes hands work to the controller as that person.
