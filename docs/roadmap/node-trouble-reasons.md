---
title: Why a node misbehaves (reasons in History, crash and memory counts, more metrics)
status: Built (this PR); unit-tested and checked on the rig with a real Prometheus; untested on the real cluster, Windows and macOS
size: M
e2e: chaos.py
manual: The reasons need a node that really drops out; the rig checks a killed and a frozen node, not a power cut, a real out-of-memory kill or a reboot.
---
The history of a node that dropped out said only "Connection lost". On 2026-12-22 a small node that ran out of memory took a
long look at charts and logs to explain, so the controller now says what it knows at that moment (`node_why.go`).
**History, log and offline notification:** how the connection ended (no heartbeat, cut at once, replaced), the node's last
report before it (memory, swap, GPU memory, heat, disk, what it was doing), and on return how long it was gone and whether the
machine restarted, only Outpost did, or neither, with the node's own view of the break. New entries: model server crashed, out
of memory. Log lines name the node, not only its id.
**From the node (`node_uptime.go`):** its uptime and the machine's, how its last connection ended, model servers that died while
in use, and Linux's count of programs killed for lack of memory. Older nodes send none of it and older controllers ignore it.
**Metrics:** per node: lost connections by reason, last seen, start and boot time, crashes, out of memory, failed loads, jobs by
kind and result, first-token wait, swap, disk, clock, health; for the controller: start time, goroutines, heap, lock wait, disk.
Two nodes with the same name no longer give two samples with the same labels. Alert rules in `docs/grafana/outpost-alerts.yml`.
**Diagnostics zip:** adds `node-history.txt` and `metrics.txt`.
Counts are kept in memory and start at 0 with the controller. Not included: systemd-oomd kills (not in the kernel's count) and
the picture server's crashes.
**Fixed 2026-12-23:** a restart that took under a second read "Outpost kept running there" in the History, because the age of the
new run was compared with the gap. A node that names a new run has restarted, whatever the times say.
