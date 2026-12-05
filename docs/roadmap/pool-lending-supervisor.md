---
title: Lending supervisor stays in order (no stray RPC servers)
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a real pool and a node restart during pool setup; the unit tests use a stand-in RPC server.
---
Findings PL-1, PL-2 and CP-1 of the 2026-12-05 concurrency review. The node runs `rpc.start`, `rpc.stop` and the resume at boot one after the other, in the order they arrived (`opQueue` in `cmd/outpost/opqueue.go`), so a stop sent before a start can no longer run after it. `rpcMgr.start` and `stop` also hold `opMu` from beginning to end, and `launch` takes the generation it was started under: if a stop or another start moved it meanwhile, the new process is killed instead of kept (`errRPCSuperseded`), so a crash restart that overlaps a stop no longer resumes lending, and two starts no longer leave a second RPC server holding memory. A TLS pool's stream token is granted again every hour while the node lends (it used to run out after 24 hours, which made a late reload on the main node fail once and rebuild the pool). The node's read loop also uses a fresh message envelope per message, as the controller's already did.

Untested: a real llama.cpp RPC server, Windows, a node restart in the middle of a pool setup.
