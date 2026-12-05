---
title: MCP client connectors
status: Built (PR 409); untested against real third-party servers
size: M
e2e: connectors.py
---
Round 2 item 8, owner approved 2026-12-05. Chats can call tools on outside MCP servers (Streamable HTTP, header auth stored encrypted). Settings > API keys > Connectors; ＋ > Connectors per chat; per-tool Ask/Always/Off reusing the cluster-tools ask card (`mcp:<id>:<tool>` kinds). Local models only; results marked as outside data. Code: `mcp_client.go`, `connectors.go`, `web/connectors.js`. No OAuth or stdio. See `docs/chat-and-api.md`. Untested: real servers, real local models choosing connector tools, Firefox/Safari.
