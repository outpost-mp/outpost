---
title: MCP client connectors
status: Built (PR 409); untested against real third-party servers
size: M
e2e: connectors.py
---
Round 2 item 8, owner approved 2026-12-05. Chats can call tools on outside MCP servers (Streamable HTTP, header auth stored encrypted). Settings > API keys > Connectors; ＋ > Connectors per chat; per-tool Ask/Always/Off reusing the cluster-tools ask card (`mcp:<id>:<tool>` kinds). Local models only; results marked as outside data. Code: `mcp_client.go`, `connectors.go`, `web/connectors.js`. No OAuth or stdio. See `docs/chat-and-api.md`. Untested: real servers, real local models choosing connector tools, Firefox/Safari.

Follow-ups (2026-12-05): a tool whose description or inputs change on a refresh drops Always (admin list shows "changed, review"; people's saved Always allow keys carry the tool fingerprint and lapse); the negotiated `MCP-Protocol-Version` is sent; plain-http addresses with a header warn; the approval card lists every argument; after a connector replied, tools not marked read-only ask again.

Follow-up (2026-12-21): OAuth sign-in was added as its own item, off unless switched on: see `connector-oauth-sign-in.md`.
