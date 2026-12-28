---
title: Hermes and OpenClaw reach their own account's tasks only, and approve no plan
status: Built (this PR); untested on the real cluster
size: S
manual: Go test `TestAdminsSealedAppReachesOnlyTheAdminsOwnTasks` (`cmd/outpost/sealed_reach_test.go`) calls the task tools as an admin's copy; the real apps were not run for it
---
Found by the security review of 2026-12-28, which read everything that became reachable from outside since the audit of 2026-12-26: Telegram and Discord, the controller's own certificate authority, Hermes and OpenClaw, the Home Assistant guide and archives in project chats.

An admin's copy of Hermes or OpenClaw used the MCP server as an admin's token does, so it listed, read, answered and (where **Let MCP approve plans** was on) approved every person's tasks. Such an app runs what a model made of web pages and can reach the internet, so text planted in a page could have had it read other people's files and send them away. Now a copy reaches the tasks of its own account only, whoever that is (`mcpReachesAll`, and the gate in `mcpLocal` judges it as an ordinary account). An admin's own token and browser reach every person's tasks as before.

No copy approves a plan any more, whatever the setting says (`fromSealedApp` in `mcp_server.go`): approving starts commands on the nodes, which are outside the app's seal and inside the home network, the one place the seal keeps it from. The plan waits for the person in Outpost, and the skill the apps are given says so.

Read and left as they are: the rest of what the review covered. What it noted for later is in the pull request.
