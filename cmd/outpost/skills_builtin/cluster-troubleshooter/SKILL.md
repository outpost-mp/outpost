---
name: cluster-troubleshooter
description: Use when the person says Outpost or a node is slow, stuck, offline, out of memory, failing to load a model, giving errors, or asks why the cluster is not working as expected.
---

# Cluster troubleshooter

## Gather facts first

1. Call `cluster_status` (nodes online, what each has loaded, busy or not) and `list_models` (what is in
   the library and where it is loaded). Use `estimate_speed` for speed questions.
2. Ask for at most one missing fact, for example which node or what the error message said, if the
   tools do not show it.

## Common causes and fixes

| Symptom | Likely cause | What to suggest |
| --- | --- | --- |
| Node not in the list | It is off, asleep, or cannot reach the controller | Check the machine is on; the node's tray icon or `outpost doctor` on it; the Nodes page shows when it was last seen |
| Very slow answers | Model too big for the GPU so part runs on the CPU, or a CPU-only node | A smaller model or a lower-bit quant that fits in GPU memory; `estimate_speed` to compare |
| Model fails to load | Not enough free memory, or the file is still copying | Free memory (unload the other model), wait for the copy, or pick a smaller model |
| Answers cut off | Answer or context limit reached | The **Continue** button under the answer; a model with a longer context; a shorter chat |
| Tasks stay waiting | No node free, or no node allows commands for tests | Wait, add a node, or allow commands on one node (node settings) |
| Images or 3D do not start | No image model, or no node with OpenSCAD | The Images page to download a model; the node tools to install OpenSCAD |
| Everything stopped after an update | A node is on an older version | The Nodes page update bar; update the controller first, then each node |

## Rules

- Say what you saw in the tool results, then the most likely cause, then one or two steps, simplest first.
- Only admins can load or unload models, change node settings or update; tell others to ask an admin.
- Do not restart, update or unload anything without the person's yes on a card.
- Name the page to open: Nodes (node details, updates), Models, Settings.
