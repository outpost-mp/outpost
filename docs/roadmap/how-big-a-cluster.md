---
title: How big a cluster can get
status: Built (this PR); measured with simulated nodes and small real pools on one cloud machine, untested on the real cluster
size: M
e2e: manyperf.py
---
Outpost was pushed until something gave: nodes per controller, models per node, nodes per pool, calls at once. The nodes were simulated (real connections and join codes, no real models), the pools were real llama.cpp with a 135M model, and everything shared 4 cores.

- **Nodes per controller.** Nothing ever dropped a node, up to 5,000. What gave first was the time to answer a page: some work was done per pair of nodes. State at 1,000 nodes went from 968 to 174 ms (p95, heartbeats at ten times the real rate) and at 2,000 from 4.1 to 0.35 s. At 5,000 it is 1.2 s.
- **Many calls at once.** On 1,000 nodes, 400 API calls sent together took 45 s with models that answer at once, now 3.6 s. Every waiting call goes over every node when anything changes, and that look took a lock per node and worked out model sizes from their names again each time; now it is one short pass (`workerNodes`, `nodesWithModel`). Every finished call also wrote the whole node list to disk.
- **The browser.** Long groups on the Nodes page and the node settings table draw 100 rows, with **Show 100 more**. At 1,000 nodes a redraw went from 310 to 70 ms and opening Chat from 4 to 0.3 s.
- **Nodes per pool.** 15 helpers work and 16 made llama.cpp stop with an internal error: it takes at most 16 devices. Outpost now refuses the pool and says how many nodes to leave out (`pool_size.go`).
- **Models per node.** 20,000 files are fine. Above about 25,000 the node's report passes 4 MB and it was refused without a usable reason; now it says why.
- **Updating more than 1,000 selected nodes** answered "pick at least one node".

Left alone: an update of hundreds of nodes started them all together after the first one passed, which made pages slow (up to 8 s at 500 nodes) while they download. Since then they update in waves (update-nodes-in-waves.md).
