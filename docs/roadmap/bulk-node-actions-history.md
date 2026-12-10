---
title: Bulk node actions and per-node history
status: Built (this PR); untested on the real cluster
size: M
e2e: nodebulk.py
manual: Bulk update and Wake need real nodes, a newer release and Wake-on-LAN hardware; the lab update stage covers a single node's update only.
---
Feature survey 2 items 2 and 6. Tick nodes on the Nodes page (per row, per group, or all shown) and run Pause, Resume, Wake, Unload model, Update or Restart on them in one go, with one result line naming each failure (`web/node-actions.js`). Update posts the ticked ids to `POST /api/nodes/update` (admin only, `handleUpdateSelected` in `controller_update.go`), which filters to online nodes with a newer release and hands them to the existing canary rollout, so the first-node check and rollback still apply. The other actions loop the existing per-node routes four at a time.

A *History* list in the node details (`node_events.go`, `GET /api/nodes/{id}/events`, admin only): connected, connection lost, model loaded or failed (with error text), unloaded, update, update failed, rollback, restart, pause, resume, sleep, wake, did not wake. Last 200 events and 30 days per node, kept in `node_events.json`, no prompts. The per-node metrics charts (`nodehist.go`) already existed and are unchanged.

Untested: Windows and macOS nodes, a real multi-node update, Wake-on-LAN through the bar, more than one real node (the 12-node layout is simulated in the browser).
