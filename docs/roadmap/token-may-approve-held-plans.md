---
title: An API token approves held plans only when that was chosen at creation
status: Built (this PR)
size: S
manual: Unit tests TestHeldPlanNeedsSessionOrChosenToken, TestNewAPITokenApproveHeld, TestMCPDoesNotApproveHeldPlan and TestCLIHeldPlanAndInterrupted cover the server, MCP and the command line client. By hand: create a Full access token with and without the box and approve a held plan with each.
---
A plan "held for a click" (outside text was involved) could be approved by any Full access API token, so a script could click the hold away; only the command line client refused, on its own side. Now the controller refuses unless the request comes from a signed-in browser or from a Full access token created with **May approve held plans** (owner's decision 2026-12-05: a setting chosen when the token is made, off by default, so existing tokens cannot). The box appears in Settings, Security, API tokens once Full access is chosen, and such tokens carry an "approves held plans" label. The MCP server never approves a held plan. The command line client now asks the controller and reports its answer. Code: `cmd/outpost/controller_auth.go` (`ApproveHeld`, `heldPlanBlocked`), `tasks_http.go` (`handleApproveTask`), `mcp_server.go`, `cli.go`, `web/settings.js`, `web/index.html`.
