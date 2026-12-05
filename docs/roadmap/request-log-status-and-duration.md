---
title: Request log shows status and duration
status: Built (this PR)
size: S
manual: Unit tests cover the log line, what is left out, and that WebSocket take-over and streaming still pass through the logging handler; reading the lines on the real controller is a look at journalctl.
---
The controller's request log line now ends when the call ends and carries the status code and the time taken (`POST /api/chats/c1/send 200 1840ms from 192.0.2.7:51234`). Quick successful reads (a GET answered in under 50 ms) are left out; `OUTPOST_DEBUG=1` logs them too. The constantly polled state and job routes are still never logged. Code in `cmd/outpost/request_log.go` (`logRequests`, `statusWriter`, which passes Flush and Hijack through for streams and node connections). From the polish list (B5 item 17).
