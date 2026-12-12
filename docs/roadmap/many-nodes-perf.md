---
title: Controller tested with 200 simulated nodes; stricter static checks
status: Built (this PR); the real cluster has about 10 nodes, so the larger sizes are only simulated
size: M
e2e: manyperf.py
---
Job specs J-6 and J-8 of the Fable review. `cmd/outpost/perf_nodes_test.go` (build tag `perf`, `sh testing/run_all.sh perf`, also at the end of the nightly `E2E_FULL` run) starts real WebSocket nodes against the controller's node endpoint at 10, 50, 100 and 200 nodes, with a heartbeat every second, pages polling `/api/state` and `/api/models`, three tabs on the state stream, a probe of how long the main lock makes others wait, then every node dropping and reconnecting at once. `testing/e2e/manyperf.py` times the Nodes and Models page redraws in the browser.

What it found and fixed: (1) every connect, disconnect and last-seen update saved the whole node list, and every node event the whole history, while the main lock was held, so 200 reconnecting nodes froze the controller for about 0.6 s (reconnect 1.3 s); both are now saved once, 2 s after a burst, and flushed on shutdown, backup and update (reconnect 16 ms, longest lock wait 14 ms). (2) the cluster state was encoded after the main lock was released while it still pointed at live node records, a data race found under `-race`; it is now encoded under the lock. (3) the state stream, `/api/state` and `/api/models` are gzip-compressed for browsers that take it: about 420 KB a second per open tab becomes about 25 KB at 200 nodes. Nodes page redraw is about 50 ms at 200 nodes and Models about 3 ms, so the pages needed no change.

CI's staticcheck job now runs `testing/staticcheck.sh`: bug checks, simplifications and unused code, judged across Linux, Windows, macOS and the e2e and perf tags; 25 findings (mostly unused code) were fixed.

Untested: a real cluster of more than about 10 nodes, Firefox and Safari reading the compressed state stream (Chromium checked), a reverse proxy in front of the controller with the compressed stream.
