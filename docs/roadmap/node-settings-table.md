---
title: Settings table on the Nodes page, with Set… for ticked nodes
status: Built (this PR); untested on the real cluster and real phones
size: M
e2e: nodesettings.py
---
A *Settings* view on the Nodes page (List | Settings) shows one row per node and one column per common setting
(model control, unload when idle, memory kept free, yield the GPU, allow commands, sandbox, sleep, hours,
storage limit, target speed, vLLM, attached server), with values changed from the default in bold. A value
opens that node's All settings window at that row. **Set…** in the bulk bar changes one setting on every ticked
node, or resets it, four nodes at a time through the existing per-node settings route (no new routes). Address
`#/nodes?view=settings&focus=<column>` opens the view with a column marked; the chat's Run code alert uses
`focus=exec`. Design: option D from the node settings redesign mockups, picked by Mark (2026-12-11) alongside
the details panel and window (`node-settings-window.md`). Untested: real phones, Firefox and Safari, the real
cluster with more than a few nodes.
