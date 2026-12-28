---
title: Hermes and OpenClaw reach their own account's tasks only
status: Built (PR 1128); untested on the real cluster
size: S
manual: Go test `TestAdminsSealedAppReachesOnlyTheAdminsOwnTasks` (`cmd/outpost/sealed_reach_test.go`) calls the task tools as an admin's copy; the real apps were not run for it
---
Found by the security review of 2026-12-28, which read everything that became reachable from outside since the audit of 2026-12-26: Telegram and Discord, the controller's own certificate authority, Hermes and OpenClaw, the Home Assistant guide and archives in project chats.

An admin's copy of Hermes or OpenClaw used the MCP server as an admin's token does, so it listed, read, answered and (where **Let MCP approve plans** was on) approved every person's tasks. Such an app runs what a model made of web pages and can reach the internet, so text planted in a page could have had it read other people's files and send them away. Now a copy reaches the tasks of its own account only, whoever that is (`mcpReachesAll`, and the gate in `mcpLocal` judges it as an ordinary account). An admin's own token and browser reach every person's tasks as before.

Approving plans: PR 1128 first refused it from every copy, whatever the setting said. The owner chose on 2026-12-28 that a copy follows **Let MCP approve plans** like any other MCP client, so that refusal was taken out again: with the setting on, a copy approves plans of its own account.

Read and left as they are: the rest of what the review covered. What it noted for later is in the pull request.
