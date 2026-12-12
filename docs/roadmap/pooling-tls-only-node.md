---
title: Nodes refuse plain memory lending; the lending helper must be the one that answers
status: Built (this PR); unit tests only; untested on the real cluster (needs a lab pooling run)
size: S
release: 1.5
stages: pool
---
Two items from the 2026-12-12 run-through, at Mark's say-so the same day ("close, no old controllers are online").

**Plain lending is gone (RT-15).** The controller has only asked for TLS pools since #458, but a node still accepted the older request: an open port in front of the RPC server that checked only the caller's address. A node now refuses that request before it stops anything of its own, and a lending setup saved that way by an older version is dropped at start, not resumed. The gatekeeper code is removed (`node_rpc.go`).

**The helper that answers must be ours (RT-14).** The node looks for a free loopback port and then starts the RPC server on it. If another program on the machine took the port in between, the node used to see "the port answers" and report lending as ready. The RPC server gives up when it cannot have its port, so the start now also requires our own process to still be running two seconds after the port answers (each pool start takes two seconds longer), and fails otherwise; when the helper exits later, pool streams are refused until its restart. The process is now waited on in one place for its whole life. Not closed completely: a helper that needs more than those two seconds to reach its port (a slow GPU start) could still be reported ready until it exits; the restart then moves to another port.

Untested: a real pool on the lab cluster (load, chat, helper restart mid-pool), Windows and macOS.
