---
title: Node-to-node link test, pooling preview and slow-link warning
status: Built (this PR); untested on the real cluster
size: M
manual: Needs two real nodes on a real network; unit tests cover the speed endpoint, the pinned-TLS client, the controller's skip rules and the node's request checks. The UI preview is not covered by an e2e script.
---
Survey rank 5, phase 1 (read-only). The peer server (`transfer/`) gets `GET /v1/speed?bytes=N` behind the same granted token as file downloads (N up to 256 MiB, zeros, no disk). `transfer.MeasureLink` times five empty requests on a warm pinned-TLS connection (median round trip) and one bulk download. The controller (`controller_links.go`) grants a one-minute token on the far node, asks the near node (`node.ask` kind `link.test`, feature `link.test`), revokes the token and keeps the result in memory for a day (`GET /api/links`, `POST /api/links/test`, one test at a time, at most 45 pairs). A test is skipped when either node serves or lends to a pool, has a pipeline being set up or is copying a model. Check cluster shows the table; the Load dialog's pool section shows the preview (shares, copy time, warning under 1 Gbit/s or over 2 ms).

Guards: no change to the pooling, load or RPC code; the test never runs against a node in a pool; the token is single purpose and short lived and is revoked afterwards; node-side checks on address, fingerprint and size (1 to 64 MB); admin only (default scope rule).

Not built: choosing pipeline versus tensor split for a pool (llama.cpp has no tensor split over RPC), an expected tokens-per-second figure for a pool, links tested automatically, the links table as a column inside the per-node check rows.

Untested: real networks and Windows or macOS nodes, a node whose firewall blocks the file-sharing port (the result is an error row), the preview on more than ten nodes, phone layout and dark mode of the new table and warning (no screenshots taken).
